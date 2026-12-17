package stats_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/peer/stats"
)

func rec(n int, state string, active time.Duration) stats.Summary {
	started := 1
	if active == 0 {
		started = 0
	}
	return stats.Summary{
		Job: fmt.Sprintf("job-%010d", n), Repo: "example.com/o/r", Harness: "claude", State: state, Gen: 1,
		ActiveNS: int64(active), Launches: 1, Started: started, Last: []stats.Launch{},
	}
}

func many(from, count int, state string) []stats.Summary {
	var out []stats.Summary
	for i := range count {
		out = append(out, rec(from+i, state, time.Minute))
	}
	return out
}

func group(t *testing.T, r stats.Report, key string) stats.Group {
	t.Helper()
	for _, g := range r.Groups {
		if g.Key == key {
			return g
		}
	}
	t.Fatalf("no group %q in %+v", key, r.Groups)
	return stats.Group{}
}

// Scenario: Tasa de éxito.
func TestSuccessIsDoneOverDoneAndFailedAndStoppedJobsCountButNotThere(t *testing.T) {
	all := append(append(many(0, 6, "done"), many(10, 2, "failed")...), many(20, 3, "stopped")...)
	g := group(t, stats.Aggregate(stats.ByHarness, []stats.PeerSummaries{{Peer: "laptop", Summaries: all}}, false, nil), "claude")
	if g.Jobs != 11 || g.Finished != 8 || g.Success == nil || *g.Success != 0.75 || g.SmallSample {
		t.Errorf("group = %+v", g)
	}
	if g.States["stopped"] != 3 || g.States["done"] != 6 {
		t.Errorf("states = %v", g.States)
	}
}

// Scenario: Muestra pequeña.
func TestAGroupOfFewerThanFiveFinishedJobsHasNoPercentage(t *testing.T) {
	small := many(0, 3, "done")
	for i := range small {
		small[i].Repo = "example.com/o/small"
	}
	r := stats.Aggregate(stats.ByRepo, []stats.PeerSummaries{{Peer: "laptop", Summaries: append(small, many(10, 5, "done")...)}}, false, nil)
	if g := group(t, r, "example.com/o/small"); !g.SmallSample || g.Success != nil || g.Finished != 3 {
		t.Errorf("small = %+v", g)
	}
	if g := group(t, r, "example.com/o/r"); g.SmallSample || g.Success == nil || *g.Success != 1 {
		t.Errorf("big = %+v", g)
	}
	if g := group(t, stats.Aggregate(stats.ByNone, []stats.PeerSummaries{{Peer: "laptop", Summaries: many(0, 4, "stopped")}}, false, nil), "all"); !g.SmallSample {
		t.Errorf("no finished Job is a small sample: %+v", g)
	}
}

// Scenario: Ida y vuelta.
func TestAJobThatWentAndCameBackCountsOnceAtItsOwnerWithTheTimeOfEveryLeg(t *testing.T) {
	a := rec(1, "done", 5*time.Minute)
	a.Gen = 3
	a.CreatedAt = at(0)
	b := rec(1, "moved", 3*time.Minute)
	b.Gen, b.Moved = 2, true
	peers := []stats.PeerSummaries{{Peer: "A", Summaries: []stats.Summary{a}}, {Peer: "B", Summaries: []stats.Summary{b}}}

	r := stats.Aggregate(stats.ByPeer, peers, false, nil)
	if len(r.Groups) != 1 {
		t.Fatalf("groups = %+v", r.Groups)
	}
	g := group(t, r, "a")
	if g.Jobs != 1 || g.ActiveP50NS != int64(8*time.Minute) || g.PartialDuration != 0 || g.Launches != 2 || g.LaunchesPerJob != 2 {
		t.Errorf("group = %+v", g)
	}

	// B is off: A answers alone, and the time of the leg in B is missing.
	if g := group(t, stats.Aggregate(stats.ByPeer, peers[:1], true, nil), "a"); g.Jobs != 1 || g.PartialDuration != 1 || g.ActiveP50NS != int64(5*time.Minute) {
		t.Errorf("with B off: %+v", g)
	}
}

func TestAJobOnlyAMovedRecordTellsOfIsGroupedUnderThePeerItPointsToAsUnconfirmed(t *testing.T) {
	moved := rec(1, "moved", time.Minute)
	moved.Moved = true
	peers := []stats.PeerSummaries{{Peer: "B", Summaries: []stats.Summary{moved}}}
	var asked []string
	r := stats.Aggregate(stats.ByPeer, peers, true, func(unowned []string) map[string]string {
		asked = unowned
		return map[string]string{moved.Job: "Mac-mini"}
	})
	if len(asked) != 1 || asked[0] != moved.Job {
		t.Fatalf("unowned = %v", asked)
	}
	if len(r.Groups) != 1 {
		t.Fatalf("groups = %+v", r.Groups)
	}
	g := group(t, r, "mac-mini")
	if g.Jobs != 1 || g.States[stats.Unconfirmed] != 1 || g.States[stats.Unknown] != 0 || g.Finished != 0 || g.PartialDuration != 1 {
		t.Errorf("group = %+v", g)
	}
}

func TestAPointerDoesNotTakeAJobFromThePeerThatOwnsIt(t *testing.T) {
	moved, owned := rec(1, "moved", time.Minute), rec(1, "done", time.Minute)
	moved.Moved = true
	peers := []stats.PeerSummaries{{Peer: "b", Summaries: []stats.Summary{moved}}, {Peer: "c", Summaries: []stats.Summary{owned}}}
	r := stats.Aggregate(stats.ByPeer, peers, false, func(unowned []string) map[string]string {
		if len(unowned) != 0 {
			t.Fatalf("unowned = %v", unowned)
		}
		return map[string]string{moved.Job: "elsewhere"}
	})
	if g := group(t, r, "c"); len(r.Groups) != 1 || g.States["done"] != 1 {
		t.Errorf("groups = %+v", r.Groups)
	}
}

func TestAJobOnlyAPointerWithoutTargetTellsOfIsUnknown(t *testing.T) {
	b := rec(1, "moved", time.Minute)
	b.Moved = true
	r := stats.Aggregate(stats.ByPeer, []stats.PeerSummaries{{Peer: "B", Summaries: []stats.Summary{b}}}, true, nil)
	g := group(t, r, stats.Unknown)
	if g.Jobs != 1 || g.States[stats.Unknown] != 1 || g.Finished != 0 || g.PartialDuration != 1 {
		t.Errorf("group = %+v", g)
	}
}

func TestPeerGroupsIgnoreTheCaseOfTheNameARecordWasStoredUnder(t *testing.T) {
	a, b := rec(1, "done", time.Minute), rec(2, "done", time.Minute)
	r := stats.Aggregate(stats.ByPeer, []stats.PeerSummaries{{Peer: "Mac-mini", Summaries: []stats.Summary{a}}, {Peer: "mac-mini", Summaries: []stats.Summary{b}}}, false, nil)
	if g := group(t, r, "mac-mini"); len(r.Groups) != 1 || g.Jobs != 2 {
		t.Errorf("groups = %+v", r.Groups)
	}
}

func TestTheHighestGenerationThatIsNotMovedOwnsTheJob(t *testing.T) {
	old := rec(1, "stopped", time.Minute)
	old.Gen = 1
	now := rec(1, "failed", time.Minute)
	now.Gen = 2
	r := stats.Aggregate(stats.ByNone, []stats.PeerSummaries{{Peer: "A", Summaries: []stats.Summary{old}}, {Peer: "B", Summaries: []stats.Summary{now}}}, false, nil)
	if g := group(t, r, "all"); g.States["failed"] != 1 || g.Jobs != 1 {
		t.Errorf("group = %+v", g)
	}
}

// Scenario: Lanzamientos incompletos.
func TestLaunchesThatDidNotStartOrEndAreCountedApart(t *testing.T) {
	s := rec(1, "running", 30*time.Second)
	s.Launches, s.Started = 3, 2
	s.Last = []stats.Launch{{ExitedAt: at(time.Minute)}, {StartedAt: at(2 * time.Minute), ExitedAt: at(2*time.Minute + 30*time.Second), Signal: "SIGKILL"}, {StartedAt: at(time.Hour)}}
	g := group(t, stats.Aggregate(stats.ByNone, []stats.PeerSummaries{{Peer: "A", Summaries: []stats.Summary{s}}}, false, nil), "all")
	if g.NotStarted != 1 || g.Running != 1 || g.Unfinished != 0 || g.ActiveP50NS != int64(30*time.Second) {
		t.Errorf("group = %+v", g)
	}
	s.State = "stopped"
	g = group(t, stats.Aggregate(stats.ByNone, []stats.PeerSummaries{{Peer: "A", Summaries: []stats.Summary{s}}}, false, nil), "all")
	if g.Running != 0 || g.Unfinished != 1 {
		t.Errorf("an open launch of a Job that is not running: %+v", g)
	}
}

func TestAJobThatNeverStartedAnAgentIsNotInThePercentiles(t *testing.T) {
	r := stats.Aggregate(stats.ByNone, []stats.PeerSummaries{{Peer: "A", Summaries: []stats.Summary{rec(1, "stopped", 0), rec(2, "done", time.Minute)}}}, false, nil)
	if g := group(t, r, "all"); g.Jobs != 2 || g.DurationJobs != 1 || g.ActiveP95NS != int64(time.Minute) {
		t.Errorf("group = %+v", g)
	}
}

func TestPercentilesAreNearestRank(t *testing.T) {
	var s []stats.Summary
	for i := 1; i <= 20; i++ {
		s = append(s, rec(i, "done", time.Duration(i)*time.Minute))
	}
	g := group(t, stats.Aggregate(stats.ByNone, []stats.PeerSummaries{{Peer: "A", Summaries: s}}, false, nil), "all")
	if g.ActiveP50NS != int64(10*time.Minute) || g.ActiveP95NS != int64(19*time.Minute) {
		t.Errorf("p50 %v p95 %v", time.Duration(g.ActiveP50NS), time.Duration(g.ActiveP95NS))
	}
}

func TestADateIsApproximateUntilSomeRecordSaysWhenTheJobWasCreated(t *testing.T) {
	dated := rec(1, "done", time.Minute)
	dated.CreatedAt = at(0)
	r := stats.Aggregate(stats.ByNone, []stats.PeerSummaries{{Peer: "A", Summaries: []stats.Summary{dated, rec(2, "done", time.Minute)}}}, false, nil)
	if g := group(t, r, "all"); g.ApproxDate != 1 {
		t.Errorf("approximate dates = %d", g.ApproxDate)
	}
}

func TestATruncatedAnswerMakesTheTotalPartial(t *testing.T) {
	r := stats.Aggregate(stats.ByNone, []stats.PeerSummaries{{Peer: "A", Summaries: many(0, 2, "done")}, {Peer: "B", Truncated: true}}, false, nil)
	if len(r.TruncatedPeers) != 1 || r.TruncatedPeers[0] != "B" {
		t.Errorf("truncated = %v", r.TruncatedPeers)
	}
}

func TestSumsOfHostileActiveTimeSaturate(t *testing.T) {
	a, b := rec(1, "moved", time.Minute), rec(1, "done", time.Minute)
	a.Moved, a.ActiveNS, b.ActiveNS = true, 1<<62+1<<61, 1<<62+1<<61
	g := group(t, stats.Aggregate(stats.ByNone, []stats.PeerSummaries{{Peer: "A", Summaries: []stats.Summary{a}}, {Peer: "B", Summaries: []stats.Summary{b}}}, false, nil), "all")
	if g.ActiveP50NS <= 0 {
		t.Errorf("overflow: %d", g.ActiveP50NS)
	}
}
