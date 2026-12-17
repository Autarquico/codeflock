package stats_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/stats"
	"github.com/Autarquico/codeflock/internal/worker/execwrap"
)

var t0 = time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)

// launch is the files one launch left: a mark that is nil is a file that is not there.
type launch struct {
	id      string
	started *time.Time
	exited  *time.Time
	code    *int
	signal  string
}

func at(d time.Duration) *time.Time { t := t0.Add(d); return &t }
func code(n int) *int               { return &n }

func lid(i int) string { return fmt.Sprintf("aaaaaa%c%c", 'a'+i/26, 'a'+i%26) }

func newStore(t *testing.T) *job.Store {
	t.Helper()
	return job.NewStore(t.TempDir())
}

func addJob(t *testing.T, s *job.Store, state job.State, launches ...launch) job.Job {
	t.Helper()
	j, err := s.Create(job.Job{Repo: "example.com/o/r", Harness: "claude", Gen: 1, Peer: "laptop", State: state})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range launches {
		dir := s.LaunchDir(j.ID, l.id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if l.started != nil {
			must(t, execwrap.Write(dir, execwrap.StartedFile, execwrap.Started{StartedAt: *l.started}))
		}
		if l.exited != nil {
			must(t, execwrap.Write(dir, execwrap.ExitFile, execwrap.Exit{ExitCode: l.code, Signal: l.signal, ExitedAt: *l.exited, Cause: execwrap.CauseExit}))
		}
	}
	return j
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestOnlyALaunchWithBothMarksAddsDurationAndTheOthersAreCountedApart(t *testing.T) {
	s := newStore(t)
	j := addJob(t, s, job.Running,
		launch{id: "aaaaaaaa", exited: at(time.Minute)}, // the agent did not start
		launch{id: "bbbbbbbb", started: at(2 * time.Minute), exited: at(2*time.Minute + 30*time.Second), signal: "SIGKILL"},
		launch{id: "cccccccc", started: at(10 * time.Minute)}, // the current one
	)
	got := stats.Summarize(s, j)
	if got.Launches != 3 || got.Started != 2 || got.ActiveNS != int64(30*time.Second) {
		t.Fatalf("launches %d, started %d, active %v", got.Launches, got.Started, time.Duration(got.ActiveNS))
	}
	if len(got.Last) != 3 || got.Last[0].StartedAt != nil || got.Last[1].Signal != "SIGKILL" || got.Last[1].ExitCode != nil || got.Last[2].ExitedAt != nil {
		t.Fatalf("last = %+v", got.Last)
	}
	if got.CreatedAt != nil || got.Moved || got.State != "running" {
		t.Errorf("summary = %+v", got)
	}
}

func TestLastKeepsTheSixteenLatestAndTheFiguresDoNotChange(t *testing.T) {
	s := newStore(t)
	var ls []launch
	for i := range 20 {
		ls = append(ls, launch{id: lid(i), started: at(time.Duration(i) * time.Hour), exited: at(time.Duration(i)*time.Hour + time.Minute), code: code(0)})
	}
	got := stats.Summarize(s, addJob(t, s, job.Done, ls...))
	if len(got.Last) != stats.MaxLast || got.Launches != 20 || got.Started != 20 || got.ActiveNS != int64(20*time.Minute) {
		t.Fatalf("last %d, launches %d, active %v", len(got.Last), got.Launches, time.Duration(got.ActiveNS))
	}
	if !got.Last[0].StartedAt.Equal(*at(4 * time.Hour)) {
		t.Errorf("the oldest kept starts at %v", got.Last[0].StartedAt)
	}
}

func TestAnEndBeforeTheStartIsNoEnd(t *testing.T) {
	s := newStore(t)
	got := stats.Summarize(s, addJob(t, s, job.Stopped, launch{id: "aaaaaaaa", started: at(time.Hour), exited: at(time.Minute), code: code(0)}))
	if got.ActiveNS != 0 || got.Last[0].ExitedAt != nil {
		t.Errorf("summary = %+v", got)
	}
}

func TestACorruptLaunchFileIsAMarkTheLaunchDoesNotHave(t *testing.T) {
	s := newStore(t)
	j := addJob(t, s, job.Done, launch{id: "aaaaaaaa", started: at(0), exited: at(time.Minute), code: code(0)})
	must(t, os.WriteFile(filepath.Join(s.LaunchDir(j.ID, "aaaaaaaa"), execwrap.ExitFile), []byte("{"), 0o600))
	got := stats.Summarize(s, j)
	if got.Launches != 1 || got.Started != 1 || got.ActiveNS != 0 {
		t.Errorf("summary = %+v", got)
	}
}

func TestAJobWithNoLaunchesHasNoneAndAMovedOneSaysSo(t *testing.T) {
	s := newStore(t)
	got := stats.Summarize(s, addJob(t, s, job.Moved))
	if got.Launches != 0 || len(got.Last) != 0 || !got.Moved || got.Last == nil {
		t.Errorf("summary = %+v", got)
	}
}

// The body of a stats is read strictly: a key the previous build does not know
// would make it refuse the whole answer of this one.
func TestASummaryOfAMovedJobCarriesNoPointer(t *testing.T) {
	s := newStore(t)
	j := addJob(t, s, job.Moved)
	j.MovedTo = &job.Location{Peer: "c", Gen: 2}
	body, err := json.Marshal(stats.Summarize(s, j))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "moved_to") {
		t.Errorf("summary = %s", body)
	}
}

func TestCollectTakesJobsAndHistoryWithinSinceAndTheLiveRecordWins(t *testing.T) {
	s := newStore(t)
	recent := addJob(t, s, job.Done, launch{id: "aaaaaaaa", started: at(100 * time.Hour), exited: at(101 * time.Hour), code: code(0)})
	old := addJob(t, s, job.Done, launch{id: "aaaaaaaa", started: at(0), exited: at(time.Hour), code: code(0)})
	undated := addJob(t, s, job.Stopped)
	h := stats.OpenHistory(s.Root())
	cleaned := func(id string, started time.Duration) stats.Summary {
		return stats.Summary{Job: id, Repo: "example.com/o/r", Harness: "codex", State: "done", Gen: 1, Last: []stats.Launch{{StartedAt: at(started)}}, Launches: 1, Started: 1}
	}
	must(t, h.Append(cleaned("job-cleanedrec", 100*time.Hour)))
	must(t, h.Append(cleaned("job-cleanedold", 0)))
	must(t, h.Append(cleaned(recent.ID, 100*time.Hour))) // still in jobs/: the directory is the whole of it

	ids := func(since time.Time) []string {
		all, err := stats.Collect(s, since)
		must(t, err)
		var out []string
		for _, x := range all {
			out = append(out, x.Job)
		}
		return out
	}
	if got := ids(time.Time{}); len(got) != 5 {
		t.Errorf("without since: %v", got)
	}
	got := ids(t0.Add(50 * time.Hour))
	if len(got) != 2 || !contains(got, recent.ID) || !contains(got, "job-cleanedrec") || contains(got, old.ID) || contains(got, undated.ID) {
		t.Errorf("since: %v", got)
	}
	all, _ := stats.Collect(s, time.Time{})
	for _, x := range all {
		if x.Job == recent.ID && x.Harness != "claude" {
			t.Errorf("the history line won over the Job in jobs/: %+v", x)
		}
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func sample(id string) stats.Summary {
	return stats.Summary{Job: id, Repo: "example.com/o/r", Harness: "claude", State: "done", Gen: 1, Last: []stats.Launch{}}
}

func TestHistoryAppendsPrivateLinesAndTheLastOfAJobCounts(t *testing.T) {
	root := t.TempDir()
	h := stats.OpenHistory(root)
	a, b := sample("job-aaaaaaaaaa"), sample("job-bbbbbbbbbb")
	must(t, h.Append(a))
	must(t, h.Append(b))
	a.Launches = 7
	must(t, h.Append(a)) // a clean that failed halfway and was repeated
	info, err := os.Stat(h.Path())
	must(t, err)
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode().Perm())
	}
	raw, _ := os.ReadFile(h.Path())
	if lines := strings.Count(string(raw), "\n"); lines != 3 {
		t.Errorf("%d lines, want 3", lines)
	}
	got, err := h.Read()
	must(t, err)
	if len(got) != 2 || got[0].Job != a.Job || got[0].Launches != 7 {
		t.Errorf("read = %+v", got)
	}
}

func TestHistoryTightensTheMode(t *testing.T) {
	root := t.TempDir()
	h := stats.OpenHistory(root)
	must(t, os.WriteFile(h.Path(), nil, 0o644)) //nolint:gosec // the point of the test
	must(t, h.Append(sample("job-aaaaaaaaaa")))
	if info, _ := os.Stat(h.Path()); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode().Perm())
	}
}

func TestACorruptLineATooLongOneAndATornLastOneAreSkippedNotFatal(t *testing.T) {
	h := stats.OpenHistory(t.TempDir())
	must(t, h.Append(sample("job-aaaaaaaaaa")))
	f, err := os.OpenFile(h.Path(), os.O_APPEND|os.O_WRONLY, 0o600)
	must(t, err)
	_, err = f.WriteString("{not json}\n" + strings.Repeat("x", 3*stats.MaxLine) + "\n" + `{"job":"job-cccccccccc","repo":"a","last":[` /* torn */)
	must(t, err)
	must(t, f.Close())
	got, err := h.Read()
	must(t, err)
	if len(got) != 1 || got[0].Job != "job-aaaaaaaaaa" {
		t.Fatalf("read = %+v", got)
	}
	// The next append starts on a line of its own, and both are read.
	must(t, h.Append(sample("job-bbbbbbbbbb")))
	got, err = h.Read()
	must(t, err)
	if len(got) != 2 || got[1].Job != "job-bbbbbbbbbb" {
		t.Errorf("after the torn line: %+v", got)
	}
}

func TestALineNeverExceedsItsBoundAndLosesTheOldestLaunchesFirst(t *testing.T) {
	h := stats.OpenHistory(t.TempDir())
	s := sample("job-aaaaaaaaaa")
	s.Repo = "example.com/" + strings.Repeat("o", 480) + "/" + strings.Repeat("r", 20)
	for i := range stats.MaxLast {
		s.Last = append(s.Last, stats.Launch{StartedAt: at(time.Duration(i) * time.Hour), ExitedAt: at(time.Duration(i)*time.Hour + time.Minute), ExitCode: code(1), Signal: "SIGKILL"})
	}
	s.Launches, s.Started, s.ActiveNS = 16, 16, int64(16*time.Minute)
	must(t, h.Append(s))
	raw, _ := os.ReadFile(h.Path())
	if len(raw) > stats.MaxLine {
		t.Fatalf("a line of %d bytes", len(raw))
	}
	got, _ := h.Read()
	if len(got) != 1 || got[0].Launches != 16 || got[0].ActiveNS != s.ActiveNS {
		t.Errorf("the figures changed: %+v", got)
	}
}

func TestAppendFailsAndSaysSoWhenTheFileCannotBeWritten(t *testing.T) {
	h := stats.OpenHistory(t.TempDir())
	must(t, os.Mkdir(h.Path(), 0o700))
	if err := h.Append(sample("job-aaaaaaaaaa")); err == nil {
		t.Fatal("nothing was written and nothing was said")
	}
}

func TestConcurrentAppendsLeaveWholeLines(t *testing.T) {
	h := stats.OpenHistory(t.TempDir())
	const writers = 40
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			s := sample(fmt.Sprintf("job-%010d", i))
			s.Repo = "example.com/o/" + strings.Repeat("r", 400)
			must(t, h.Append(s))
		})
	}
	wg.Wait()
	raw, _ := os.ReadFile(h.Path())
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != writers {
		t.Fatalf("%d lines, want %d", len(lines), writers)
	}
	got, err := h.Read()
	must(t, err)
	if len(got) != writers {
		t.Errorf("%d readable lines, want %d", len(got), writers)
	}
}

// A Job of 0.6 or later says when it was created: its date is not approximate.
func TestAJobThatSaysWhenItWasCreatedIsDatedByIt(t *testing.T) {
	s := newStore(t)
	j := addJob(t, s, job.Done, launch{id: "aaaaaaaa", started: at(time.Hour), exited: at(2 * time.Hour), code: code(0)})
	j.CreatedAt = "2026-12-01T10:00:00Z"
	got := stats.Summarize(s, j)
	if got.CreatedAt == nil || got.CreatedAt.Format(time.RFC3339) != j.CreatedAt {
		t.Errorf("created at %v", got.CreatedAt)
	}
}
