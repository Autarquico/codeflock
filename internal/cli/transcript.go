package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/Autarquico/codeflock/internal/domain"
)

// The roles and outcomes an entry of a transcript can have, and the kinds of the
// entries that stand for what could not be served.
const (
	RoleToolCall   = "tool_call"
	RoleToolResult = "tool_result"
	RoleOther      = "other"

	OutcomeOK      = "ok"
	OutcomeError   = "error"
	OutcomeUnknown = "unknown"

	kindLineTooLarge   = "line_too_large"
	kindEntriesOmitted = "entries_omitted"
)

// TranscriptEntry is one content block of the conversation of a Job, as its
// owner normalized it. Its fields are those of `cflk transcript --json`.
type TranscriptEntry struct {
	At      time.Time `json:"at"`
	Role    string    `json:"role"`
	Text    string    `json:"text,omitempty"`
	CallID  string    `json:"call_id,omitempty"`
	Tool    string    `json:"tool,omitempty"`
	Outcome string    `json:"outcome,omitempty"`
	Kind    string    `json:"kind,omitempty"`
}

// TranscriptPage is a stretch of the conversation. Next is the cursor to ask the
// page that follows with.
type TranscriptPage struct {
	Entries []TranscriptEntry `json:"entries"`
	Next    string            `json:"next"`
	EOF     bool              `json:"eof"`
}

// maxTranscriptResets is how many times a run starts over after its owner
// refuses the cursor, before it fails.
const maxTranscriptResets = 3

// followInterval is how often --follow asks again.
const followInterval = time.Second

// transcriptRun is one execution of `cflk transcript`: what it has seen of the
// calls so far, since a result can come on a later page than its call.
type transcriptRun struct {
	jobs  Jobs
	id    string
	out   io.Writer
	notes io.Writer
	json  bool
	// tally, when set, counts the calls instead of printing the entries.
	tally *toolTally
	tools map[string]string // call_id -> tool, of the calls seen
	// after is the cursor of the last page shown; empty is the start.
	after string
	// resets is how many times the cursor was refused.
	resets int
	// wait returns when it is time to ask again, or with the error that ends the run.
	wait func(ctx context.Context) error
}

func waitInterval(ctx context.Context) error {
	t := time.NewTimer(followInterval)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func newTranscriptCmd(opts Options) *cobra.Command {
	cmd := jobCmd(opts, "transcript [--follow] [--tools] JOB", "Show the conversation of a Job: messages and tool calls, in order", cobra.ExactArgs(1),
		func(cmd *cobra.Command, jobs Jobs, args []string) error {
			follow, _ := cmd.Flags().GetBool("follow")
			tools, _ := cmd.Flags().GetBool("tools")
			asJSON, _ := cmd.Flags().GetBool(flagJSON)
			if follow && tools {
				return domain.NewError(domain.CodeInvalidRequest, "--tools counts a whole conversation: it does not combine with --follow", nil)
			}
			r := &transcriptRun{
				jobs: jobs, id: args[0], out: cmd.OutOrStdout(), notes: cmd.ErrOrStderr(), json: asJSON,
				tools: map[string]string{}, wait: waitInterval,
			}
			if tools {
				r.tally = newToolTally()
			}
			ctx := cmd.Context()
			var err error
			if follow {
				err = r.follow(ctx)
			} else {
				err = r.drain(ctx)
			}
			if err != nil {
				return err
			}
			if r.tally != nil {
				return emit(cmd, r.tally.report(), r.tally.print)
			}
			return nil
		})
	cmd.Flags().Bool("follow", false, "keep asking while the Job runs or waits; Ctrl-C stops the command, not the Job")
	cmd.Flags().Bool("tools", false, "count the calls by tool and outcome instead of printing the conversation")
	cmd.Long = `Show the conversation of a Job: what was said and each tool call with its result.

Without --json each entry is a line with its time, its role and its text; with it,
one JSON object per line. A call whose result came on a later page is printed with
outcome unknown on its own line, and its result follows on its own line with the
outcome and the tool of the call. --tools counts calls by tool instead, with the
outcome the results gave.

When the Job is on another peer, its owner must allow it with [transcript] share = true.
If the owner's file changes under the reading, the command starts over (output
included) at most ` + fmt.Sprint(maxTranscriptResets) + ` times.`
	return cmd
}

// drain asks pages from where the run is until the last one, showing each as it
// comes. A page that fails is not shown at all.
func (r *transcriptRun) drain(ctx context.Context) error {
	for {
		page, err := r.jobs.Transcript(ctx, r.id, r.after)
		var coded *domain.Error
		if errors.As(err, &coded) && coded.Code == domain.CodeTranscriptReset {
			if r.resets++; r.resets > maxTranscriptResets {
				return err
			}
			fmt.Fprintln(r.notes, "the transcript changed under the reading: starting over")
			r.after = ""
			continue
		}
		if err != nil {
			return err
		}
		if err := r.show(page.Entries); err != nil {
			return err
		}
		r.after = page.Next
		if page.EOF {
			return nil
		}
	}
}

// follow drains the conversation and, while the Job runs or waits, asks again
// from where it left. The state is read before each drain, so what the Job wrote
// before it stopped is still shown. A moved Job ends the run with where it went.
func (r *transcriptRun) follow(ctx context.Context) error {
	for {
		v, err := r.jobs.Show(ctx, r.id)
		if err != nil {
			return err
		}
		if v.State == "moved" {
			fmt.Fprintf(r.notes, "%s moved to %s: follow it there with `cflk transcript --follow %s`\n", printable(r.id), printable(v.MovedTo), printable(r.id))
			return nil
		}
		if err := r.drain(ctx); err != nil {
			return err
		}
		if v.State != "running" && v.State != "waiting" {
			return nil
		}
		if err := r.wait(ctx); err != nil {
			if ctx.Err() != nil {
				return nil // Ctrl-C ends the command; the Job is not touched
			}
			return err
		}
	}
}

func (r *transcriptRun) show(entries []TranscriptEntry) error {
	for _, e := range entries {
		e = r.remember(e)
		switch {
		case r.tally != nil:
			r.tally.add(e)
		case r.json:
			if err := encodeJSON(r.out, e); err != nil {
				return err
			}
		default:
			if err := printEntry(r.out, e); err != nil {
				return err
			}
		}
	}
	return nil
}

// remember gives a result the tool of its call when it came on another page.
func (r *transcriptRun) remember(e TranscriptEntry) TranscriptEntry {
	if e.CallID == "" {
		return e
	}
	switch {
	case e.Role == RoleToolCall && e.Tool != "":
		r.tools[e.CallID] = e.Tool
	case e.Role == RoleToolResult && e.Tool == "":
		e.Tool = r.tools[e.CallID]
	}
	return e
}

// printEntry is an entry as a line: time, role, what the entry is about and its
// text. Every string comes from the session of an agent, maybe of another peer,
// so it goes through printable; a text of several lines keeps them, indented.
func printEntry(w io.Writer, e TranscriptEntry) error {
	const stamp = "2006-01-02 15:04:05"
	at := strings.Repeat(" ", len(stamp))
	if !e.At.IsZero() {
		at = e.At.Local().Format(stamp)
	}
	switch {
	case e.Role == RoleOther && e.Kind == kindLineTooLarge:
		_, err := fmt.Fprintf(w, "%s  [a line too large to show was skipped]\n", at)
		return err
	case e.Role == RoleOther && e.Kind == kindEntriesOmitted:
		_, err := fmt.Fprintf(w, "%s  [more entries of this line were left out]\n", at)
		return err
	}
	what := printable(e.Role)
	if e.Role == RoleOther {
		what += " " + printable(e.Kind)
	}
	if e.Tool != "" {
		what += " " + printable(e.Tool)
	}
	if e.Outcome != "" {
		what += " [" + printable(e.Outcome) + "]"
	}
	lines := strings.Split(e.Text, "\n")
	if _, err := fmt.Fprintf(w, "%s  %s  %s\n", at, what, printable(lines[0])); err != nil {
		return err
	}
	for _, l := range lines[1:] {
		if _, err := fmt.Fprintf(w, "%s  %s\n", at, printable(l)); err != nil {
			return err
		}
	}
	return nil
}

// toolTally counts the calls of a conversation by tool and outcome. A call and
// its result are one call, whichever page each came on; the outcome is the one
// the result gave when it gave one.
type toolTally struct {
	calls map[string]*tallied // by call_id
	anon  []*tallied          // calls with no id
}

type tallied struct{ tool, outcome string }

func newToolTally() *toolTally { return &toolTally{calls: map[string]*tallied{}} }

func (t *toolTally) add(e TranscriptEntry) {
	if e.Role != RoleToolCall && e.Role != RoleToolResult {
		return
	}
	c := t.calls[e.CallID]
	if e.CallID == "" || c == nil {
		c = &tallied{outcome: OutcomeUnknown}
		if e.CallID == "" {
			t.anon = append(t.anon, c)
		} else {
			t.calls[e.CallID] = c
		}
	}
	if e.Tool != "" {
		c.tool = e.Tool
	}
	if e.Outcome == OutcomeOK || e.Outcome == OutcomeError {
		c.outcome = e.Outcome
	}
}

// ToolCount is how many calls of a tool ended each way.
type ToolCount struct {
	Tool    string `json:"tool"`
	OK      int    `json:"ok"`
	Error   int    `json:"error"`
	Unknown int    `json:"unknown"`
}

// ToolReport is what `cflk transcript --tools` prints.
type ToolReport struct {
	Tools []ToolCount `json:"tools"`
}

func (t *toolTally) report() ToolReport {
	by := map[string]*ToolCount{}
	for _, c := range append(slices.Collect(maps.Values(t.calls)), t.anon...) {
		n := by[c.tool]
		if n == nil {
			n = &ToolCount{Tool: c.tool}
			by[c.tool] = n
		}
		switch c.outcome {
		case OutcomeOK:
			n.OK++
		case OutcomeError:
			n.Error++
		default:
			n.Unknown++
		}
	}
	out := ToolReport{Tools: []ToolCount{}}
	for _, name := range slices.Sorted(maps.Keys(by)) {
		out.Tools = append(out.Tools, *by[name])
	}
	return out
}

func (t *toolTally) print(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TOOL\tOK\tERROR\tUNKNOWN")
	for _, n := range t.report().Tools {
		name := printable(n.Tool)
		if name == "" {
			name = "(unknown)"
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\n", name, n.OK, n.Error, n.Unknown)
	}
	return tw.Flush()
}
