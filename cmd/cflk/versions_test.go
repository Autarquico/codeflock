package main

import (
	"bufio"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/remote/remotetest"
	"github.com/Autarquico/codeflock/internal/peer/wire"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
	"github.com/Autarquico/codeflock/internal/worker/doctor"
)

// peerOf answers as a peer that runs version: a hello with it, and to
// anything else the refusal of its generation. A 0.5 knows no version field
// and says so; a later one says the minor versions differ.
func peerOf(name, version string) remotetest.ServeFunc {
	return func(_ context.Context, in io.Reader, out io.Writer) error {
		line, _ := bufio.NewReader(in).ReadString('\n')
		_, _ = io.Copy(io.Discard, in)
		resp := wire.Response{Hello: &wire.Hello{Name: name, Version: version, Harnesses: []string{"claude", "codex"}}}
		switch {
		case strings.Contains(line, `"op":"hello"`):
		case strings.HasPrefix(version, "0.5"):
			resp = wire.Response{Error: &wire.Error{Code: string(domain.CodeInvalidRequest), Message: `header: unknown field "version"`}}
		default:
			resp = wire.Response{Error: &wire.Error{Code: string(domain.CodeVersionIncompatible), Message: "peers talk only within the same minor version"}}
		}
		return wire.WriteResponse(out, resp, nil)
	}
}

func dialsTo(n *moveNet, peer string) int {
	count := 0
	for _, d := range n.dialer.Dialed {
		if d.Peer == peer {
			count++
		}
	}
	return count
}

func TestAPeerOf05IsOutdatedAndAskedOnlyForItsVersion(t *testing.T) {
	remoteVersion(t, "0.6.0")
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini", "old")
	n.dialer.Peers["old"] = peerOf("old", "0.5.0")

	list, err := n.fleet("laptop").List(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Unreachable) != 1 {
		t.Fatalf("unreachable = %+v", list.Unreachable)
	}
	u := list.Unreachable[0]
	if u.Peer != "old" || !u.Outdated || u.Version != "0.5.0" || !strings.Contains(u.Problem, "install.sh | CFLK_VERSION=v0.6.0 sh") {
		t.Errorf("old = %+v", u)
	}
	if got := dialsTo(n, "old"); got != 2 {
		t.Errorf("old was asked %d times: a ps that it refuses and a hello", got)
	}

	peers, err := n.fleet("laptop").Peers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range peers {
		switch p.Name {
		case "old":
			if !p.Reachable || !p.Outdated || p.Version != "0.5.0" {
				t.Errorf("old = %+v", p)
			}
		default:
			if p.Outdated || p.Version != "0.6.0" {
				t.Errorf("%s = %+v", p.Name, p)
			}
		}
	}
}

func TestALaterPeerIsOutdatedAndTheHintSaysToUpdateThisOne(t *testing.T) {
	remoteVersion(t, "0.6.0")
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "new")
	n.dialer.Peers["new"] = peerOf("new", "0.7.1")

	list, err := n.fleet("laptop").List(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Unreachable) != 1 || !list.Unreachable[0].Outdated || !strings.Contains(list.Unreachable[0].Problem, "update this peer to 0.7.1") {
		t.Errorf("unreachable = %+v", list.Unreachable)
	}
}

func TestALocalBuildTalksToEveryVersion(t *testing.T) {
	remoteVersion(t, "dev")
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	peers, err := n.fleet("laptop").Peers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range peers {
		if p.Outdated || p.Version != "dev" {
			t.Errorf("%s = %+v", p.Name, p)
		}
	}
}

func TestRunOnAnyGoesOnlyToAPeerOfThisMinorVersion(t *testing.T) {
	stubHarnessesOnPath(t)
	remoteVersion(t, "0.6.0")
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "new")
	n.dialer.Peers["new"] = peerOf("new", "0.7.0") // no Jobs: the fewest
	n.started(t, "laptop")

	v, err := n.fleet("laptop").Run(t.Context(), cli.RunRequest{Prompt: "work", On: "any"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Peer != "laptop" {
		t.Errorf("the Job went to %s", v.Peer)
	}
}

func TestAMoveToAPeerOfAnotherMinorVersionStopsNothing(t *testing.T) {
	remoteVersion(t, "0.6.0")
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "new")
	n.dialer.Peers["new"] = peerOf("new", "0.7.0")
	v := n.started(t, "laptop")

	_, err := n.fleet("laptop").Move(t.Context(), cli.MoveRequest{ID: v.ID, To: "new"})
	if codeOf(err) != domain.CodeVersionIncompatible {
		t.Fatalf("move to another minor version: %v", err)
	}
	if got := n.record(t, "laptop", v.ID); got.State != job.Running || got.Move != nil {
		t.Errorf("the Job = %+v", got)
	}
	if got := dialsTo(n, "new"); got != 1 {
		t.Errorf("new was asked %d times: only its version", got)
	}
}

func TestTheDatesOfAJobTravelWithIt(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "a", "b", "c")
	v := n.started(t, "a")
	created := n.record(t, "a", v.ID).CreatedAt
	if _, err := time.Parse(time.RFC3339, created); err != nil || !strings.HasSuffix(created, "Z") {
		t.Fatalf("created_at = %q", created)
	}
	mustMove(t, n.fleet("a"), cli.MoveRequest{ID: v.ID, To: "b"})
	eventually(t, "b runs it", func() bool { return n.record(t, "b", v.ID).SessionID != "" })
	mustMove(t, n.fleet("b"), cli.MoveRequest{ID: v.ID, To: "c"})

	got, err := n.fleet("a").Show(t.Context(), v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Peer != "c" || got.CreatedAt != created || len(got.History) != 3 {
		t.Fatalf("show = %+v", got)
	}
	for i, s := range got.History {
		if s.Gen != i+1 || s.At == "" {
			t.Errorf("history[%d] = %+v", i, s)
		}
	}
}

func TestAJobOf05HasNoDatesAndShowsAllTheSame(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "a")
	v := n.started(t, "a")
	p, err := n.peers["a"].open()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.store.WithLock(v.ID, func(j *job.Job) error {
		j.CreatedAt = ""
		for i := range j.History {
			j.History[i].At = ""
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := n.fleet("a").Show(t.Context(), v.ID)
	if err != nil || got.CreatedAt != "" || len(got.History) != 1 || got.History[0].At != "" {
		t.Fatalf("show = %+v, %v", got, err)
	}
}

func TestAJobOnlyAnOutdatedPeerCouldHoldSaysHowToUpdateIt(t *testing.T) {
	remoteVersion(t, "0.6.0")
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "old")
	n.dialer.Peers["old"] = peerOf("old", "0.5.0")

	_, err := n.fleet("laptop").Show(t.Context(), "job-aaaaaaaaaa")
	if codeOf(err) != domain.CodeVersionIncompatible || !strings.Contains(err.Error(), "install.sh | CFLK_VERSION=v0.6.0 sh") {
		t.Errorf("show: %v", err)
	}
}

func TestTheDoctorNamesThePeersOfAnotherMinorAndWhatToDo(t *testing.T) {
	remoteVersion(t, "0.6.0")
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini", "old")
	n.dialer.Peers["old"] = peerOf("old", "0.5.0")
	peers, err := n.fleet("laptop").Peers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c := peerVersions(peers)
	if c.Status != doctor.ComponentWarn || !strings.Contains(c.Message, "old runs 0.5.0") || strings.Contains(c.Message, "mini") ||
		!strings.Contains(c.Action, "install.sh | CFLK_VERSION=v0.6.0 sh") {
		t.Errorf("doctor = %+v", c)
	}
	if c := peerVersions(peers[:0]); c.Status != doctor.ComponentOK {
		t.Errorf("no peers = %+v", c)
	}
}
