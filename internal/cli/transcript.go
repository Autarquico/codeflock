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
	// Job is the Job as its owner had it when it served the page: --follow reads
	// from it where the Job is and whether it moved, without asking again.
	Job JobView `json:"-"`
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
	// following is set by --follow: the pages are then also the way to see the Job.
	following bool
	// origin is the Job as the first page showed it; a page from another peer or
	// generation means the Job moved.
	origin *JobView
	// state is the state the first page of this round showed.
	state     string
	stateSeen bool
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
				following: follow, jobs: jobs, id: args[0], out: cmd.OutOrStdout(), notes: cmd.ErrOrStderr(), json: asJSON,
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
		if err != nil && r.movedMeanwhile(ctx) {
			return errFollowEnded
		}
		var coded *domain.Error
		if errors.As(err, &coded) && coded.Code == domain.CodeTranscriptReset {
			if r.resets++; r.resets > maxTranscriptResets {
				return err
			}
			fmt.Fprintln(r.notes, "the transcript changed under the reading: starting over")
			r.after = ""
			clear(r.tools)
			if r.tally != nil {
				r.tally = newToolTally() // what was counted is counted again
			}
			continue
		}
		if err != nil {
			return err
		}
		if err := r.watch(page.Job); err != nil {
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

// errFollowEnded is how watch ends --follow without it being a failure.
var errFollowEnded = errors.New("follow ended")

// watch is what --follow learns from a page before showing it: the state of the
// Job as the round began, and whether the Job left the peer and generation it was
// first seen on, which is a move whatever state the new owner reports. A move
// ends the run with where the Job went, and nothing of the new owner's
// conversation is shown after what the old one gave.
func (r *transcriptRun) watch(v JobView) error {
	if !r.following {
		return nil
	}
	if !r.stateSeen {
		r.state, r.stateSeen = v.State, true
	}
	switch {
	case r.origin == nil:
		r.origin = &v
	case r.left(v):
		r.sayMoved(v)
		return errFollowEnded
	}
	if v.State == "moved" { // the fallback: the Job left and the page does not say where
		fmt.Fprintf(r.notes, "%s moved to another peer: follow it there with `cflk transcript --follow %s`\n", printable(r.id), printable(r.id))
		return errFollowEnded
	}
	return nil
}

func (r *transcriptRun) left(v JobView) bool {
	return r.origin != nil && (!strings.EqualFold(v.Peer, r.origin.Peer) || v.Gen != r.origin.Gen)
}

func (r *transcriptRun) sayMoved(v JobView) {
	fmt.Fprintf(r.notes, "%s moved to %s: follow it there with `cflk transcript --follow %s`\n", printable(r.id), printable(v.Peer), printable(r.id))
}

// movedMeanwhile is asked only when a page request failed while following: after
// a move the new owner may refuse what the old one served (it does not share, or
// it does not take the cursor), and the user needs to know where the Job went more
// than why. It asks the Job once; if it is on another peer or generation, says so.
func (r *transcriptRun) movedMeanwhile(ctx context.Context) bool {
	if !r.following || r.origin == nil || ctx.Err() != nil {
		return false
	}
	v, err := r.jobs.Show(ctx, r.id)
	if err != nil || !r.left(v) {
		return false
	}
	r.sayMoved(v)
	return true
}

// follow drains the conversation and, while the Job runs, waits or is stopping,
// asks again from where it left. The state is the one the first page of each
// round showed, so what the Job wrote before it stopped is still shown. Ctrl-C,
// whenever it comes, ends the command and not the Job.
//
// A Job that is moving is followed too: the run ends when a page comes from the
// peer or generation it landed on, saying where. Known limit: a round that lands
// in the brief window where the Job is stopped before `cflk move` saves it as
// moving (cmd/cflk/move.go) ends like a plain stop, without saying where.
func (r *transcriptRun) follow(ctx context.Context) error {
	for {
		r.stateSeen = false
		err := r.drain(ctx)
		switch {
		case errors.Is(err, errFollowEnded) || ctx.Err() != nil:
			return nil
		case err != nil:
			return err
		}
		if r.state != "running" && r.state != "waiting" && r.state != "stopping" && r.state != "moving" {
			return nil
		}
		if err := r.wait(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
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
