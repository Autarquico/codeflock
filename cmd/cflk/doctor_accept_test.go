//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/remote/remotetest"
)

// --- Scenario: Doctor no pregunta -------------------------------------------

// The whole `cflk doctor`, composed as main does: it lists the peers, here and
// over ssh, and asks none of them for its quota.
func TestPlanQuota_DoctorNoPreguntaPorElComandoCompleto(t *testing.T) {
	api := newPlanAPI(t, fixtures(claudeFixture(t), codexFixture(t)))
	newPeer := func() acceptPeer {
		p := newAcceptPeer(t, planConfig(t, ""), api.seams().withToken(fixed("tok")), "claude", "codex")
		writeCodexLogin(t, p.codexHome, "chatgpt")
		return p
	}
	mini, laptop := newPeer(), newPeer()
	dialer := &remotetest.Dialer{Peers: map[string]remotetest.ServeFunc{"mini": mini.servePeer}}
	f := laptop.fleet()
	f.transport, f.windows = sshAttach{dialer}, &windowLog{}
	f.discover = func(context.Context) (discovery.Result, error) {
		return discovery.Result{Peers: []discovery.Peer{{ID: "nmini", Name: "mini", Host: "mini.ts.net", Online: true}}}, nil
	}
	// The checks of this machine find no tool of the real one, nor its data.
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	var out, errOut bytes.Buffer
	opts := cli.Options{Doctor: checkWithPeers(f), Jobs: f, Roster: f.Roster}
	if code := cli.RunContextWith(t.Context(), opts, []string{"doctor"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("cflk doctor = %d: %s %s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "peer:mini") || !strings.Contains(out.String(), "responde (hello)") {
		t.Fatalf("the doctor did not reach the peer:\n%s", out.String())
	}
	if api.total() != 0 {
		t.Errorf("the doctor made %d requests to the plan APIs", api.total())
	}
	for _, p := range []acceptPeer{laptop, mini} {
		if _, err := os.Stat(filepath.Join(p.root, "quota")); !os.IsNotExist(err) {
			t.Errorf("the doctor left a quota cache directory (%v)", err)
		}
	}

	// The same fleet, asked for its quota, does ask and write: the test is live.
	if _, err := f.Peers(t.Context()); err != nil || api.total() == 0 {
		t.Errorf("peers: %d requests, %v", api.total(), err)
	}
	if _, err := os.Stat(filepath.Join(laptop.root, "quota")); err != nil {
		t.Errorf("peers wrote no cache: %v", err)
	}
}
