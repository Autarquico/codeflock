//go:build linux || darwin

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/peer/wire"
)

const (
	claudeBody = `{"five_hour":null,"seven_day":{"utilization":36.0,"resets_at":"2026-12-21T20:00:00+00:00"}}`
	codexBody  = `{"rate_limit":{"primary_window":{"used_percent":7,"limit_window_seconds":18000,"reset_at":1797790736}}}`
)

// planServer answers body to every request and counts them.
func planServer(t *testing.T, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s, &hits
}

func withClaudeToken() func(string) string {
	return func(k string) string {
		if k == "CLAUDE_CODE_OAUTH_TOKEN" {
			return "test-token"
		}
		return ""
	}
}

// Scenario: Claude by its API, with the login of the peer.
func TestClaudeQuotaComesFromTheAPIWithTheLoginOfThePeer(t *testing.T) {
	srv, hits := planServer(t, claudeBody)
	l := quotaPeerWith(t, t.TempDir(), planConfig(t, ""), planSeams{claudeURL: srv.URL, client: srv.Client(), getenv: withClaudeToken()}, "claude")
	got := quotaOf(t, l)["claude"]
	if got.Status != wire.QuotaOK || got.Source != "api" || len(got.Windows) != 1 || got.Windows[0].UsedPercent != 36 || hits.Load() != 1 {
		t.Errorf("claude = %+v, %d requests", got, hits.Load())
	}
}

func TestClaudeAPIOffIsUnsupportedAndNeitherReadsTheLoginNorAsks(t *testing.T) {
	srv, hits := planServer(t, claudeBody)
	l := quotaPeerWith(t, t.TempDir(), planConfig(t, "[quota]\nclaude_api = false\n"), planSeams{claudeURL: srv.URL, client: srv.Client(), getenv: withClaudeToken()}, "claude")
	got := quotaOf(t, l)["claude"]
	if got.Status != wire.QuotaUnsupported || got.Reason != "desactivado en este peer" || got.Source != "api" || hits.Load() != 0 {
		t.Errorf("claude = %+v, %d requests", got, hits.Load())
	}
}

func TestANonBooleanSwitchIsABadConfigAndAsksNothing(t *testing.T) {
	srv, hits := planServer(t, claudeBody)
	l := quotaPeerWith(t, t.TempDir(), planConfig(t, "[quota]\nclaude_api = \"no\"\n"), planSeams{claudeURL: srv.URL, client: srv.Client(), getenv: withClaudeToken()}, "claude")
	got := quotaOf(t, l)["claude"]
	if got.Status != wire.QuotaUnknown || got.Reason != "configuración inválida" || hits.Load() != 0 {
		t.Errorf("claude = %+v, %d requests", got, hits.Load())
	}
}

func TestClaudeThatAnswersLateIsUnknownByTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	l := quotaPeerWith(t, t.TempDir(), planConfig(t, ""), planSeams{claudeURL: srv.URL, client: srv.Client(), getenv: withClaudeToken(), budget: 100 * time.Millisecond}, "claude")
	got := quotaOf(t, l)["claude"]
	if got.Status != wire.QuotaUnknown || got.Reason != "sin respuesta a tiempo" || got.Source != "api" {
		t.Errorf("claude = %+v", got)
	}
}

func chatgptLogin(t *testing.T, home string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"test-token"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCodexQuotaComesFromTheAPIAndFallsBackToItsRolloutsWhenSwitchedOff(t *testing.T) {
	srv, hits := planServer(t, codexBody)
	home := t.TempDir()
	chatgptLogin(t, home)
	writeRollout(t, home, tokenCount("2026-01-02T10:00:00Z", 42))
	on := quotaPeerWith(t, home, planConfig(t, ""), planSeams{codexURL: srv.URL, client: srv.Client()}, "codex")
	if got := quotaOf(t, on)["codex"]; got.Status != wire.QuotaOK || got.Source != "api" || got.Windows[0].UsedPercent != 7 {
		t.Errorf("codex on = %+v", got)
	}
	for _, cfg := range []string{"[quota]\ncodex_api = false\n", "[quota]\ncodex_api = 1\n"} {
		before := hits.Load()
		off := quotaPeerWith(t, home, planConfig(t, cfg), planSeams{codexURL: srv.URL, client: srv.Client()}, "codex")
		if got := quotaOf(t, off)["codex"]; got.Status != wire.QuotaOK || got.Source != "harness" || got.Windows[0].UsedPercent != 42 || hits.Load() != before {
			t.Errorf("codex with %q = %+v", cfg, got)
		}
	}
}

func TestCodexWithoutAChatGPTLoginReadsItsRollouts(t *testing.T) {
	srv, hits := planServer(t, codexBody)
	home := t.TempDir()
	writeRollout(t, home, tokenCount("2026-01-02T10:00:00Z", 42))
	l := quotaPeerWith(t, home, planConfig(t, ""), planSeams{codexURL: srv.URL, client: srv.Client()}, "codex")
	if got := quotaOf(t, l)["codex"]; got.Source != "harness" || got.Windows[0].UsedPercent != 42 || hits.Load() != 0 {
		t.Errorf("codex = %+v, %d requests", got, hits.Load())
	}
}
