package claude_test

import (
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
