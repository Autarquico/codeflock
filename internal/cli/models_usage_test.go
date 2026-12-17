package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/providers/status"
	"github.com/Autarquico/codeflock/internal/providers/usage"
)

const testAdminKey = "sk-admin-0123456789abcdef"

var bothOperational = status.Report{Providers: []status.Provider{
	{Name: "anthropic", Status: status.Operational},
	{Name: "openai", Status: status.Operational},
}}

// runUsage runs `cflk models` with the real usage client, pointed at origins as a test may.
func runUsage(t *testing.T, origins usage.Origins, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	opts := Options{
		ModelsStatus: func(context.Context) status.Report { return bothOperational },
		ModelsUsage: func(ctx context.Context, since time.Duration) usage.Report {
			c := usage.NewClient()
			c.Origins = origins
			return c.Fetch(ctx, since)
		},
	}
	var out, errb bytes.Buffer
	code = RunContextWith(context.Background(), opts, append([]string{"models"}, args...), strings.NewReader(""), &out, &errb)
	return code, out.String(), errb.String()
}

func serveFixtures(t *testing.T, routes map[string]string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		data, err := os.ReadFile(filepath.Join("..", "providers", "usage", "testdata", name)) //nolint:gosec // a fixture
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// isolatedHome points every directory cflk could write under to an empty temp
// one, and returns a check that they are still empty.
func isolatedHome(t *testing.T) (stillEmpty func()) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, filepath.Join(home, name))
	}
	return func() {
		t.Helper()
		_ = filepath.WalkDir(home, func(path string, _ fs.DirEntry, err error) error {
			if err == nil && path != home {
				t.Errorf("%s was created", path)
			}
			return nil
		})
	}
}

func clearKeys(t *testing.T) {
	t.Helper()
	t.Setenv(usage.AnthropicKeyEnv, "")
	t.Setenv(usage.OpenAIKeyEnv, "")
}

// Scenario: Estado sin keys.
func TestModelsWithoutKeysShowsStatusAndUnsupportedUsage(t *testing.T) {
	clearKeys(t)
	code, stdout, _ := runUsage(t, usage.Origins{})
	want := "anthropic: operational\nopenai: operational\n"
	if code != 0 || !strings.HasPrefix(stdout, want) || strings.Count(stdout, "unsupported (sin admin key)") != 2 {
		t.Errorf("exit %d, %q", code, stdout)
	}
	for _, line := range strings.Split(stdout, "\n") {
		if strings.Contains(line, "input 0") || strings.Contains(line, "cost $0") {
			t.Errorf("a zero where there is no data: %q", line)
		}
	}
}

// Scenario: Uso con admin key.
func TestModelsWithAnAnthropicKeyShowsTokensAndCostAndOpenAIUnsupported(t *testing.T) {
	stillEmpty := isolatedHome(t)
	t.Setenv(usage.AnthropicKeyEnv, testAdminKey)
	t.Setenv(usage.OpenAIKeyEnv, "")
	url := serveFixtures(t, map[string]string{
		"/v1/organizations/analytics/usage": "anthropic-usage.json",
		"/v1/organizations/analytics/cost":  "anthropic-cost.json",
	})
	origins := usage.Origins{Anthropic: url, OpenAI: "http://127.0.0.1:1"}

	code, stdout, _ := runUsage(t, origins, "--since", "7d", "--json")
	var view struct {
		Status status.Report `json:"status"`
		Usage  usage.Report  `json:"usage"`
	}
	if err := json.Unmarshal([]byte(stdout), &view); code != 0 || err != nil {
		t.Fatalf("exit %d, %q: %v", code, stdout, err)
	}
	a, o := view.Usage.Providers[0], view.Usage.Providers[1]
	if a.State != usage.OK || len(a.Models) != 2 || a.Models[1].CostUSD != "412.8000" || a.TotalCostUSD != "412.9250" || o.State != usage.Unsupported {
		t.Errorf("usage = %+v", view.Usage)
	}
	if got := view.Usage.To.Sub(view.Usage.From); got != 7*24*time.Hour {
		t.Errorf("range = %s", got)
	}
	oneJSONValue(t, stdout)

	_, text, _ := runUsage(t, origins)
	for _, want := range []string{"claude-sonnet-5: input 1284500, output 891000, cache read 3200000, cache write 215400, cost $412.8000", "total cost: $412.9250", "openai: unsupported (sin admin key)"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	stillEmpty()
}

// Scenario: La key no se filtra.
func TestModelsDoesNotLeakTheKeyOrTheBodyOfAnError(t *testing.T) {
	stillEmpty := isolatedHome(t)
	t.Setenv(usage.AnthropicKeyEnv, testAdminKey)
	t.Setenv(usage.OpenAIKeyEnv, testAdminKey+"-openai")
	var elsewhere int
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere++ }))
	t.Cleanup(other.Close)
	unauthorized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"bad key ` + r.Header.Get("x-api-key") + `","detail":"body-text"}`)) //nolint:gosec // a test server echoing the key
	}))
	t.Cleanup(unauthorized.Close)
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	t.Cleanup(redirecting.Close)

	for _, args := range [][]string{nil, {"--json"}} {
		code, stdout, stderr := runUsage(t, usage.Origins{Anthropic: unauthorized.URL, OpenAI: redirecting.URL}, args...)
		all := stdout + stderr
		if code != 0 {
			t.Errorf("%v: exit %d", args, code)
		}
		for _, leak := range []string{testAdminKey, "body-text", "bad key"} {
			if strings.Contains(all, leak) {
				t.Errorf("%v: output has %q:\n%s", args, leak, all)
			}
		}
		for _, want := range []string{"HTTP 401", "HTTP 302"} {
			if !strings.Contains(all, want) {
				t.Errorf("%v: output lacks %q:\n%s", args, want, all)
			}
		}
	}
	if elsewhere != 0 {
		t.Error("the redirect was followed")
	}
	stillEmpty()
}

func TestModelsUsageTextHasNoControlCharacters(t *testing.T) {
	hostile := usage.Report{Providers: []usage.Provider{
		{Name: "anthropic", State: usage.OK, Models: []usage.Model{{Name: "m\x1b[31m\nfake: ok", CostUSD: "1.0\x07"}}, RefreshedAt: "t\x1b"},
		{Name: "openai", State: usage.Unknown, Reason: "r\x1b]0;x\x07"},
	}}
	opts := Options{
		ModelsStatus: func(context.Context) status.Report { return bothOperational },
		ModelsUsage:  func(context.Context, time.Duration) usage.Report { return hostile },
	}
	var out bytes.Buffer
	RunContextWith(context.Background(), opts, []string{"models"}, strings.NewReader(""), &out, &bytes.Buffer{})
	if strings.ContainsAny(out.String(), "\x1b\x07") || strings.Contains(out.String(), "\nfake") {
		t.Errorf("%q", out.String())
	}
}

func TestModelsFailsOnlyWhenNoStatusWasRead(t *testing.T) {
	clearKeys(t)
	opts := Options{ModelsStatus: func(context.Context) status.Report {
		return status.Report{Providers: []status.Provider{hung, hung}}
	}}
	var out, errb bytes.Buffer
	if code := RunContextWith(context.Background(), opts, []string{"models"}, strings.NewReader(""), &out, &errb); code != 8 {
		t.Errorf("exit %d", code)
	}
	if !strings.Contains(out.String(), "unsupported (sin admin key)") {
		t.Errorf("the usage is shown even then: %q", out.String())
	}
}

func TestSinceIsParsedAndBounded(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"7d", 7 * 24 * time.Hour, true},
		{"24h", 24 * time.Hour, true},
		{"31d", 31 * 24 * time.Hour, true},
		{"744h", 31 * 24 * time.Hour, true},
		{"745h", 0, false},
		{"32d", 0, false},
		{"0d", 0, false},
		{"7", 0, false},
		{"-7d", 0, false},
		{"1w", 0, false},
		{"99999999999d", 0, false},
	} {
		got, err := parseSince(tc.in)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("%q: %v, %v", tc.in, got, err)
		}
	}
	clearKeys(t)
	if code, _, stderr := runUsage(t, usage.Origins{}, "--since", "32d"); code != 2 || !strings.Contains(stderr, "31d") {
		t.Errorf("exit %d, %q", code, stderr)
	}
}

// With --json, a failure to read any status still carries the usage.
func TestModelsJSONKeepsTheUsageWhenNoStatusWasRead(t *testing.T) {
	clearKeys(t)
	opts := Options{ModelsStatus: func(context.Context) status.Report {
		return status.Report{Providers: []status.Provider{hung, hung}}
	}}
	var out, errb bytes.Buffer
	if code := RunContextWith(context.Background(), opts, []string{"models", "--json"}, strings.NewReader(""), &out, &errb); code != 8 {
		t.Errorf("exit %d", code)
	}
	if all := out.String() + errb.String(); !strings.Contains(all, "sin admin key") {
		t.Errorf("the usage went missing: %q", all)
	}
}
