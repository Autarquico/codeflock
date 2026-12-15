//go:build realcli && (linux || darwin)

package remote_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/remote"
	"github.com/Autarquico/codeflock/internal/peer/wire"
)

// legacyRelease is the last release before peers said their version.
const legacyRelease = "v0.5.0-beta.3"

// execDialer runs `cflk peer` of a binary on this machine.
type execDialer struct{ binary, home string }

func (e execDialer) Dial(ctx context.Context, _ discovery.Peer, args ...string) (remote.Conn, error) {
	cmd := exec.CommandContext(ctx, e.binary, append([]string{"peer"}, args...)...) //nolint:gosec // the release installed by the test
	cmd.Env = append(os.Environ(), "HOME="+e.home)
	in, err := cmd.StdinPipe()
	if err != nil {
		return remote.Conn{}, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return remote.Conn{}, err
	}
	if err := cmd.Start(); err != nil {
		return remote.Conn{}, err
	}
	return remote.Conn{In: in, Out: out, Wait: cmd.Wait}, nil
}

// TestAReal05PeerIsRecognisedAndSaysItsVersion installs the 0.5 release with its
// installer (network) and asks it as a peer of this version would.
func TestAReal05PeerIsRecognisedAndSaysItsVersion(t *testing.T) {
	dir := t.TempDir()
	install := exec.CommandContext(t.Context(), "sh", "-c",
		"curl -fsSL https://github.com/Autarquico/codeflock/releases/download/"+legacyRelease+"/install.sh | sh")
	install.Env = append(os.Environ(), "CFLK_VERSION="+legacyRelease, "CFLK_INSTALL_DIR="+dir, "HOME="+dir)
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("installing %s: %v\n%s", legacyRelease, err, out)
	}
	was := remote.Version
	remote.Version = "0.6.0"
	t.Cleanup(func() { remote.Version = was })

	d := execDialer{binary: filepath.Join(dir, "cflk"), home: dir}
	_, _, err := remote.Call(t.Context(), d, discovery.Peer{Name: "old"}, wire.Request{Op: wire.OpPS}, nil)
	var e *domain.Error
	if !asDomain(err, &e) || e.Code != domain.CodeVersionIncompatible || e.Details["version"] != "0.5.0-beta.3" {
		t.Fatalf("ps to a 0.5: %v (%+v)", err, e)
	}
}

func asDomain(err error, target **domain.Error) bool {
	e, ok := err.(*domain.Error) //nolint:errorlint // Call returns it unwrapped
	*target = e
	return ok
}
