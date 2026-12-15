package remote

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/wire"
)

// Version is the cflk version this peer sends with its requests and compares
// with the others'. The binary sets it from its build.
var Version = "dev"

// versionPattern is a version that can travel in an argv.
var versionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`)

// firstWithUpgrade is the first minor version whose peers take `cflk peers upgrade`.
var firstWithUpgrade = wire.MinorVersion{Major: 0, Minor: 6}

// CheckVersion asks peer its version with a hello and fails with
// CF_VERSION_INCOMPATIBLE if it is of another minor version: for an order that
// must not start (stop an agent, say) when the peer it ends at would refuse it.
func CheckVersion(ctx context.Context, d Dialer, peer discovery.Peer) error {
	resp, _, err := Call(ctx, d, peer, wire.Request{Op: wire.OpHello}, nil)
	if err != nil {
		return err
	}
	if theirs := cleanText(resp.Hello.Version); !wire.Compatible(theirs, Version) {
		return domain.NewError(domain.CodeVersionIncompatible, IncompatibleMessage(peer.Name, theirs), map[string]any{"version": theirs})
	}
	return nil
}

// stamp puts this peer's version on a request that carries one.
func stamp(req wire.Request) wire.Request {
	if wire.CarriesVersion(req.Op) && req.Version == "" {
		req.Version = Version
	}
	return req
}

// refusedVersion reports whether a peer's error is the refusal of our version:
// CF_VERSION_INCOMPATIBLE, or the complaint of a 0.5, which knows no version field.
func refusedVersion(e *wire.Error) bool {
	return e.Code == string(domain.CodeVersionIncompatible) ||
		e.Code == string(domain.CodeInvalidRequest) && strings.Contains(e.Message, `unknown field "version"`)
}

// incompatible is the error for a peer that refused our version. A hello, which
// every version answers, says which one it runs; the error carries it in
// Details["version"] (empty if the hello failed too) and says how to put both
// peers on the same minor version.
func incompatible(ctx context.Context, d Dialer, peer discovery.Peer) error {
	theirs := ""
	if resp, _, err := Call(ctx, d, peer, wire.Request{Op: wire.OpHello}, nil); err == nil && resp.Hello != nil {
		theirs = cleanText(resp.Hello.Version)
	}
	return domain.NewError(domain.CodeVersionIncompatible, IncompatibleMessage(peer.Name, theirs), map[string]any{"version": theirs})
}

// IncompatibleMessage says that peer runs another minor version and how to
// fix it: the peer that is behind is the one to update.
func IncompatibleMessage(peer, theirs string) string {
	shown := theirs
	if shown == "" {
		shown = "an older version"
	}
	msg := fmt.Sprintf("peer %s runs cflk %s and this one %s: peers talk only within the same minor version; ", peer, shown, Version)
	return msg + UpdateHint(peer, theirs)
}

// UpdateHint is how to bring peer, which runs theirs, to the minor version of
// this one, or this one to theirs when it is ahead.
func UpdateHint(peer, theirs string) string {
	t, theirsOK := wire.MinorOf(theirs)
	o, oursOK := wire.MinorOf(Version)
	if theirsOK && oursOK && o.Before(t) {
		return fmt.Sprintf("update this peer to %s", theirs)
	}
	if theirsOK && !t.Before(firstWithUpgrade) {
		return fmt.Sprintf("update it with `cflk peers upgrade %s`", peer)
	}
	if !oursOK {
		return "install on it the version this peer runs"
	}
	return fmt.Sprintf("update it on %s with `curl -fsSL https://github.com/Autarquico/codeflock/releases/download/v%[2]s/install.sh | CFLK_VERSION=v%[2]s sh`",
		peer, strings.TrimPrefix(Version, "v"))
}
