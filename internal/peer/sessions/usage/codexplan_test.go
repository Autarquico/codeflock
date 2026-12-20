package usage

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	codexAccess  = "codex-ACCESS-SENTINEL-123"
	codexRefresh = "codex-REFRESH-SENTINEL-456"
)

func codexHome(t *testing.T, auth string) string {
	t.Helper()
	dir := t.TempDir()
	if auth != "" {
		if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(auth), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func chatgptAuth(accountID string) string {
	return `{"auth_mode":"chatgpt","tokens":{"access_token":"` + codexAccess +
		`","refresh_token":"` + codexRefresh + `","account_id":"` + accountID + `"}}`
}

func codexFixture(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/codex-wham-usage.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func serveBody(t *testing.T, code int, body string) string {
	t.Helper()
	return serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	})
}

func newCodex(t *testing.T, url, home string) (CodexPlan, *PlanFetcher) {
	t.Helper()
	f, _ := fetcher(t)
	return CodexPlan{Fetcher: f, URL: url, ConfigDir: home}, f
}

func TestCodexPlanFixture(t *testing.T) {
	var gotAuth, gotAccount string
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotAccount = r.Header.Get("Authorization"), r.Header.Get("ChatGPT-Account-Id")
		_, _ = w.Write([]byte(codexFixture(t)))
	})
	c, f := newCodex(t, url, codexHome(t, chatgptAuth("acct-header-1")))
	res, asked := c.Quota(context.Background())
	if !asked || res.State != PlanOK || len(res.Windows) != 2 {
		t.Fatalf("got %+v, asked %v", res, asked)
	}
	p, s := res.Windows[0], res.Windows[1]
	if p.UsedPercent != 0 || p.WindowMinutes != 300 || p.ResetsAt != time.Unix(1797790736, 0).UTC() {
		t.Errorf("primary %+v", p)
	}
	if s.UsedPercent != 6 || s.WindowMinutes != 10080 || s.ResetsAt != time.Unix(1798357850, 0).UTC() {
		t.Errorf("secondary %+v", s)
	}
	if !res.ObservedAt.Equal(f.now()) {
		t.Errorf("observed %v", res.ObservedAt)
	}
	if gotAuth != "Bearer "+codexAccess || gotAccount != "acct-header-1" {
		t.Errorf("headers %q %q", gotAuth, gotAccount)
	}
}

func TestCodexPlanNoAccountHeaderWithoutID(t *testing.T) {
	var present bool
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, present = r.Header["Chatgpt-Account-Id"]
		_, _ = w.Write([]byte(codexFixture(t)))
	})
	auth := `{"auth_mode":"chatgpt","tokens":{"access_token":"` + codexAccess + `"}}`
	c, _ := newCodex(t, url, codexHome(t, auth))
	if _, asked := c.Quota(context.Background()); !asked || present {
		t.Errorf("asked %v, header present %v", asked, present)
	}
}

func TestCodexPlanNotAsked(t *testing.T) {
	url := serve(t, func(http.ResponseWriter, *http.Request) { t.Error("asked") })
	cases := map[string]string{ //nolint:gosec // test sentinels, not credentials
		"no file":      "",
		"api key":      `{"auth_mode":"apikey","OPENAI_API_KEY":"sk-x"}`,
		"api key+tok":  `{"auth_mode":"apikey","tokens":{"access_token":"x"}}`,
		"no mode":      `{"tokens":{"access_token":"x"}}`,
		"empty token":  `{"auth_mode":"chatgpt","tokens":{"access_token":""}}`,
		"no tokens":    `{"auth_mode":"chatgpt"}`,
		"invalid json": `{`,
	}
	for name, auth := range cases {
		c, _ := newCodex(t, url, codexHome(t, auth))
		if res, asked := c.Quota(context.Background()); asked || res.State != "" {
			t.Errorf("%s: asked %v, %+v", name, asked, res)
		}
	}
}

func TestCodexPlanDenied(t *testing.T) {
	c, _ := newCodex(t, serveBody(t, 401, codexRefresh), codexHome(t, chatgptAuth("a")))
	res, asked := c.Quota(context.Background())
	if !asked || res.State != PlanUnknown || res.Reason != ReasonDenied {
		t.Errorf("got %+v, asked %v", res, asked)
	}
}

func TestCodexPlanMalformed(t *testing.T) {
	win := func(used, secs, reset string) string {
		return `{"used_percent":` + used + `,"limit_window_seconds":` + secs + `,"reset_at":` + reset + `}`
	}
	good := win("5", "18000", "1797790736")
	body := func(p, s string) string {
		return `{"rate_limit":{"primary_window":` + p + `,"secondary_window":` + s + `}}`
	}
	cases := map[string]string{
		"not json":       `<html>`,
		"no rate_limit":  `{"plan_type":"plus"}`,
		"rate_limit nil": `{"rate_limit":null}`,
		"both absent":    `{"rate_limit":{}}`,
		"both null":      body("null", "null"),
		"string percent": body(win(`"5"`, "18000", "1"), "null"),
		"string seconds": body(good, win("5", `"x"`, "1")),
		"negative":       body(win("-1", "18000", "1"), "null"),
		"zero minutes":   body(win("5", "30", "1"), "null"),
		"missing field":  body(`{"used_percent":5,"limit_window_seconds":60}`, "null"),
		"bad second":     body(good, win(`true`, "60", "1")),
	}
	for name, b := range cases {
		c, _ := newCodex(t, serveBody(t, 200, b), codexHome(t, chatgptAuth("a")))
		res, asked := c.Quota(context.Background())
		if !asked || res.State != PlanUnknown || res.Reason != ReasonFormat || len(res.Windows) != 0 {
			t.Errorf("%s: got %+v, asked %v", name, res, asked)
		}
	}
}

func TestCodexPlanOneWindowAndClamp(t *testing.T) {
	b := `{"rate_limit":{"primary_window":null,"secondary_window":` +
		`{"used_percent":140.5,"limit_window_seconds":604800,"reset_at":1798357850}}}`
	c, _ := newCodex(t, serveBody(t, 200, b), codexHome(t, chatgptAuth("a")))
	res, _ := c.Quota(context.Background())
	if res.State != PlanOK || len(res.Windows) != 1 {
		t.Fatalf("got %+v", res)
	}
	if w := res.Windows[0]; w.UsedPercent != 100 || !w.Clamped || w.WindowMinutes != 10080 {
		t.Errorf("window %+v", w)
	}
}

func TestCodexPlanKeepsNothingElse(t *testing.T) {
	fixture := codexFixture(t)
	c, f := newCodex(t, serveBody(t, 200, fixture), codexHome(t, chatgptAuth("acct-sentinel-789")))
	res, _ := c.Quota(context.Background())
	denied, _ := newCodex(t, serveBody(t, 401, ""), codexHome(t, chatgptAuth("acct-sentinel-789")))
	denied.Fetcher = f
	denied.URL += "/other"
	dres, _ := denied.Quota(context.Background())

	cache, err := os.ReadFile(filepath.Join(f.CacheDir, "codex.json"))
	if err != nil {
		t.Fatal(err)
	}
	out := strings.Join([]string{
		stringify(res), stringify(dres), string(cache),
	}, "\n")
	for _, secret := range []string{
		"peer@example.invalid", "user-0000000000000000000000", "00000000-0000-4000-8000-000000000000",
		"acct-sentinel-789", codexAccess, codexRefresh, "plus",
	} {
		if strings.Contains(out, secret) {
			t.Errorf("%q leaked", secret)
		}
	}
}

func stringify(r PlanResult) string {
	var b strings.Builder
	b.WriteString(r.State + string(r.Reason))
	for _, w := range r.Windows {
		b.WriteString(w.ResetsAt.String())
	}
	return b.String()
}

func TestCodexPlanCacheAnswersWithoutAsking(t *testing.T) {
	calls := 0
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write([]byte(codexFixture(t)))
	})
	c, _ := newCodex(t, url, codexHome(t, chatgptAuth("a")))
	first, _ := c.Quota(context.Background())
	second, asked := c.Quota(context.Background())
	if calls != 1 || !asked || second.State != PlanOK || len(second.Windows) != 2 || !second.ObservedAt.Equal(first.ObservedAt) {
		t.Errorf("calls %d, %+v", calls, second)
	}
}

// The account the request names is part of the cache key: the same token for
// another account asks again.
func TestCodexPlanCacheKeysByAccount(t *testing.T) {
	calls := 0
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write([]byte(codexFixture(t)))
	})
	f, _ := fetcher(t)
	home := t.TempDir()
	c := CodexPlan{Fetcher: f, URL: url, ConfigDir: home}
	for _, account := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(chatgptAuth(account)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, asked := c.Quota(context.Background()); !asked {
			t.Fatal("not asked")
		}
	}
	if calls != 2 {
		t.Errorf("%d requests for two accounts", calls)
	}
}
