package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/Autarquico/codeflock/internal/domain"
)

// JobView is a Job as the CLI shows it.
type JobView struct {
	ID        string `json:"id"`
	Peer      string `json:"peer"`
	Repo      string `json:"repo"`
	Branch    string `json:"branch"`
	Harness   string `json:"harness"`
	State     string `json:"state"`
	Gen       int    `json:"gen"`
	SessionID string `json:"session_id,omitempty"`
	// Terminal is the tmux session of the current launch, if there is one.
	Terminal string `json:"terminal,omitempty"`
	// Problem is why the Job could not be read up to date; the other fields are
	// then what was last recorded.
	Problem string `json:"problem,omitempty"`
	// MovedTo and MovedGen say where a Job that is moved lives now.
	MovedTo  string `json:"moved_to,omitempty"`
	MovedGen int    `json:"moved_gen,omitempty"`
	// FinishID is the finish in progress of a Job that is finishing: the one a
	// `pull --finish --abort` gives up.
	FinishID string `json:"finish_id,omitempty"`
	// CreatedAt is when the Job was created (RFC 3339, UTC) and History the
	// peers that held it, each since when; both are empty in a Job of 0.5.
	CreatedAt string               `json:"created_at,omitempty"`
	History   []domain.HistoryStep `json:"history,omitempty"`
	// PR is the pull request a `pull --finish --pr` opened or found.
	PR string `json:"pr,omitempty"`
}

// UnreachablePeer is a peer that did not answer a listing, and why.
type UnreachablePeer struct {
	Peer    string `json:"peer"`
	Problem string `json:"problem"`
	// Outdated says the peer answered but runs another minor version (Version,
	// when it said it), so its Jobs are not listed.
	Outdated bool   `json:"outdated,omitempty"`
	Version  string `json:"version,omitempty"`
}

// JobList is what `cflk ps` lists: the Jobs of the peers that answered, and
// apart from them the peers that did not.
type JobList struct {
	Jobs        []JobView         `json:"jobs"`
	Unreachable []UnreachablePeer `json:"unreachable"`
}

// RunRequest asks for a new Job on the current repo.
type RunRequest struct {
	// Harness is the user's name for it ("claude", "codex"); empty is the default.
	Harness string
	// Branch is the branch or commit the Job starts from; empty is the current commit.
	Branch string
	// On is the peer that runs it; empty is this one.
	On string
	// ID is the id of a delegation that failed or whose answer was lost: asking
	// again with it starts nothing twice. Empty draws a new one.
	ID     string
	Prompt string
}

// MoveRequest is a Job to move to another peer, or the resolution of a move
// that was left unconfirmed.
type MoveRequest struct {
	ID string
	// To is the peer the Job goes to; empty for Retry and Abort, which use the one the move named.
	To string
	// Retry repeats prepare and activate with the same transfer; Abort gives the move up.
	Retry, Abort bool
}

// PullRequest brings a Job to this peer.
type PullRequest struct {
	ID string
	// Finish stops the Job where it is and brings its branch to the repository of
	// the current directory; Push also publishes the branch to origin. Abort gives
	// a finish that was left unconfirmed (finishing) up.
	Finish, Push, Abort bool
	// PR, with Finish, also opens the pull request of the branch (and pushes it).
	PR *PROptions
}

// PROptions is the pull request of a finish: its title (the branch when empty),
// whether it is a draft, and whether to merge it, how (squash, merge or rebase)
// and without waiting for its checks (Now). The merge is always bound to the
// commit the finish sealed.
type PROptions struct {
	Title    string
	Draft    bool
	Merge    bool
	Strategy string
	Now      bool
}

// PeerView is a peer as `cflk peers` shows it.
type PeerView struct {
	Name string `json:"name"`
	// This is true for the machine the command runs on.
	This      bool `json:"this,omitempty"`
	Reachable bool `json:"reachable"`
	// Version is the cflk it runs; Outdated, that it is of another minor version
	// than this peer, which talks to it only to say so.
	Version   string   `json:"version,omitempty"`
	Outdated  bool     `json:"outdated,omitempty"`
	Harnesses []string `json:"harnesses,omitempty"`
	Jobs      int      `json:"jobs"`
	// Problem is why the peer did not answer.
	Problem string `json:"problem,omitempty"`
	// Probe is the command that asks the peer what the transport asks it: what to
	// try by hand when it does not answer.
	Probe string `json:"-"`
}

// UpgradeRequest asks peers to install a release of cflk.
type UpgradeRequest struct {
	// Peers are the peers named; All is every peer, this one included.
	Peers []string
	All   bool
	// Version is the release (vX.Y.Z); empty is the version of this cflk.
	Version string
	// DryRun only says what each peer runs and what it would install.
	DryRun bool
}

// UpgradeResult is what became of one peer.
type UpgradeResult struct {
	Peer string `json:"peer"`
	This bool   `json:"this,omitempty"`
	// From is the version it ran and To the one it runs now (or would, in a dry run).
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// Done says it was installed; Already, that the peer ran it.
	Done    bool `json:"done,omitempty"`
	Already bool `json:"already,omitempty"`
	// Problem is why it was not.
	Problem string `json:"problem,omitempty"`
}

// Jobs is what the job commands need of a peer. cmd/cflk composes it (ADR 0001):
// the CLI knows neither the runner nor the adapters. Every method that reads a Job
// reconciles it first.
type Jobs interface {
	Run(ctx context.Context, req RunRequest) (JobView, error)
	// List is the Jobs of every peer, or of the one named; a peer that does not
	// answer is in Unreachable, not among the Jobs.
	List(ctx context.Context, peer string) (JobList, error)
	// Peers lists the peers and whether they answer.
	Peers(ctx context.Context) ([]PeerView, error)
	// Upgrade installs a release of cflk on peers; see UpgradeRequest.
	Upgrade(ctx context.Context, req UpgradeRequest) ([]UpgradeResult, error)
	Show(ctx context.Context, id string) (JobView, error)
	Stop(ctx context.Context, id string) (JobView, error)
	Resume(ctx context.Context, id string) (JobView, error)
	// ResumeForce resumes a Job here even if it is moving, which may leave two copies.
	ResumeForce(ctx context.Context, id string) (JobView, error)
	// Move moves the Job to another peer and starts it there; see MoveRequest.
	Move(ctx context.Context, req MoveRequest) (JobView, error)
	// Pull moves the Job to this peer, or finishes it here; see PullRequest.
	Pull(ctx context.Context, req PullRequest) (JobView, error)
	// Clean deletes what is left of a moved, done or stopped Job on this peer.
	// Clean refuses a Job whose work nothing retrieved, unless force.
	Clean(ctx context.Context, id string, force bool) (JobView, error)
	Screen(ctx context.Context, id string) (string, error)
	Send(ctx context.Context, id, text string) (JobView, error)
	// Attach enters the terminal of the Job and returns when the person leaves it.
	// Without a terminal it opens a window for it.
	Attach(ctx context.Context, id string, readOnly bool) error
}

func jobsOf(opts Options) (Jobs, error) {
	if opts.Jobs == nil {
		return nil, domain.NewError(domain.CodeNotImplemented, "this build has no Jobs", nil)
	}
	return opts.Jobs, nil
}

// jobCmd builds a command whose argument is a Job id.
func jobCmd(opts Options, use, short string, extra cobra.PositionalArgs, do func(cmd *cobra.Command, jobs Jobs, args []string) error) *cobra.Command {
	return &cobra.Command{
		Use: use, Short: short, Args: extra,
		RunE: func(cmd *cobra.Command, args []string) error {
			jobs, err := jobsOf(opts)
			if err != nil {
				return err
			}
			return do(cmd, jobs, args)
		},
	}
}

func emitJob(cmd *cobra.Command, v JobView) error {
	return emit(cmd, v, func(w io.Writer) error { return printJob(w, v) })
}

func newJobCmds(opts Options) []*cobra.Command {
	run := jobCmd(opts, "run [--harness claude|codex] [--branch B] [--on PEER [--id JOB]] -- PROMPT",
		"Start a Job: an agent working on a new branch cflk/<id> of this repo", cobra.ExactArgs(1),
		func(cmd *cobra.Command, jobs Jobs, args []string) error {
			f := cmd.Flags()
			var req RunRequest
			req.Harness, _ = f.GetString("harness")
			req.Branch, _ = f.GetString("branch")
			req.On, _ = f.GetString("on")
			req.ID, _ = f.GetString("id")
			req.Prompt = args[0]
			v, err := jobs.Run(cmd.Context(), req)
			if err != nil {
				return err
			}
			return emitJob(cmd, v)
		})
	run.Flags().String("harness", "", "the agent: claude (default) or codex")
	run.Flags().String("branch", "", "start from this branch or commit instead of the current one")
	run.Flags().String("on", "", "the peer that runs it: its name, or any for the one with fewest Jobs (default: this one)")

	run.Flags().String("id", "", "retry a delegation with the id its failure named (needs --on PEER): the peer answers the Job it already has instead of starting another")

	ps := jobCmd(opts, "ps [--peer PEER]", "List the Jobs of every peer (or of one)", cobra.NoArgs,
		func(cmd *cobra.Command, jobs Jobs, _ []string) error {
			only, _ := cmd.Flags().GetString("peer")
			list, err := jobs.List(cmd.Context(), only)
			if err != nil {
				return err
			}
			if list.Jobs == nil {
				list.Jobs = []JobView{}
			}
			if list.Unreachable == nil {
				list.Unreachable = []UnreachablePeer{}
			}
			return emit(cmd, list, func(w io.Writer) error { return printJobs(w, list) })
		})

	ps.Flags().String("peer", "", "only the Jobs of this peer")

	peers := jobCmd(opts, "peers", "List the peers, whether they answer, their harnesses and their Jobs", cobra.NoArgs,
		func(cmd *cobra.Command, jobs Jobs, _ []string) error {
			list, err := jobs.Peers(cmd.Context())
			if err != nil {
				return err
			}
			if list == nil {
				list = []PeerView{}
			}
			return emit(cmd, list, func(w io.Writer) error { return printPeers(w, list) })
		})
	upgrade := jobCmd(opts, "upgrade [PEER...] [--all] [--version vX.Y.Z] [--dry-run]",
		"Install a release of cflk on peers: by default the version of this one", cobra.ArbitraryArgs,
		func(cmd *cobra.Command, jobs Jobs, args []string) error {
			req := UpgradeRequest{Peers: args}
			req.All, _ = cmd.Flags().GetBool("all")
			req.Version, _ = cmd.Flags().GetString("version")
			req.DryRun, _ = cmd.Flags().GetBool("dry-run")
			results, err := jobs.Upgrade(cmd.Context(), req)
			if err != nil {
				return err
			}
			if err := emit(cmd, results, func(w io.Writer) error { return printUpgrades(w, results, req.DryRun) }); err != nil {
				return err
			}
			for _, r := range results {
				if r.Problem != "" {
					return domain.NewError(domain.CodeInternal, "not every peer was upgraded", nil)
				}
			}
			return nil
		})
	upgrade.Flags().Bool("all", false, "every peer, this one included")
	upgrade.Flags().String("version", "", "the release to install, vX.Y.Z (default: the version of this cflk)")
	upgrade.Flags().Bool("dry-run", false, "only say what each peer runs and what it would install")
	peers.AddCommand(upgrade)

	show := jobCmd(opts, "show JOB", "Show a Job", cobra.ExactArgs(1),
		func(cmd *cobra.Command, jobs Jobs, args []string) error {
			v, err := jobs.Show(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return emitJob(cmd, v)
		})

	stop := jobCmd(opts, "stop JOB", "Stop the agent of a Job; if a process survives the Job stays stopping", cobra.ExactArgs(1),
		func(cmd *cobra.Command, jobs Jobs, args []string) error {
			v, err := jobs.Stop(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return emitJob(cmd, v)
		})

	resume := jobCmd(opts, "resume [--force] JOB", "Start the agent of a stopped or lost Job again, in the same session", cobra.ExactArgs(1),
		func(cmd *cobra.Command, jobs Jobs, args []string) error {
			force, _ := cmd.Flags().GetBool("force")
			resume := jobs.Resume
			if force {
				fmt.Fprintln(cmd.ErrOrStderr(), "warning: --force starts the agent here even if the Job moved: a copy may be running on another peer")
				resume = jobs.ResumeForce
			}
			v, err := resume(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return emitJob(cmd, v)
		})
	resume.Flags().Bool("force", false, "resume a Job that is moving, although a copy may run on the other peer")

	move := jobCmd(opts, "move JOB --to PEER | move --retry JOB | move --abort JOB", "Move a Job to another peer, with its conversation, and resume it there", cobra.ExactArgs(1),
		func(cmd *cobra.Command, jobs Jobs, args []string) error {
			f := cmd.Flags()
			req := MoveRequest{ID: args[0]}
			req.To, _ = f.GetString("to")
			req.Retry, _ = f.GetBool("retry")
			req.Abort, _ = f.GetBool("abort")
			switch {
			case req.Retry && req.Abort:
				return domain.NewError(domain.CodeInvalidRequest, "--retry and --abort are alternatives", nil)
			case (req.Retry || req.Abort) && req.To != "":
				return domain.NewError(domain.CodeInvalidRequest, "--retry and --abort use the peer the move named: leave --to out", nil)
			case !req.Retry && !req.Abort && req.To == "":
				return domain.NewError(domain.CodeInvalidRequest, "say where the Job goes: --to PEER", nil)
			}
			v, err := jobs.Move(cmd.Context(), req)
			if err != nil {
				return err
			}
			return emitJob(cmd, v)
		})
	move.Flags().String("to", "", "the peer the Job moves to")
	move.Flags().Bool("retry", false, "repeat a move that was left unconfirmed (moving) with the same transfer")
	move.Flags().Bool("abort", false, "give up a move that was left unconfirmed: the Job goes back to stopped here")

	pull := jobCmd(opts, "pull JOB | pull --finish [--push] JOB | pull --finish --abort JOB",
		"Bring a Job here: move it to this peer, or stop it and take its branch cflk/<id> into this repository", cobra.ExactArgs(1),
		func(cmd *cobra.Command, jobs Jobs, args []string) error {
			f := cmd.Flags()
			req := PullRequest{ID: args[0]}
			req.Finish, _ = f.GetBool("finish")
			req.Push, _ = f.GetBool("push")
			req.Abort, _ = f.GetBool("abort")
			pr, err := prOptions(cmd, opts, req.ID)
			if err != nil {
				return err
			}
			req.PR = pr
			publishing := req.Push || req.PR != nil
			switch {
			case (publishing || req.Abort) && !req.Finish:
				return domain.NewError(domain.CodeInvalidRequest, "--push, --pr, --merge and --abort go with --finish", nil)
			case publishing && req.Abort:
				return domain.NewError(domain.CodeInvalidRequest, "--abort gives a finish up: it does not push", nil)
			}
			v, err := jobs.Pull(cmd.Context(), req)
			if v.PR != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "the pull request is %s\n", v.PR)
			}
			if err != nil {
				return err
			}
			if req.Finish && !req.Abort {
				fmt.Fprintf(cmd.ErrOrStderr(), "the work is on the branch %s of this repository; your checkout was not changed: `git switch %s` to see it\n", v.Branch, v.Branch)
			}
			return emitJob(cmd, v)
		})
	pull.Flags().Bool("finish", false, "stop the Job where it is, bring its branch here and mark it done")
	pull.Flags().Bool("push", false, "with --finish, also push the branch to origin")
	pull.Flags().Bool("abort", false, "with --finish, give up a finish that was left unconfirmed: the Job goes back to stopped")
	pull.Flags().Bool("pr", false, "with --finish, push the branch and open its pull request with gh (or find the open one)")
	pull.Flags().String("title", "", "with --pr, the title of the pull request (the branch if not given)")
	pull.Flags().Bool("draft", false, "with --pr, open it as a draft")
	pull.Flags().Bool("merge", false, "with --finish, also merge the pull request once its checks pass, bound to the sealed commit; asks first, on a terminal only")
	pull.Flags().String("strategy", "squash", "with --merge: squash, merge or rebase")
	pull.Flags().Bool("now", false, "with --merge, merge without waiting for the checks (auto-merge off)")

	clean := jobCmd(opts, "clean JOB", "Delete what is left on this peer of a moved, done or stopped Job (worktrees, trust, mirror refs)", cobra.ExactArgs(1),
		func(cmd *cobra.Command, jobs Jobs, args []string) error {
			force, _ := cmd.Flags().GetBool("force")
			v, err := jobs.Clean(cmd.Context(), args[0], force)
			if err != nil {
				return err
			}
			return emitJob(cmd, v)
		})

	clean.Long = `Delete what is left on this peer of a moved, done or stopped Job: its worktrees, trust
entries and refs. Without --force it refuses when that would delete work nothing
else holds:

  - any worktree here (one per generation the Job held) has files, untracked
    files or staged changes beyond what was sealed when the Job left it (a Job
    that ended by itself sealed nothing: any uncommitted change counts), or
  - a Job that ended by itself has commits that no branch, tag or remote-tracking
    ref of the repository keeps (the mirror's own cflk/<id> branch does not count).

Work that moved to another peer, or was fetched by a finish, is theirs.`
	clean.Flags().Bool("force", false, "delete the work even if nothing else holds it")

	screen := jobCmd(opts, "screen JOB", "Show what the terminal of the Job's agent shows now", cobra.ExactArgs(1),
		func(cmd *cobra.Command, jobs Jobs, args []string) error {
			text, err := jobs.Screen(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return emit(cmd, struct {
				Screen string `json:"screen"`
			}{text}, func(w io.Writer) error { _, err := io.WriteString(w, text); return err })
		})

	send := jobCmd(opts, "send JOB TEXT", "Type TEXT into the agent of a Job and press Enter", cobra.ExactArgs(2),
		func(cmd *cobra.Command, jobs Jobs, args []string) error {
			v, err := jobs.Send(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			return emitJob(cmd, v)
		})

	attach := jobCmd(opts, "attach [--read-only] JOB", "Enter the terminal of a Job (a new window when there is no terminal here)", cobra.ExactArgs(1),
		func(cmd *cobra.Command, jobs Jobs, args []string) error {
			readOnly, _ := cmd.Flags().GetBool("read-only")
			return jobs.Attach(cmd.Context(), args[0], readOnly)
		})
	attach.Flags().Bool("read-only", false, "what you type does not reach the agent")

	return []*cobra.Command{run, ps, peers, show, stop, resume, move, pull, clean, screen, send, attach, newPeerCmd(opts), newInternalCmd(opts)}
}

func printJobs(w io.Writer, list JobList) error {
	if len(list.Jobs) == 0 {
		if _, err := fmt.Fprintln(w, "no Jobs"); err != nil {
			return err
		}
	} else {
		t := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(t, "JOB\tPEER\tSTATE\tHARNESS\tREPO\tBRANCH")
		for _, j := range list.Jobs {
			state := printable(j.State)
			if j.Problem != "" {
				state += "?"
			}
			fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%s\n", dash(printable(j.ID)), printable(j.Peer), state, dash(printable(j.Harness)), dash(printable(j.Repo)), dash(printable(j.Branch)))
		}
		if err := t.Flush(); err != nil {
			return err
		}
	}
	for _, u := range list.Unreachable {
		label := "unreachable"
		if u.Outdated {
			label = "outdated"
		}
		if _, err := fmt.Fprintf(w, "%s: %s (%s)\n", label, printable(u.Peer), printable(u.Problem)); err != nil {
			return err
		}
	}
	return nil
}

func printPeers(w io.Writer, peers []PeerView) error {
	t := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(t, "PEER\tSTATE\tVERSION\tHARNESSES\tJOBS\tPROBLEM")
	for _, p := range peers {
		name, state, harnesses, jobs := printable(p.Name), "reachable", printable(strings.Join(p.Harnesses, ",")), fmt.Sprint(p.Jobs)
		problem := dash(printable(p.Problem))
		if p.This {
			name += " (this)"
		}
		switch {
		case !p.Reachable:
			state, harnesses, jobs = "unreachable", "-", "-"
		case p.Outdated:
			state = "outdated"
		}
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%s\n", name, state, dash(printable(p.Version)), harnesses, jobs, problem)
	}
	return t.Flush()
}

func printUpgrades(w io.Writer, results []UpgradeResult, dryRun bool) error {
	t := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	for _, r := range results {
		name := printable(r.Peer)
		if r.This {
			name += " (this)"
		}
		var what string
		switch {
		case r.Problem != "":
			what = "not upgraded: " + printable(r.Problem)
		case r.Already:
			what = "already " + printable(r.To)
		case dryRun:
			what = printable(dash(r.From)) + " -> " + printable(r.To) + " (dry run)"
		default:
			what = printable(dash(r.From)) + " -> " + printable(r.To)
		}
		fmt.Fprintf(t, "%s\t%s\n", name, what)
	}
	if err := t.Flush(); err != nil {
		return err
	}
	if !dryRun && slices.ContainsFunc(results, func(r UpgradeResult) bool { return r.Done }) {
		_, err := fmt.Fprintln(w, "next: `cflk doctor` on each upgraded peer, and `cflk mcp install` again where the MCP server is installed")
		return err
	}
	return nil
}

func printJob(w io.Writer, j JobView) error {
	t := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	state := j.State
	if j.MovedTo != "" {
		state += " -> " + j.MovedTo
	}
	rows := [][2]string{
		{"job", j.ID},
		{"state", state},
		{"peer", j.Peer},
		{"repo", j.Repo},
		{"branch", j.Branch},
		{"harness", j.Harness},
		{"gen", fmt.Sprint(j.Gen)},
	}
	if j.CreatedAt != "" {
		rows = append(rows, [2]string{"created", j.CreatedAt})
	}
	if j.SessionID != "" {
		rows = append(rows, [2]string{"session", j.SessionID})
	}
	if j.Terminal != "" {
		rows = append(rows, [2]string{"terminal", j.Terminal})
	}
	if j.Problem != "" {
		rows = append(rows, [2]string{"problem", j.Problem})
	}
	for _, r := range rows {
		fmt.Fprintf(t, "%s:\t%s\n", r[0], printable(r[1]))
	}
	return t.Flush()
}

// newInternalCmd groups the commands cflk runs on itself: the wrapper under which
// a launch runs and the program Codex notifies. They have a fixed argv, written by
// the runner, and are not for people.
func newInternalCmd(opts Options) *cobra.Command {
	wrapper := &cobra.Command{
		Use: "wrapper LAUNCH_DIR", Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if opts.Wrapper == nil {
				return domain.NewError(domain.CodeNotImplemented, "this build has no wrapper", nil)
			}
			return opts.Wrapper(args[0])
		},
	}
	notify := &cobra.Command{
		Use: "notify MARKER SESSION_FILE PAYLOAD", Args: cobra.ExactArgs(3),
		RunE: func(_ *cobra.Command, args []string) error {
			if opts.Notify == nil {
				return domain.NewError(domain.CodeNotImplemented, "this build has no notify handler", nil)
			}
			return opts.Notify(args[0], args[1], args[2])
		},
	}
	hook := &cobra.Command{
		Use: "hook EVENT LAUNCH_DIR", Args: cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			if opts.Hook == nil {
				return domain.NewError(domain.CodeNotImplemented, "this build has no hooks", nil)
			}
			return opts.Hook(args[0], args[1])
		},
	}
	notice := &cobra.Command{
		Use: "notice LAUNCH_DIR EVENT KEY", Args: cobra.ExactArgs(3),
		RunE: func(_ *cobra.Command, args []string) error {
			if opts.Notice == nil {
				return domain.NewError(domain.CodeNotImplemented, "this build has no notices", nil)
			}
			return opts.Notice(args[0], args[1], args[2])
		},
	}
	internal := &cobra.Command{Use: "internal", Hidden: true}
	internal.AddCommand(wrapper, notify, hook, notice)
	return internal
}

// newPeerCmd is `cflk peer`, what other peers run over ssh. It has a fixed argv:
// the operation and its data come in on stdin (a header and a body, see
// internal/peer/wire), so nothing a person or a peer wrote is ever an argument
// of a shell. It is not for people.
func newPeerCmd(opts Options) *cobra.Command {
	attach := &cobra.Command{
		Use: "attach [--read-only] [--caller-version V] JOB", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.PeerAttach == nil {
				return domain.NewError(domain.CodeNotImplemented, "this build does not serve peers", nil)
			}
			readOnly, _ := cmd.Flags().GetBool("read-only")
			callerVersion, _ := cmd.Flags().GetString("caller-version")
			return opts.PeerAttach(cmd.Context(), args[0], readOnly, callerVersion)
		},
	}
	attach.Flags().Bool("read-only", false, "what the person types does not reach the agent")
	attach.Flags().String("caller-version", "", "the cflk version of the peer that attaches: only the same minor version is let in")
	peer := &cobra.Command{
		Use: "peer", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.PeerServe == nil {
				return domain.NewError(domain.CodeNotImplemented, "this build does not serve peers", nil)
			}
			return opts.PeerServe(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
	peer.AddCommand(attach)
	return peer
}

// prOptions reads the pull request flags of `cflk pull`: nil without --pr or
// --merge. A merge is asked for on the terminal before anything is done.
func prOptions(cmd *cobra.Command, opts Options, id string) (*PROptions, error) {
	f := cmd.Flags()
	pr, _ := f.GetBool("pr")
	o := PROptions{}
	o.Merge, _ = f.GetBool("merge")
	o.Title, _ = f.GetString("title")
	o.Draft, _ = f.GetBool("draft")
	o.Strategy, _ = f.GetString("strategy")
	o.Now, _ = f.GetBool("now")
	if !pr && !o.Merge {
		if f.Changed("title") || o.Draft || f.Changed("strategy") || o.Now {
			return nil, domain.NewError(domain.CodeInvalidRequest, "--title, --draft, --strategy and --now go with --pr or --merge", nil)
		}
		return nil, nil
	}
	if !o.Merge && (f.Changed("strategy") || o.Now) {
		return nil, domain.NewError(domain.CodeInvalidRequest, "--strategy and --now go with --merge", nil)
	}
	if o.Merge && o.Draft {
		return nil, domain.NewError(domain.CodeInvalidRequest, "a draft cannot be merged: --draft goes with --pr", nil)
	}
	switch o.Strategy {
	case "squash", "merge", "rebase":
	default:
		return nil, domain.NewError(domain.CodeInvalidRequest, "--strategy is squash, merge or rebase", nil)
	}
	if o.Merge {
		if opts.Interactive == nil || !opts.Interactive() {
			return nil, domain.NewError(domain.CodeConfirmationRequired, "--merge asks first, on a terminal: run it there", nil)
		}
		when := "once its checks pass"
		if o.Now {
			when = "now, without waiting for its checks"
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "this stops job %s, pushes cflk/%s to origin, opens its pull request (or takes the open one) and merges it (%s) into its base %s.\nType merge to go on: ", id, id, o.Strategy, when)
		answer, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
		if strings.TrimSpace(answer) != "merge" {
			return nil, domain.NewError(domain.CodeConfirmationRequired, "nothing was done: the merge was not confirmed", nil)
		}
	}
	return &o, nil
}
