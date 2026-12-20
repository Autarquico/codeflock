package usage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	claudeAccess  = "sk-ant-oat01-SENTINEL-access"
	claudeRefresh = "sk-ant-ort01-SENTINEL-refresh"
)

type claudeRig struct {
	plan  ClaudePlan
	hits  *atomic.Int32
	auth  *atomic.Value // Authorization of the last request
	cache string
	creds string
}

// newClaudeRig serves body with status and holds a login in a config dir.
func newClaudeRig(t *testing.T, status int, body string, expiresAt time.Time) *claudeRig {
	t.Helper()
	r := &claudeRig{hits: new(atomic.Int32), auth: new(atomic.Value)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.hits.Add(1)
		r.auth.Store(req.Header.Get("Authorization"))
		if req.Header.Get("Anthropic-Beta") != "oauth-2025-04-20" || req.Header.Get("Accept") != "application/json" {
			http.Error(w, "bad headers", http.StatusBadRequest)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	r.cache = filepath.Join(dir, "quota")
	r.creds = filepath.Join(dir, ".credentials.json")
	login := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"refreshToken":%q,"expiresAt":%d}}`,
		claudeAccess, claudeRefresh, expiresAt.UnixMilli())
	if err := os.WriteFile(r.creds, []byte(login), 0o600); err != nil {
		t.Fatal(err)
	}
	f := NewPlanFetcher(r.cache)
	f.Now = func() time.Time { return time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC) }
	r.plan = ClaudePlan{
		Fetcher: f, URL: srv.URL, ConfigDir: dir, GOOS: "linux",
		Getenv: func(string) string { return "" },
	}
	return r
}

func later() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) }

func TestClaudePlanFixture(t *testing.T) {
	body, err := os.ReadFile("testdata/claude-oauth-usage.json")
	if err != nil {
		t.Fatal(err)
	}
	r := newClaudeRig(t, 200, string(body), later())
	got := r.plan.Quota(context.Background())
	if got.State != PlanOK || len(got.Windows) != 1 {
		t.Fatalf("got %+v", got)
	}
	w := got.Windows[0]
	if w.UsedPercent != 36 || w.WindowMinutes != 10080 || w.Clamped || w.ResetsAt.IsZero() {
		t.Errorf("window = %+v", w)
	}
	if !got.ObservedAt.Equal(r.plan.Fetcher.now()) {
		t.Errorf("ObservedAt = %v", got.ObservedAt)
	}
	if a := r.auth.Load(); a != "Bearer "+claudeAccess {
		t.Errorf("Authorization = %v", a)
	}
}

func TestClaudePlanFixtureHasNoPersonalData(t *testing.T) {
	body, err := os.ReadFile("testdata/claude-oauth-usage.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"@", "uuid", "email", "account_id", "org_id"} {
		if strings.Contains(string(body), s) {
			t.Errorf("fixture contains %q", s)
		}
	}
}

func TestClaudePlanMappingTable(t *testing.T) {
	const reset = "2026-12-21T20:00:00+00:00"
	win := func(u string) string { return fmt.Sprintf(`{"utilization":%s,"resets_at":%q}`, u, reset) }
	tests := []struct {
		name    string
		body    string
		state   string
		reason  Reason
		minutes []int
		pct     float64
		clamped bool
	}{
		{"both null", `{"five_hour":null,"seven_day":null}`, PlanUnknown, ReasonNoWindows, nil, 0, false},
		{"both absent", `{"other":1}`, PlanUnknown, ReasonFormat, nil, 0, false},
		{"not an object", `[1]`, PlanUnknown, ReasonFormat, nil, 0, false},
		{"broken json", `{"five_hour":`, PlanUnknown, ReasonFormat, nil, 0, false},
		{"one valid one null", `{"five_hour":null,"seven_day":` + win("36.0") + `}`, PlanOK, "", []int{10080}, 36, false},
		{"one valid one absent", `{"five_hour":` + win("80") + `}`, PlanOK, "", []int{300}, 80, false},
		{"both valid", `{"five_hour":` + win("80") + `,"seven_day":` + win("36") + `}`, PlanOK, "", []int{300, 10080}, 80, false},
		{"valid and malformed", `{"five_hour":` + win("80") + `,"seven_day":"x"}`, PlanUnknown, ReasonFormat, nil, 0, false},
		{"null and absent", `{"five_hour":null}`, PlanUnknown, ReasonNoWindows, nil, 0, false},
		{"zero is real", `{"seven_day":` + win("0") + `}`, PlanOK, "", []int{10080}, 0, false},
		{"utilization absent", `{"seven_day":{"resets_at":"` + reset + `"}}`, PlanUnknown, ReasonFormat, nil, 0, false},
		{"utilization null", `{"seven_day":` + win("null") + `}`, PlanUnknown, ReasonFormat, nil, 0, false},
		{"utilization negative", `{"seven_day":` + win("-1") + `}`, PlanUnknown, ReasonFormat, nil, 0, false},
		{"utilization string", `{"seven_day":` + win(`"36"`) + `}`, PlanUnknown, ReasonFormat, nil, 0, false},
		{"resets_at absent", `{"seven_day":{"utilization":3}}`, PlanUnknown, ReasonFormat, nil, 0, false},
		{"resets_at not rfc3339", `{"seven_day":{"utilization":3,"resets_at":"tomorrow"}}`, PlanUnknown, ReasonFormat, nil, 0, false},
		{"over 100 clamps", `{"seven_day":` + win("140.5") + `}`, PlanOK, "", []int{10080}, 100, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newClaudeRig(t, 200, tc.body, later())
			got := r.plan.Quota(context.Background())
			if got.State != tc.state || got.Reason != tc.reason || len(got.Windows) != len(tc.minutes) {
				t.Fatalf("got %+v", got)
			}
			for i, m := range tc.minutes {
				if got.Windows[i].WindowMinutes != m {
					t.Errorf("window %d minutes = %d, want %d", i, got.Windows[i].WindowMinutes, m)
				}
			}
			if len(tc.minutes) > 0 && (got.Windows[0].UsedPercent != tc.pct || got.Windows[0].Clamped != tc.clamped) {
				t.Errorf("window 0 = %+v", got.Windows[0])
			}
		})
	}
}

func TestClaudePlanEnvTokenIsFinal(t *testing.T) {
	r := newClaudeRig(t, 401, `{"error":"no"}`, later())
	if err := os.Remove(r.creds); err != nil { // reading it would be a second source
		t.Fatal(err)
	}
	if err := os.Mkdir(r.creds, 0o700); err != nil { // and reading it would fail loudly
		t.Fatal(err)
	}
	r.plan.Getenv = func(k string) string {
		if k == "CLAUDE_CODE_OAUTH_TOKEN" {
			return "env-" + claudeAccess
		}
		return ""
	}
	got := r.plan.Quota(context.Background())
	if got.State != PlanUnknown || got.Reason != ReasonDenied {
		t.Fatalf("got %+v", got)
	}
	if r.hits.Load() != 1 || r.auth.Load() != "Bearer env-"+claudeAccess {
		t.Errorf("hits=%d auth=%v", r.hits.Load(), r.auth.Load())
	}
}

func TestClaudePlanFileDeniedDoesNotTryKeychain(t *testing.T) {
	r := newClaudeRig(t, 403, `{}`, later())
	r.plan.Keychain = func(context.Context) ([]byte, error) {
		t.Error("keychain read on linux")
		return nil, errors.New("no")
	}
	if got := r.plan.Quota(context.Background()); got.Reason != ReasonDenied {
		t.Fatalf("got %+v", got)
	}
}

func TestClaudePlanExpiredMakesNoRequestAndLeavesFile(t *testing.T) {
	r := newClaudeRig(t, 200, `{}`, time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC))
	before, _ := os.ReadFile(r.creds)
	got := r.plan.Quota(context.Background())
	if got.State != PlanUnknown || got.Reason != ReasonExpired || r.hits.Load() != 0 {
		t.Fatalf("got %+v hits=%d", got, r.hits.Load())
	}
	after, _ := os.ReadFile(r.creds)
	if string(before) != string(after) {
		t.Error("credentials file changed")
	}
}

func TestClaudePlanNoLogin(t *testing.T) {
	r := newClaudeRig(t, 200, `{}`, later())
	_ = os.Remove(r.creds)
	if got := r.plan.Quota(context.Background()); got.Reason != ReasonNoToken || r.hits.Load() != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestClaudePlanKeychainOnDarwin(t *testing.T) {
	r := newClaudeRig(t, 200, `{"seven_day":{"utilization":5,"resets_at":"2026-12-21T20:00:00Z"}}`, later())
	_ = os.Remove(r.creds) // the file is not read on darwin
	r.plan.GOOS = "darwin"
	r.plan.Keychain = func(context.Context) ([]byte, error) {
		return []byte(fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"expiresAt":%d}}`, claudeAccess, later().UnixMilli())), nil
	}
	if got := r.plan.Quota(context.Background()); got.State != PlanOK {
		t.Fatalf("got %+v", got)
	}
	if r.auth.Load() != "Bearer "+claudeAccess {
		t.Errorf("auth = %v", r.auth.Load())
	}
}

func TestClaudePlanHungKeychainIsCutByContext(t *testing.T) {
	r := newClaudeRig(t, 200, `{}`, later())
	r.plan.GOOS = "darwin"
	r.plan.Keychain = func(ctx context.Context) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	got := r.plan.Quota(ctx)
	if got.State != PlanUnknown || got.Reason != ReasonTimeout || r.hits.Load() != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestClaudePlanHungSecurityBinaryIsKilled(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nexec sleep 30\n"
	if err := os.WriteFile(filepath.Join(bin, "security"), []byte(script), 0o700); err != nil { //nolint:gosec // test stub
		t.Skip("cannot write a stub")
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	r := newClaudeRig(t, 200, `{}`, later())
	r.plan.GOOS = "darwin"
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	got := r.plan.Quota(ctx)
	if got.Reason != ReasonTimeout || time.Since(start) > 2*time.Second {
		t.Fatalf("got %+v after %v", got, time.Since(start))
	}
}

func TestClaudePlanCacheShortCircuitsAndKeysByToken(t *testing.T) {
	r := newClaudeRig(t, 200, `{"seven_day":{"utilization":5,"resets_at":"2026-12-21T20:00:00Z"}}`, later())
	r.plan.Quota(context.Background())
	r.plan.Quota(context.Background())
	if r.hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", r.hits.Load())
	}
	r.plan.Getenv = func(string) string { return "another-token" }
	r.plan.Quota(context.Background())
	if r.hits.Load() != 2 {
		t.Fatalf("a new credential must not use the cache, hits = %d", r.hits.Load())
	}
}

func TestClaudePlanTokenNeverLeaks(t *testing.T) {
	echo := fmt.Sprintf(`{"seven_day":{"utilization":5,"resets_at":"2026-12-21T20:00:00Z"},"echo":%q,"token":%q}`, claudeAccess, claudeRefresh)
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"200 echoing": {200, echo},
		"401 echoing": {401, echo},
		"500 echoing": {500, echo},
		"broken json": {200, `{"x":"` + claudeAccess},
		"empty":       {200, ``},
	} {
		t.Run(name, func(t *testing.T) {
			r := newClaudeRig(t, tc.status, tc.body, later())
			got := r.plan.Quota(context.Background())
			assertNoSentinel(t, fmt.Sprintf("%+v", got))
			_ = filepath.Walk(r.cache, func(p string, info os.FileInfo, err error) error {
				if err == nil && !info.IsDir() {
					raw, _ := os.ReadFile(p) //nolint:gosec // a file under the test cache
					assertNoSentinel(t, string(raw))
				}
				return nil
			})
		})
	}
}

func TestClaudePlanTimeoutLeaksNothing(t *testing.T) {
	r := newClaudeRig(t, 200, `{}`, later())
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		<-req.Context().Done()
	}))
	defer slow.Close()
	r.plan.URL = slow.URL
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	got := r.plan.Quota(ctx)
	if got.Reason != ReasonTimeout {
		t.Fatalf("got %+v", got)
	}
	assertNoSentinel(t, fmt.Sprintf("%+v", got))
}

func assertNoSentinel(t *testing.T, s string) {
	t.Helper()
	if strings.Contains(s, "SENTINEL") {
		t.Errorf("credential leaked in %q", s)
	}
}

// An expiresAt of 0, or below, is a date long past, not a missing one.
func TestClaudePlanZeroOrNegativeExpiryIsExpired(t *testing.T) {
	for _, ms := range []int64{0, -1, time.Time{}.UnixMilli()} {
		r := newClaudeRig(t, 200, `{}`, later())
		login := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"expiresAt":%d}}`, claudeAccess, ms)
		if err := os.WriteFile(r.creds, []byte(login), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := r.plan.Quota(context.Background()); got.Reason != ReasonExpired || r.hits.Load() != 0 {
			t.Errorf("expiresAt %d: %+v, %d requests", ms, got, r.hits.Load())
		}
	}
}
