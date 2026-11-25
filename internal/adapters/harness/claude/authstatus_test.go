package claude_test

import (
	"context"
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

func TestACredentialInTheEnvironmentIsNeverRejected(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	closed := func(context.Context) ([]byte, error) { return []byte(`{"loggedIn":false}`), nil }
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	if got, _ := claude.CheckLogin(t.Context(), closed, now); got != claude.LoginRejected {
		t.Fatalf("without a credential: %v", got)
	}
	for _, name := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		t.Setenv(name, "x")
		if got, reason := claude.CheckLogin(t.Context(), closed, now); got != claude.LoginUnverified || reason != "" {
			t.Errorf("%s set: %v %q", name, got, reason)
		}
		t.Setenv(name, "")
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
