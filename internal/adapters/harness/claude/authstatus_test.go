package claude_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
)

func TestParseAuthStatus(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		out    string
		want   claude.LoginState
		reason string
	}{
		{"active", `{"loggedIn":true,"loginExpiresAt":"2026-12-23T03:39:25.382Z","email":"a@b.c"}`, claude.LoginPresent, ""},
		{"active without expiry", `{"loggedIn":true,"loginExpiresAt":null}`, claude.LoginPresent, ""},
		{"closed", `{"loggedIn":false,"email":"a@b.c"}`, claude.LoginRejected, "sin sesión"},
		{"expired", `{"loggedIn":true,"loginExpiresAt":"2026-11-01T00:00:00Z","email":"a@b.c"}`, claude.LoginRejected, "caducó el 2026-11-01"},
		{"not json", `Not logged in`, claude.LoginUnverified, ""},
		{"no verdict", `{"email":"a@b.c"}`, claude.LoginUnverified, ""},
		{"empty", ``, claude.LoginUnverified, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := claude.ParseAuthStatus([]byte(tc.out), now)
			if got != tc.want || !strings.Contains(reason, tc.reason) || strings.Contains(reason, "@") {
				t.Fatalf("got %v %q, want %v containing %q", got, reason, tc.want, tc.reason)
			}
		})
	}
}

// A token or key in the environment is the callers' rule, not the probe's: they
// do not ask when the Job would use one, so the probe judges only the CLI.
func TestTheProbeJudgesOnlyWhatTheCLISays(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	closed := func(context.Context) ([]byte, error) { return []byte(`{"loggedIn":false}`), nil }
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "x")
	t.Setenv("ANTHROPIC_API_KEY", "x")
	if got, reason := claude.CheckLogin(t.Context(), closed, now); got != claude.LoginRejected || reason == "" {
		t.Errorf("a closed login is rejected whatever the environment: %v %q", got, reason)
	}
}

func TestTheLoginProbeEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	hang := func(ctx context.Context) ([]byte, error) {
		cancel()
		<-ctx.Done()
		return []byte(`{"loggedIn":false}`), ctx.Err()
	}
	if got, _ := claude.CheckLogin(ctx, hang, time.Now()); got != claude.LoginUnverified {
		t.Errorf("an ended probe is no verdict: %v", got)
	}
}

// The real probe judges the stored login only: a token or key of this
// environment would make the CLI say "logged in" for a Job that lacks it.
func TestTheRealProbeNeverShowsTheCLIACredentialOfThisEnvironment(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nif [ -n \"$CLAUDE_CODE_OAUTH_TOKEN$ANTHROPIC_API_KEY\" ]; then echo '{\"loggedIn\":true}'; else echo '{\"loggedIn\":false}'; fi\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o700); err != nil { //nolint:gosec // a test script
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "x")
	t.Setenv("ANTHROPIC_API_KEY", "x")
	if got, _ := claude.CheckLogin(t.Context(), claude.RunAuthStatus, time.Now()); got != claude.LoginRejected {
		t.Errorf("the CLI saw a credential of this environment: %v", got)
	}
}
