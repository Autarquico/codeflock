package usage_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/providers/usage"
)

const adminKey = "sk-admin-0123456789abcdef"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name) //nolint:gosec // a fixture of this package
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// client reads the keys of the environment, as in production, and talks to the test servers.
func client(t *testing.T, anthropicKey, openaiKey string, origins usage.Origins) *usage.Client {
	t.Helper()
	t.Setenv(usage.AnthropicKeyEnv, anthropicKey)
	t.Setenv(usage.OpenAIKeyEnv, openaiKey)
	c := usage.NewClient()
	c.Origins, c.Timeout = origins, time.Second
	return c
}

func fetch(c *usage.Client) usage.Report { return c.Fetch(context.Background(), 7*24*time.Hour) }

func body(data []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) }
}

func byPath(routes map[string][]byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}
}

func TestNewClientSendsKeysOnlyToTheFixedHTTPSOrigins(t *testing.T) {
	c := usage.NewClient()
	if c.Origins != (usage.Origins{Anthropic: "https://api.anthropic.com", OpenAI: "https://api.openai.com"}) {
		t.Errorf("origins = %+v", c.Origins)
	}
}

// Scenario: Estado sin keys.
func TestWithoutKeysEveryProviderIsUnsupportedNeverZero(t *testing.T) {
	c := client(t, "", "", usage.Origins{Anthropic: "http://127.0.0.1:1", OpenAI: "http://127.0.0.1:1"})
	for _, p := range fetch(c).Providers {
		if p.State != usage.Unsupported || p.Reason != "sin admin key" || len(p.Models) != 0 || p.TotalCostUSD != "" {
			t.Errorf("provider = %+v", p)
		}
	}
}

// Scenario: Uso con admin key.
func TestAnthropicUsageAndCostPerModelAndOpenAIUnsupported(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []*http.Request
	)
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Clone(context.Background()))
		mu.Unlock()
		byPath(map[string][]byte{
			"/v1/organizations/analytics/usage": fixture(t, "anthropic-usage.json"),
			"/v1/organizations/analytics/cost":  fixture(t, "anthropic-cost.json"),
		})(w, r)
	})
	rep := fetch(client(t, adminKey, "", usage.Origins{Anthropic: url, OpenAI: "http://127.0.0.1:1"}))
	a, o := rep.Providers[0], rep.Providers[1]
	if o.State != usage.Unsupported {
		t.Errorf("openai = %+v", o)
	}
	if a.State != usage.OK || len(a.Models) != 2 || a.TotalCostUSD != "412.9250" || a.RefreshedAt != "2026-12-15T10:02:11Z" {
		t.Fatalf("anthropic = %+v", a)
	}
	haiku, sonnet := a.Models[0], a.Models[1]
	if haiku.Name != "claude-haiku-5" || haiku.Input != 500 || haiku.Output != 70 || haiku.CostUSD != "0.1250" {
		t.Errorf("haiku = %+v", haiku)
	}
	want := usage.Tokens{Input: 1284500, Output: 891000, CacheRead: 3200000, CacheWrite: 215400}
	if sonnet.Name != "claude-sonnet-5" || sonnet.Tokens != want || sonnet.CostUSD != "412.8000" {
		t.Errorf("sonnet = %+v", sonnet)
	}
	if len(seen) != 2 {
		t.Fatalf("%d requests", len(seen))
	}
	for _, r := range seen {
		h := r.Header
		if h.Get("x-api-key") != adminKey || h.Get("anthropic-version") != "2026-10-21" || h.Get("anthropic-beta") != "analytics-usage-cost-2026-08-24" {
			t.Errorf("headers = %v", h)
		}
		q := r.URL.Query()
		if q.Get("group_by[]") != "model" || q.Get("starting_at") == "" || q.Get("ending_at") == "" || r.URL.RawQuery == "" || strings.Contains(r.URL.RawQuery, adminKey) {
			t.Errorf("query = %v", q)
		}
	}
}

func TestOpenAITokensPerModelAndCostOnlyInTotal(t *testing.T) {
	url := serve(t, byPath(map[string][]byte{
		"/v1/organization/usage/completions": fixture(t, "openai-completions.json"),
		"/v1/organization/costs":             fixture(t, "openai-costs.json"),
	}))
	rep := fetch(client(t, "", adminKey, usage.Origins{Anthropic: "http://127.0.0.1:1", OpenAI: url}))
	o := rep.Providers[1]
	if rep.Providers[0].State != usage.Unsupported || o.State != usage.OK || o.TotalCostUSD != "1.7500" || len(o.Models) != 2 {
		t.Fatalf("report = %+v", rep)
	}
	gpt, mini := o.Models[0], o.Models[1]
	if gpt.Name != "gpt-5" || gpt.Tokens != (usage.Tokens{Input: 1100, Output: 300, CacheRead: 400}) {
		t.Errorf("gpt-5 = %+v", gpt)
	}
	if mini.Name != "gpt-5-mini" || mini.Input != 50 {
		t.Errorf("mini = %+v", mini)
	}
	if gpt.CostUSD != "" || mini.CostUSD != "" {
		t.Error("the cost of OpenAI is not split among models")
	}
}

func TestOneProviderFailingDoesNotHideTheOther(t *testing.T) {
	broken := serve(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	good := serve(t, byPath(map[string][]byte{
		"/v1/organization/usage/completions": fixture(t, "openai-completions.json"),
		"/v1/organization/costs":             fixture(t, "openai-costs.json"),
	}))
	rep := fetch(client(t, adminKey, adminKey+"-o", usage.Origins{Anthropic: broken, OpenAI: good}))
	if a := rep.Providers[0]; a.State != usage.Unknown || a.Reason != "HTTP 502" {
		t.Errorf("anthropic = %+v", a)
	}
	if rep.Providers[1].State != usage.OK {
		t.Errorf("openai = %+v", rep.Providers[1])
	}
}

// Scenario: La key no se filtra.
func TestErrorReasonHasTheCodeNotTheBodyNorTheKey(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid key ` + r.Header.Get("x-api-key") + `","hint":"body-text"}`)) //nolint:gosec // a test server echoing the key
	})
	rep := fetch(client(t, adminKey, "", usage.Origins{Anthropic: url, OpenAI: "http://127.0.0.1:1"}))
	a := rep.Providers[0]
	if a.State != usage.Unknown || a.Reason != "HTTP 401 (admin key not accepted)" {
		t.Fatalf("anthropic = %+v", a)
	}
	out, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), adminKey) || strings.Contains(string(out), "body-text") {
		t.Errorf("report = %s", out)
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	var other atomic.Int32
	target := serve(t, func(http.ResponseWriter, *http.Request) { other.Add(1) })
	url := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target, http.StatusFound) })
	rep := fetch(client(t, adminKey, adminKey+"-o", usage.Origins{Anthropic: url, OpenAI: url}))
	for _, p := range rep.Providers {
		if p.State != usage.Unknown || p.Reason != "HTTP 302 (redirect not followed)" {
			t.Errorf("provider = %+v", p)
		}
	}
	if other.Load() != 0 {
		t.Error("the redirect was followed")
	}
}

func TestHungSourceIsUnknownInTimeAndTheOtherIsShown(t *testing.T) {
	hung := serve(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	good := serve(t, byPath(map[string][]byte{
		"/v1/organization/usage/completions": fixture(t, "openai-completions.json"),
		"/v1/organization/costs":             fixture(t, "openai-costs.json"),
	}))
	c := client(t, adminKey, adminKey+"-o", usage.Origins{Anthropic: hung, OpenAI: good})
	c.Timeout = 200 * time.Millisecond
	start := time.Now()
	rep := fetch(c)
	if time.Since(start) > 3*time.Second {
		t.Errorf("took %s", time.Since(start))
	}
	if a := rep.Providers[0]; a.State != usage.Unknown || a.Reason != "no answer in time" {
		t.Errorf("anthropic = %+v", a)
	}
	if rep.Providers[1].State != usage.OK {
		t.Errorf("openai = %+v", rep.Providers[1])
	}
}

func TestAnswerOver1MiBIsUnknown(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(strings.Repeat(" ", 2<<20))) })
	a := fetch(client(t, adminKey, "", usage.Origins{Anthropic: url})).Providers[0]
	if a.State != usage.Unknown || a.Reason != "response over 1 MiB" {
		t.Errorf("anthropic = %+v", a)
	}
}

func TestPagesAreFollowedAndBounded(t *testing.T) {
	t.Run("a second page is read", func(t *testing.T) {
		url := serve(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/cost"):
				_, _ = w.Write(fixture(t, "anthropic-cost.json"))
			case r.URL.Query().Get("page") == "":
				_, _ = w.Write([]byte(`{"data":[{"group":{"model":"m"},"usage":{"output_tokens":1}}],"has_more":true,"next_page":"p2"}`))
			case r.URL.Query().Get("page") == "p2":
				_, _ = w.Write([]byte(`{"data":[{"group":{"model":"m"},"usage":{"output_tokens":2}}],"has_more":false}`))
			}
		})
		a := fetch(client(t, adminKey, "", usage.Origins{Anthropic: url})).Providers[0]
		var m usage.Model
		for _, candidate := range a.Models {
			if candidate.Name == "m" {
				m = candidate
			}
		}
		if a.State != usage.OK || m.Output != 3 {
			t.Errorf("anthropic = %+v", a)
		}
	})
	t.Run("an endless listing is unknown after 10 pages", func(t *testing.T) {
		var usageCalls atomic.Int32
		url := serve(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/usage") {
				usageCalls.Add(1)
			}
			_, _ = w.Write([]byte(`{"data":[],"has_more":true,"next_page":"again"}`))
		})
		a := fetch(client(t, adminKey, "", usage.Origins{Anthropic: url})).Providers[0]
		if a.State != usage.Unknown || a.Reason != "more than 10 pages" || usageCalls.Load() != 10 {
			t.Errorf("anthropic = %+v after %d calls", a, usageCalls.Load())
		}
	})
}

func TestAnswersThatAreNotWhatTheyShouldBeAreUnknown(t *testing.T) {
	for name, data := range map[string]string{ //nolint:gosec // bodies of the test, not credentials
		"not json":        `<html>`,
		"negative tokens": `{"data":[{"group":{"model":"m"},"usage":{"output_tokens":-5}}]}`,
		"no next page":    `{"data":[],"has_more":true}`,
	} {
		url := serve(t, body([]byte(data)))
		if a := fetch(client(t, adminKey, "", usage.Origins{Anthropic: url})).Providers[0]; a.State != usage.Unknown || a.Reason != "unexpected answer" {
			t.Errorf("%s: %+v", name, a)
		}
	}
	t.Run("a cost that is not dollars", func(t *testing.T) {
		url := serve(t, body([]byte(`{"data":[{"group":{"model":"m"},"cost":{"amount":"1.0","currency":"EUR"}}]}`)))
		if a := fetch(client(t, adminKey, "", usage.Origins{Anthropic: url})).Providers[0]; a.State != usage.Unknown {
			t.Errorf("anthropic = %+v", a)
		}
	})
}

func TestModelNamesFromOutsideAreCleaned(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/cost") {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"group":{"model":"a\u001b[31mb\u202ec` + strings.Repeat("x", 300) + `"},"usage":{}}]}`))
	})
	a := fetch(client(t, adminKey, "", usage.Origins{Anthropic: url})).Providers[0]
	name := a.Models[0].Name
	if strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f || r == 0x202e }) || len(name) > 100 {
		t.Errorf("name = %q", name)
	}
}

// A model whose name is cleaned keeps its cost: the costs per model add up to
// the total.
func TestTheCostOfAModelWhoseNameIsCleanedIsKept(t *testing.T) {
	long := strings.Repeat("x", 300)
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/cost") {
			_, _ = w.Write([]byte(`{"data":[{"group":{"model":"` + long + `"},"cost":{"currency":"USD","amount":"150.000000"}},` +
				`{"group":{"model":""},"cost":{"currency":"USD","amount":"50.000000"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"group":{"model":"` + long + `"},"usage":{"output_tokens":1}},{"group":{"model":""},"usage":{"output_tokens":1}}]}`))
	})
	a := fetch(client(t, adminKey, "", usage.Origins{Anthropic: url})).Providers[0]
	if len(a.Models) != 2 {
		t.Fatalf("models = %+v", a.Models)
	}
	for _, m := range a.Models {
		if m.CostUSD == "" {
			t.Errorf("model %q lost its cost: %+v", m.Name, a)
		}
	}
}
