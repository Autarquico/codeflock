//go:build linux || darwin

package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
)

func TestADiffCapturesTheWorkOfARunningJobWithoutTouchingIt(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	n.writeInto(t, "mini", v, "notes.txt", "not committed")
	wt := n.peers["mini"].store().WorktreeDir(v.ID, v.Gen)
	branchBefore := runGit(t, wt, "rev-parse", "HEAD")

	res, err := n.fleet("laptop").Diff(t.Context(), cli.DiffRequest{A: v.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Diff, "notes.txt") || res.From != n.record(t, "mini", v.ID).BaseCommit || len(res.Jobs) != 1 {
		t.Fatalf("diff = %+v", res)
	}
	got := n.record(t, "mini", v.ID)
	if got.State != job.Running && got.State != job.Waiting || runGit(t, wt, "rev-parse", "HEAD") != branchBefore ||
		!strings.Contains(runGit(t, wt, "status", "--porcelain"), "?? notes.txt") {
		t.Errorf("the Job was touched: %s, HEAD %s, status %q", got.State, runGit(t, wt, "rev-parse", "HEAD"), runGit(t, wt, "status", "--porcelain"))
	}
	p, _ := n.peers["laptop"].open()
	if refs := runGit(t, p.mirrorDir(v.Repo), "for-each-ref", "refs/cflk/"+v.ID+"/snap/"); refs != "" {
		t.Errorf("snapshot refs left: %s", refs)
	}
}

func TestADiffOfTwoJobsComparesTheirWorkAcrossPeers(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	a, b := n.delegated(t, "mini"), n.delegated(t, "laptop")
	n.writeInto(t, "mini", a, "a.txt", "a")
	n.writeInto(t, "laptop", b, "b.txt", "b")

	res, err := n.fleet("laptop").Diff(t.Context(), cli.DiffRequest{A: a.ID, B: b.ID, Patch: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Diff, "-a") || !strings.Contains(res.Diff, "+b") || len(res.Jobs) != 2 {
		t.Errorf("diff = %q", res.Diff)
	}
}

func TestASnapshotOfAJobThatIsMovingIsRefused(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	if err := n.peers["mini"].store().WithLockSave(v.ID, func(j *job.Job, save func() error) error {
		j.State = job.Moving
		return save()
	}); err != nil {
		t.Fatal(err)
	}
	_, err := n.fleet("laptop").Diff(t.Context(), cli.DiffRequest{A: v.ID})
	requireCode(t, err, domain.CodeInvalidTransition)
	if got := n.record(t, "mini", v.ID); got.State != job.Moving {
		t.Errorf("state %s", got.State)
	}
	for _, peer := range []string{"mini", "laptop"} {
		p, _ := n.peers[peer].open()
		if _, err := os.Stat(p.mirrorDir(v.Repo)); err != nil {
			continue // no mirror: nothing was put in it
		}
		if refs := runGit(t, p.mirrorDir(v.Repo), "for-each-ref", "refs/cflk/"+v.ID+"/snap/"); refs != "" {
			t.Errorf("%s keeps %s", peer, refs)
		}
	}
}

// A diff whose second Job cannot be captured leaves no ref of the first.
func TestADiffThatFailsHalfWayLeavesNoSnapshot(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	a, b := n.delegated(t, "mini"), n.delegated(t, "mini")
	if err := n.peers["mini"].store().WithLockSave(b.ID, func(j *job.Job, save func() error) error {
		j.State = job.Finishing
		return save()
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := n.fleet("laptop").Diff(t.Context(), cli.DiffRequest{A: a.ID, B: b.ID}); err == nil {
		t.Fatal("a Job that is finishing was captured")
	}
	p, _ := n.peers["laptop"].open()
	if refs := runGit(t, p.mirrorDir(a.Repo), "for-each-ref", "refs/cflk/"); strings.Contains(refs, "/snap/") {
		t.Errorf("left: %s", refs)
	}
}

// The base is base_commit, not the oldest of a history cut to its last entries.
func TestADiffIsAgainstTheBaseEvenWhenTheHistoryNoLongerHasIt(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	base := n.record(t, "mini", v.ID).BaseCommit
	wt := n.peers["mini"].store().WorktreeDir(v.ID, v.Gen)
	runGit(t, wt, "commit", "-q", "--allow-empty", "-m", "later")
	later := runGit(t, wt, "rev-parse", "HEAD")
	if err := n.peers["mini"].store().WithLockSave(v.ID, func(j *job.Job, save func() error) error {
		j.History = []job.Entry{{Gen: 1, Peer: "mini", Commit: later}}
		return save()
	}); err != nil {
		t.Fatal(err)
	}
	res, err := n.fleet("laptop").Diff(t.Context(), cli.DiffRequest{A: v.ID})
	if err != nil || res.From != base || res.ApproxBase {
		t.Errorf("from %s (base %s, approx %v): %v", res.From, base, res.ApproxBase, err)
	}
}

func TestTheBaseAndTheCreationOfAJobTravelWithIt(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	before := n.record(t, "mini", v.ID)
	if before.BaseCommit == "" || time.Since(before.CreatedAt) > time.Minute {
		t.Fatalf("created %+v", before)
	}
	mustPull(t, n.fleet("laptop"), cli.PullRequest{ID: v.ID})
	after := n.record(t, "laptop", v.ID)
	if after.BaseCommit != before.BaseCommit || !after.CreatedAt.Equal(before.CreatedAt) {
		t.Errorf("after a move: base %s at %v, was %s at %v", after.BaseCommit, after.CreatedAt, before.BaseCommit, before.CreatedAt)
	}
	shown, err := n.fleet("laptop").Show(t.Context(), v.ID)
	if err != nil || shown.Base != before.BaseCommit || shown.CreatedAt == "" {
		t.Errorf("show %+v: %v", shown, err)
	}
}

func TestAJobOf06WithoutABaseUsesTheOldestOfItsHistory(t *testing.T) {
	j := job.Job{History: []job.Entry{{Gen: 1, Commit: strings.Repeat("a", 40)}, {Gen: 2, Commit: strings.Repeat("b", 40)}}}
	if got := baseOf(j); got != strings.Repeat("a", 40) {
		t.Errorf("base = %s", got)
	}
}
