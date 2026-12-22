//go:build integration

package tmux

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cfruntime "github.com/Autarquico/codeflock/internal/adapters/runtime"
)

// statusRuntime is a Runtime with a tmux server of its own, killed with the test.
func statusRuntime(t *testing.T) *Runtime {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		if os.Getenv("CF_REQUIRE_TMUX") == "1" {
			t.Fatal("CF_REQUIRE_TMUX=1 and tmux is not installed")
		}
		t.Skip("tmux is not installed")
	}
	r, err := New(Options{Socket: SocketName(t.TempDir())})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.KillServer(context.WithoutCancel(t.Context())) })
	return r
}

func statusSession(t *testing.T, r *Runtime, run string) cfruntime.Handle {
	t.Helper()
	h, err := r.Start(t.Context(), cfruntime.Spec{Name: cfruntime.NameFor(run, 1), Dir: t.TempDir(), Command: []string{"sleep", "60"}})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func statusTmux(t *testing.T, r *Runtime, args ...string) string {
	t.Helper()
	out, stderr, err := r.exec(t.Context(), args...)
	if err != nil {
		t.Fatalf("tmux %v: %v (%s)", args, err, stderr)
	}
	return strings.TrimSuffix(out, "\n")
}

func statusTarget(t *testing.T, r *Runtime, h cfruntime.Handle) string {
	t.Helper()
	session, err := r.session(h)
	if err != nil {
		t.Fatal(err)
	}
	return "=" + session + ":"
}

// statusOwn is what the session sets for itself of what the status line uses.
func statusOwn(t *testing.T, r *Runtime, target string) string {
	t.Helper()
	var own []string
	for _, o := range []string{"status", "status-interval", "status-format"} {
		own = append(own, statusTmux(t, r, "show-options", "-t", target, o))
	}
	return strings.TrimSpace(strings.Join(own, "\n"))
}

func statusGlobals(t *testing.T, r *Runtime) string {
	t.Helper()
	var all []string
	for _, o := range []string{"status", "status-interval", "status-format"} {
		all = append(all, statusTmux(t, r, "show-options", "-g", o))
	}
	return strings.Join(all, "\n")
}

// statusScreen attaches a client to the session from another tmux server, which
// is what runs #() and draws the line, and returns the reader of its screen.
func statusScreen(t *testing.T, r *Runtime, target string) func() string {
	t.Helper()
	outer := statusRuntime(t)
	client := "exec tmux -L " + r.socket + " -f /dev/null attach-session -t " + shellQuote(strings.TrimSuffix(target, ":"))
	statusTmux(t, outer, "new-session", "-d", "-s", "screen", "-x", "250", "-y", "10", client)
	return func() string {
		return statusTmux(t, outer, "capture-pane", "-p", "-t", "=screen:")
	}
}

// statusStartUp is what a client may take to attach and draw its first state.
const statusStartUp = 15 * time.Second

// statusStateChange is what the spec promises for a change of state to show,
// plus what polling the screen adds to it.
const statusStateChange = 10*time.Second + 500*time.Millisecond

// statusShows waits until the screen has the line want, at most within from since.
func statusShows(t *testing.T, screen func() string, want string, since time.Time, within time.Duration) {
	t.Helper()
	for {
		got := screen()
		late := time.Since(since) > within
		for _, line := range strings.Split(got, "\n") {
			if !late && strings.TrimRight(line, " ") == want {
				return
			}
		}
		if late {
			t.Fatalf("no line %q on the screen within %v:\n%s", want, within, got)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestStatusLine_IsTheSecondLineOfThatSessionOnly(t *testing.T) {
	r := statusRuntime(t)
	h, other := statusSession(t, r, "run_status"), statusSession(t, r, "run_other")
	target := statusTarget(t, r, h)
	globals := statusGlobals(t, r)
	marker := filepath.Join(t.TempDir(), "waiting")
	line := StatusLine{Job: "job-abcdefghij", Peer: "omarch02", Harness: "claude", WaitingMarker: marker}
	if !shellSafePath.MatchString(marker) {
		t.Fatalf("the temporary directory %q has no state: set another TMPDIR", marker)
	}

	if err := r.SetStatusLine(t.Context(), h, line); err != nil {
		t.Fatal(err)
	}
	first := statusOwn(t, r, target)
	if err := r.SetStatusLine(t.Context(), h, line); err != nil {
		t.Fatal(err)
	}

	if again := statusOwn(t, r, target); again != first {
		t.Errorf("a second time changed the session:\n%s\nthen:\n%s", first, again)
	}
	if got := statusTmux(t, r, "show-options", "-v", "-t", target, "status"); got != "2" {
		t.Errorf("status = %q", got)
	}
	if got := statusTmux(t, r, "show-options", "-v", "-t", target, "status-interval"); got != "5" {
		t.Errorf("status-interval = %q", got)
	}
	if got, want := statusTmux(t, r, "show-options", "-v", "-t", target, "status-format[0]"), statusTmux(t, r, "show-options", "-gv", "status-format[0]"); got != want || want == "" {
		t.Errorf("status-format[0] = %q, want %q", got, want)
	}
	command := "[ -e " + marker + " ] && echo waiting || echo running"
	if got, want := statusTmux(t, r, "show-options", "-v", "-t", target, "status-format[1]"), "cflk job-abcdefghij · omarch02 · claude · #("+command+")"; got != want {
		t.Errorf("status-format[1] = %q, want %q", got, want)
	}
	if got := statusGlobals(t, r); got != globals {
		t.Errorf("the global options changed:\n%s", got)
	}
	if got := statusOwn(t, r, statusTarget(t, r, other)); got != "" {
		t.Errorf("the other session has options of its own:\n%s", got)
	}

	state := func() string {
		out, err := exec.CommandContext(t.Context(), "sh", "-c", command).Output() //nolint:gosec // the command of the status line
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if got := state(); got != "running" {
		t.Errorf("without the marker: %q", got)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != "waiting" {
		t.Errorf("with the marker: %q", got)
	}
}

func TestStatusLine_StateMovesOnAnAttachedClient(t *testing.T) {
	r := statusRuntime(t)
	h := statusSession(t, r, "run_status")
	marker := filepath.Join(t.TempDir(), "waiting")
	if err := r.SetStatusLine(t.Context(), h, StatusLine{Job: "job-abcdefghij", Peer: "omarch02", From: "mac-mini", Harness: "claude", WaitingMarker: marker}); err != nil {
		t.Fatal(err)
	}
	screen := statusScreen(t, r, statusTarget(t, r, h))
	const text = "cflk job-abcdefghij · omarch02 <- mac-mini · claude · "

	statusShows(t, screen, text+"running", time.Now(), statusStartUp)
	changed := time.Now()
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	statusShows(t, screen, text+"waiting", changed, statusStateChange)
	changed = time.Now()
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	statusShows(t, screen, text+"running", changed, statusStateChange)
}

func TestStatusLine_NothingOfTheJobRuns(t *testing.T) {
	r := statusRuntime(t)
	h := statusSession(t, r, "run_status")
	target := statusTarget(t, r, h)
	dir := t.TempDir()
	evil := "#(touch " + dir + "/a) #{session_name} #[fg=red] ##[x] % %H ' ; #"
	line := StatusLine{
		Job: evil, Peer: "p\x1b\n\t\x07", Harness: "h;",
		WaitingMarker: dir + `/a "root" #(touch ` + dir + `/b) '/waiting`,
	}
	if err := r.SetStatusLine(t.Context(), h, line); err != nil {
		t.Fatal(err)
	}
	want := "cflk " + evil + " · p · h;"

	if got := statusTmux(t, r, "show-options", "-v", "-t", target, "status-format[1]"); strings.Contains(got, "echo waiting") {
		t.Errorf("the line asks for the state with an unsafe path: %q", got)
	}
	// display-message leaves the '##' of a '##[' for the drawing of the line to halve.
	expanded := strings.NewReplacer("#[", "##[", "##[x]", "####[x]").Replace(want)
	if got := statusTmux(t, r, "display-message", "-p", "-t", target, "#{E:status-format[1]}"); got != expanded {
		t.Errorf("expanded = %q, want %q", got, expanded)
	}
	statusShows(t, statusScreen(t, r, target), want, time.Now(), statusStartUp)
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("something ran: %v, %v", entries, err)
	}
}

func TestStatusLine_AFailureLeavesTheSessionAsItWas(t *testing.T) {
	// Each step, as the argument of the set-option a tmux refuses.
	for _, step := range []struct{ option, refused string }{
		{"status-format[0]", "status-format[0] "},
		{"status-format[1]", "status-format[1] "},
		{"status-interval", "status-interval "},
		{"status", "status 2"},
	} {
		t.Run(step.option, func(t *testing.T) {
			r := statusRuntime(t)
			h := statusSession(t, r, "run_status")
			target := statusTarget(t, r, h)
			tmuxPath, err := exec.LookPath(r.binary)
			if err != nil {
				t.Fatal(err)
			}
			fake := filepath.Join(t.TempDir(), "tmux")
			script := "#!/bin/sh\ncase \"$*\" in *' set-option -t '*' '" + shellQuote(step.refused) + "*) exit 1 ;; esac\nexec " + shellQuote(tmuxPath) + " \"$@\"\n"
			if err := os.WriteFile(fake, []byte(script), 0o700); err != nil { //nolint:gosec // a script of the test
				t.Fatal(err)
			}
			r.binary = fake
			err = r.SetStatusLine(t.Context(), h, StatusLine{Job: "job-abcdefghij"})
			r.binary = tmuxPath

			if err == nil || !strings.Contains(err.Error(), "setting "+step.option+" of ") {
				t.Fatalf("err = %v, not the one of %s", err, step.option)
			}
			if got := statusOwn(t, r, target); got != "" {
				t.Errorf("the session keeps options of its own:\n%s", got)
			}
			if got := statusTmux(t, r, "display-message", "-p", "-t", target, "#{status-format[0]}"); got == "" {
				t.Error("the first line is empty")
			}
		})
	}
}
