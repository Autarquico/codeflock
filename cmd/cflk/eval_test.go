//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/eval"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
	"github.com/Autarquico/codeflock/internal/worker/procident"
)

// waitEval asks how an eval goes until it ends.
func waitEval(t *testing.T, f *fleet, id, eid string) cli.EvalView {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		v, err := f.EvalShow(t.Context(), id, eid)
		if err != nil {
			t.Fatal(err)
		}
		if v.Status != eval.Running {
			return v
		}
		if time.Now().After(deadline) {
			t.Fatalf("the eval is still running: %+v", v)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestAnEvalRunsOverTheWorkOfARunningJobOnItsPeer(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	n.writeInto(t, "mini", v, "notes.txt", "not committed")
	wt := n.peers["mini"].store().WorktreeDir(v.ID, v.Gen)
	head := runGit(t, wt, "rev-parse", "HEAD")

	started, err := n.fleet("laptop").Eval(t.Context(), cli.EvalRequest{ID: v.ID, Argv: []string{"cat", "notes.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if started.Status != eval.Running || started.Peer != "mini" || started.Commit == head {
		t.Fatalf("started %+v", started)
	}
	got := waitEval(t, n.fleet("laptop"), v.ID, "")
	if got.Status != eval.Passed || got.ID != started.ID || got.Commit != started.Commit || got.Log != "not committed" {
		t.Errorf("eval %+v", got)
	}
	if runGit(t, wt, "rev-parse", "HEAD") != head || !strings.Contains(runGit(t, wt, "status", "--porcelain"), "?? notes.txt") {
		t.Error("the Job's worktree was touched")
	}
	if r := n.record(t, "mini", v.ID); r.State != job.Running && r.State != job.Waiting {
		t.Errorf("the Job is %s", r.State)
	}
	p, _ := n.peers["mini"].open()
	dir := filepath.Join(p.evalsDir(v.ID), got.ID)
	if _, err := os.Stat(filepath.Join(dir, eval.WorktreeIn)); !os.IsNotExist(err) {
		t.Errorf("the worktree of the eval is still there: %v", err)
	}
	if list := runGit(t, wt, "worktree", "list"); strings.Contains(list, got.ID) {
		t.Errorf("git remembers the worktree of the eval:\n%s", list)
	}
}

func TestAnEvalThatFailsSaysSo(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "laptop")
	if _, err := n.fleet("laptop").Eval(t.Context(), cli.EvalRequest{ID: v.ID, Argv: []string{"sh", "-c", "echo broken; exit 2"}}); err != nil {
		t.Fatal(err)
	}
	got := waitEval(t, n.fleet("laptop"), v.ID, "")
	if got.Status != eval.Failed || got.ExitCode == nil || *got.ExitCode != 2 || got.Log != "broken\n" {
		t.Errorf("eval %+v", got)
	}
}

func TestOneEvalAtATimeAndNothingTakesItsJobMeanwhile(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	first, err := n.fleet("laptop").Eval(t.Context(), cli.EvalRequest{ID: v.ID, Argv: []string{"sleep", "30"}, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_, err = n.fleet("laptop").Eval(t.Context(), cli.EvalRequest{ID: v.ID, Argv: []string{"true"}})
	requireCode(t, err, domain.CodeInProgress)
	if !strings.Contains(err.Error(), first.ID) {
		t.Errorf("the refusal does not name the eval: %v", err)
	}
	_, err = n.fleet("laptop").Pull(t.Context(), cli.PullRequest{ID: v.ID})
	requireCode(t, err, domain.CodeInProgress)
	if r := n.record(t, "mini", v.ID); r.State != job.Running && r.State != job.Waiting {
		t.Errorf("the refused move left the Job %s", r.State)
	}

	got := waitEval(t, n.fleet("laptop"), v.ID, first.ID)
	if got.Status != eval.Timeout || got.Survivors {
		t.Errorf("eval %+v", got)
	}
	mustPull(t, n.fleet("laptop"), cli.PullRequest{ID: v.ID})
}

func TestAnEvalWhoseProcessDiedWithoutAResultIsAnError(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	n.peers["mini"].over.evaluator = func(string) []string { return []string{"true"} }
	v := n.delegated(t, "mini")
	if _, err := n.fleet("laptop").Eval(t.Context(), cli.EvalRequest{ID: v.ID, Argv: []string{"true"}}); err != nil {
		t.Fatal(err)
	}
	got := waitEval(t, n.fleet("laptop"), v.ID, "")
	if got.Status != eval.Error || got.Problem == "" {
		t.Errorf("eval %+v", got)
	}
	if _, err := n.fleet("laptop").Eval(t.Context(), cli.EvalRequest{ID: v.ID, Argv: []string{"true"}}); err != nil {
		t.Errorf("a dead eval still holds the Job: %v", err)
	}
}

func TestAJobWithoutEvalsSaysSo(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	_, err := n.fleet("laptop").EvalShow(t.Context(), v.ID, "")
	requireCode(t, err, domain.CodeNotFound)
	_, err = n.fleet("laptop").Eval(t.Context(), cli.EvalRequest{ID: v.ID, Argv: []string{"true"}, Timeout: 3 * time.Hour})
	requireCode(t, err, domain.CodeInvalidRequest)
}

func TestAJobKeepsItsLastEvals(t *testing.T) {
	dir := t.TempDir()
	for i := range eval.Kept + 3 {
		if err := os.MkdirAll(filepath.Join(dir, eval.NewID(time.UnixMilli(int64(1000+i)))), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	newest := eval.NewID(time.UnixMilli(int64(1000 + eval.Kept + 2)))
	pruneEvals(t.Context(), dir, newest)
	ids, _ := eval.IDs(dir)
	if len(ids) != eval.Kept || ids[len(ids)-1] != newest {
		t.Errorf("kept %v", ids)
	}
}

func TestCleanAndFinishWaitForAnEval(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	first, err := n.fleet("laptop").Eval(t.Context(), cli.EvalRequest{ID: v.ID, Argv: []string{"sleep", "30"}, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_, err = n.fleet("laptop").Pull(t.Context(), cli.PullRequest{ID: v.ID, Finish: true})
	requireCode(t, err, domain.CodeInProgress)
	if r := n.record(t, "mini", v.ID); r.State != job.Running && r.State != job.Waiting {
		t.Errorf("the refused finish left the Job %s", r.State)
	}
	if _, err := n.fleet("laptop").Stop(t.Context(), v.ID); err != nil {
		t.Fatal(err)
	}
	_, err = n.peers["mini"].Clean(t.Context(), v.ID, true) // clean runs on the Job's peer
	requireCode(t, err, domain.CodeInProgress)

	waitEval(t, n.fleet("laptop"), v.ID, first.ID)
	if _, err := n.peers["mini"].Clean(t.Context(), v.ID, true); err != nil {
		t.Fatal(err)
	}
	p, _ := n.peers["mini"].open()
	if _, err := os.Stat(p.evalsDir(v.ID)); !os.IsNotExist(err) {
		t.Errorf("the evals of the Job are still there: %v", err)
	}
}

func TestAnEvalIsAliveOnlyAsTheProcessThatWasRecorded(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, eval.SpecFile), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !evalAlive(dir) {
		t.Error("an eval just started, without its pid yet, is not alive")
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, eval.SpecFile), old, old); err != nil {
		t.Fatal(err)
	}
	if evalAlive(dir) {
		t.Error("an eval that never recorded its pid is alive an hour later")
	}
	self := os.Getpid()
	token, err := procident.StartOf(self)
	if err != nil {
		t.Skipf("this platform cannot tell when a process started: %v", err)
	}
	for record, want := range map[string]bool{
		fmt.Sprintf("%d %s", self, token):    true,
		fmt.Sprintf("%d %s", self, "1|2"):    false, // the pid of another process, reused
		fmt.Sprintf("%d %s", 1<<22+7, token): false, // gone
		"not a pid":                          false,
	} {
		if err := os.WriteFile(filepath.Join(dir, evalPIDFile), []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := evalAlive(dir); got != want {
			t.Errorf("%q: alive %v", record, got)
		}
	}
}

// A Job that moved keeps its directory here (its record says where it went):
// its evals, and their logs, go with the clean all the same.
func TestCleaningAJobThatMovedDeletesItsEvals(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	first, err := n.fleet("laptop").Eval(t.Context(), cli.EvalRequest{ID: v.ID, Argv: []string{"true"}})
	if err != nil {
		t.Fatal(err)
	}
	waitEval(t, n.fleet("laptop"), v.ID, first.ID)
	mustPull(t, n.fleet("laptop"), cli.PullRequest{ID: v.ID})
	p, _ := n.peers["mini"].open()
	if _, err := os.Stat(p.evalsDir(v.ID)); err != nil {
		t.Fatalf("no evals to clean: %v", err)
	}
	if _, err := n.peers["mini"].Clean(t.Context(), v.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.evalsDir(v.ID)); !os.IsNotExist(err) {
		t.Errorf("the evals of a Job that moved are still there: %v", err)
	}
}

// The eval of a finish runs over the commit the finish seals, and only one that
// passes brings it.
func TestAFinishWithAnEvalBringsOnlyWhatPassed(t *testing.T) {
	evalFinishPoll = 20 * time.Millisecond
	t.Cleanup(func() { evalFinishPoll = time.Second })
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	n.writeInto(t, "mini", v, "notes.txt", "half done")

	_, err := n.fleet("laptop").Pull(t.Context(), cli.PullRequest{ID: v.ID, Finish: true, Eval: []string{"grep", "-q", "all done", "notes.txt"}})
	requireCode(t, err, domain.CodeEvalFailed)
	if !strings.Contains(err.Error(), "cflk eval "+v.ID+" --show") {
		t.Errorf("the failure does not say where to look: %v", err)
	}
	if r := n.record(t, "mini", v.ID); r.State != job.Stopped || r.LastEval == nil || r.LastEval.Status != eval.Failed {
		t.Fatalf("after a failed eval the Job is %s, last eval %+v", r.State, r.LastEval)
	}
	if refs := runGit(t, ".", "for-each-ref", "refs/heads/cflk/"+v.ID); refs != "" {
		t.Fatalf("the branch came: %s", refs)
	}

	n.writeInto(t, "mini", v, "notes.txt", "all done")
	done, err := n.fleet("laptop").Pull(t.Context(), cli.PullRequest{ID: v.ID, Finish: true, Eval: []string{"grep", "-q", "all done", "notes.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	there := n.record(t, "mini", v.ID)
	if done.State != "done" || there.LastEval == nil || there.LastEval.Status != eval.Passed || there.LastEval.Commit != there.Finish.Commit {
		t.Errorf("done %+v, last eval %+v, sealed %s", done, there.LastEval, there.Finish.Commit)
	}
	if got := runGit(t, ".", "show", "cflk/"+v.ID+":notes.txt"); got != "all done" {
		t.Errorf("the branch has %q", got)
	}
}

func TestShowAndDiffSayTheLastEval(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	first, err := n.fleet("laptop").Eval(t.Context(), cli.EvalRequest{ID: v.ID, Argv: []string{"true"}})
	if err != nil {
		t.Fatal(err)
	}
	waitEval(t, n.fleet("laptop"), v.ID, first.ID)
	shown, err := n.fleet("laptop").Show(t.Context(), v.ID)
	if err != nil || shown.LastEval != eval.Passed || shown.LastEvalCommit != first.Commit || shown.LastEvalAt == "" {
		t.Errorf("show %+v: %v", shown, err)
	}
	res, err := n.fleet("laptop").Diff(t.Context(), cli.DiffRequest{A: v.ID})
	if err != nil || res.Jobs[0].LastEval != eval.Passed {
		t.Errorf("diff %+v: %v", res.Jobs, err)
	}
}

// A finish whose eval is still under way when the caller stops waiting stays
// finishing, and nothing brings its work past the eval meanwhile.
func TestAFinishIsNotBroughtPastItsEvalUnderWay(t *testing.T) {
	evalFinishPoll = 20 * time.Millisecond
	t.Cleanup(func() { evalFinishPoll = time.Second })
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := n.fleet("laptop").Pull(ctx, cli.PullRequest{ID: v.ID, Finish: true, Eval: []string{"sleep", "30"}})
		done <- err
	}()
	var eid string
	eventually(t, "the eval runs", func() bool {
		var running bool
		eid, running = minePeer(t, n, "mini").runningEval(v.ID)
		return running
	})
	cancel() // whoever waited for it goes away
	err := <-done
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "cflk eval "+v.ID+" --show "+eid) {
		t.Fatalf("a finish whose eval was not seen to its end: %v", err)
	}
	if r := n.record(t, "mini", v.ID); r.State != job.Finishing {
		t.Fatalf("the Job is %s", r.State)
	}
	_, err = n.fleet("laptop").Pull(t.Context(), cli.PullRequest{ID: v.ID, Finish: true})
	requireCode(t, err, domain.CodeInProgress)
	if refs := runGit(t, ".", "for-each-ref", "refs/heads/cflk/"+v.ID); refs != "" {
		t.Fatalf("the branch came past the eval: %s", refs)
	}
	raw, _ := os.ReadFile(filepath.Join(minePeer(t, n, "mini").evalsDir(v.ID), eid, evalPIDFile)) //nolint:gosec // a test
	pidText, _, _ := strings.Cut(string(raw), " ")
	if pid, err := strconv.Atoi(pidText); err == nil && pid > 0 {
		_ = syscall.Kill(-pid, syscall.SIGKILL) // the eval's group: not left to run out its 30s
	}
}

func TestAFinishWithAnEvalItCannotRunStopsNothing(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	for _, req := range []cli.PullRequest{
		{ID: v.ID, Finish: true, Eval: []string{"make"}, EvalTimeout: 3 * time.Hour},
		{ID: v.ID, Finish: true, Eval: []string{"make"}, EvalTimeout: 10 * time.Millisecond},
		{ID: v.ID, Finish: true, Abort: true, Eval: []string{"make"}},
		{ID: v.ID, Finish: true, Eval: []string{""}},
	} {
		_, err := n.fleet("laptop").Pull(t.Context(), req)
		requireCode(t, err, domain.CodeInvalidRequest)
	}
	if r := n.record(t, "mini", v.ID); r.State != job.Running && r.State != job.Waiting {
		t.Errorf("a refused eval stopped the Job: %s", r.State)
	}
}

func minePeer(t *testing.T, n *moveNet, name string) *peer {
	t.Helper()
	p, err := n.peers[name].open()
	if err != nil {
		t.Fatal(err)
	}
	return p
}
