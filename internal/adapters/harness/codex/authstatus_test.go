package codex_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
)

// fakeCodex puts a `codex` on PATH that runs body.
func fakeLoginStatusCLI(t *testing.T, body string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { //nolint:gosec // a test script
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
}

func TestTheRealProbeRejectsOnlyWhatTheCLISaysIsNoLogin(t *testing.T) {
	tests := []struct {
		name, script string
		want         bool
	}{
		{"no login", "echo 'Not logged in'; exit 1", true},
		{"no login on stderr", "echo 'Not logged in' >&2; exit 1", true},
		{"login", "echo 'Logged in using ChatGPT'", false},
		{"a failure of another kind", "echo 'error: unrecognized subcommand' >&2; exit 2", false},
		{"silent failure", "exit 1", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fakeLoginStatusCLI(t, tc.script)
			if got := codex.LoginRejected(t.Context(), nil); got != tc.want {
				t.Errorf("rejected = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestACodexThatIsNotInstalledIsNoRejection(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if codex.LoginRejected(t.Context(), nil) {
		t.Error("a probe that cannot run proves nothing")
	}
}

func TestTheLoginProbeEndsWithItsContext(t *testing.T) {
	fakeLoginStatusCLI(t, "sleep 30; echo 'Not logged in'")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if codex.LoginRejected(ctx, nil) {
		t.Error("an ended probe is no verdict")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the probe outlived its context: %v", took)
	}
}
