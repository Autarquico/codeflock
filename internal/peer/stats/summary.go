// Package stats is what a peer remembers of how its Jobs went: the summary of a
// Job, read from its record and its launches or from history.jsonl once the Job
// was cleaned, and the arithmetic that turns the summaries of every peer into
// the figures of `cflk stats`.
package stats

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/worker/execwrap"
)

// MaxLast is how many launches a summary lists: the most recent ones, only to be
// shown. The figures come from ActiveNS and the counters, so cutting Last
// changes none of them.
const MaxLast = 16

// SignalPattern is what the signal of an exit looks like (execwrap names them SIG...).
var SignalPattern = regexp.MustCompile(`^SIG[A-Z0-9]{1,16}$`)

// Launch is what one launch left of its run on this peer. A launch that never
// started has no StartedAt; one that has not ended (the current one, or one a
// reboot cut) has no ExitedAt; a nil ExitCode with a Signal is an exit by signal.
type Launch struct {
	StartedAt *time.Time `json:"started_at,omitempty"`
	ExitedAt  *time.Time `json:"exited_at,omitempty"`
	ExitCode  *int       `json:"exit_code,omitempty"`
	Signal    string     `json:"signal,omitempty"`
}

// Summary is a Job as one peer saw it, the same in the op and in history.jsonl.
// CreatedAt is nil for a Job whose record does not say when it was created (before
// 0.6): its date is then approximate, the start of its first launch.
type Summary struct {
	Job     string `json:"job"`
	Repo    string `json:"repo"`
	Harness string `json:"harness"`
	State   string `json:"state"`
	Gen     int    `json:"gen"`
	// Moved says the Job lives on another peer: this record adds the launches that
	// ran here, and its state does not count.
	Moved     bool       `json:"moved"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	CleanedAt *time.Time `json:"cleaned_at,omitempty"`
	// ActiveNS is the sum of exited_at - started_at of the launches of this peer
	// that have both marks; Launches counts every launch, Started those with a
	// started.json.
	ActiveNS int64    `json:"active_ns"`
	Launches int      `json:"launches"`
	Started  int      `json:"started"`
	Last     []Launch `json:"last"`
}

// Latest is the most recent moment the summary knows of, or the zero time.
func (s Summary) Latest() time.Time {
	var latest time.Time
	for _, t := range s.times() {
		if t.After(latest) {
			latest = t
		}
	}
	return latest
}

func (s Summary) times() []time.Time {
	var out []time.Time
	for _, t := range []*time.Time{s.CreatedAt} {
		if t != nil {
			out = append(out, *t)
		}
	}
	for _, l := range s.Last {
		for _, t := range []*time.Time{l.StartedAt, l.ExitedAt} {
			if t != nil {
				out = append(out, *t)
			}
		}
	}
	return out
}

// Within says whether the Job has its date, or a launch, at or after since. A
// Job with no date at all is within no window: nothing says when it was.
func (s Summary) Within(since time.Time) bool {
	if since.IsZero() {
		return true
	}
	for _, t := range s.times() {
		if !t.Before(since) {
			return true
		}
	}
	return false
}

// Summarize reads the launches of the Job from its directory in the store. A
// file that is missing or corrupt is a mark the launch does not have.
func Summarize(store *job.Store, j job.Job) Summary {
	s := Summary{
		Job: j.ID, Repo: j.Repo, Harness: j.Harness, State: string(j.State), Gen: j.Gen,
		Moved: j.State == job.Moved, Last: []Launch{},
	}
	if created, err := time.Parse(time.RFC3339, j.CreatedAt); err == nil {
		s.CreatedAt = &created
	}
	launches := observe(store, j.ID)
	s.Launches = len(launches)
	for _, l := range launches {
		if l.StartedAt != nil {
			s.Started++
			if l.ExitedAt != nil {
				s.ActiveNS += l.ExitedAt.Sub(*l.StartedAt).Nanoseconds()
			}
		}
	}
	s.Last = append(s.Last, launches[max(0, len(launches)-MaxLast):]...)
	return s
}

type observed struct {
	id  string
	key *time.Time
	Launch
}

// observe lists the launches of a Job oldest first. Their order is the first
// mark each has (the harness started, else the wrapper did, else it ended); one
// that has none is a launch that is only beginning, and goes last.
func observe(store *job.Store, id string) []Launch {
	entries, err := os.ReadDir(filepath.Join(store.Dir(id), "launches"))
	if err != nil {
		return nil
	}
	var all []observed
	for _, e := range entries {
		if !job.ValidLaunchID(e.Name()) {
			continue
		}
		dir := store.LaunchDir(id, e.Name())
		o := observed{id: e.Name()}
		var started execwrap.Started
		if ok, err := execwrap.Read(dir, execwrap.StartedFile, &started); err == nil && ok {
			o.StartedAt = &started.StartedAt
		}
		var exit execwrap.Exit
		if ok, err := execwrap.Read(dir, execwrap.ExitFile, &exit); err == nil && ok {
			o.ExitedAt, o.ExitCode = &exit.ExitedAt, exit.ExitCode
			if SignalPattern.MatchString(exit.Signal) {
				o.Signal = exit.Signal
			}
		}
		if o.StartedAt != nil && o.ExitedAt != nil && o.ExitedAt.Before(*o.StartedAt) {
			o.ExitedAt = nil // a clock that went back: the end is not one
		}
		var wrapper execwrap.Wrapper
		wrapped, err := execwrap.Read(dir, execwrap.WrapperFile, &wrapper)
		switch {
		case o.StartedAt != nil:
			o.key = o.StartedAt
		case err == nil && wrapped:
			o.key = &wrapper.StartedAt
		case o.ExitedAt != nil:
			o.key = o.ExitedAt
		}
		all = append(all, o)
	}
	sort.SliceStable(all, func(a, b int) bool {
		x, y := all[a], all[b]
		switch {
		case x.key == nil || y.key == nil:
			return x.key != nil && y.key == nil
		case !x.key.Equal(*y.key):
			return x.key.Before(*y.key)
		}
		return cmp.Less(x.id, y.id)
	})
	out := make([]Launch, len(all))
	for i, o := range all {
		out[i] = o.Launch
	}
	return out
}

// Collect is what this peer answers a stats with: the summary of every Job in
// jobs/ and of every Job cleaned (history.jsonl) that is within since. A Job in
// both is the one in jobs/: its directory is the whole of it.
func Collect(store *job.Store, since time.Time) ([]Summary, error) {
	jobs, err := store.List()
	if err != nil {
		return nil, err
	}
	history, err := OpenHistory(store.Root()).Read()
	if err != nil {
		return nil, err
	}
	var out []Summary
	live := make(map[string]bool, len(jobs))
	for _, j := range jobs {
		live[j.ID] = true
		if s := Summarize(store, j); s.Within(since) {
			out = append(out, s)
		}
	}
	for _, s := range history {
		if !live[s.Job] && s.Within(since) {
			out = append(out, s)
		}
	}
	return out, nil
}

var errNotRegular = errors.New("stats: history.jsonl is not a regular file")
