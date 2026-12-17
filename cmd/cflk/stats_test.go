//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/stats"
	"github.com/Autarquico/codeflock/internal/peer/wire"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
	"github.com/Autarquico/codeflock/internal/worker/execwrap"
)

var statsEpoch = time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)

// ran is one launch a seeded Job has on disk: a nil mark is a file that is not there.
type ran struct {
	id             string
	start, end     time.Duration // from statsEpoch
	started, ended bool
	signal         string
}

func ranFor(id string, start, length time.Duration) ran {
	return ran{id: id, start: start, end: start + length, started: true, ended: true}
}

// seed writes a Job and its launches in the store of a peer, as a run that happened would have left them.
func (n *moveNet) seed(t *testing.T, peerName string, id string, state job.State, gen int, repo string, launches ...ran) {
	t.Helper()
	p, err := n.peers[peerName].open()
	if err != nil {
		t.Fatal(err)
	}
	rec := job.Job{Repo: repo, Harness: claude.ID, Gen: gen, Peer: peerName, State: state, CreatedBy: "laptop"}
	if len(launches) > 0 {
		rec.Launch = &job.Launch{ID: launches[len(launches)-1].id}
	}
	if _, err := p.store.CreateAs(id, rec); err != nil {
		t.Fatal(err)
	}
	for _, l := range launches {
		dir := p.store.LaunchDir(id, l.id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if l.started {
			must(t, execwrap.Write(dir, execwrap.StartedFile, execwrap.Started{StartedAt: statsEpoch.Add(l.start)}))
		}
		if l.ended {
			zero := 0
			exit := execwrap.Exit{ExitedAt: statsEpoch.Add(l.end), Cause: execwrap.CauseExit, Signal: l.signal}
			if l.signal == "" {
				exit.ExitCode = &zero
			}
			must(t, execwrap.Write(dir, execwrap.ExitFile, exit))
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func statsID(i int) string {
	const digits = "abcdefghijklmnopqrstuvwxyz234567"
	id := []byte("job-aaaaaaaaaa")
	for pos := len(id) - 1; i > 0; pos, i = pos-1, i/len(digits) {
		id[pos] = digits[i%len(digits)]
	}
	return string(id)
}

const statsRepo = "example.com/o/r"

func statsNet(t *testing.T, names ...string) *moveNet {
	t.Helper()
	return newMoveNet(t, []fakeharness.Step{neverEnds}, names...)
}

// peersOnly is the fleet of a peer as discovery gives it: the others, not itself.
func (n *moveNet) peersOnly(on string) *fleet {
	f := n.fleet(on)
	all := f.discover
	f.discover = func(ctx context.Context) (discovery.Result, error) {
		res, err := all(ctx)
		res.Peers = slices.DeleteFunc(slices.Clone(res.Peers), func(p discovery.Peer) bool { return p.Name == on })
		return res, err
	}
	return f
}

func (n *moveNet) stats(t *testing.T, on string, by string, since time.Time) cli.StatsReport {
	t.Helper()
	r, err := n.peersOnly(on).Stats(t.Context(), cli.StatsRequest{By: by, Since: since})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func groupOf(t *testing.T, r cli.StatsReport, key string) cli.StatsGroup {
	t.Helper()
	for _, g := range r.Groups {
		if g.Key == key {
			return g
		}
	}
	t.Fatalf("no group %q among %+v", key, r.Groups)
	return cli.StatsGroup{}
}

// Scenario: Tasa de éxito.
func TestSuccessIsSixOfEightAndTheStoppedJobsCountAsJobsOnly(t *testing.T) {
	n := statsNet(t, "laptop")
	i := 0
	add := func(state job.State, count int) {
		for range count {
			i++
			n.seed(t, "laptop", statsID(i), state, 1, statsRepo, ranFor("aaaaaaaa", 0, time.Hour))
		}
	}
	add(job.Done, 6) // two of them ended by `pull --finish`: they are done all the same
	add(job.Failed, 2)
	add(job.Stopped, 3)
	g := groupOf(t, n.stats(t, "laptop", stats.ByHarness, time.Time{}), claude.ID)
	if g.Jobs != 11 || g.Finished != 8 || g.Success == nil || *g.Success != 0.75 || g.States["stopped"] != 3 {
		t.Errorf("group = %+v", g)
	}
}

// Scenario: Lanzamientos incompletos.
func TestALaunchThatDidNotStartAndOneStillOpenAddNoTimeAndAreNamed(t *testing.T) {
	n := statsNet(t, "laptop")
	n.seed(t, "laptop", statsID(1), job.Running, 1, statsRepo,
		ran{id: "aaaaaaaa", end: time.Minute, ended: true}, // the agent did not start
		ran{id: "bbbbbbbb", start: 2 * time.Minute, end: 2*time.Minute + 40*time.Second, started: true, ended: true, signal: "SIGKILL"},
		ran{id: "cccccccc", start: time.Hour, started: true}, // the current one
	)
	var out bytes.Buffer
	opts := cli.Options{Jobs: n.peersOnly("laptop")}
	if code := cli.RunContextWith(t.Context(), opts, []string{"stats", "--json"}, strings.NewReader(""), &out, io.Discard); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	var report cli.StatsReport
	must(t, json.Unmarshal(out.Bytes(), &report))
	g := groupOf(t, report, "all")
	if g.Launches != 3 || g.NotStarted != 1 || g.Running != 1 || g.Unfinished != 0 || g.ActiveP50NS != int64(40*time.Second) {
		t.Errorf("group = %+v", g)
	}
}

// Scenario: Muestra pequeña.
func TestARepoWithThreeFinishedJobsIsASmallSampleWithNoPercentage(t *testing.T) {
	n := statsNet(t, "laptop")
	for i := 1; i <= 3; i++ {
		n.seed(t, "laptop", statsID(i), job.Done, 1, "example.com/o/small", ranFor("aaaaaaaa", 0, time.Minute))
	}
	for i := 4; i <= 9; i++ {
		n.seed(t, "laptop", statsID(i), job.Done, 1, statsRepo, ranFor("aaaaaaaa", 0, time.Minute))
	}
	r := n.stats(t, "laptop", stats.ByRepo, time.Time{})
	if g := groupOf(t, r, "example.com/o/small"); !g.SmallSample || g.Success != nil || g.Finished != 3 {
		t.Errorf("small = %+v", g)
	}
	if g := groupOf(t, r, statsRepo); g.SmallSample || g.Success == nil {
		t.Errorf("big = %+v", g)
	}
}

func historyLines(t *testing.T, n *moveNet, peerName string) []string {
	t.Helper()
	raw, err := os.ReadFile(stats.OpenHistory(n.peers[peerName].store().Root()).Path())
	if os.IsNotExist(err) {
		return nil
	}
	must(t, err)
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// Scenario: Lo limpiado se cuenta.
func TestACleanedJobIsInTheHistoryAndStillCounts(t *testing.T) {
	n := statsNet(t, "laptop")
	id := statsID(1)
	n.seed(t, "laptop", id, job.Done, 1, statsRepo, ranFor("aaaaaaaa", 0, time.Minute), ranFor("bbbbbbbb", time.Hour, 2*time.Minute))
	before := n.stats(t, "laptop", stats.ByNone, time.Time{})

	if _, err := n.fleet("laptop").Clean(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(n.peers["laptop"].store().Dir(id)); !os.IsNotExist(err) {
		t.Fatalf("the Job is still in jobs/: %v", err)
	}
	lines := historyLines(t, n, "laptop")
	if len(lines) != 1 || !strings.Contains(lines[0], id) {
		t.Fatalf("history = %q", lines)
	}
	if info, _ := os.Stat(stats.OpenHistory(n.peers["laptop"].store().Root()).Path()); info.Mode().Perm() != 0o600 {
		t.Errorf("history mode %v", info.Mode().Perm())
	}
	after := n.stats(t, "laptop", stats.ByNone, time.Time{})
	g := groupOf(t, after, "all")
	if g.Jobs != 1 || g.Launches != 2 || g.ActiveP50NS != int64(3*time.Minute) || g.Success != nil || g.States["done"] != 1 {
		t.Errorf("after the clean: %+v (before %+v)", g, groupOf(t, before, "all"))
	}
}

func TestACleanOfAMovedJobKeepsItsRecordAndWritesNoHistory(t *testing.T) {
	n := statsNet(t, "laptop")
	n.seed(t, "laptop", statsID(1), job.Moved, 2, statsRepo, ranFor("aaaaaaaa", 0, time.Minute))
	if _, err := n.fleet("laptop").Clean(t.Context(), statsID(1), false); err != nil {
		t.Fatal(err)
	}
	if lines := historyLines(t, n, "laptop"); lines != nil {
		t.Errorf("history = %q", lines)
	}
	if _, err := n.peers["laptop"].store().Get(statsID(1)); err != nil {
		t.Errorf("the record of the move is gone: %v", err)
	}
}

// Scenario: Clean repetido.
func TestACleanRepeatedAfterItFailedHalfwayLeavesTwoLinesAndCountsOnce(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes what a mode forbids")
	}
	n := statsNet(t, "laptop")
	id := statsID(1)
	n.seed(t, "laptop", id, job.Done, 1, statsRepo, ranFor("aaaaaaaa", 0, time.Minute))
	store := n.peers["laptop"].store()
	locked := filepath.Join(store.WorktreeDir(id, 1), "sub")
	must(t, os.MkdirAll(locked, 0o700))
	must(t, os.WriteFile(filepath.Join(locked, "f"), []byte("x"), 0o600))
	must(t, os.Chmod(locked, 0o500))                  //nolint:gosec // a directory that cannot be emptied
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) //nolint:gosec // undo, so the test directory can go

	if _, err := n.fleet("laptop").Clean(t.Context(), id, true); err == nil {
		t.Fatal("the clean that had to fail succeeded")
	}
	if lines := historyLines(t, n, "laptop"); len(lines) != 1 {
		t.Fatalf("history after the failure = %q", lines)
	}
	must(t, os.Chmod(locked, 0o700)) //nolint:gosec // undo
	if _, err := n.fleet("laptop").Clean(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	if lines := historyLines(t, n, "laptop"); len(lines) != 2 {
		t.Fatalf("history after the repeat = %q", lines)
	}
	if g := groupOf(t, n.stats(t, "laptop", stats.ByNone, time.Time{}), "all"); g.Jobs != 1 || g.Launches != 1 {
		t.Errorf("group = %+v", g)
	}
}

// Scenario: Sin escritura no se borra.
func TestACleanThatCannotWriteTheHistoryFailsAndDeletesNothing(t *testing.T) {
	n := statsNet(t, "laptop")
	id := statsID(1)
	n.seed(t, "laptop", id, job.Done, 1, statsRepo, ranFor("aaaaaaaa", 0, time.Minute))
	store := n.peers["laptop"].store()
	wt := store.WorktreeDir(id, 1)
	must(t, os.MkdirAll(wt, 0o700))
	must(t, os.Mkdir(stats.OpenHistory(store.Root()).Path(), 0o700)) // a file that cannot be written

	_, err := n.fleet("laptop").Clean(t.Context(), id, true)
	if err == nil || !strings.Contains(err.Error(), "history") {
		t.Fatalf("err = %v", err)
	}
	if got, err := store.Get(id); err != nil || got.State != job.Done {
		t.Errorf("the record: %+v %v", got, err)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("the worktree was deleted: %v", err)
	}
}

// Scenario: Dos cleans a la vez.
func TestTwoCleansAtOnceLeaveTwoWholeLines(t *testing.T) {
	n := statsNet(t, "laptop")
	ids := []string{statsID(1), statsID(2)}
	for _, id := range ids {
		n.seed(t, "laptop", id, job.Done, 1, "example.com/"+strings.Repeat("o", 300)+"/r", ranFor("aaaaaaaa", 0, time.Minute))
	}
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() {
			if _, err := n.fleet("laptop").Clean(context.WithoutCancel(t.Context()), id, false); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	lines := historyLines(t, n, "laptop")
	if len(lines) != 2 {
		t.Fatalf("history = %q", lines)
	}
	for i, line := range lines {
		var s stats.Summary
		if err := json.Unmarshal([]byte(line), &s); err != nil || s.Job != ids[0] && s.Job != ids[1] {
			t.Errorf("line %d is not a whole summary: %v %q", i, err, line)
		}
	}
}

// Scenario: Ida y vuelta.
func TestAJobThatWentAndCameBackCountsOnceAtItsOwnerAndWithBDownItsTimeIsPartial(t *testing.T) {
	n := statsNet(t, "laptop", "mini")
	id := statsID(1)
	// Ran on laptop (gen 1), on mini (gen 2) and again on laptop (gen 3), where it finished.
	n.seed(t, "laptop", id, job.Done, 3, statsRepo, ranFor("aaaaaaaa", 0, 2*time.Minute), ranFor("bbbbbbbb", 3*time.Hour, 3*time.Minute))
	n.seed(t, "mini", id, job.Moved, 2, statsRepo, ranFor("cccccccc", time.Hour, 4*time.Minute))

	r := n.stats(t, "laptop", stats.ByPeer, time.Time{})
	if len(r.Groups) != 1 {
		t.Fatalf("groups = %+v", r.Groups)
	}
	if g := groupOf(t, r, "laptop"); g.Jobs != 1 || g.Launches != 3 || g.ActiveP50NS != int64(9*time.Minute) || g.PartialDuration != 0 || len(r.Unreachable) != 0 {
		t.Errorf("both up: %+v %+v", g, r.Unreachable)
	}

	n.cutNext("mini", wire.OpStats, false)
	r = n.stats(t, "laptop", stats.ByPeer, time.Time{})
	g := groupOf(t, r, "laptop")
	if g.Jobs != 1 || g.PartialDuration != 1 || g.ActiveP50NS != int64(5*time.Minute) || len(r.Unreachable) != 1 || r.Unreachable[0].Peer != "mini" {
		t.Errorf("mini off: %+v %+v", g, r.Unreachable)
	}
}

// A Job whose only record is a pointer to a peer that did not answer is that
// peer's, unconfirmed: the pointer comes from the listing, not from the summary.
func TestAMovedJobWhoseTargetDidNotAnswerIsGroupedUnderTheTargetAsUnconfirmed(t *testing.T) {
	n := statsNet(t, "laptop", "mini")
	p, err := n.peers["mini"].open()
	must(t, err)
	_, err = p.store.CreateAs(statsID(1), job.Job{Repo: statsRepo, Harness: claude.ID, Gen: 1, Peer: "mini", State: job.Moved, CreatedBy: "laptop", MovedTo: &job.Location{Peer: "Ghost", Gen: 2}})
	must(t, err)

	r := n.stats(t, "laptop", stats.ByPeer, time.Time{})
	if g := groupOf(t, r, "ghost"); len(r.Groups) != 1 || g.Jobs != 1 || g.States[stats.Unconfirmed] != 1 {
		t.Errorf("groups = %+v", r.Groups)
	}
}

// The owner of a moved Job is off: only the peer that holds the pointer is asked
// for it, not the owner again nor the peers that have nothing to say.
func TestTheOwnerOfAMovedJobBeingOffOnlyThePeerThatHoldsThePointerIsAskedAgain(t *testing.T) {
	n := statsNet(t, "laptop", "mini", "other")
	n.seed(t, "other", statsID(2), job.Done, 1, statsRepo, ranFor("aaaaaaaa", 0, time.Minute))
	p, err := n.peers["mini"].open()
	must(t, err)
	_, err = p.store.CreateAs(statsID(1), job.Job{Repo: statsRepo, Harness: claude.ID, Gen: 1, Peer: "mini", State: job.Moved, CreatedBy: "laptop", MovedTo: &job.Location{Peer: "dead", Gen: 2}})
	must(t, err)
	n.found = append(n.found, discovery.Peer{ID: "ndead", Name: "dead", Host: "dead.ts.net", Online: true})
	n.dialer.Peers["dead"] = func(ctx context.Context, _ io.Reader, _ io.Writer) error {
		<-ctx.Done()
		return ctx.Err()
	}

	r := n.stats(t, "laptop", stats.ByPeer, time.Time{})

	if g := groupOf(t, r, "dead"); g.Jobs != 1 || g.States[stats.Unconfirmed] != 1 {
		t.Errorf("groups = %+v", r.Groups)
	}
	if len(r.Unreachable) != 1 || r.Unreachable[0].Peer != "dead" {
		t.Errorf("unreachable = %+v", r.Unreachable)
	}
	dials := map[string]int{}
	for _, d := range n.dialer.Dialed {
		dials[d.Peer]++
	}
	if dials["mini"] != 2 || dials["other"] != 1 || dials["dead"] != 1 {
		t.Errorf("dials = %v: stats once each, and the listing only of mini", dials)
	}
}

func TestSinceLeavesOutTheJobsOfBeforeAtEveryPeer(t *testing.T) {
	n := statsNet(t, "laptop", "mini")
	n.seed(t, "laptop", statsID(1), job.Done, 1, statsRepo, ranFor("aaaaaaaa", 0, time.Minute))
	n.seed(t, "mini", statsID(2), job.Done, 1, statsRepo, ranFor("aaaaaaaa", 40*time.Hour, time.Minute))
	n.seed(t, "mini", statsID(3), job.Done, 1, statsRepo, ranFor("aaaaaaaa", time.Hour, time.Minute))
	if g := groupOf(t, n.stats(t, "laptop", stats.ByNone, time.Time{}), "all"); g.Jobs != 3 {
		t.Fatalf("without since: %+v", g)
	}
	g := groupOf(t, n.stats(t, "laptop", stats.ByNone, statsEpoch.Add(24*time.Hour)), "all")
	if g.Jobs != 1 {
		t.Errorf("with since: %+v", g)
	}
}

func TestAPeerThatAnswersWithAHostileSummaryIsListedAndTheOthersStillCount(t *testing.T) {
	n := statsNet(t, "laptop", "mini")
	n.seed(t, "laptop", statsID(1), job.Done, 1, statsRepo, ranFor("aaaaaaaa", 0, time.Minute))
	n.dialer.Peers["mini"] = func(_ context.Context, in io.Reader, out io.Writer) error {
		if _, _, err := wire.ReadRequest(in); err != nil {
			return err
		}
		bad := stats.Summary{Job: "../../etc/passwd", Repo: statsRepo, Harness: "claude", State: "done", Last: []stats.Launch{}}
		return wire.WriteResponse(out, wire.Response{Stats: &wire.StatsResult{Count: 1}, Summaries: []stats.Summary{bad}}, nil)
	}
	r := n.stats(t, "laptop", stats.ByNone, time.Time{})
	if len(r.Unreachable) != 1 || r.Unreachable[0].Peer != "mini" || !strings.Contains(r.Unreachable[0].Problem, "protocol error") {
		t.Errorf("unreachable = %+v", r.Unreachable)
	}
	if g := groupOf(t, r, "all"); g.Jobs != 1 {
		t.Errorf("the Jobs of the peers that answered: %+v", g)
	}
}

func TestATruncatedAnswerMarksTheTotalPartial(t *testing.T) {
	n := statsNet(t, "laptop", "mini")
	n.dialer.Peers["mini"] = func(_ context.Context, in io.Reader, out io.Writer) error {
		if _, _, err := wire.ReadRequest(in); err != nil {
			return err
		}
		return wire.WriteResponse(out, wire.Response{Stats: &wire.StatsResult{Truncated: true}, Summaries: []stats.Summary{}}, nil)
	}
	if r := n.stats(t, "laptop", stats.ByNone, time.Time{}); len(r.TruncatedPeers) != 1 || r.TruncatedPeers[0] != "mini" {
		t.Errorf("truncated = %v", r.TruncatedPeers)
	}
}

func TestAnOwnerThatHasAJobWithoutADateMarksItsDateApproximate(t *testing.T) {
	n := statsNet(t, "laptop")
	n.seed(t, "laptop", statsID(1), job.Done, 1, statsRepo, ranFor("aaaaaaaa", 0, time.Minute))
	if g := groupOf(t, n.stats(t, "laptop", stats.ByNone, time.Time{}), "all"); g.ApproxDate != 1 {
		t.Errorf("group = %+v", g)
	}
}

func TestAPeerServesStatsWithoutTheTranscriptOrAnythingButTheSummary(t *testing.T) {
	tp := newTwoPeers(t)
	s := peerService{tp.remote}
	p, err := tp.remote.open()
	must(t, err)
	_, err = p.store.CreateAs(statsID(1), job.Job{Repo: statsRepo, Harness: claude.ID, Gen: 1, Peer: "mac-mini", State: job.Stopped, CreatedBy: "laptop"})
	must(t, err)
	resp, _, err := tp.call(t, wire.Request{Op: wire.OpStats, Since: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}, "")
	must(t, err)
	if resp.Stats.Count != 0 {
		t.Errorf("a Job with no date is within no window: %+v", resp.Stats)
	}
	resp, _, err = tp.call(t, wire.Request{Op: wire.OpStats}, "")
	must(t, err)
	if resp.Stats.Count != 1 || resp.Summaries[0].Job != statsID(1) || resp.Summaries[0].State != "stopped" {
		t.Errorf("answer = %+v %+v", resp.Stats, resp.Summaries)
	}
	if _, err := s.Stats(t.Context(), time.Time{}); err != nil {
		t.Error(err)
	}
}
