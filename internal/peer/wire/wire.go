// Package wire is the stream two peers speak over `ssh <peer> cflk peer`: one
// JSON header line (at most 64 KiB, an op from a closed list, no field that is
// not declared) followed by a body whose length the header declares. Everything a
// peer sends is untrusted: nothing here reaches a shell, and a stream that does
// not match its header is refused whole.
package wire

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Autarquico/codeflock/internal/adapters/harness"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/sessions/transcript"
	"github.com/Autarquico/codeflock/internal/peer/stats"
)

// MaxHeader is the longest header line, newline excluded.
const MaxHeader = 64 << 10

// MaxBody is the longest body of the ops of this package (a prompt, a text, a
// screen). A session archive has the limits of harness.SessionLimit instead.
const MaxBody = 1 << 20

// MaxArchive is the longest body of a prepare: the session archive, which has
// the limits of harness.SessionLimit (the archive is compressed, so it is never
// longer than what it holds).
const MaxArchive = harness.DefaultMaxSessionBytes

// MaxHistory is the most history entries a prepare carries (the latest ones).
const MaxHistory = 32

// MaxListedJobs is the most Jobs one ps (or one stats) answers with, and
// MaxListBody the longest body that carries them: the list travels in the body,
// not in the header, so that a long history cannot overflow the header limit.
// With the text of every view bounded (maxViewText), and every summary too
// (stats.MaxLine), MaxListedJobs of either fit in MaxListBody.
const (
	MaxListedJobs = 1000
	MaxListBody   = 8 << 20
)

// ErrProtocol is the class of every refusal of a malformed stream.
var ErrProtocol = errors.New("wire: protocol error")

func protocolf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrProtocol, fmt.Sprintf(format, args...))
}

// Op is what a request asks for. The set is closed.
type Op string

// The ops. attach is not one of them: it is the one command that needs the
// terminal on stdin, so it has an argv of its own (`cflk peer attach`).
const (
	OpHello  Op = "hello"
	OpPS     Op = "ps"
	OpShow   Op = "show"
	OpRun    Op = "run"
	OpScreen Op = "screen"
	// OpUsage asks the owner of a Job for the tokens its session spent.
	OpUsage Op = "usage"
	// OpTranscript asks the owner of a Job, if it shares its transcripts, for one page of its conversation.
	OpTranscript Op = "transcript"
	// OpQuota asks a peer for the quota of its harnesses, as their files last said.
	OpQuota  Op = "quota"
	OpSend   Op = "send"
	OpStop   Op = "stop"
	OpResume Op = "resume"
	// OpMirror makes sure the bare mirror of a repo exists and says where it is,
	// so that the sender can push the Job's code to it.
	OpMirror Op = "mirror"
	// OpMove, OpMoveRetry and OpMoveAbort ask the peer that owns a Job to move it
	// to another peer, to repeat a movement left unconfirmed, or to take it back.
	OpMove      Op = "move"
	OpMoveRetry Op = "move-retry"
	OpMoveAbort Op = "move-abort"
	// OpPrepare, OpActivate and OpAbortTransfer are what the source of a movement
	// says to its destination: receive the code and the session and start nothing,
	// start the agent, give the movement up.
	OpPrepare       Op = "prepare"
	OpActivate      Op = "activate"
	OpAbortTransfer Op = "abort-transfer"
	// OpFinish asks the peer that owns a Job to stop it, seal it and send the commit
	// to the peer named in `to`; OpFinishDone says the commit arrived, and the Job is
	// done; OpFinishAbort gives the finish up.
	OpFinish      Op = "finish"
	OpFinishDone  Op = "finish-done"
	OpFinishAbort Op = "finish-abort"

	// OpUpgrade installs a release over the cflk of the peer. Like hello, its
	// request and its answer never change, so a peer of any version takes it.
	OpUpgrade Op = "upgrade"
	// The owner captures a Job's worktree, without stopping it, into the mirror
	// of the peer that asks.
	OpSnapshot Op = "snapshot"

	// The owner runs a command over a snapshot of a Job (the argv and the
	// timeout are the body, EvalOrder), and says how one went.
	OpEval     Op = "eval"
	OpEvalShow Op = "eval-show"
	// The peer a fork went to undoes it: stops and cleans the Job if it is a
	// fork, and drops what a fork that was not made left in its mirror of Repo.
	OpForkAbort Op = "fork-abort"
	// OpForkSession asks the owner of a Job for a fork with its conversation:
	// it captures the work and the session and hands both to To as the transfer
	// of a new Job, ForkID, of generation 1.
	OpForkSession Op = "fork-session"
	// OpStats asks a peer for the summary of the Jobs it has run since a moment.
	OpStats Op = "stats"
)

// Request is the header of what a peer asks. Fields an op does not use must be
// absent.
type Request struct {
	Op Op `json:"op"`
	// Version is the cflk version of the sender, on every op but hello: a peer
	// answers only the requests of its own minor version.
	Version string `json:"version,omitempty"`
	// Job is the id of the Job the op acts on, or, for run, the id the sender
	// drew and under which the code is already in the mirror.
	Job string `json:"job,omitempty"`
	// Gen is the generation the sender expects the Job to be in.
	Gen int `json:"gen,omitempty"`
	// Harness, Repo, Commit and CreatedBy describe the Job of a run.
	Harness   string `json:"harness,omitempty"`
	Repo      string `json:"repo,omitempty"`
	Commit    string `json:"commit,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
	// To is the peer a move sends the Job to.
	To string `json:"to,omitempty"`
	// ToNames are the other names the sender has (its hostname, the ones its
	// peers may know it by), tried when To, its node ID, is not known to the owner.
	ToNames []string `json:"to_names,omitempty"`
	// Transfer identifies a movement; History is the ownership of the Job so far (the
	// latest MaxHistory entries); Force asks a resume to go ahead of a movement
	// that was not confirmed.
	Transfer string         `json:"transfer,omitempty"`
	History  []HistoryEntry `json:"history,omitempty"`
	// Base and CreatedAt travel with a movement: the commit the Job started
	// from and when it was created (RFC 3339), which history, cut to
	// MaxHistory, cannot keep.
	Base      string `json:"base,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	// ForkedFrom is the Job a run, or the movement of a Job, is a fork of.
	ForkedFrom string `json:"forked_from,omitempty"`
	Force      bool   `json:"force,omitempty"`
	// Finish identifies a `pull --finish` the owner has under way.
	Finish string `json:"finish,omitempty"`
	// Release is the release an upgrade installs (vX.Y.Z).
	Release string `json:"release,omitempty"`
	// Eval names an eval of the Job.
	Eval string `json:"eval,omitempty"`
	// ForkID is the id of the Job a fork-session makes.
	ForkID string `json:"fork_id,omitempty"`
	// After is the cursor of the last page of a transcript the sender has, as the
	// owner gave it; absent, the page is the first.
	After string `json:"after,omitempty"`
	// Since is the moment (RFC 3339) a stats starts at; absent is all there is.
	Since string `json:"since,omitempty"`
	// Size is the length of the body that follows: the prompt of a run, the text
	// of a send, the session archive of a prepare.
	Size int64 `json:"size,omitempty"`
}

// HistoryEntry is one ownership step of a Job.
type HistoryEntry struct {
	Gen    int    `json:"gen"`
	Peer   string `json:"peer"`
	Commit string `json:"commit,omitempty"`
	At     string `json:"at,omitempty"`
}

// shape says which fields an op takes.
type shape struct {
	job, gen, run, repo, body bool
	// genRequired: the generation is a positive number, not "whatever it is".
	genRequired bool
	// to, transfer, history and force are the fields of a movement.
	to, transfer, history, force bool
	// archive: the body is a session archive and may be as long as one.
	archive bool
	// finish: the id of a finish is allowed, and required if finishRequired.
	finish, finishRequired bool
	// release: the release of an upgrade, required.
	release bool
	// eval: the id of an eval is allowed (none is the last one).
	eval bool
	// fork: the Job a new one is a fork of is allowed.
	fork bool
	// forkID: the id of the Job a fork makes is required.
	forkID bool
	// after: the cursor of a transcript is allowed.
	after bool
	// since: the start of a stats.
	since bool
}

var shapes = map[Op]shape{
	OpHello:      {},
	OpPS:         {},
	OpShow:       {job: true, gen: true},
	OpStop:       {job: true, gen: true},
	OpResume:     {job: true, gen: true, force: true},
	OpScreen:     {job: true, gen: true},
	OpUsage:      {job: true, gen: true, genRequired: true},
	OpTranscript: {job: true, gen: true, genRequired: true, after: true},
	OpQuota:      {},
	OpSend:       {job: true, gen: true, body: true},
	OpRun:        {job: true, run: true, repo: true, body: true, fork: true},
	OpMirror:     {repo: true},

	OpMove:      {job: true, gen: true, genRequired: true, to: true},
	OpMoveRetry: {job: true, gen: true, genRequired: true},
	OpMoveAbort: {job: true, gen: true, genRequired: true},
	OpPrepare: {
		job: true, gen: true, genRequired: true, run: true, repo: true, body: true, archive: true,
		transfer: true, history: true, fork: true,
	},
	OpActivate:      {job: true, gen: true, genRequired: true, transfer: true},
	OpAbortTransfer: {job: true, gen: true, genRequired: true, transfer: true},

	OpFinish:      {job: true, gen: true, genRequired: true, to: true},
	OpFinishDone:  {job: true, gen: true, genRequired: true, finish: true, finishRequired: true},
	OpFinishAbort: {job: true, gen: true, genRequired: true, finish: true, finishRequired: true},

	OpUpgrade:     {release: true},
	OpSnapshot:    {job: true, gen: true, genRequired: true, to: true},
	OpEval:        {job: true, gen: true, genRequired: true, body: true},
	OpEvalShow:    {job: true, gen: true, eval: true},
	OpForkAbort:   {job: true, repo: true},
	OpForkSession: {job: true, gen: true, genRequired: true, to: true, transfer: true, forkID: true},
	OpStats:       {since: true},
}

var (
	evalPattern    = regexp.MustCompile(`^ev-[0-9a-z]{6,32}$`)
	commitPattern  = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	harnessPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	repoPattern    = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._-]+){2,}$`)
	namePattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	releasePattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)
)

// ValidName reports whether s can name a peer: letters, digits, '.', '_' and
// '-', not starting with a symbol, so that it is never an option for ssh or git.
func ValidName(s string) bool { return namePattern.MatchString(s) }

// maxVersion bounds the version a request carries.
const maxVersion = 64

// ValidTime reports whether s is empty or a time as a Job records it (RFC 3339).
func ValidTime(s string) bool {
	if s == "" {
		return true
	}
	_, err := time.Parse(time.RFC3339, s)
	return err == nil && len(s) <= 40
}

// MaxToNames is how many alternative names a request may carry for its sender.
const MaxToNames = 8

// ValidCommit reports whether s is a full git object id.
func ValidCommit(s string) bool { return commitPattern.MatchString(s) }

// checkPresent refuses a header that names a field its op does not take, even
// with a zero value: "absent" is not the same as "0" or "".
func (r Request) checkPresent(keys map[string]bool) error {
	sh := shapes[r.Op]
	for key, allowed := range map[string]bool{
		"job": sh.job, "gen": sh.gen, "repo": sh.repo, "size": sh.body,
		"harness": sh.run, "commit": sh.run, "created_by": sh.run,
		"to": sh.to, "transfer": sh.transfer, "history": sh.history, "force": sh.force, "finish": sh.finish, "after": sh.after,
		"created_at": sh.history, "base": sh.history, "release": sh.release, "eval": sh.eval,
		"fork_id": sh.forkID, "forked_from": sh.fork, "since": sh.since,
	} {
		if keys[key] && !allowed {
			return protocolf("op %s: field %s is not allowed", r.Op, key)
		}
	}
	return nil
}

// Validate checks the header against the shape of its op.
func (r Request) Validate() error {
	sh, ok := shapes[r.Op]
	if !ok {
		return protocolf("unknown op %q", r.Op)
	}
	switch {
	case sh.release != (r.Release != ""):
		return protocolf("op %s: release is %s", r.Op, requiredOrForbidden(sh.release))
	case r.Release != "" && !releasePattern.MatchString(r.Release):
		return protocolf("%q is not a release (vX.Y.Z)", r.Release)
	case versionFree[r.Op] && r.Version != "":
		return protocolf("op %s carries no version", r.Op)
	case len(r.Version) > maxVersion:
		return protocolf("version of %d bytes", len(r.Version))
	case sh.job != (r.Job != ""):
		return protocolf("op %s: job is %s", r.Op, requiredOrForbidden(sh.job))
	case r.Job != "" && !job.ValidID(r.Job):
		return protocolf("%q is not a Job id", r.Job)
	case r.Gen < 0 || (!sh.gen && r.Gen != 0) || (sh.genRequired && r.Gen == 0):
		return protocolf("op %s: gen %d is not valid", r.Op, r.Gen)
	case sh.repo != (r.Repo != ""):
		return protocolf("op %s: repo is %s", r.Op, requiredOrForbidden(sh.repo))
	case r.Repo != "" && !validRepo(r.Repo):
		return protocolf("%q is not a normalized repo", r.Repo)
	case sh.body && (r.Size <= 0 || r.Size > sh.bodyLimit()):
		return protocolf("op %s: size %d is not between 1 and %d", r.Op, r.Size, sh.bodyLimit())
	case !sh.body && r.Size != 0:
		return protocolf("op %s takes no body", r.Op)
	case r.After != "" && !sh.after:
		return protocolf("op %s takes no cursor", r.Op)
	case r.After != "" && !validCursorText(r.After):
		return protocolf("the cursor is not valid")
	}
	if sh.run {
		if !harnessPattern.MatchString(r.Harness) || !ValidCommit(r.Commit) || !ValidName(r.CreatedBy) {
			return protocolf("op run: harness, commit or created_by is not valid")
		}
	} else if r.Harness != "" || r.Commit != "" || r.CreatedBy != "" {
		return protocolf("op %s takes no run fields", r.Op)
	}
	return r.validateTransfer(sh)
}

func (sh shape) bodyLimit() int64 {
	if sh.archive {
		return MaxArchive
	}
	return MaxBody
}

// validateTransfer checks the fields of a movement.
func (r Request) validateTransfer(sh shape) error {
	for _, n := range r.ToNames {
		if !ValidName(n) {
			return protocolf("%q cannot name a peer", n)
		}
	}
	switch {
	case sh.transfer != (r.Transfer != ""):
		return protocolf("op %s: transfer is %s", r.Op, requiredOrForbidden(sh.transfer))
	case r.Transfer != "" && !job.ValidTransferID(r.Transfer):
		return protocolf("%q is not a transfer id", r.Transfer)
	case sh.to != (r.To != ""):
		return protocolf("op %s: to is %s", r.Op, requiredOrForbidden(sh.to))
	case r.To != "" && !ValidName(r.To):
		return protocolf("%q cannot name a peer", r.To)
	case len(r.ToNames) > MaxToNames || (r.To == "" && len(r.ToNames) > 0):
		return protocolf("op %s: %d names for the peer", r.Op, len(r.ToNames))
	case !sh.finish && r.Finish != "", sh.finishRequired && r.Finish == "":
		return protocolf("op %s: finish is %s", r.Op, requiredOrForbidden(sh.finishRequired))
	case r.Finish != "" && !job.ValidTransferID(r.Finish):
		return protocolf("%q is not a finish id", r.Finish)
	case !sh.history && len(r.History) > 0:
		return protocolf("op %s takes no history", r.Op)
	case len(r.History) > MaxHistory:
		return protocolf("a history of %d entries", len(r.History))
	case !sh.history && (r.Base != "" || r.CreatedAt != ""):
		return protocolf("op %s takes no base or creation date", r.Op)
	case r.Base != "" && !ValidCommit(r.Base):
		return protocolf("%q is not a commit", r.Base)
	case !ValidTime(r.CreatedAt):
		return protocolf("op %s: created_at %q is not valid", r.Op, r.CreatedAt)
	case r.Force && !sh.force:
		return protocolf("op %s cannot be forced", r.Op)
	case r.Eval != "" && (!sh.eval || !evalPattern.MatchString(r.Eval)):
		return protocolf("op %s: eval %q is not valid here", r.Op, r.Eval)
	case r.ForkedFrom != "" && (!sh.fork || !job.ValidID(r.ForkedFrom)):
		return protocolf("op %s: forked_from %q is not valid here", r.Op, r.ForkedFrom)
	case sh.forkID != (r.ForkID != ""):
		return protocolf("op %s: fork_id is %s", r.Op, requiredOrForbidden(sh.forkID))
	case r.ForkID != "" && (!job.ValidID(r.ForkID) || r.ForkID == r.Job):
		return protocolf("%q is not the id of a fork of %s", r.ForkID, r.Job)
	case r.Since != "" && !sh.since:
		return protocolf("op %s takes no since", r.Op)
	}
	if r.Since != "" {
		if _, err := time.Parse(time.RFC3339, r.Since); err != nil {
			return protocolf("since is not an RFC 3339 time")
		}
	}
	for _, e := range r.History {
		if e.Gen < 1 || !ValidName(e.Peer) || (e.Commit != "" && !ValidCommit(e.Commit)) || !ValidTime(e.At) {
			return protocolf("a history entry is not valid")
		}
	}
	return nil
}

func requiredOrForbidden(required bool) string {
	if required {
		return "required"
	}
	return "not allowed"
}

// validRepo accepts the shape NormalizeRepo produces: a lowercase host with an
// optional port, then at least owner and repo, each of plain characters and
// neither dotted nor ending in ".git".
func validRepo(s string) bool {
	if len(s) > 512 || !repoPattern.MatchString(s) || strings.HasSuffix(s, ".git") {
		return false
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// SnapshotRef is where a snapshot of a Job goes in the mirror of the peer that
// asked: refs/cflk/<job>/snap/<n>, n a fresh transfer id, so that two never meet.
func SnapshotRef(jobID, n string) (string, error) {
	if !job.ValidID(jobID) || !job.ValidTransferID(n) {
		return "", protocolf("no snapshot ref for job %q, %q", jobID, n)
	}
	return fmt.Sprintf("refs/cflk/%s/snap/%s", jobID, n), nil
}

// Snapshot is the answer of snapshot: the commit of the worktree, where it was
// put in the mirror of the peer that asked, and the commit the Job started from.
type Snapshot struct {
	Commit string `json:"commit"`
	Ref    string `json:"ref"`
	Base   string `json:"base"`
	// ApproxBase says the Job, of 0.5, did not keep its base: Base is the
	// oldest commit of its history.
	ApproxBase bool `json:"approx_base,omitempty"`
}

// Validate checks the shape of what a peer says about a snapshot.
func (s Snapshot) Validate() error {
	if !ValidCommit(s.Commit) || !ValidCommit(s.Base) || !strings.HasPrefix(s.Ref, "refs/cflk/") || len(s.Ref) > 128 {
		return protocolf("snapshot %q is not valid", s.Ref)
	}
	return nil
}

// EvalOrder is the body of an eval: what to run, without a shell, and for how
// long at most (seconds; zero is the default of the owner).
type EvalOrder struct {
	Argv    []string `json:"argv"`
	Timeout int      `json:"timeout_sec,omitempty"`
	// Finish evaluates the commit a finish under way sealed, not a snapshot.
	Finish string `json:"finish,omitempty"`
}

// Eval is what a peer says of an eval of one of its Jobs.
type Eval struct {
	ID        string   `json:"id"`
	Status    string   `json:"status"`
	Commit    string   `json:"commit,omitempty"`
	Argv      []string `json:"argv,omitempty"`
	ExitCode  *int     `json:"exit_code,omitempty"`
	StartedAt string   `json:"started_at,omitempty"`
	EndedAt   string   `json:"ended_at,omitempty"`
	Survivors bool     `json:"survivors,omitempty"`
	Problem   string   `json:"problem,omitempty"`
}

var evalStatuses = []string{"running", "passed", "failed", "timeout", "error"}

// Validate checks the identity of an eval and bounds its text, which is only printed.
func (e Eval) Validate() error {
	text := len(e.Problem) + len(e.StartedAt) + len(e.EndedAt)
	for _, a := range e.Argv {
		text += len(a)
	}
	if !evalPattern.MatchString(e.ID) || !slices.Contains(evalStatuses, e.Status) || (e.Commit != "" && !ValidCommit(e.Commit)) || text > MaxBody {
		return protocolf("eval %q is not valid", e.ID)
	}
	return nil
}

// MirrorRef is the immutable ref under which generation gen of a Job travels:
// refs/cflk/<job>/g<gen>.
func MirrorRef(jobID string, gen int) (string, error) {
	if !job.ValidID(jobID) || gen < 1 {
		return "", protocolf("no mirror ref for job %q gen %d", jobID, gen)
	}
	return fmt.Sprintf("refs/cflk/%s/g%d", jobID, gen), nil
}

// Error is how a response says that an op failed.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// JobView is a Job as peers exchange it.
type JobView struct {
	ID        string `json:"id"`
	Peer      string `json:"peer"`
	Repo      string `json:"repo"`
	Branch    string `json:"branch"`
	Harness   string `json:"harness"`
	State     string `json:"state"`
	Gen       int    `json:"gen"`
	SessionID string `json:"session_id,omitempty"`
	Terminal  string `json:"terminal,omitempty"`
	Problem   string `json:"problem,omitempty"`
	// MovedTo and MovedGen say where a Job that is moved lives now.
	MovedTo  string `json:"moved_to,omitempty"`
	MovedGen int    `json:"moved_gen,omitempty"`
	// FinishID is the finish in progress of a Job that is finishing.
	FinishID string `json:"finish_id,omitempty"`
	// CreatedAt and History say when the Job was created and which peers held
	// it since; History is in show, not in a listing.
	CreatedAt string               `json:"created_at,omitempty"`
	History   []domain.HistoryStep `json:"history,omitempty"`
	// PR is the pull request this peer opened for the user: a view that a peer
	// sends with it is refused, so that only this peer's gh names it.
	PR string `json:"pr,omitempty"`
	// Base is the commit the Job started from.
	Base string `json:"base,omitempty"`
	// LastEval is the status of the last eval of the Job, over LastEvalCommit, ended at LastEvalAt (RFC 3339).
	LastEval       string `json:"last_eval,omitempty"`
	LastEvalCommit string `json:"last_eval_commit,omitempty"`
	LastEvalAt     string `json:"last_eval_at,omitempty"`
	// ForkedFrom is the Job this one is a fork of.
	ForkedFrom string `json:"forked_from,omitempty"`
}

// maxViewText bounds each text field of a view.
const maxViewText = 512

func (v *JobView) texts() []*string {
	return []*string{&v.Peer, &v.Repo, &v.Branch, &v.Harness, &v.SessionID, &v.Terminal, &v.Problem, &v.MovedTo}
}

// Clamp cuts the text fields of the view to what a peer accepts.
func (v JobView) Clamp() JobView {
	for _, f := range v.texts() {
		if len(*f) > maxViewText {
			*f = strings.ToValidUTF8((*f)[:maxViewText], "")
		}
	}
	if !ValidTime(v.CreatedAt) {
		v.CreatedAt = ""
	}
	var history []domain.HistoryStep
	for _, s := range v.History {
		if s.Gen >= 1 && ValidName(s.Peer) && ValidTime(s.At) {
			history = append(history, s)
		}
	}
	if len(history) > MaxHistory {
		history = history[len(history)-MaxHistory:]
	}
	v.History = history
	return v
}

// Validate refuses a view whose identity fields a peer could use to mislead,
// or whose text is longer than the bound: the rest is text that is only ever printed.
func (v JobView) Validate() error {
	if !job.ValidID(v.ID) || !job.State(v.State).Valid() || v.Gen < 0 || v.MovedGen < 0 ||
		!ValidTime(v.CreatedAt) || len(v.History) > MaxHistory || v.PR != "" ||
		(v.Base != "" && !ValidCommit(v.Base)) || (v.ForkedFrom != "" && !job.ValidID(v.ForkedFrom)) ||
		(v.LastEval != "" && !slices.Contains(evalStatuses, v.LastEval)) || (v.LastEvalCommit != "" && !ValidCommit(v.LastEvalCommit)) ||
		!ValidTime(v.LastEvalAt) {
		return protocolf("job view %q is not valid", v.ID)
	}
	for _, s := range v.History {
		if s.Gen < 1 || !ValidName(s.Peer) || !ValidTime(s.At) {
			return protocolf("job view %q has a history step that is not valid", v.ID)
		}
	}
	for _, f := range v.texts() {
		if len(*f) > maxViewText {
			return protocolf("job view %q has text longer than %d bytes", v.ID, maxViewText)
		}
	}
	return nil
}

// Transfer states: what a destination says of a movement.
const (
	TransferPrepared  = "prepared"
	TransferActivated = "activated"
	TransferAborted   = "aborted"
)

// CodeTransferAborted is the error of an order for a movement that is given up:
// the destination has not started anything and never will for that transfer.
const CodeTransferAborted domain.Code = "CF_TRANSFER_ABORTED"

// Transfer is what a destination answers about a movement.
type Transfer struct {
	ID    string `json:"id"`
	Gen   int    `json:"gen"`
	State string `json:"state"`
}

// Validate checks the shape of what a peer says about a movement.
func (t Transfer) Validate() error {
	switch t.State {
	case TransferPrepared, TransferActivated, TransferAborted:
	default:
		return protocolf("transfer state %q", t.State)
	}
	if !job.ValidTransferID(t.ID) || t.Gen < 1 {
		return protocolf("transfer %q is not valid", t.ID)
	}
	return nil
}

// Finish is what the owner answers to a finish: the id of the finish and the
// exact commit it sealed, which it has sent to the peer that asked.
type Finish struct {
	ID     string `json:"id"`
	Commit string `json:"commit"`
}

// Validate checks the shape of what a peer says about a finish.
func (f Finish) Validate() error {
	if !job.ValidTransferID(f.ID) || !ValidCommit(f.Commit) {
		return protocolf("finish %q is not valid", f.ID)
	}
	return nil
}

// Hello is what a peer says about itself.
type Hello struct {
	Name      string   `json:"name"`
	Version   string   `json:"version"`
	Harnesses []string `json:"harnesses"`
	Jobs      int      `json:"jobs"`
}

// Response is the header of what a peer answers. Exactly one of Error or the
// result of the op is present.
type Response struct {
	Error  *Error   `json:"error,omitempty"`
	Hello  *Hello   `json:"hello,omitempty"`
	Job    *JobView `json:"job,omitempty"`
	Mirror string   `json:"mirror,omitempty"`
	// Transfer is the answer of prepare and abort-transfer.
	Transfer *Transfer `json:"transfer,omitempty"`
	// Finish is the answer of finish.
	Finish *Finish `json:"finish,omitempty"`
	// Upgrade is the answer of upgrade.
	Upgrade *Upgrade `json:"upgrade,omitempty"`
	// Snapshot is the answer of snapshot.
	Snapshot *Snapshot `json:"snapshot,omitempty"`
	// Eval is the answer of eval and eval-show; the body of an eval-show is
	// the end of its log.
	Eval *Eval `json:"eval,omitempty"`
	// Usage is the answer of usage.
	Usage *Usage `json:"usage,omitempty"`
	// Transcript is the answer of transcript: its entries are the body, which
	// WriteResponse writes from them and ReadResponse reads into them.
	Transcript *Transcript `json:"transcript,omitempty"`
	// Quota is the answer of quota.
	Quota *Quota `json:"quota,omitempty"`
	// Listing says the body is the list of Jobs (a ps), which WriteResponse
	// writes from Jobs and ReadResponse reads into it. An empty list is a
	// non-nil empty Jobs.
	Listing bool      `json:"listing,omitempty"`
	Jobs    []JobView `json:"-"`
	// Stats is the answer of stats; the body is the Summaries, which WriteResponse
	// writes and ReadResponse reads into it (an empty list is a non-nil empty slice).
	Stats     *StatsResult    `json:"stats,omitempty"`
	Summaries []stats.Summary `json:"-"`
	// Size is the length of the body that follows: the screen of a screen op, or the list.
	Size int64 `json:"size,omitempty"`
}

// StatsResult says what the body of a stats answer holds: Count summaries, and
// whether the peer had more Jobs than that.
type StatsResult struct {
	Count     int  `json:"count"`
	Truncated bool `json:"truncated"`
}

// Limits on what a response may carry: the text of a peer is only ever printed,
// so it is bounded rather than interpreted.
const (
	maxErrorMessage = 4096
	maxHarnesses    = 32
	maxHelloText    = 256
	maxMirrorPath   = 4096
)

var errorCodePattern = regexp.MustCompile(`^CF_[A-Z0-9_]{1,60}$`)

// Validate checks that the response says one thing (an error or a result, never
// both), the identity fields of the views, the size and the bounds of the text.
func (r Response) Validate() error {
	limit := int64(MaxBody)
	if r.Listing || r.Stats != nil {
		limit = MaxListBody
	}
	if r.Size < 0 || r.Size > limit || ((r.Listing || r.Transcript != nil || r.Stats != nil) && r.Size == 0) {
		return protocolf("response size %d is not valid", r.Size)
	}
	if len(r.Jobs) > MaxListedJobs {
		return protocolf("%d Jobs in one listing", len(r.Jobs))
	}
	results := 0
	for _, present := range []bool{r.Hello != nil, r.Job != nil, r.Listing || r.Jobs != nil, r.Mirror != "", r.Transfer != nil, r.Finish != nil, r.Upgrade != nil, r.Snapshot != nil, r.Eval != nil, r.Usage != nil, r.Transcript != nil, r.Quota != nil, r.Stats != nil} {
		if present {
			results++
		}
	}
	if r.Error != nil {
		if results > 0 || r.Size != 0 {
			return protocolf("response carries an error and a result")
		}
		if !errorCodePattern.MatchString(r.Error.Code) || len(r.Error.Message) > maxErrorMessage {
			return protocolf("response error is not valid")
		}
	}
	if results > 1 {
		return protocolf("response carries more than one result")
	}
	if len(r.Mirror) > maxMirrorPath {
		return protocolf("mirror path of %d bytes", len(r.Mirror))
	}
	if r.Hello != nil {
		if err := r.Hello.Validate(); err != nil {
			return err
		}
	}
	if r.Upgrade != nil && (len(r.Upgrade.From) > maxHelloText || len(r.Upgrade.To) > maxHelloText) {
		return protocolf("upgrade answer is not valid")
	}
	if r.Job != nil {
		if err := r.Job.Validate(); err != nil {
			return err
		}
	}
	if r.Transfer != nil {
		if err := r.Transfer.Validate(); err != nil {
			return err
		}
	}
	if r.Finish != nil {
		if err := r.Finish.Validate(); err != nil {
			return err
		}
	}
	if r.Snapshot != nil {
		if err := r.Snapshot.Validate(); err != nil {
			return err
		}
	}
	if r.Eval != nil {
		if err := r.Eval.Validate(); err != nil {
			return err
		}
	}
	if r.Usage != nil {
		if err := r.Usage.Validate(); err != nil {
			return err
		}
	}
	if r.Quota != nil {
		if err := r.Quota.Validate(); err != nil {
			return err
		}
	}
	if r.Transcript != nil {
		if err := r.Transcript.Validate(); err != nil {
			return err
		}
	}
	for _, v := range r.Jobs {
		if err := v.Validate(); err != nil {
			return err
		}
	}
	return r.validateStats()
}

func (r Response) validateStats() error {
	if r.Stats == nil {
		return nil
	}
	if r.Stats.Count < 0 || r.Stats.Count > MaxListedJobs || len(r.Summaries) > MaxListedJobs {
		return protocolf("stats of %d Jobs", r.Stats.Count)
	}
	if r.Summaries != nil && len(r.Summaries) != r.Stats.Count {
		return protocolf("stats say %d Jobs and carry %d", r.Stats.Count, len(r.Summaries))
	}
	seen := make(map[string]bool, len(r.Summaries))
	for _, s := range r.Summaries {
		if err := ValidSummary(s); err != nil {
			return err
		}
		if seen[s.Job] {
			return protocolf("stats carry job %s twice", s.Job)
		}
		seen[s.Job] = true
	}
	return nil
}

// Expect checks that the response is the answer to req: the result its op
// gives, about the Job that was asked, and nothing else.
func (r Response) Expect(req Request) error {
	var ok bool
	bare := r.Transfer == nil && r.Finish == nil && r.Upgrade == nil && r.Snapshot == nil && r.Eval == nil && r.Usage == nil && r.Quota == nil && r.Transcript == nil && r.Stats == nil
	switch req.Op {
	case OpUpgrade:
		ok = r.Upgrade != nil && r.Hello == nil && r.Job == nil && !r.Listing && r.Mirror == "" && r.Size == 0 && r.Transfer == nil && r.Finish == nil && r.Snapshot == nil && r.Eval == nil && r.Usage == nil && r.Quota == nil && r.Transcript == nil && r.Stats == nil
	case OpHello:
		ok = r.Hello != nil && r.Job == nil && !r.Listing && r.Mirror == "" && r.Size == 0 && bare
	case OpPS:
		ok = r.Listing && r.Hello == nil && r.Job == nil && r.Mirror == "" && bare
	case OpShow, OpStop, OpResume, OpSend, OpRun, OpMove, OpMoveRetry, OpMoveAbort, OpActivate, OpFinishDone, OpFinishAbort:
		ok = r.Job != nil && r.Job.ID == req.Job && r.Hello == nil && !r.Listing && r.Mirror == "" && r.Size == 0 && bare
	case OpForkSession:
		ok = r.Job != nil && r.Job.ID == req.ForkID && r.Job.ForkedFrom == req.Job && r.Hello == nil && !r.Listing && r.Mirror == "" && r.Size == 0 && bare
	case OpForkAbort:
		ok = r.Hello == nil && r.Job == nil && !r.Listing && r.Mirror == "" && r.Size == 0 && bare
	case OpScreen:
		ok = r.Hello == nil && r.Job == nil && !r.Listing && r.Mirror == "" && bare
	case OpMirror:
		ok = r.Mirror != "" && r.Hello == nil && r.Job == nil && !r.Listing && r.Size == 0 && bare
	case OpFinish:
		ok = r.Finish != nil && r.Hello == nil && r.Job == nil && !r.Listing && r.Mirror == "" && r.Size == 0 && r.Transfer == nil && r.Upgrade == nil && r.Snapshot == nil && r.Eval == nil && r.Usage == nil && r.Quota == nil && r.Transcript == nil && r.Stats == nil
	case OpEval:
		ok = r.Eval != nil && r.Size == 0 && r.Snapshot == nil && r.Finish == nil && r.Hello == nil && r.Job == nil && !r.Listing && r.Mirror == "" && r.Transfer == nil && r.Upgrade == nil && r.Usage == nil && r.Quota == nil && r.Transcript == nil && r.Stats == nil
	case OpEvalShow:
		ok = r.Eval != nil && (req.Eval == "" || r.Eval.ID == req.Eval) && r.Snapshot == nil && r.Finish == nil && r.Hello == nil && r.Job == nil && !r.Listing && r.Mirror == "" && r.Transfer == nil && r.Upgrade == nil && r.Usage == nil && r.Quota == nil && r.Transcript == nil && r.Stats == nil
	case OpSnapshot:
		ok = r.Snapshot != nil && strings.HasPrefix(r.Snapshot.Ref, "refs/cflk/"+req.Job+"/snap/") && r.Finish == nil && r.Hello == nil && r.Job == nil && !r.Listing && r.Mirror == "" && r.Size == 0 && r.Transfer == nil && r.Upgrade == nil && r.Eval == nil && r.Usage == nil && r.Quota == nil && r.Transcript == nil && r.Stats == nil
	case OpPrepare, OpAbortTransfer:
		ok = r.Transfer != nil && r.Transfer.ID == req.Transfer && r.Transfer.Gen == req.Gen &&
			r.Hello == nil && r.Job == nil && !r.Listing && r.Mirror == "" && r.Size == 0 && r.Finish == nil && r.Upgrade == nil && r.Snapshot == nil && r.Eval == nil && r.Usage == nil && r.Quota == nil && r.Transcript == nil && r.Stats == nil
	case OpUsage:
		ok = r.Usage != nil && r.Hello == nil && r.Job == nil && !r.Listing && r.Mirror == "" && r.Size == 0 && r.Transfer == nil && r.Finish == nil && r.Quota == nil && r.Transcript == nil && r.Upgrade == nil && r.Snapshot == nil && r.Eval == nil && r.Stats == nil
	case OpTranscript:
		ok = r.Transcript != nil && r.Stats == nil && r.Hello == nil && r.Job == nil && !r.Listing && r.Mirror == "" && r.Transfer == nil && r.Finish == nil && r.Usage == nil && r.Quota == nil && r.Upgrade == nil && r.Snapshot == nil && r.Eval == nil &&
			r.Transcript.advances(req.After)
	case OpQuota:
		ok = r.Quota != nil && r.Hello == nil && r.Job == nil && !r.Listing && r.Mirror == "" && r.Size == 0 && r.Transfer == nil && r.Finish == nil && r.Usage == nil && r.Transcript == nil && r.Upgrade == nil && r.Snapshot == nil && r.Eval == nil && r.Stats == nil
	case OpStats:
		ok = r.Stats != nil && r.Hello == nil && r.Job == nil && !r.Listing && r.Mirror == "" && r.Transfer == nil && r.Finish == nil && r.Upgrade == nil && r.Snapshot == nil && r.Eval == nil && r.Usage == nil && r.Quota == nil && r.Transcript == nil
	}
	if !ok {
		return protocolf("the answer is not the one op %s asks for", req.Op)
	}
	return nil
}

// Upgrade is what a peer answers to an upgrade: the version it ran and the one
// it runs now.
type Upgrade struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Validate bounds what a peer says about itself.
func (h Hello) Validate() error {
	if h.Jobs < 0 || len(h.Name) > maxHelloText || len(h.Version) > maxHelloText || len(h.Harnesses) > maxHarnesses {
		return protocolf("hello is not valid")
	}
	for _, name := range h.Harnesses {
		if !harnessPattern.MatchString(name) {
			return protocolf("hello: %q is not a harness name", name)
		}
	}
	return nil
}

// WriteFrame writes the header line and then body, whose length must be the
// Size the header declares (the caller sets it).
func WriteFrame(w io.Writer, header any, body []byte) error {
	line, err := json.Marshal(header)
	if err != nil {
		return err
	}
	if len(line) > MaxHeader {
		return protocolf("header of %d bytes", len(line))
	}
	if _, err := w.Write(append(line, '\n')); err != nil {
		return err
	}
	if len(body) == 0 {
		return nil
	}
	_, err = w.Write(body)
	return err
}

// ReadFrame reads one header into header (a pointer to a struct) and then
// declaredSize(header) bytes of body, and requires the stream to end there. The
// header may not carry a field the struct does not declare, a field spelled
// other than as declared, a field twice, a null, nor anything after its JSON
// value; a body shorter or longer than declared is refused.
func ReadFrame(r io.Reader, header any, declaredSize func() int64) ([]byte, error) {
	body, _, err := readFrame(r, header, declaredSize, MaxBody, nil)
	return body, err
}

// readFrame is ReadFrame with the longest body it takes, and says which fields
// the header named.
func readFrame(r io.Reader, header any, declaredSize func() int64, limit int64, peek func([]byte) error) ([]byte, map[string]bool, error) {
	br := bufio.NewReader(r)
	line, err := readLine(br)
	if err != nil {
		return nil, nil, err
	}
	if peek != nil {
		if err := peek(line); err != nil {
			return nil, nil, err
		}
	}
	keys, err := strictKeys(line, reflect.TypeOf(header))
	if err != nil {
		return nil, nil, protocolf("header: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(header); err != nil {
		return nil, nil, protocolf("header: %v", err)
	}
	size := declaredSize()
	if size < 0 || size > limit {
		return nil, nil, protocolf("body of %d bytes", size)
	}
	// The body grows as it arrives: a header that declares a long one does not make us allocate it.
	var buf bytes.Buffer
	if n, err := io.CopyN(&buf, br, size); err != nil || n != size {
		return nil, nil, protocolf("body truncated: declared %d bytes", size)
	}
	body := buf.Bytes()
	if body == nil {
		body = []byte{}
	}
	if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
		return nil, nil, protocolf("data after the declared body")
	}
	return body, keys, nil
}

// strictKeys checks what encoding/json lets through: the JSON text must be one
// value of type t whose object keys are exactly the declared names (the
// decoder accepts any case), none twice and no value null. It returns the keys
// of the top-level object.
func strictKeys(data []byte, t reflect.Type) (map[string]bool, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	keys := map[string]bool{}
	if err := walk(dec, t, keys); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("data after the JSON value")
	}
	return keys, nil
}

// walk consumes one JSON value that should be a t. keys, if not nil, collects
// the keys of the object.
func walk(dec *json.Decoder, t reflect.Type, keys map[string]bool) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return errors.New("null is not a value")
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch {
	case delim == '{' && t.Kind() == reflect.Struct:
		fields := declaredFields(t)
		seen := map[string]bool{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := keyTok.(string)
			ft, declared := fields[key]
			switch {
			case !declared:
				return fmt.Errorf("unknown field %q", key)
			case seen[key]:
				return fmt.Errorf("field %q twice", key)
			}
			seen[key] = true
			if keys != nil {
				keys[key] = true
			}
			if err := walk(dec, ft, nil); err != nil {
				return err
			}
		}
	case delim == '[' && t.Kind() == reflect.Slice:
		for dec.More() {
			if err := walk(dec, t.Elem(), nil); err != nil {
				return err
			}
		}
	default:
		// Not the shape of t: the decoder says so; here the value is only skipped.
		for depth := 1; depth > 0; {
			tok, err := dec.Token()
			if err != nil {
				return err
			}
			if d, ok := tok.(json.Delim); ok {
				if d == '{' || d == '[' {
					depth++
				} else {
					depth--
				}
			}
		}
		return nil
	}
	_, err = dec.Token()
	return err
}

// declaredFields is the field of a struct by the exact name of its json tag.
func declaredFields(t reflect.Type) map[string]reflect.Type {
	fields := map[string]reflect.Type{}
	for f := range t.Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
			fields[name] = f.Type
		}
	}
	return fields
}

// readLine reads up to the newline, refusing a header longer than MaxHeader.
func readLine(br *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		b, err := br.ReadByte()
		if err != nil {
			return nil, protocolf("header: no complete line")
		}
		if b == '\n' {
			return line, nil
		}
		if len(line) >= MaxHeader {
			return nil, protocolf("header longer than %d bytes", MaxHeader)
		}
		line = append(line, b)
	}
}

// ReadRequest reads and validates a request and its body.
func ReadRequest(r io.Reader) (Request, []byte, error) { return ReadRequestAs(r, "") }

// ReadRequestAs is ReadRequest on a peer that runs version ours: a request of
// another minor version, or without one, is an *IncompatibleError, found before
// the rest of the header is checked or the body read. An empty ours checks nothing.
func ReadRequestAs(r io.Reader, ours string) (Request, []byte, error) {
	var peek func([]byte) error
	if ours != "" {
		peek = func(line []byte) error { return checkVersion(line, ours) }
	}
	var req Request
	body, keys, err := readFrame(r, &req, func() int64 {
		if sh, ok := shapes[req.Op]; ok && req.Size > sh.bodyLimit() {
			return -1 // longer than its op takes: refused before any of it is read
		}
		return req.Size
	}, MaxArchive, peek)
	if err != nil {
		return Request{}, nil, err
	}
	if err := req.Validate(); err != nil {
		return Request{}, nil, err
	}
	if err := req.checkPresent(keys); err != nil {
		return Request{}, nil, err
	}
	return req, body, nil
}

// ReadResponse reads and validates a response and its body.
func ReadResponse(r io.Reader) (Response, []byte, error) {
	var resp Response
	body, _, err := readFrame(r, &resp, func() int64 { return resp.Size }, MaxListBody, nil)
	if err != nil {
		return Response{}, nil, err
	}
	if err := resp.Validate(); err != nil {
		return Response{}, nil, err
	}
	switch {
	case resp.Listing:
		if resp.Jobs, err = decodeJobs(body); err != nil {
			return Response{}, nil, err
		}
	case resp.Transcript != nil:
		if resp.Transcript.Entries, err = decodeEntries(body); err != nil {
			return Response{}, nil, err
		}
		if err := resp.Transcript.checkNotEmpty(); err != nil {
			return Response{}, nil, err
		}
	}
	if resp.Listing || resp.Transcript != nil {
		if err := resp.Validate(); err != nil {
			return Response{}, nil, err
		}
	}
	if resp.Stats != nil {
		if resp.Summaries, err = decodeSummaries(body); err != nil {
			return Response{}, nil, err
		}
		if err := resp.Validate(); err != nil {
			return Response{}, nil, err
		}
	}
	return resp, body, nil
}

// decodeJobs reads the body of a listing: a JSON array of views, read as strictly as a header.
func decodeJobs(body []byte) ([]JobView, error) {
	jobs := []JobView{}
	if _, err := strictKeys(body, reflect.TypeOf(jobs)); err != nil {
		return nil, protocolf("listing: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&jobs); err != nil {
		return nil, protocolf("listing: %v", err)
	}
	return jobs, nil
}

// decodeSummaries reads the body of a stats: a JSON array of summaries, read as strictly as a header.
func decodeSummaries(body []byte) ([]stats.Summary, error) {
	summaries := []stats.Summary{}
	if _, err := strictKeys(body, reflect.TypeOf(summaries)); err != nil {
		return nil, protocolf("stats: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&summaries); err != nil {
		return nil, protocolf("stats: %v", err)
	}
	return summaries, nil
}

// Limits on a summary: far beyond what a real Job reaches, and low enough that
// the sum of what many peers say cannot overflow.
const (
	maxSummaryLaunches = 1_000_000
	maxSummaryGen      = 1_000_000
	maxSummaryActiveNS = int64(100 * 365 * 24 * time.Hour)
)

// ValidSummary refuses a summary whose identity fields a peer could use to
// mislead, whose numbers cannot be a Job's, or whose dates are not in order.
func ValidSummary(s stats.Summary) error {
	switch {
	case !job.ValidID(s.Job) || !job.State(s.State).Valid():
		return protocolf("summary of %q is not valid", s.Job)
	case !harnessPattern.MatchString(s.Harness) || !validRepo(s.Repo):
		return protocolf("summary of %s: harness or repo is not valid", s.Job)
	case s.Moved != (s.State == string(job.Moved)):
		return protocolf("summary of %s: moved does not match its state", s.Job)
	case s.Gen < 0 || s.Gen > maxSummaryGen:
		return protocolf("summary of %s: gen %d", s.Job, s.Gen)
	case s.ActiveNS < 0 || s.ActiveNS > maxSummaryActiveNS:
		return protocolf("summary of %s: active time %d", s.Job, s.ActiveNS)
	case s.Launches < 0 || s.Launches > maxSummaryLaunches || s.Started < 0 || s.Started > s.Launches:
		return protocolf("summary of %s: %d launches, %d started", s.Job, s.Launches, s.Started)
	case s.Last == nil || len(s.Last) > stats.MaxLast || len(s.Last) > s.Launches:
		return protocolf("summary of %s: %d recent launches", s.Job, len(s.Last))
	}
	for _, l := range s.Last {
		switch {
		case l.StartedAt != nil && l.ExitedAt != nil && l.ExitedAt.Before(*l.StartedAt):
			return protocolf("summary of %s: a launch ended before it started", s.Job)
		case l.Signal != "" && !stats.SignalPattern.MatchString(l.Signal):
			return protocolf("summary of %s: %q is not a signal", s.Job, l.Signal)
		}
	}
	return nil
}

// Page is what one stats answers with out of every summary a peer has: the
// valid ones (a summary that could not be sent would make the whole answer be
// refused), the most recent MaxListedJobs of them, and whether there were more.
func Page(all []stats.Summary) (page []stats.Summary, truncated bool) {
	page = make([]stats.Summary, 0, len(all))
	for _, s := range all {
		if s.Last == nil {
			s.Last = []stats.Launch{}
		}
		if ValidSummary(s) == nil {
			page = append(page, s)
		}
	}
	sort.SliceStable(page, func(a, b int) bool {
		if la, lb := page[a].Latest(), page[b].Latest(); !la.Equal(lb) {
			return la.After(lb)
		}
		return page[a].Job < page[b].Job
	})
	if len(page) > MaxListedJobs {
		page, truncated = page[:MaxListedJobs], true
	}
	return page, truncated
}

// WriteRequest validates and writes a request.
func WriteRequest(w io.Writer, req Request, body []byte) error {
	req.Size = int64(len(body))
	if err := req.Validate(); err != nil {
		return err
	}
	return WriteFrame(w, req, body)
}

// WriteResponse writes a response with body. A response with Summaries has them as its body; one with Jobs (non-nil) is
// a listing: its body is the list, and body must be empty.
func WriteResponse(w io.Writer, resp Response, body []byte) error {
	if resp.Stats != nil {
		if len(body) > 0 || resp.Summaries == nil || resp.Stats.Count != len(resp.Summaries) || len(resp.Summaries) > MaxListedJobs {
			return protocolf("stats of %d Jobs with a body of %d bytes", resp.Stats.Count, len(body))
		}
		list, err := json.Marshal(resp.Summaries)
		if err != nil {
			return err
		}
		if len(list) > MaxListBody {
			return protocolf("stats of %d bytes", len(list))
		}
		body = list
	}
	if resp.Jobs != nil {
		if len(body) > 0 || len(resp.Jobs) > MaxListedJobs {
			return protocolf("a listing of %d Jobs with a body of %d bytes", len(resp.Jobs), len(body))
		}
		list, err := json.Marshal(resp.Jobs)
		if err != nil {
			return err
		}
		if len(list) > MaxListBody {
			return protocolf("listing of %d bytes", len(list))
		}
		resp.Listing, body = true, list
	}
	if resp.Transcript != nil {
		if len(body) > 0 {
			return protocolf("a transcript with a body of its own")
		}
		if err := resp.Transcript.checkNotEmpty(); err != nil {
			return err
		}
		entries := resp.Transcript.Entries
		if entries == nil {
			entries = []transcript.Entry{}
		}
		page, err := json.Marshal(entries)
		if err != nil {
			return err
		}
		if len(page) > MaxBody {
			return protocolf("transcript page of %d bytes", len(page))
		}
		body = page
	}
	resp.Size = int64(len(body))
	return WriteFrame(w, resp, body)
}

// Usage is what the owner of a Job says its session spent: by model, when
// Status is UsageOK; with why not when it is UsageNotObservable. A figure the
// harness did not write is absent, never 0.
type Usage struct {
	Status string       `json:"status"`
	Reason string       `json:"reason,omitempty"`
	Models []UsageModel `json:"models,omitempty"`
}

// UsageModel is what a session spent with one model.
type UsageModel struct {
	Model      string `json:"model"`
	Input      *int64 `json:"input,omitempty"`
	Output     *int64 `json:"output,omitempty"`
	CacheRead  *int64 `json:"cache_read,omitempty"`
	CacheWrite *int64 `json:"cache_write,omitempty"`
}

// The statuses of a usage.
const (
	UsageOK            = "ok"
	UsageNotObservable = "not_observable"
)

// Bounds of a usage: a peer's figures and names are printed, never interpreted.
const (
	MaxUsageModels = 16
	maxUsageReason = 256
)

var modelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)

// Validate bounds what a peer says a session spent.
func (u Usage) Validate() error {
	switch {
	case u.Status != UsageOK && u.Status != UsageNotObservable:
		return protocolf("usage status %q", u.Status)
	case u.Status == UsageNotObservable && len(u.Models) > 0:
		return protocolf("a usage that is not observable has figures")
	case len(u.Models) > MaxUsageModels:
		return protocolf("a usage of %d models", len(u.Models))
	case len(u.Reason) > maxUsageReason || !utf8.ValidString(u.Reason):
		return protocolf("usage reason is not valid")
	}
	for _, m := range u.Models {
		if !modelPattern.MatchString(m.Model) {
			return protocolf("%q is not a model name", m.Model)
		}
		for _, n := range []*int64{m.Input, m.Output, m.CacheRead, m.CacheWrite} {
			if n != nil && *n < 0 {
				return protocolf("model %s has a negative figure", m.Model)
			}
		}
	}
	return nil
}

// Quota is what a peer says the quota of its harnesses was when they last wrote
// it: one entry per harness it has.
type Quota struct {
	Harnesses []HarnessQuota `json:"harnesses"`
}

// HarnessQuota is the quota of one harness: windows and when they were observed
// when Status is QuotaOK; why not when it is not.
type HarnessQuota struct {
	Harness string `json:"harness"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	// Source is where the figures come from: the files of the harness.
	Source     string        `json:"source"`
	Windows    []QuotaWindow `json:"windows,omitempty"`
	ObservedAt string        `json:"observed_at,omitempty"`
}

// QuotaWindow is how full one window of a quota is. ResetsAt is RFC 3339; Clamped
// says the file had more than 100 %.
type QuotaWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int     `json:"window_minutes"`
	ResetsAt      string  `json:"resets_at,omitempty"`
	Clamped       bool    `json:"clamped,omitempty"`
}

// The statuses of a quota, and where its figures come from.
const (
	QuotaOK            = "ok"
	QuotaUnknown       = "unknown"
	QuotaUnsupported   = "unsupported"
	QuotaSourceHarness = "harness"
	QuotaSourceAPI     = "api"
)

// Bounds of a quota: a peer's figures and texts are printed, never interpreted.
const (
	MaxQuotaHarnesses = 8
	MaxQuotaWindows   = 4
	maxQuotaReason    = 256
	// maxWindowMinutes is a year.
	maxWindowMinutes = 366 * 24 * 60
)

// Validate bounds what a peer says about its quota.
func (q Quota) Validate() error {
	if len(q.Harnesses) > MaxQuotaHarnesses {
		return protocolf("a quota of %d harnesses", len(q.Harnesses))
	}
	for _, h := range q.Harnesses {
		if err := h.validate(); err != nil {
			return err
		}
	}
	return nil
}

func (h HarnessQuota) validate() error {
	switch {
	case !harnessPattern.MatchString(h.Harness):
		return protocolf("quota: %q is not a harness name", h.Harness)
	case h.Source != QuotaSourceHarness && h.Source != QuotaSourceAPI:
		return protocolf("quota of %s: source %q", h.Harness, h.Source)
	case len(h.Reason) > maxQuotaReason || !utf8.ValidString(h.Reason):
		return protocolf("quota of %s: reason is not valid", h.Harness)
	case len(h.Windows) > MaxQuotaWindows:
		return protocolf("quota of %s: %d windows", h.Harness, len(h.Windows))
	}
	switch h.Status {
	case QuotaOK:
		if len(h.Windows) == 0 || h.ObservedAt == "" {
			return protocolf("quota of %s: ok without windows or observed_at", h.Harness)
		}
	case QuotaUnknown, QuotaUnsupported:
		if len(h.Windows) > 0 || h.Reason == "" {
			return protocolf("quota of %s: %s with windows or without a reason", h.Harness, h.Status)
		}
	default:
		return protocolf("quota of %s: status %q", h.Harness, h.Status)
	}
	if h.ObservedAt != "" {
		if _, err := time.Parse(time.RFC3339, h.ObservedAt); err != nil {
			return protocolf("quota of %s: observed_at is not RFC 3339", h.Harness)
		}
	}
	for _, w := range h.Windows {
		if err := w.validate(h.Harness); err != nil {
			return err
		}
	}
	return nil
}

func (w QuotaWindow) validate(harness string) error {
	// The negated comparison is also false for NaN.
	if !(w.UsedPercent >= 0 && w.UsedPercent <= 100) || w.WindowMinutes <= 0 || w.WindowMinutes > maxWindowMinutes {
		return protocolf("quota of %s: a window with %v %% over %d minutes", harness, w.UsedPercent, w.WindowMinutes)
	}
	if w.ResetsAt != "" {
		if _, err := time.Parse(time.RFC3339, w.ResetsAt); err != nil {
			return protocolf("quota of %s: resets_at is not RFC 3339", harness)
		}
	}
	return nil
}
