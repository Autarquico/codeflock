// Package mcp serves the peer network to a model over the Model Context
// Protocol. Every tool is one of the use cases of the CLI (cli.Jobs), and the
// profile decides which tools exist at all.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"
	"unicode"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Autarquico/codeflock/internal/buildinfo"
	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/providers/status"
)

// Profile is what a model may do. Write includes Read.
type Profile string

// The profiles of `cflk mcp serve`.
const (
	Read  Profile = "read"
	Write Profile = "write"
)

// ParseProfile reads the value of --profile.
func ParseProfile(s string) (Profile, error) {
	switch p := Profile(s); p {
	case Read, Write:
		return p, nil
	}
	return "", domain.NewError(domain.CodeInvalidRequest,
		fmt.Sprintf("unknown profile %q: use read or write", s), nil)
}

// Transport is how the model reaches the server. What a conversation shows
// depends on it: only a model on this machine's stdio may read its text.
type Transport string

// The transports of the server.
const (
	Stdio Transport = "stdio"
	HTTP  Transport = "http"
)

// Jobs is what the tools use of a peer: the use cases of the CLI, which
// cli.Jobs implements.
type Jobs interface {
	Run(ctx context.Context, req cli.RunRequest) (cli.JobView, error)
	List(ctx context.Context, peer string) (cli.JobList, error)
	Peers(ctx context.Context) ([]cli.PeerView, error)
	Diff(ctx context.Context, req cli.DiffRequest) (cli.DiffResult, error)
	Show(ctx context.Context, id string) (cli.JobView, error)
	ShowUsage(ctx context.Context, id string) (cli.JobWithUsage, error)
	Stop(ctx context.Context, id string) (cli.JobView, error)
	Resume(ctx context.Context, id string) (cli.JobView, error)
	Screen(ctx context.Context, id string) (string, error)
	Transcript(ctx context.Context, id, after string) (cli.TranscriptPage, error)
	Send(ctx context.Context, id, text string) (cli.JobView, error)
	Move(ctx context.Context, req cli.MoveRequest) (cli.JobView, error)
	Pull(ctx context.Context, req cli.PullRequest) (cli.JobView, error)
	Clean(ctx context.Context, id string, force bool) (cli.JobView, error)
	Eval(ctx context.Context, req cli.EvalRequest) (cli.EvalView, error)
	EvalShow(ctx context.Context, id, eid string) (cli.EvalView, error)
	Fork(ctx context.Context, req cli.ForkRequest) (cli.JobView, error)
	Stats(ctx context.Context, req cli.StatsRequest) (cli.StatsReport, error)
	// Attach opens a window attached to the Job: the server has no terminal.
	Attach(ctx context.Context, id string, readOnly bool) error
}

var _ Jobs = cli.Jobs(nil)

// Option changes what NewServer composes.
type Option func(*tools)

// WithModelsStatus replaces how `models_status` reads the status pages.
func WithModelsStatus(read func(context.Context) status.Report) Option {
	return func(t *tools) { t.modelsStatus = read }
}

// NewServer builds the MCP server of a profile for a model that arrives over
// transport, which every caller must say: jobs_transcript shows the text of a
// conversation only to the write profile over stdio. Only the tools the profile
// allows are registered, so asking for another is an unknown tool. diag
// receives the text of the errors the model is not shown.
func NewServer(transport Transport, profile Profile, jobs Jobs, diag io.Writer, options ...Option) *sdk.Server {
	return newServer(tools{jobs: jobs, profile: profile, diag: diag, transcriptText: profile == Write && transport == Stdio}, options)
}

// NewRemoteServer is NewServer for a client on another machine (ServeHTTP):
// without jobs_attach, without the text of transcripts, and with a line in
// diag for every call.
func NewRemoteServer(profile Profile, jobs Jobs, diag io.Writer, options ...Option) *sdk.Server {
	return newServer(tools{jobs: jobs, profile: profile, diag: diag, remote: true}, options)
}

func newServer(t tools, options []Option) *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "codeflock", Version: buildinfo.Get().Version}, nil)
	t.modelsStatus = status.NewClient().Fetch
	for _, o := range options {
		o(&t)
	}
	t.read(s)
	if t.profile == Write {
		t.write(s)
	}
	return s
}

// add registers a tool whose handler returns its result as any value. The
// output schema is declared by hand and kept small: the SDK would derive one
// from the Go type and fail on the first field it cannot describe. The input
// schema is derived from In without null: a model that sends null for an
// optional field is mistaken, and clients reject schemas with unions. A
// *domain.Error comes back as a tool error that keeps its code and details; a
// cancelled call propagates as a cancellation; any other error is CF_INTERNAL
// for the model, and its text goes to t.diag, since it can carry paths.
func add[In any](t tools, s *sdk.Server, name, description string, out *jsonschema.Schema, h func(context.Context, In) (any, error)) {
	if t.names != nil {
		*t.names = append(*t.names, name)
	}
	in, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("mcp: input schema of %s: %v", name, err))
	}
	withoutNull(in)
	sdk.AddTool(s, &sdk.Tool{Name: name, Description: description, InputSchema: in, OutputSchema: out},
		func(ctx context.Context, _ *sdk.CallToolRequest, in In) (result *sdk.CallToolResult, _ any, _ error) {
			if t.remote {
				defer logCall(t.diag, name, time.Now(), &result)
			}
			res, err := h(ctx, in)
			var coded *domain.Error
			if errors.As(err, &coded) {
				return toolError(coded), nil, nil
			}
			if err != nil {
				if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
					return nil, nil, ctx.Err()
				}
				if !t.remote { // over HTTP the log has the code only: the text may carry what a peer said
					fmt.Fprintf(t.diag, "cflk mcp: %s: %v\n", name, err)
				}
				return toolError(domain.NewError(domain.CodeInternal, "unexpected error; see the stderr of cflk mcp serve", nil)), nil, nil
			}
			return nil, res, nil
		})
}

// withoutNull removes "null" from the types of a schema and of everything
// inside it, so the field that Go derives as nullable (a slice, a pointer) is
// described by its plain type.
func withoutNull(s *jsonschema.Schema) {
	if s == nil {
		return
	}
	if s.Types != nil {
		s.Types = slices.DeleteFunc(s.Types, func(t string) bool { return t == "null" })
		if len(s.Types) == 1 {
			s.Type, s.Types = s.Types[0], nil
		}
	}
	for _, p := range s.Properties {
		withoutNull(p)
	}
	withoutNull(s.Items)
	withoutNull(s.AdditionalProperties)
}

// Bounds of what a failure shows the model: the message and details of an
// error can come from another machine (a peer's answer), so they are cut to a
// size and stripped of control characters; the code is kept.
const (
	maxErrorText    = 512
	maxErrorEntries = 20
	maxErrorDepth   = 4
)

func toolError(e *domain.Error) *sdk.CallToolResult {
	code, message := cleanText(string(e.Code)), cleanText(e.Message)
	structured := map[string]any{"code": code, "message": message}
	if details := cleanDetails(e.Details); len(details) > 0 {
		structured["details"] = details
	}
	return &sdk.CallToolResult{
		IsError:           true,
		Content:           []sdk.Content{&sdk.TextContent{Text: fmt.Sprintf("%s: %s", code, message)}},
		StructuredContent: structured,
	}
}

// cleanText drops control and format characters (a newline, an escape sequence
// or a bidi or zero-width mark has no place in an error line) and cuts the text to maxErrorText runes.
func cleanText(s string) string {
	runes := make([]rune, 0, min(len(s), maxErrorText))
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if len(runes) == maxErrorText {
			return string(runes) + "..."
		}
		runes = append(runes, r)
	}
	return string(runes)
}

// cleanDetails is details as plain JSON values with bounded text, entries and depth.
func cleanDetails(details map[string]any) map[string]any {
	raw, err := json.Marshal(details)
	if err != nil {
		return nil
	}
	var plain map[string]any
	if json.Unmarshal(raw, &plain) != nil {
		return nil
	}
	cleaned, _ := cleanValue(plain, 0).(map[string]any)
	return cleaned
}

func cleanValue(v any, depth int) any {
	switch v := v.(type) {
	case string:
		return cleanText(v)
	case map[string]any:
		if depth >= maxErrorDepth {
			return nil
		}
		out := map[string]any{}
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if len(out) == maxErrorEntries {
				break
			}
			out[cleanText(key)] = cleanValue(v[key], depth+1)
		}
		return out
	case []any:
		if depth >= maxErrorDepth {
			return nil
		}
		out := make([]any, 0, min(len(v), maxErrorEntries))
		for _, item := range v[:min(len(v), maxErrorEntries)] {
			out = append(out, cleanValue(item, depth+1))
		}
		return out
	}
	return v
}

// objectOf is the schema of an object with the named properties, all required.
func objectOf(props map[string]string) *jsonschema.Schema {
	s := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{}}
	for name, typ := range props {
		s.Properties[name] = &jsonschema.Schema{Type: typ}
		s.Required = append(s.Required, name)
	}
	return s
}

// Serve runs s over in and out until in ends or ctx is done. out carries only
// JSON-RPC: whatever else there is to say goes to the diagnostics of the caller.
func Serve(ctx context.Context, s *sdk.Server, in io.Reader, out io.Writer) error {
	return s.Run(ctx, &sdk.IOTransport{Reader: io.NopCloser(in), Writer: nopWriteCloser{out}})
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
