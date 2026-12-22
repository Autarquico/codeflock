//go:build integration && (linux || darwin)

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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

// attachedScreen runs argv in a terminal of another tmux server and returns the
// reader of the lines of its screen.
func attachedScreen(t *testing.T, argv []string) func() []string {
	t.Helper()
	socket := tmux.SocketName(t.TempDir())
	outer, err := tmux.New(tmux.Options{Socket: socket})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outer.KillServer(context.WithoutCancel(t.Context())) })
	run := func(args ...string) string {
		out, err := exec.CommandContext(t.Context(), "tmux", append([]string{"-L", socket, "-f", "/dev/null"}, args...)...).CombinedOutput() //nolint:gosec // the tmux of the test
		if err != nil {
			t.Fatalf("tmux %v: %v (%s)", args, err, out)
		}
		return strings.TrimSuffix(string(out), "\n")
	}
	run(append([]string{"new-session", "-d", "-s", "screen", "-x", "250", "-y", "10"}, argv...)...)
	return func() []string { return strings.Split(run("capture-pane", "-p", "-t", "=screen:"), "\n") }
}

func TestAttach_EntersWithOnlyTheFirstBarWhenTheStatusLineFails(t *testing.T) {
	l, p, j := movedHere(t)
	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	// A tmux that refuses to set options of a session. It has to be called tmux.
	refusing := filepath.Join(t.TempDir(), "tmux")
	script := "#!/bin/sh\ncase \"$*\" in *' set-option -t '*) exit 1 ;; esac\nexec '" + tmuxPath + "' \"$@\"\n"
	if err := os.WriteFile(refusing, []byte(script), 0o700); err != nil { //nolint:gosec // a script of the test
		t.Fatal(err)
	}
	if p.tmux, err = tmux.New(tmux.Options{Socket: tmux.SocketName(p.root), Binary: refusing}); err != nil {
		t.Fatal(err)
	}
	_, attach, err := l.attachCommand(t.Context(), j.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if attach.Path != refusing {
		t.Fatalf("the client is %s, not the tmux that refuses", attach.Path)
	}

	screen := attachedScreen(t, windowArgv(attach))
	// The first bar is the last line of the screen: a second one would be below it.
	var lines []string
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		lines = screen()
		if strings.HasPrefix(lines[len(lines)-1], "[cflk") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the client did not enter:\n%s", strings.Join(lines, "\n"))
		}
	}
	if got := strings.Join(lines, "\n"); strings.Contains(got, "cflk "+j.ID) {
		t.Errorf("there is a second line:\n%s", got)
	}
	if got := sessionOption(t, l, j.ID, "status"); got != "" {
		t.Errorf("status = %q, so the line did not fail", got)
	}
}
