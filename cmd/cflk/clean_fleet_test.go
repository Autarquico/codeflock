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
	"github.com/Autarquico/codeflock/internal/peer/wire"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
)

func rowsOf(list cli.JobList, id string) []cli.JobView {
	var rows []cli.JobView
	for _, r := range list.Jobs {
		if r.ID == id {
			rows = append(rows, r)
		}
	}
	return rows
}

func TestCleanOfAStoppedJobKeepsTheProtectionsOfADoneOne(t *testing.T) {
	// delegated to mini: the work lives in a mirror, where no branch of the user keeps it.
	stopped := func(t *testing.T) (*moveNet, cli.JobView) {
		n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
		v := n.delegated(t, "mini")
		p, _ := n.peers["mini"].open()
		if err := p.runner.Stop(t.Context(), v.ID); err != nil {
			t.Fatal(err)
		}
		if got := n.record(t, "mini", v.ID); got.State != job.Stopped {
			t.Fatalf("state = %s, want stopped", got.State)
		}
		return n, v
	}
	t.Run("forgets it whole", func(t *testing.T) {
		n, v := stopped(t)
		if _, err := n.fleet("mini").Clean(t.Context(), v.ID, false); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(n.peers["mini"].store().Dir(v.ID)); !os.IsNotExist(err) {
			t.Fatalf("the Job directory is still there: %v", err)
		}
	})
	t.Run("refuses unsaved changes", func(t *testing.T) {
		n, v := stopped(t)
		n.writeInto(t, "mini", v, "notes.txt", "mine")
		_, err := n.fleet("mini").Clean(t.Context(), v.ID, false)
		requireCode(t, err, domain.CodeInvalidTransition)
		if got := n.record(t, "mini", v.ID); got.State != job.Stopped {
			t.Fatalf("the refused clean changed the record: %s", got.State)
		}
		if _, err := n.fleet("mini").Clean(t.Context(), v.ID, true); err != nil {
			t.Fatalf("force: %v", err)
		}
	})
	t.Run("refuses commits no ref keeps", func(t *testing.T) {
		n, v := stopped(t)
		wt := n.peers["mini"].store().WorktreeDir(v.ID, 1)
		runGit(t, wt, "commit", "--allow-empty", "-m", "unpublished")
		_, err := n.fleet("mini").Clean(t.Context(), v.ID, false)
		requireCode(t, err, domain.CodeInvalidTransition)
		runGit(t, wt, "branch", "keep", "HEAD")
		if _, err := n.fleet("mini").Clean(t.Context(), v.ID, false); err != nil {
			t.Fatalf("commits in a branch: %v", err)
		}
	})
}

// A failed or lost Job has no agent left: it is cleaned like a stopped one, with
// the same protection of what nothing else holds.
func TestCleanOfAFailedOrLostJobKeepsTheProtectionsOfAStoppedOne(t *testing.T) {
	for _, state := range []job.State{job.Failed, job.Lost} {
		ended := func(t *testing.T) (*moveNet, cli.JobView) {
			n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
			v := n.delegated(t, "mini")
			p, _ := n.peers["mini"].open()
			if err := p.runner.Stop(t.Context(), v.ID); err != nil {
				t.Fatal(err)
			}
			if err := p.store.WithLock(v.ID, func(j *job.Job) error { j.State = state; return nil }); err != nil {
				t.Fatal(err)
			}
			return n, v
		}
		t.Run(string(state)+" forgets it whole", func(t *testing.T) {
			n, v := ended(t)
			if _, err := n.fleet("mini").Clean(t.Context(), v.ID, false); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(n.peers["mini"].store().Dir(v.ID)); !os.IsNotExist(err) {
				t.Fatalf("the Job directory is still there: %v", err)
			}
		})
		t.Run(string(state)+" refuses unsaved changes", func(t *testing.T) {
			n, v := ended(t)
			n.writeInto(t, "mini", v, "notes.txt", "mine")
			_, err := n.fleet("mini").Clean(t.Context(), v.ID, false)
			requireCode(t, err, domain.CodeInvalidTransition)
			if _, err := n.fleet("mini").Clean(t.Context(), v.ID, true); err != nil {
				t.Fatalf("force: %v", err)
			}
		})
		t.Run(string(state)+" refuses commits no ref keeps", func(t *testing.T) {
			n, v := ended(t)
			wt := n.peers["mini"].store().WorktreeDir(v.ID, 1)
			runGit(t, wt, "commit", "--allow-empty", "-m", "unpublished")
			_, err := n.fleet("mini").Clean(t.Context(), v.ID, false)
			requireCode(t, err, domain.CodeInvalidTransition)
		})
	}
}

// A Job recorded as lost whose session is in fact there is not cleaned under its agent.
func TestCleanOfALostJobWhoseAgentStillRunsIsRefused(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	p, _ := n.peers["mini"].open()
	if err := p.store.WithLock(v.ID, func(j *job.Job) error { j.State = job.Lost; return nil }); err != nil {
		t.Fatal(err)
	}
	_, err := n.fleet("mini").Clean(t.Context(), v.ID, true)
	requireCode(t, err, domain.CodeInvalidTransition)
	if !strings.Contains(err.Error(), "still runs") {
		t.Fatalf("err = %v", err)
	}
}

// A Job is stopped for a moment while it starts, arrives or leaves on a move:
// a clean then must neither delete it under that operation nor race it.
func TestCleanDoesNotTakeAStoppedJobThatAStartOrAMoveIsInTheMiddleOf(t *testing.T) {
	stopped := func(t *testing.T) (*moveNet, cli.JobView, *peer) {
		n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
		v := n.delegated(t, "mini")
		p, _ := n.peers["mini"].open()
		if err := p.runner.Stop(t.Context(), v.ID); err != nil {
			t.Fatal(err)
		}
		return n, v, p
	}
	t.Run("never launched: a start in progress, or one that died", func(t *testing.T) {
		n, v, p := stopped(t)
		if err := p.store.WithLock(v.ID, func(j *job.Job) error { j.Launch = nil; return nil }); err != nil {
			t.Fatal(err)
		}
		_, err := n.fleet("mini").Clean(t.Context(), v.ID, false)
		requireCode(t, err, domain.CodeInvalidTransition)
		if !strings.Contains(err.Error(), "never launched") {
			t.Fatalf("err = %v", err)
		}
		if _, err := n.fleet("mini").Clean(t.Context(), v.ID, true); err != nil {
			t.Fatalf("force: %v", err)
		}
	})
	t.Run("waits for whoever holds the start lock", func(t *testing.T) {
		n, v, p := stopped(t)
		release, err := p.store.LockStart(v.ID)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := n.fleet("mini").Clean(t.Context(), v.ID, false); done <- err }()
		select {
		case err := <-done:
			release()
			t.Fatalf("clean ran while a start or a move held the Job: %v", err)
		case <-time.After(300 * time.Millisecond):
		}
		release()
		if err := <-done; err != nil {
			t.Fatalf("after the lock: %v", err)
		}
	})
}

func TestCleanOfAJobThatLivesOnAnotherPeerSaysWhereItIsAndHowToCleanIt(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	_, err := n.fleet("laptop").Clean(t.Context(), v.ID, false)
	requireCode(t, err, domain.CodeNotFound)
	if !strings.Contains(err.Error(), "mini") || !strings.Contains(err.Error(), "stop "+v.ID) || strings.Contains(err.Error(), "Clean it there") {
		t.Fatalf("a running Job must be stopped first: %v", err)
	}
	if got := n.record(t, "mini", v.ID); got.State == job.Done {
		t.Fatal("a remote clean must not purge")
	}
	_, err = n.fleet("laptop").Clean(t.Context(), "job-aaaaaaaaaa", false)
	requireCode(t, err, domain.CodeNotFound)
}

func TestPsDropsTheMovedRecordOfAJobCleanedAtItsDestination(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "laptop")
	mustMove(t, n.fleet("laptop"), cli.MoveRequest{ID: v.ID, To: "mini"})
	n.done(t, "mini", v.ID)
	if _, err := n.fleet("mini").Clean(t.Context(), v.ID, true); err != nil {
		t.Fatal(err)
	}
	list, err := n.fleet("laptop").List(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if rows := rowsOf(list, v.ID); len(rows) != 0 {
		t.Fatalf("an orphan pointer is listed: %+v", rows)
	}
}

func TestHideMovedKeepsThePointerNobodyConfirmedAndFollowsChains(t *testing.T) {
	moved := func(peer, to string) cli.JobView {
		return cli.JobView{ID: "job-aaaaaaaaaa", Peer: peer, State: string(job.Moved), MovedTo: to}
	}
	t.Run("the destination did not answer or was not asked", func(t *testing.T) {
		got := hideMoved([]cli.JobView{moved("a", "b")}, map[string]bool{"a": true, "b": false}, nil)
		if len(got) != 1 || !strings.Contains(got[0].Problem, "unconfirmed") {
			t.Fatalf("got %+v", got)
		}
		got = hideMoved([]cli.JobView{moved("a", "outside")}, map[string]bool{"a": true}, nil)
		if len(got) != 1 || !strings.Contains(got[0].Problem, "unconfirmed") {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("the destination answered and has a record: the pointer stays", func(t *testing.T) {
		got := hideMoved([]cli.JobView{moved("a", "b"), moved("b", "c")}, map[string]bool{"a": true, "b": true, "c": false}, nil)
		if len(got) != 2 {
			t.Fatalf("got %+v", got)
		}
	})
	// mini is "mac-mini" to discovery and "Mac-mini" in its own rows: the
	// pointer of the laptop, recorded with the discovery name, finds its record.
	t.Run("the destination answers under another name than its rows", func(t *testing.T) {
		jobs := []cli.JobView{moved("laptop", "mac-mini"), moved("Mac-mini", "omarch")}
		got := hideMoved(jobs, map[string]bool{"laptop": true, "mac-mini": true, "omarch": false}, map[string]string{"mac-mini": "mac-mini"})
		if len(got) != 2 {
			t.Fatalf("the pointer to a record that is there was dropped: %+v", got)
		}
		got = hideMoved(jobs, map[string]bool{"laptop": true, "mini": true, "omarch": false}, map[string]string{"mac-mini": "mini"})
		if len(got) != 2 || got[0].Problem != "" {
			t.Fatalf("an ssh alias: %+v", got)
		}
	})
	t.Run("a chain that ends in nothing is dropped whole", func(t *testing.T) {
		got := hideMoved([]cli.JobView{moved("a", "b"), moved("b", "c")}, map[string]bool{"a": true, "b": true, "c": true}, nil)
		if len(got) != 0 {
			t.Fatalf("got %+v", got)
		}
	})
}

// The Job moved from the laptop to mini and was cleaned on mini: the record of
// the move on the laptop is all that is left, and clean on mini says so.
func TestCleanOfAJobWhoseOnlyRecordIsAMoveOnAnotherPeerSaysWhereItIs(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "laptop")
	mustMove(t, n.fleet("laptop"), cli.MoveRequest{ID: v.ID, To: "mini"})
	n.done(t, "mini", v.ID)
	if _, err := n.fleet("mini").Clean(t.Context(), v.ID, true); err != nil {
		t.Fatal(err)
	}
	_, err := n.fleet("mini").Clean(t.Context(), v.ID, false)
	requireCode(t, err, domain.CodeNotFound)
	if !strings.Contains(err.Error(), "on laptop (moved)") || !strings.Contains(err.Error(), "Clean it there: ssh") {
		t.Fatalf("err = %v", err)
	}
}

func TestCleanOfAJobWhosePeersDidNotAnswerKeepsThatError(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	n.cutNext("mini", wire.OpShow, false)
	_, err := n.fleet("laptop").Clean(t.Context(), v.ID, false)
	requireCode(t, err, domain.CodePeerNoAnswer)
}

func TestCleanOfAFinishedJobOnAnotherPeerSaysToCleanItThere(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	n.done(t, "mini", v.ID)
	_, err := n.fleet("laptop").Clean(t.Context(), v.ID, false)
	if err == nil || !strings.Contains(err.Error(), "Clean it there: ssh") || !strings.Contains(err.Error(), "clean "+v.ID) {
		t.Fatalf("a finished Job is cleaned where it is: %v", err)
	}
}

func TestCleanOfALostJobOnAnotherPeerSaysToCleanItThere(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	n.done(t, "mini", v.ID)
	p, _ := n.peers["mini"].open()
	if err := p.store.WithLock(v.ID, func(j *job.Job) error { j.State = job.Lost; return nil }); err != nil {
		t.Fatal(err)
	}
	_, err := n.fleet("laptop").Clean(t.Context(), v.ID, false)
	if err == nil || strings.Contains(err.Error(), "still active") || !strings.Contains(err.Error(), "Clean it there") {
		t.Fatalf("a lost Job is cleaned where it is, not active: %v", err)
	}
}
