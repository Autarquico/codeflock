package main

import (
	"bufio"
	"context"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/remote"
	"github.com/Autarquico/codeflock/internal/peer/remote/remotetest"
	"github.com/Autarquico/codeflock/internal/peer/wire"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
)

// installs records the releases a peer was asked to install, and installs them.
type installs struct {
	mu       sync.Mutex
	releases []string
}

func (in *installs) install(_ context.Context, release string) (wire.Upgrade, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.releases = append(in.releases, release)
	return wire.Upgrade{From: remote.Version, To: strings.TrimPrefix(release, "v")}, nil
}

func (in *installs) got() []string {
	in.mu.Lock()
	defer in.mu.Unlock()
	return append([]string(nil), in.releases...)
}

// upgradable answers as a peer that runs version and takes an upgrade; with
// lose, it installs and closes without answering.
func upgradable(name string, version *string, lose bool) remotetest.ServeFunc {
	return func(_ context.Context, in io.Reader, out io.Writer) error {
		req, _, err := wire.ReadRequest(bufio.NewReader(in))
		if err != nil {
			return err
		}
		switch req.Op {
		case wire.OpHello:
			return wire.WriteResponse(out, wire.Response{Hello: &wire.Hello{Name: name, Version: *version, Harnesses: []string{}}}, nil)
		case wire.OpUpgrade:
			from := *version
			*version = strings.TrimPrefix(req.Release, "v")
			if lose {
				return io.ErrUnexpectedEOF
			}
			return wire.WriteResponse(out, wire.Response{Upgrade: &wire.Upgrade{From: from, To: *version}}, nil)
		}
		return wire.WriteResponse(out, wire.Response{Error: &wire.Error{Code: string(domain.CodeVersionIncompatible), Message: "another version"}}, nil)
	}
}

func resultOf(t *testing.T, results []cli.UpgradeResult, peer string) cli.UpgradeResult {
	t.Helper()
	for _, r := range results {
		if r.Peer == peer {
			return r
		}
	}
	t.Fatalf("no result for %s in %+v", peer, results)
	return cli.UpgradeResult{}
}

func TestUpgradeAllInstallsTheReleaseOnEveryPeerAndThisOneLast(t *testing.T) {
	remoteVersion(t, "0.6.1")
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	var laptop, mini installs
	n.peers["laptop"].over.upgrade = laptop.install
	n.peers["mini"].over.upgrade = mini.install

	results, err := n.fleet("laptop").Upgrade(t.Context(), cli.UpgradeRequest{All: true, Version: "v0.6.2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || results[1].Peer != "laptop" || !results[1].This {
		t.Fatalf("results = %+v", results)
	}
	for _, r := range results {
		if !r.Done || r.From != "0.6.1" || r.To != "0.6.2" || r.Problem != "" {
			t.Errorf("%s = %+v", r.Peer, r)
		}
	}
	if got := mini.got(); len(got) != 1 || got[0] != "v0.6.2" {
		t.Errorf("mini installed %v", got)
	}
	if got := laptop.got(); len(got) != 1 || got[0] != "v0.6.2" {
		t.Errorf("laptop installed %v", got)
	}
}

func TestUpgradeBringsAPeerOfAnotherMinorToThisVersion(t *testing.T) {
	remoteVersion(t, "0.7.0")
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "old")
	version := "0.6.0"
	n.dialer.Peers["old"] = upgradable("old", &version, false)

	results, err := n.fleet("laptop").Upgrade(t.Context(), cli.UpgradeRequest{Peers: []string{"old"}})
	if err != nil {
		t.Fatal(err)
	}
	if r := resultOf(t, results, "old"); !r.Done || r.From != "0.6.0" || r.To != "0.7.0" || len(results) != 1 {
		t.Errorf("results = %+v", results)
	}
	if version != "0.7.0" {
		t.Errorf("old runs %s", version)
	}
}

func TestAPeerAlreadyOnTheReleaseIsLeftAlone(t *testing.T) {
	remoteVersion(t, "0.6.1")
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	var mini installs
	n.peers["mini"].over.upgrade = mini.install

	results, err := n.fleet("laptop").Upgrade(t.Context(), cli.UpgradeRequest{All: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if !r.Already || r.Done {
			t.Errorf("%s = %+v", r.Peer, r)
		}
	}
	if len(mini.got()) != 0 {
		t.Errorf("mini installed %v", mini.got())
	}
}

func TestADryRunInstallsNothing(t *testing.T) {
	remoteVersion(t, "0.7.0")
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "old")
	version := "0.6.0"
	n.dialer.Peers["old"] = upgradable("old", &version, false)
	var laptop installs
	n.peers["laptop"].over.upgrade = laptop.install

	results, err := n.fleet("laptop").Upgrade(t.Context(), cli.UpgradeRequest{All: true, Version: "v0.7.1", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if r := resultOf(t, results, "old"); r.Done || r.From != "0.6.0" || r.To != "0.7.1" || version != "0.6.0" {
		t.Errorf("old = %+v, runs %s", r, version)
	}
	if len(laptop.got()) != 0 {
		t.Errorf("laptop installed %v", laptop.got())
	}
}

func TestAnUpgradeWhoseAnswerIsLostIsConfirmedWithAHello(t *testing.T) {
	remoteVersion(t, "0.7.0")
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "old")
	version := "0.6.0"
	n.dialer.Peers["old"] = upgradable("old", &version, true)

	results, err := n.fleet("laptop").Upgrade(t.Context(), cli.UpgradeRequest{Peers: []string{"old"}})
	if err != nil {
		t.Fatal(err)
	}
	if r := resultOf(t, results, "old"); !r.Done || r.Problem != "" {
		t.Errorf("old = %+v", r)
	}
}

func TestALocalBuildMustSayWhichReleaseToInstall(t *testing.T) {
	remoteVersion(t, "dev")
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	if _, err := n.fleet("laptop").Upgrade(t.Context(), cli.UpgradeRequest{All: true}); codeOf(err) != domain.CodeInvalidRequest {
		t.Errorf("upgrade from a local build: %v", err)
	}
	if _, err := n.fleet("laptop").Upgrade(t.Context(), cli.UpgradeRequest{}); codeOf(err) != domain.CodeInvalidRequest {
		t.Errorf("upgrade of no peer: %v", err)
	}
}

func TestAPeerTakesAnUpgradeFromAnyVersion(t *testing.T) {
	remoteVersion(t, "0.6.0")
	l := isolated(t)
	var here installs
	l.over.upgrade = here.install
	out, _, code := serveCommand(t, l, `{"op":"upgrade","release":"v0.7.0"}`+"\n", "peer")
	resp, _, err := wire.ReadResponse(strings.NewReader(out))
	if code != 0 || err != nil || resp.Upgrade == nil || resp.Upgrade.To != "0.7.0" {
		t.Fatalf("upgrade without a version: exit %d, %q, %v", code, out, err)
	}
	if got := here.got(); len(got) != 1 || got[0] != "v0.7.0" {
		t.Errorf("installed %v", got)
	}
}
