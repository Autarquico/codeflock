//go:build linux || darwin

package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/server"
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
	if created, err := time.Parse(time.RFC3339, before.CreatedAt); before.BaseCommit == "" || err != nil || time.Since(created) > time.Minute {
		t.Fatalf("created %+v", before)
	}
	mustPull(t, n.fleet("laptop"), cli.PullRequest{ID: v.ID})
	after := n.record(t, "laptop", v.ID)
	if after.BaseCommit != before.BaseCommit || after.CreatedAt != before.CreatedAt {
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

// As Tailscale does, the discovery of a peer lists the others, not itself: a
// diff of a Job of this peer is not asked of this peer by its node ID.
func TestADiffOfAJobOfThisPeerNeedsNoPeer(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "laptop")
	n.writeInto(t, "laptop", v, "notes.txt", "x")
	f := n.fleet("laptop")
	all := f.discover
	f.discover = func(ctx context.Context) (discovery.Result, error) {
		res, err := all(ctx)
		res.Peers = slices.DeleteFunc(slices.Clone(res.Peers), func(p discovery.Peer) bool { return p.ID == res.Self.ID })
		return res, err
	}
	n.peers["laptop"].net = &network{transport: n.dialer, discover: f.discover}
	if res, err := f.Diff(t.Context(), cli.DiffRequest{A: v.ID}); err != nil || !strings.Contains(res.Diff, "notes.txt") {
		t.Errorf("diff %+v: %v", res, err)
	}
}

func TestACaptureReadsAgainAWorktreeWhoseAgentCommitted(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	n.writeInto(t, "mini", v, "notes.txt", "x")
	commits := 1
	capturing = func(wt string) {
		if commits > 0 {
			commits--
			runGit(t, wt, "commit", "-q", "--allow-empty", "-m", "the agent")
		}
	}
	t.Cleanup(func() { capturing = func(string) {} })
	res, err := n.fleet("laptop").Diff(t.Context(), cli.DiffRequest{A: v.ID})
	if err != nil || !strings.Contains(res.Diff, "notes.txt") {
		t.Fatalf("diff %+v: %v", res, err)
	}
	wt := n.peers["mini"].store().WorktreeDir(v.ID, v.Gen)
	if parent := runGit(t, filepath.Dir(wt), "-C", wt, "rev-parse", res.To+"^"); parent != runGit(t, wt, "rev-parse", "HEAD") {
		t.Errorf("the capture is not over the agent's commit: parent %s", parent)
	}

	commits = 2
	_, err = n.fleet("laptop").Diff(t.Context(), cli.DiffRequest{A: v.ID})
	requireCode(t, err, domain.CodeInProgress)
}

func TestADiffOfAJobOf06SaysItsBaseIsApproximate(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	if err := n.peers["mini"].store().WithLockSave(v.ID, func(j *job.Job, save func() error) error {
		j.BaseCommit = ""
		return save()
	}); err != nil {
		t.Fatal(err)
	}
	res, err := n.fleet("laptop").Diff(t.Context(), cli.DiffRequest{A: v.ID})
	if err != nil || !res.ApproxBase {
		t.Errorf("diff %+v: %v", res, err)
	}
}

func TestADiffOfAJobWithADirtySubmoduleIsRefused(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	wt := n.peers["mini"].store().WorktreeDir(v.ID, v.Gen)
	sub := t.TempDir()
	runGit(t, sub, "init", "-q")
	runGit(t, sub, "commit", "-q", "--allow-empty", "-m", "sub")
	runGit(t, wt, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "sub")
	runGit(t, wt, "commit", "-qm", "with a submodule")
	if err := os.WriteFile(filepath.Join(wt, "sub", "dirty.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := n.fleet("laptop").Diff(t.Context(), cli.DiffRequest{A: v.ID})
	requireCode(t, err, domain.CodeInvalidTransition)
}

// A Job that came to this peer has the mirror for repository: its snapshot ref
// is the one delivered, and it stays for whoever asked.
func TestASnapshotInTheMirrorItselfKeepsItsRef(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	mustPull(t, n.fleet("laptop"), cli.PullRequest{ID: v.ID})
	moved := n.record(t, "laptop", v.ID)
	snap, err := n.peers["laptop"].snapshot(t.Context(), server.SnapshotInput{Job: v.ID, Gen: moved.Gen})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := n.peers["laptop"].open()
	if got := runGit(t, p.mirrorDir(v.Repo), "rev-parse", snap.Ref); got != snap.Commit {
		t.Errorf("ref %s is %q, want %s", snap.Ref, got, snap.Commit)
	}
}
