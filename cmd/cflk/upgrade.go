package main

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/remote"
	"github.com/Autarquico/codeflock/internal/peer/upgrade"
	"github.com/Autarquico/codeflock/internal/peer/wire"
)

// upgradeTimeout is how long a peer has to download, verify and install a release.
const upgradeTimeout = 5 * time.Minute

// releaseBaseVar points the downloads of an upgrade elsewhere (tests, mirrors),
// as it does for install.sh; the signature is checked all the same.
const releaseBaseVar = "CFLK_RELEASE_BASE_URL"

// Upgrade installs a release on the peers named, or on every peer with All
// (this one last, so that the others are asked by the version that asks).
func (f *fleet) Upgrade(ctx context.Context, req cli.UpgradeRequest) ([]cli.UpgradeResult, error) {
	release, err := releaseOf(req.Version)
	if err != nil {
		return nil, err
	}
	res, err := f.discover(ctx)
	if err != nil {
		return nil, err
	}
	self, peers, err := f.upgradeTargets(res, req)
	if err != nil {
		return nil, err
	}
	want := strings.TrimPrefix(release, "v")
	var results []cli.UpgradeResult
	var pending []discovery.Peer
	for _, r := range f.ask(ctx, peers, wire.Request{Op: wire.OpHello}, f.timeout) {
		out := cli.UpgradeResult{Peer: r.peer.Name, To: want}
		switch {
		case r.err != nil:
			out.Problem = r.err.Error()
		case r.resp.Hello.Version == want:
			out.From, out.Already = want, true
		default:
			out.From = r.resp.Hello.Version
			pending = append(pending, r.peer)
		}
		results = append(results, out)
	}
	if !req.DryRun {
		for _, r := range f.ask(ctx, pending, wire.Request{Op: wire.OpUpgrade, Release: release}, upgradeTimeout) {
			f.settle(ctx, results, r, want)
		}
	}
	if self {
		results = append(results, f.upgradeSelf(ctx, release, req.DryRun))
	}
	return results, nil
}

// releaseOf is the release to install: the one asked, or this cflk's own.
func releaseOf(version string) (string, error) {
	if version == "" {
		if _, ok := wire.MinorOf(remote.Version); !ok {
			return "", invalid("this cflk is %s, not a release: say which to install with --version vX.Y.Z", remote.Version)
		}
		version = "v" + strings.TrimPrefix(remote.Version, "v")
	}
	if !upgrade.ValidRelease(version) {
		return "", invalid("%q is not a release (vX.Y.Z)", version)
	}
	return version, nil
}

// upgradeTargets are the peers an upgrade asks, and whether it includes this one.
func (f *fleet) upgradeTargets(res discovery.Result, req cli.UpgradeRequest) (self bool, peers []discovery.Peer, err error) {
	if req.All {
		for _, p := range res.Peers {
			if this, err := f.isThis(p.Name); err != nil || !this {
				peers = append(peers, p)
			}
		}
		return true, peers, nil
	}
	if len(req.Peers) == 0 {
		return false, nil, invalid("name the peers to upgrade, or --all for every one")
	}
	for _, name := range req.Peers {
		this, err := f.isThis(name)
		if err != nil {
			return false, nil, err
		}
		if this {
			self = true
			continue
		}
		p, err := findPeer(res, name)
		if err != nil {
			return false, nil, err
		}
		peers = append(peers, p)
	}
	return self, peers, nil
}

// settle records the answer of one upgrade. An answer that did not arrive is
// not a failure yet: a hello says which version the peer runs now.
func (f *fleet) settle(ctx context.Context, results []cli.UpgradeResult, r reply, want string) {
	for i := range results {
		if results[i].Peer != r.peer.Name {
			continue
		}
		switch code := codeOf(r.err); {
		case r.err == nil:
			results[i].From, results[i].Done = cmp.Or(r.resp.Upgrade.From, results[i].From), true
		case code == domain.CodePeerNoAnswer || code == domain.CodePeerUnreachable:
			hello := f.ask(ctx, []discovery.Peer{r.peer}, wire.Request{Op: wire.OpHello}, f.timeout)[0]
			if hello.err == nil && hello.resp.Hello.Version == want {
				results[i].Done = true
			} else {
				results[i].Problem = r.err.Error()
			}
		default:
			results[i].Problem = r.err.Error()
		}
	}
}

func (f *fleet) upgradeSelf(ctx context.Context, release string, dryRun bool) cli.UpgradeResult {
	name, _ := f.selfName()
	out := cli.UpgradeResult{Peer: name, This: true, From: remote.Version, To: strings.TrimPrefix(release, "v")}
	switch {
	case out.From == out.To:
		out.Already = true
	case dryRun:
	default:
		if _, err := f.local.upgradeHere(ctx, release); err != nil {
			out.Problem = err.Error()
		} else {
			out.Done = true
		}
	}
	return out
}

// upgradeHere installs release over this binary.
func (l *localJobs) upgradeHere(ctx context.Context, release string) (wire.Upgrade, error) {
	if l.over.upgrade != nil {
		return l.over.upgrade(ctx, release)
	}
	p, err := l.open()
	if err != nil {
		return wire.Upgrade{}, err
	}
	exe, err := filepath.EvalSymlinks(l.exe)
	if err != nil {
		return wire.Upgrade{}, fmt.Errorf("where this cflk is: %w", err)
	}
	r, err := upgrade.Installer{
		Exe: exe, BaseURL: os.Getenv(releaseBaseVar), Trust: upgrade.BuiltIn(),
		LockPath: filepath.Join(p.root, "upgrade.lock"),
	}.Install(ctx, release, remote.Version)
	return wire.Upgrade{From: r.From, To: r.To}, err
}

func (s peerService) Upgrade(ctx context.Context, release string) (wire.Upgrade, error) {
	return s.l.upgradeHere(ctx, release)
}
