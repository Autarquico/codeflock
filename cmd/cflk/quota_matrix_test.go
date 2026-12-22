//go:build linux || darwin

package main

// The gaps of docs/specs/ui-usage-attach.md, "Tests que faltaban", on the quota:
// the two [quota] keys together and two queries over the same cache.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/peer/wire"
)

// --- Scenario: Configuración inválida dice qué clave ------------------------

func TestPlanQuota_ConfiguracionInvalidaDiceQueClave(t *testing.T) {
	type claudeWant struct {
		status, reason string
		asked          bool
	}
	asked := claudeWant{status: wire.QuotaOK, asked: true}
	off := claudeWant{status: wire.QuotaUnsupported, reason: "desactivado en este peer"}
	badKey := claudeWant{status: wire.QuotaUnknown, reason: "configuración inválida: [quota] claude_api"}
	values := []struct {
		name, value string
		claude      claudeWant
		codexAsked  bool
	}{
		{"absent", "", asked, true},
		{"true", "true", asked, true},
		{"false", "false", off, false},
		{"invalid", `"no"`, badKey, false},
	}
	type row struct {
		name, config string
		claude       claudeWant
		codexAsked   bool
	}
	unreadable := claudeWant{status: wire.QuotaUnknown, reason: "configuración inválida: config.toml"}
	rows := []row{{name: "config.toml that is not TOML", config: "[quota\n", claude: unreadable}}
	for _, c := range values {
		for _, x := range values {
			config := "[quota]\n"
			if c.value != "" {
				config += "claude_api = " + c.value + "\n"
			}
			if x.value != "" {
				config += "codex_api = " + x.value + "\n"
			}
			rows = append(rows, row{fmt.Sprintf("claude %s, codex %s", c.name, x.name), config, c.claude, x.codexAsked})
		}
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			api := newPlanAPI(t, fixtures(claudeFixture(t), codexFixture(t)))
			reads := &loginReads{}
			plan := reads.seams(api)
			// As on darwin with no token in the environment: the keychain is read too.
			plan.goos = "darwin"
			plan.getenv = func(string) string { reads.env.Add(1); return "" }
			plan.keychain = func(context.Context) ([]byte, error) {
				reads.keychain.Add(1)
				return []byte(`{"claudeAiOauth":{"accessToken":"tok"}}`), nil
			}
			p := newAcceptPeer(t, planConfig(t, tc.config), plan, "claude", "codex")
			authRead := fifoCodexLogin(t, p.codexHome)
			writeRollout(t, p.codexHome, tokenCount("2026-01-02T10:00:00Z", 42))
			got := quotaOf(t, p.localJobs)

			c := got["claude"]
			if c.Status != tc.claude.status || c.Reason != tc.claude.reason || c.Source != "api" {
				t.Errorf("claude = %+v, want %s (%s)", c, tc.claude.status, tc.claude.reason)
			}
			env, keychain, requests := reads.env.Load(), reads.keychain.Load(), api.count("/claude")
			if tc.claude.asked {
				if env == 0 || keychain != 1 || requests != 1 {
					t.Errorf("claude: %d env reads, %d keychain reads, %d requests; want its login read and one request", env, keychain, requests)
				}
			} else if env != 0 || keychain != 0 || requests != 0 {
				t.Errorf("claude: %d env reads, %d keychain reads, %d requests; want none", env, keychain, requests)
			}

			x := got["codex"]
			source, requestsWanted := "harness", 0
			if tc.codexAsked {
				source, requestsWanted = "api", 1
			}
			if x.Status != wire.QuotaOK || x.Reason != "" || x.Source != source {
				t.Errorf("codex = %+v, want ok from %s", x, source)
			}
			if !tc.codexAsked && (len(x.Windows) != 1 || x.Windows[0].UsedPercent != 42) {
				t.Errorf("codex = %+v, want its rollouts", x)
			}
			if n := api.count("/codex"); n != requestsWanted || authRead.Load() != tc.codexAsked {
				t.Errorf("codex: %d requests, auth.json read: %v", n, authRead.Load())
			}
		})
	}
}

// --- Scenario: Caché entre procesos -----------------------------------------

func TestPlanQuota_CacheEntreProcesosDosConsultasALaVez(t *testing.T) {
	// The first request of each endpoint waits a moment for a second one, so that
	// both queries miss the cache and write it; one request alone is also valid.
	var mu sync.Mutex
	second := map[string]chan struct{}{"/claude": make(chan struct{}), "/codex": make(chan struct{})}
	claude, codexBody := claudeFixture(t), codexFixture(t)
	api := newPlanAPI(t, func(w http.ResponseWriter, r *http.Request, n int) {
		mu.Lock()
		both := second[r.URL.Path]
		mu.Unlock()
		switch n {
		case 1:
			select {
			case <-both:
			case <-time.After(200 * time.Millisecond):
			}
		case 2:
			close(both)
		}
		fixtures(claude, codexBody)(w, r, n)
	})
	first := newAcceptPeer(t, planConfig(t, ""), api.seams().withToken(fixed("tok")), "claude", "codex")
	writeCodexLogin(t, first.codexHome, "chatgpt")
	peers := []*localJobs{first.localJobs, newLocalJobs("/cflk", first.over)} // two processes, one state directory
	for _, l := range peers {
		if _, err := l.open(); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	results := make([]wire.Quota, len(peers))
	errs := make([]error, len(peers))
	for i, l := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = l.quota(t.Context())
		}()
	}
	wg.Wait()

	windows := func(q wire.Quota) map[string][]wire.QuotaWindow {
		out := map[string][]wire.QuotaWindow{}
		for _, h := range q.Harnesses {
			if h.Status != wire.QuotaOK || h.Source != "api" {
				t.Errorf("%s = %+v", h.Harness, h)
			}
			out[h.Harness] = h.Windows
		}
		return out
	}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("query %d: %v", i, err)
		}
	}
	want := windows(results[0])
	if len(want) != 2 || !reflect.DeepEqual(want, windows(results[1])) {
		t.Fatalf("the two answers differ: %+v and %+v", results[0], results[1])
	}
	for _, harness := range []string{"claude", "codex"} {
		raw, err := os.ReadFile(filepath.Join(first.root, "quota", harness+".json")) //nolint:gosec // the state of the peer of this test
		if err != nil || !json.Valid(raw) {
			t.Errorf("cache of %s = %q, %v", harness, raw, err)
		}
	}

	before := api.total()
	later, err := newLocalJobs("/cflk", first.over).quota(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, windows(later)) || api.total() != before {
		t.Errorf("later = %+v, %d new requests", later, api.total()-before)
	}
}
