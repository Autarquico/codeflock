//go:build linux || darwin

package main

import (
	"os"
	"strings"
	"testing"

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
		got := hideMoved([]cli.JobView{moved("a", "b")}, map[string]bool{"a": true, "b": false})
		if len(got) != 1 || !strings.Contains(got[0].Problem, "unconfirmed") {
			t.Fatalf("got %+v", got)
		}
		got = hideMoved([]cli.JobView{moved("a", "outside")}, map[string]bool{"a": true})
		if len(got) != 1 || !strings.Contains(got[0].Problem, "unconfirmed") {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("the destination answered and has a record: the pointer stays", func(t *testing.T) {
		got := hideMoved([]cli.JobView{moved("a", "b"), moved("b", "c")}, map[string]bool{"a": true, "b": true, "c": false})
		if len(got) != 2 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("a chain that ends in nothing is dropped whole", func(t *testing.T) {
		got := hideMoved([]cli.JobView{moved("a", "b"), moved("b", "c")}, map[string]bool{"a": true, "b": true, "c": true})
		if len(got) != 0 {
			t.Fatalf("got %+v", got)
		}
	})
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

func TestCleanOfALostJobOnAnotherPeerDoesNotSayItIsActive(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	n.done(t, "mini", v.ID)
	p, _ := n.peers["mini"].open()
	if err := p.store.WithLock(v.ID, func(j *job.Job) error { j.State = job.Lost; return nil }); err != nil {
		t.Fatal(err)
	}
	_, err := n.fleet("laptop").Clean(t.Context(), v.ID, false)
	if err == nil || strings.Contains(err.Error(), "still active") || !strings.Contains(err.Error(), "show "+v.ID) {
		t.Fatalf("a lost Job is not active: %v", err)
	}
}
