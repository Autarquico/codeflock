//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/wire"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
)

func TestAForkToAnotherHarnessStartsFromTheWorkOfTheJob(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini", "omarch")
	v := n.delegated(t, "mini")
	n.writeInto(t, "mini", v, "notes.txt", "half done")
	before := n.record(t, "mini", v.ID)

	fork, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Job: v.ID, Harness: "codex", On: "omarch", Prompt: "finish the tests"})
	if err != nil {
		t.Fatal(err)
	}
	got := n.record(t, "omarch", fork.ID)
	if got.ForkedFrom != v.ID || fork.ForkedFrom != v.ID || got.Harness != "codex" || got.Gen != 1 {
		t.Errorf("fork %+v", got)
	}
	wt := n.peers["omarch"].store().WorktreeDir(fork.ID, 1)
	if notes := runGit(t, wt, "show", "HEAD:notes.txt"); notes != "half done" {
		t.Errorf("the fork does not start from the work: %q", notes)
	}
	if got.BaseCommit != runGit(t, wt, "rev-parse", "HEAD") {
		t.Errorf("base %s", got.BaseCommit)
	}
	after := n.record(t, "mini", v.ID)
	if after.State != before.State || after.Gen != before.Gen {
		t.Errorf("the Job forked changed: %s gen %d", after.State, after.Gen)
	}
	p, _ := n.peers["laptop"].open()
	if refs := runGit(t, p.mirrorDir(v.Repo), "for-each-ref", "refs/cflk/"+v.ID+"/snap/"); refs != "" {
		t.Errorf("snapshot refs left: %s", refs)
	}
}

func TestAForkHereAndItsRetryAndAbort(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	fork, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Job: v.ID, Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if fork.Peer != "laptop" || n.record(t, "laptop", fork.ID).ForkedFrom != v.ID {
		t.Fatalf("fork %+v", fork)
	}
	again, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Retry: fork.ID})
	if err != nil || again.ID != fork.ID {
		t.Errorf("retry %+v: %v", again, err)
	}
	if _, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Abort: fork.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := n.peers["laptop"].store().Get(fork.ID); err == nil {
		t.Error("the fork is still there")
	}
	_, err = n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Retry: fork.ID})
	requireCode(t, err, domain.CodeNotFound)
	_, err = n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Retry: v.ID})
	requireCode(t, err, domain.CodeInvalidRequest)
}

func TestAForkWithTheSameHarnessIsNotMadeYet(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	for _, h := range []string{"", "claude"} {
		_, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Job: v.ID, Harness: h})
		requireCode(t, err, domain.CodeInvalidRequest)
	}
	jobs, _ := n.peers["laptop"].store().List()
	if len(jobs) != 0 {
		t.Errorf("a refused fork made %d Jobs", len(jobs))
	}
}

func TestAForkTravelsWithItsOrigin(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	fork, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Job: v.ID, Harness: "codex", On: "mini"})
	if err != nil {
		t.Fatal(err)
	}
	// The fake agent keeps its conversation where Claude does: the fork moves as one of Claude.
	eventually(t, "the fork runs", func() bool { return n.record(t, "mini", fork.ID).SessionID != "" })
	if err := n.peers["mini"].store().WithLockSave(fork.ID, func(j *job.Job, save func() error) error {
		j.Harness = claude.ID
		return save()
	}); err != nil {
		t.Fatal(err)
	}
	mustPull(t, n.fleet("laptop"), cli.PullRequest{ID: fork.ID})
	if got := n.record(t, "laptop", fork.ID); got.ForkedFrom != v.ID {
		t.Errorf("after a move the fork is of %q", got.ForkedFrom)
	}
}

// forkLeftNothing says the peer has no Job, branch, worktree or ref of the fork.
func forkLeftNothing(t *testing.T, n *moveNet, peer, id, repo string) {
	t.Helper()
	p, _ := n.peers[peer].open()
	if _, err := p.store.Get(id); err == nil {
		t.Errorf("%s keeps the Job %s", peer, id)
	}
	if _, err := os.Stat(p.store.Dir(id)); !os.IsNotExist(err) {
		t.Errorf("%s keeps the directory of %s: %v", peer, id, err)
	}
	if _, err := os.Stat(p.mirrorDir(repo)); err != nil {
		return
	}
	if refs := runGit(t, p.mirrorDir(repo), "for-each-ref", "refs/cflk/"+id+"/", "refs/heads/cflk/"+id); refs != "" {
		t.Errorf("%s keeps %s", peer, refs)
	}
	if _, err := os.Stat(p.forkFile(id)); !os.IsNotExist(err) && peer == "laptop" {
		t.Errorf("the record of the fork is still there: %v", err)
	}
}

func TestAForkOnAnotherPeerIsUndoneThere(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini", "omarch")
	v := n.delegated(t, "mini")
	fork, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Job: v.ID, Harness: "codex", On: "omarch"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Abort: fork.ID}); err != nil {
		t.Fatal(err)
	}
	forkLeftNothing(t, n, "omarch", fork.ID, v.Repo)
	forkLeftNothing(t, n, "laptop", fork.ID, v.Repo)
	if r := n.record(t, "mini", v.ID); r.State != job.Running && r.State != job.Waiting {
		t.Errorf("the Job forked is %s", r.State)
	}
}

// The run reached the peer and the Job runs, but its answer was lost.
func TestAForkWhoseAnswerWasLostIsAskedAgainNotMadeTwice(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini", "omarch")
	v := n.delegated(t, "mini")
	n.cutNext("omarch", wire.OpRun, true)
	_, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Job: v.ID, Harness: "codex", On: "omarch"})
	if err == nil || !strings.Contains(err.Error(), "cflk fork --retry") {
		t.Fatalf("the lost answer: %v", err)
	}
	p, _ := n.peers["laptop"].open()
	entries, _ := os.ReadDir(filepath.Dir(p.forkFile("job-aaaaaaaaaa")))
	if len(entries) != 1 {
		t.Fatalf("%d forks recorded", len(entries))
	}
	id := strings.TrimSuffix(entries[0].Name(), ".json")
	got, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Retry: id})
	if err != nil || got.ID != id || got.ForkedFrom != v.ID {
		t.Fatalf("retry %+v: %v", got, err)
	}
	jobs, _ := n.peers["omarch"].store().List()
	if len(jobs) != 1 {
		t.Errorf("omarch has %d Jobs", len(jobs))
	}
	if _, err := os.Stat(p.forkFile(id)); !os.IsNotExist(err) {
		t.Error("the record outlived the fork")
	}
}

// The run never reached the peer: what was pushed for it goes with --abort.
func TestAForkThatWasNeverMadeLeavesNothingOnceAborted(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini", "omarch")
	v := n.delegated(t, "mini")
	n.cutNext("omarch", wire.OpRun, false)
	if _, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Job: v.ID, Harness: "codex", On: "omarch"}); err == nil {
		t.Fatal("a run cut before it arrived worked")
	}
	p, _ := n.peers["laptop"].open()
	entries, _ := os.ReadDir(filepath.Dir(p.forkFile("job-aaaaaaaaaa")))
	if len(entries) != 1 {
		t.Fatalf("%d forks recorded", len(entries))
	}
	id := strings.TrimSuffix(entries[0].Name(), ".json")
	if _, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Abort: id}); err != nil {
		t.Fatal(err)
	}
	forkLeftNothing(t, n, "omarch", id, v.Repo)
	forkLeftNothing(t, n, "laptop", id, v.Repo)
}
