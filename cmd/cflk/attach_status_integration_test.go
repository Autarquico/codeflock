//go:build integration && (linux || darwin)

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/adapters/runtime/tmux"
	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/peer/job"
)

// movedHere is a running Job of the peer omarch02 that was on mac-mini before.
func movedHere(t *testing.T) (*localJobs, *peer, job.Job) {
	t.Helper()
	repoWithOrigin(t)
	l := peerNamed(t, "omarch02", fake, neverEnds)
	v, err := l.Run(t.Context(), cli.RunRequest{Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := l.open()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.store.WithLock(v.ID, func(j *job.Job) error {
		j.History = []job.Entry{{Gen: 1, Peer: "mac-mini"}, {Gen: 2, Peer: "omarch02"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return l, p, mustGet(t, p, v.ID)
}

// sessionOption is what the session entered by attach sets for itself, "" if nothing.
func sessionOption(t *testing.T, l *localJobs, id, option string) string {
	t.Helper()
	_, attach, err := l.attachCommand(t.Context(), id, false)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(attach.Args, "attach-session")
	if i < 0 {
		t.Fatalf("not an attach command: %v", attach.Args)
	}
	args := append(slices.Clone(attach.Args[:i]), "show-options", "-v", "-t", attach.Args[len(attach.Args)-1]+":", option)
	cmd := exec.CommandContext(t.Context(), attach.Path, args...) //nolint:gosec // the tmux of the attach command
	cmd.Env = attach.Env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("tmux %v: %v", args, err)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func TestAttachCommand_GivesTheSessionTheStatusLineOfTheJob(t *testing.T) {
	l, p, j := movedHere(t)

	if got := sessionOption(t, l, j.ID, "status"); got != "2" {
		t.Errorf("status = %q", got)
	}
	line := sessionOption(t, l, j.ID, "status-format[1]")
	for _, want := range []string{"omarch02 <- mac-mini", p.store.WaitingPath(j.ID, j.Launch.ID)} {
		if !strings.Contains(line, want) {
			t.Errorf("status-format[1] = %q, without %q", line, want)
		}
	}
}

func TestAttachCommand_GoesOnWithoutTheStatusLine(t *testing.T) {
	l, p, j := movedHere(t)
	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	// A tmux that refuses to show the second line. It has to be called tmux.
	refusing := filepath.Join(t.TempDir(), "tmux")
	script := "#!/bin/sh\ncase \"$*\" in *' status 2') exit 1 ;; esac\nexec '" + tmuxPath + "' \"$@\"\n"
	if err := os.WriteFile(refusing, []byte(script), 0o700); err != nil { //nolint:gosec // a script of the test
		t.Fatal(err)
	}
	if p.tmux, err = tmux.New(tmux.Options{Socket: tmux.SocketName(p.root), Binary: refusing}); err != nil {
		t.Fatal(err)
	}

	// sessionOption fails the test if attachCommand returns an error.
	if got := sessionOption(t, l, j.ID, "status"); got != "" {
		t.Errorf("status = %q, so the line did not fail", got)
	}
}
