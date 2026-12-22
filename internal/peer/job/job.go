// Package job is the local model of a Job on one peer: its record, its
// identifiers, its state machine and the store that keeps it on disk.
package job

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// State is where a Job is in its life on this peer.
type State string

// The states of a Job, exactly as the p2p-peers spec lists them.
const (
	Running   State = "running"
	Waiting   State = "waiting"   // waiting for a person
	Stopping  State = "stopping"  // being stopped; a process may remain
	Stopped   State = "stopped"   //
	Done      State = "done"      //
	Failed    State = "failed"    //
	Lost      State = "lost"      // no process and no exit record, e.g. after a reboot
	Moving    State = "moving"    // transfer in progress or unconfirmed
	Finishing State = "finishing" // a `pull --finish` in progress
	Moved     State = "moved"     // lives on another peer
)

// Valid reports whether s is one of the spec's states.
func (s State) Valid() bool {
	_, ok := transitions[s]
	return ok
}

// Job is the record kept in jobs/<id>/job.json.
type Job struct {
	ID        string `json:"id"`
	Repo      string `json:"repo"` // normalized host/owner/repo
	Branch    string `json:"branch"`
	Harness   string `json:"harness"`
	SessionID string `json:"session_id,omitempty"`
	Gen       int    `json:"gen"`
	Peer      string `json:"peer"`
	State     State  `json:"state"`
	CreatedBy string `json:"created_by"`
	// CreatedAt is when the Job was created, on the peer where it was (RFC 3339
	// in UTC); empty in a Job recorded before 0.8.
	CreatedAt string  `json:"created_at,omitempty"`
	History   []Entry `json:"history,omitempty"`
	// BaseCommit is the commit the Job started from, kept whole across moves;
	// a Job recorded before 0.8 has none.
	BaseCommit string `json:"base_commit,omitempty"`
	// LastEval is the last eval of the Job that ended on this peer.
	LastEval *EvalNote `json:"last_eval,omitempty"`
	// ForkedFrom is the Job this one is a fork of; it started from a snapshot
	// of that Job's work, its BaseCommit.
	ForkedFrom string `json:"forked_from,omitempty"`

	// Imported is the conversation a move brought, as it was when it arrived: what
	// the transcript holds up to Bytes was written on another peer, under another
	// account.
	Imported *Imported `json:"imported,omitempty"`

	// StoppingFrom is the state the Job was in when the Stop that is under way
	// began, so that a retry of it knows what it was cutting short.
	StoppingFrom State `json:"stopping_from,omitempty"`

	// ArrivedBy is the transfer that brought the Job to this peer at its current
	// generation; empty for a Job that was created here.
	ArrivedBy string `json:"arrived_by,omitempty"`

	Launch  *Launch   `json:"launch,omitempty"`   // the current launch
	Move    *Move     `json:"move,omitempty"`     // set while Moving
	Finish  *Finish   `json:"finish,omitempty"`   // set while Finishing
	MovedTo *Location `json:"moved_to,omitempty"` // set when Moved
}

// lowerPeerNames puts the peer names of a record written before they were
// lowercase in the form they are compared and shown in.
func (j *Job) lowerPeerNames() {
	j.Peer = strings.ToLower(j.Peer)
	for i := range j.History {
		j.History[i].Peer = strings.ToLower(j.History[i].Peer)
	}
	if j.Move != nil {
		j.Move.To = strings.ToLower(j.Move.To)
	}
	if j.MovedTo != nil {
		j.MovedTo.Peer = strings.ToLower(j.MovedTo.Peer)
	}
}

// Imported is the transcript a session was imported as: its id and its length.
type Imported struct {
	SessionID string `json:"session_id"`
	Bytes     int64  `json:"bytes"`
}

// Entry is one ownership step of the Job.
type Entry struct {
	Gen    int    `json:"gen"`
	Peer   string `json:"peer"`
	Commit string `json:"commit,omitempty"`
	At     string `json:"at,omitempty"` // when Peer got it, RFC 3339 in UTC
}

// Now is the time as a Job records it: RFC 3339 in UTC, to the second.
func Now() string { return time.Now().UTC().Format(time.RFC3339) }

// Move is the reservation a source peer writes before transferring the Job.
type Move struct {
	To       string `json:"to"`
	Gen      int    `json:"gen"`
	Transfer string `json:"transfer"`
	Commit   string `json:"commit"`
}

// Finish is the reservation written by `pull --finish`.
type Finish struct {
	ID     string `json:"finish"`
	Commit string `json:"commit"`
}

// Location says where a moved Job lives now.
type Location struct {
	Peer string `json:"peer"`
	Gen  int    `json:"gen"`
}

// ErrInvalidTransition is what a change of state the spec does not allow wraps.
var ErrInvalidTransition = errors.New("not allowed in that state")

// Transition changes the state of j, refusing the changes the spec does not allow.
func (j *Job) Transition(to State) error {
	if !CanTransition(j.State, to) {
		return fmt.Errorf("job %s is %s, it cannot become %s: %w", j.ID, j.State, to, ErrInvalidTransition)
	}
	j.State = to
	return nil
}

// GenDir is the worktree directory name of a generation.
func GenDir(gen int) string { return fmt.Sprintf("g%d", gen) }

// StaleError is an order for a generation the Job is not in, or for a Job that
// has moved away.
type StaleError struct {
	ID         string
	Want, Have int
	State      State
}

func (e *StaleError) Error() string {
	return fmt.Sprintf("job %s is at generation %d (%s), not %d", e.ID, e.Have, e.State, e.Want)
}

// ExpectGen refuses the Job unless it is in generation gen and has not moved:
// what every order to a remote Job checks, under the Job's lock. Zero expects nothing.
func (j Job) ExpectGen(gen int) error {
	if gen == 0 || (j.Gen == gen && j.State != Moved) {
		return nil
	}
	return &StaleError{ID: j.ID, Want: gen, Have: j.Gen, State: j.State}
}

// OwnedGen says whether this peer, named peer, held the Job at generation gen:
// it is there now, or its history says it was.
func (j Job) OwnedGen(peer string, gen int) bool {
	for _, e := range j.History {
		if e.Gen == gen && strings.EqualFold(e.Peer, peer) {
			return true
		}
	}
	return false
}

// EvalNote is what a Job keeps of an eval: which, how it went, over which
// commit and when it ended.
type EvalNote struct {
	ID     string    `json:"id"`
	Status string    `json:"status"`
	Commit string    `json:"commit"`
	At     time.Time `json:"at"`
}
