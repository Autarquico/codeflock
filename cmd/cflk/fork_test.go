//go:build linux || darwin

package main

import (
	"os"
	"os/exec"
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

// sessionOf says which transcripts under the home of a peer hold the conversation.
func sessionOf(t *testing.T, n *moveNet, peer string) string {
	t.Helper()
	out, _ := exec.CommandContext(t.Context(), "grep", "-rl", secretPlan, filepath.Join(n.peers[peer].home, "projects")).Output() //nolint:gosec // a test
	return string(out)
}

func TestAForkWithTheSameHarnessCarriesTheConversation(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini", "omarch")
	v := n.delegated(t, "mini")
	n.writeInto(t, "mini", v, "notes.txt", "half done")
	before := n.record(t, "mini", v.ID)

	for _, on := range []string{"", "omarch", "mini"} {
		fork, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Job: v.ID, On: on})
		if err != nil {
			t.Fatalf("on %q: %v", on, err)
		}
		peer := cmpOr(on, "laptop")
		got := n.record(t, peer, fork.ID)
		if fork.Peer != peer || got.ForkedFrom != v.ID || got.Gen != 1 || got.Harness != before.Harness {
			t.Errorf("on %q: fork %+v", on, got)
		}
		if got.SessionID == "" || got.SessionID == before.SessionID || !strings.Contains(sessionOf(t, n, peer), got.SessionID) {
			t.Errorf("on %q: the conversation is not under the fork's session %q", on, got.SessionID)
		}
		if notes := runGit(t, n.peers[peer].store().WorktreeDir(fork.ID, 1), "show", "HEAD:notes.txt"); notes != "half done" {
			t.Errorf("on %q: the fork does not start from the work: %q", on, notes)
		}
		forkLeftNothing(t, n, "laptop", "job-aaaaaaaaaa", v.Repo) // no record of a fork under way, here
		if entries, _ := os.ReadDir(filepath.Dir(minePeer(t, n, "mini").forkFile(fork.ID))); len(entries) != 0 {
			t.Errorf("on %q: the owner keeps %d fork records", on, len(entries))
		}
	}
	after := n.record(t, "mini", v.ID)
	if after.State != before.State || after.Gen != before.Gen || after.SessionID != before.SessionID {
		t.Errorf("the Job forked changed: %+v", after)
	}
}

func TestAForkWithTheConversationTakesNoPrompt(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	_, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Job: v.ID, Prompt: "and now this"})
	requireCode(t, err, domain.CodeInvalidRequest)
	if jobs, _ := n.peers["laptop"].store().List(); len(jobs) != 0 {
		t.Errorf("a refused fork made %d Jobs", len(jobs))
	}
}

// The fork was made, but the answer of its owner was lost.
func TestAForkWithTheConversationWhoseAnswerWasLostIsNotMadeTwice(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini", "omarch")
	v := n.delegated(t, "mini")
	n.cutNext("mini", wire.OpForkSession, true)
	_, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Job: v.ID, On: "omarch"})
	if err == nil || !strings.Contains(err.Error(), "cflk fork --retry") {
		t.Fatalf("the lost answer: %v", err)
	}
	id := onlyFork(t, n, "laptop")
	got, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Retry: id})
	if err != nil || got.ID != id || got.ForkedFrom != v.ID {
		t.Fatalf("retry %+v: %v", got, err)
	}
	if jobs, _ := n.peers["omarch"].store().List(); len(jobs) != 1 || n.launchesOn("omarch") != 1 {
		t.Errorf("omarch has %d Jobs and %d launches", len(jobs), n.launchesOn("omarch"))
	}
}

// The owner prepared the fork on its peer and lost it there: --abort undoes it
// on both, and the owner does not send it after.
func TestAHalfMadeForkWithTheConversationLeavesNothingOnceAborted(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini", "omarch")
	v := n.delegated(t, "mini")
	n.cutNext("omarch", wire.OpActivate, false)
	if _, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Job: v.ID, On: "omarch"}); err == nil {
		t.Fatal("a fork cut before it was activated worked")
	}
	id := onlyFork(t, n, "laptop")
	if _, err := os.Stat(minePeer(t, n, "mini").forkSessionFile(id)); err != nil {
		t.Fatalf("the owner does not keep the fork to send it again: %v", err)
	}
	if _, err := n.fleet("laptop").Fork(t.Context(), cli.ForkRequest{Abort: id}); err != nil {
		t.Fatal(err)
	}
	for _, peer := range []string{"omarch", "laptop", "mini"} {
		forkLeftNothing(t, n, peer, id, v.Repo)
	}
	if _, err := os.Stat(minePeer(t, n, "mini").forkSessionFile(id)); !os.IsNotExist(err) {
		t.Errorf("the owner keeps the conversation of the fork: %v", err)
	}
	if r := n.record(t, "mini", v.ID); r.State != job.Running && r.State != job.Waiting {
		t.Errorf("the Job forked is %s", r.State)
	}
}

func onlyFork(t *testing.T, n *moveNet, peer string) string {
	t.Helper()
	p, _ := n.peers[peer].open()
	entries, _ := os.ReadDir(filepath.Dir(p.forkFile("job-aaaaaaaaaa")))
	if len(entries) != 1 {
		t.Fatalf("%d forks recorded on %s", len(entries), peer)
	}
	return strings.TrimSuffix(entries[0].Name(), ".json")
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

func minePeer(t *testing.T, n *moveNet, name string) *peer {
	t.Helper()
	p, err := n.peers[name].open()
	if err != nil {
		t.Fatal(err)
	}
	return p
}
