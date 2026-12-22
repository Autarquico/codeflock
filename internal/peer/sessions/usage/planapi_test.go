package usage

import (
	"context"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const sentinel = "sk-SENTINEL-token-0123456789"

func fetcher(t *testing.T) (*PlanFetcher, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	f := NewPlanFetcher(filepath.Join(t.TempDir(), "quota"))
	f.Now = func() time.Time { return now }
	return f, &now
}

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

func TestFetchOKSendsHeaders(t *testing.T) {
	f, _ := fetcher(t)
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+sentinel || r.Header.Get("Accept") != "application/json" {
			http.Error(w, "bad headers", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"a":1}`))
	})
	body, reason := f.Fetch(context.Background(), url, http.Header{"Authorization": {"Bearer " + sentinel}})
	if reason != "" || string(body) != `{"a":1}` {
		t.Fatalf("got %q, %q", body, reason)
	}
}

func TestFetchStatusReasons(t *testing.T) {
	cases := map[int]Reason{
		401: ReasonDenied, 403: ReasonDenied, 429: ReasonRateLimited,
		500: ReasonStatus, 204: ReasonStatus, 404: ReasonStatus,
	}
	f, _ := fetcher(t)
	for code, want := range cases {
		url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(sentinel))
		})
		body, got := f.Fetch(context.Background(), url, nil)
		if got != want || body != nil {
			t.Errorf("%d: got %q, %q; want %q", code, body, got, want)
		}
		if strings.Contains(string(got), sentinel) {
			t.Errorf("%d: reason carries the body", code)
		}
	}
}

func TestFetchDoesNotFollowRedirect(t *testing.T) {
	var hits atomic.Int32
	other := serve(t, func(http.ResponseWriter, *http.Request) { hits.Add(1) })
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other, http.StatusFound)
	})
	f, _ := fetcher(t)
	body, reason := f.Fetch(context.Background(), url, http.Header{"Authorization": {"Bearer " + sentinel}})
	if body != nil || reason != ReasonStatus || hits.Load() != 0 {
		t.Fatalf("got %q, %q, %d hits at the other host", body, reason, hits.Load())
	}
}

func TestFetchBodyLimit(t *testing.T) {
	f, _ := fetcher(t)
	big := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		chunk := []byte(strings.Repeat("x", 1<<20))
		for range 10 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	if body, reason := f.Fetch(context.Background(), big, nil); body != nil || reason != ReasonFormat {
		t.Fatalf("10 MiB: got %d bytes, %q", len(body), reason)
	}
	exact := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", planBodyLimit)))
	})
	if body, reason := f.Fetch(context.Background(), exact, nil); len(body) != planBodyLimit || reason != "" {
		t.Fatalf("256 KiB: got %d bytes, %q", len(body), reason)
	}
}

func TestFetchTimeoutByContext(t *testing.T) {
	release := make(chan struct{})
	url := serve(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	f, _ := fetcher(t)
	if body, reason := f.Fetch(ctx, url, nil); body != nil || reason != ReasonTimeout {
		t.Fatalf("got %q, %q", body, reason)
	}
}

func TestFetchNetworkAndConfig(t *testing.T) {
	f, _ := fetcher(t)
	s := httptest.NewServer(http.NotFoundHandler())
	url := s.URL
	s.Close()
	if _, reason := f.Fetch(context.Background(), url, nil); reason != ReasonNetwork {
		t.Errorf("closed server: %q", reason)
	}
	if _, reason := f.Fetch(context.Background(), "http://bad host/\x7f", nil); reason != ReasonBadRequest {
		t.Errorf("bad url: %q", reason)
	}
}

func TestFetchReasonNeverCarriesErrorText(t *testing.T) {
	f, _ := fetcher(t)
	url := "http://" + sentinel + ".invalid:1/"
	_, reason := f.Fetch(context.Background(), url, nil)
	if strings.Contains(string(reason), sentinel) || !slicesContainsReason(reason) {
		t.Fatalf("reason %q is not a fixed one", reason)
	}
}

func slicesContainsReason(r Reason) bool {
	for _, k := range knownReasons {
		if k == r {
			return true
		}
	}
	return false
}

func okResult(at time.Time) PlanResult {
	return PlanResult{
		State: PlanOK, ObservedAt: at,
		Windows: []Window{{UsedPercent: 42.5, WindowMinutes: 300, ResetsAt: at.Add(time.Hour)}, {UsedPercent: 100, WindowMinutes: 10080, Clamped: true}},
	}
}

func TestCacheHitWithinTTLMissAfter(t *testing.T) {
	f, now := fetcher(t)
	key := PlanKey("env", "/cfg", sentinel)
	want := okResult(*now)
	f.Put("claude", key, want)

	*now = now.Add(planCacheTTL - time.Second)
	got, ok := f.Get("claude", key)
	if !ok || got.State != PlanOK || len(got.Windows) != 2 || got.Windows[0] != want.Windows[0] || got.Windows[1] != want.Windows[1] || !got.ObservedAt.Equal(want.ObservedAt) {
		t.Fatalf("hit: %+v %v", got, ok)
	}
	*now = now.Add(time.Second)
	if _, ok := f.Get("claude", key); ok {
		t.Fatal("hit at 5 min")
	}
}

func TestCacheKeepsUnknownWithReason(t *testing.T) {
	f, _ := fetcher(t)
	f.Put("codex", "k", PlanResult{State: PlanUnknown, Reason: ReasonDenied})
	got, ok := f.Get("codex", "k")
	if !ok || got.State != PlanUnknown || got.Reason != ReasonDenied {
		t.Fatalf("%+v %v", got, ok)
	}
}

func TestCacheOtherKeyIsMiss(t *testing.T) {
	f, now := fetcher(t)
	f.Put("claude", PlanKey("env", "", "tokenA"), okResult(*now))
	for _, other := range []string{PlanKey("env", "", "tokenB"), PlanKey("file", "", "tokenA"), PlanKey("env", "/x", "tokenA")} {
		if _, ok := f.Get("claude", other); ok {
			t.Errorf("hit for key %s", other)
		}
	}
	if _, ok := f.Get("codex", PlanKey("env", "", "tokenA")); ok {
		t.Error("hit for another harness")
	}
}

func TestPlanKeyFieldsDoNotBlur(t *testing.T) {
	if PlanKey("ab", "c") == PlanKey("a", "bc") {
		t.Fatal("fields confused")
	}
	if k := PlanKey("env", "", sentinel); strings.Contains(k, "SENTINEL") || len(k) != 2*planKeyBytes {
		t.Fatalf("key %q", k)
	}
}

func TestCacheInvalidEntriesAreMiss(t *testing.T) {
	f, now := fetcher(t)
	stored := now.Format(time.RFC3339)
	obs := stored
	cases := map[string]string{
		"corrupt":        `{not json`,
		"empty":          ``,
		"bad state":      `{"key":"k","state":"meh","observed_at":"` + obs + `","stored_at":"` + stored + `"}`,
		"ok no windows":  `{"key":"k","state":"ok","observed_at":"` + obs + `","stored_at":"` + stored + `"}`,
		"unknown reason": `{"key":"k","state":"unknown","reason":"texto libre","observed_at":"` + obs + `","stored_at":"` + stored + `"}`,
		"percent":        `{"key":"k","state":"ok","windows":[{"used_percent":101,"window_minutes":300,"resets_at":"` + obs + `"}],"observed_at":"` + obs + `","stored_at":"` + stored + `"}`,
		"minutes":        `{"key":"k","state":"ok","windows":[{"used_percent":1,"window_minutes":0,"resets_at":"` + obs + `"}],"observed_at":"` + obs + `","stored_at":"` + stored + `"}`,
		"no percent":     `{"key":"k","state":"ok","windows":[{"window_minutes":300,"resets_at":"` + obs + `"}],"observed_at":"` + obs + `","stored_at":"` + stored + `"}`,
		"null percent":   `{"key":"k","state":"ok","windows":[{"used_percent":null,"window_minutes":300,"resets_at":"` + obs + `"}],"observed_at":"` + obs + `","stored_at":"` + stored + `"}`,
		"no minutes":     `{"key":"k","state":"ok","windows":[{"used_percent":1,"resets_at":"` + obs + `"}],"observed_at":"` + obs + `","stored_at":"` + stored + `"}`,
		"no resets_at":   `{"key":"k","state":"ok","windows":[{"used_percent":1,"window_minutes":300}],"observed_at":"` + obs + `","stored_at":"` + stored + `"}`,
		"no stored_at":   `{"key":"k","state":"unknown","reason":"sin red"}`,
		"future":         `{"key":"k","state":"unknown","reason":"sin red","stored_at":"2027-01-01T00:00:00Z"}`,
	}
	if err := os.MkdirAll(f.CacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range cases {
		if err := os.WriteFile(filepath.Join(f.CacheDir, "claude.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := f.Get("claude", "k"); ok {
			t.Errorf("%s: hit", name)
		}
	}
	good := `{"key":"k","state":"unknown","reason":"sin red","stored_at":"` + stored + `"}`
	if err := os.WriteFile(filepath.Join(f.CacheDir, "claude.json"), []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Get("claude", "k"); !ok {
		t.Error("control entry is a miss")
	}
}

func TestCachePermissionsAndContent(t *testing.T) {
	f, now := fetcher(t)
	f.Put("claude", PlanKey("env", "", sentinel), okResult(*now))
	di, err := os.Stat(f.CacheDir)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(f.CacheDir, "claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("dir %v, file %v", di.Mode().Perm(), fi.Mode().Perm())
	}
	raw, _ := os.ReadFile(filepath.Join(f.CacheDir, "claude.json"))
	if strings.Contains(string(raw), sentinel) {
		t.Fatal("the cache holds the token")
	}
}

func TestExpiredByDeadlineIsNotStored(t *testing.T) {
	f, _ := fetcher(t)
	f.Put("claude", "k", PlanResult{State: PlanUnknown, Reason: ReasonTimeout})
	if _, err := os.Stat(filepath.Join(f.CacheDir, "claude.json")); !os.IsNotExist(err) {
		t.Fatalf("stored: %v", err)
	}
}

func TestPutFailureIsIgnored(t *testing.T) {
	f, now := fetcher(t)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.CacheDir = filepath.Join(blocker, "quota")
	f.Put("claude", "k", okResult(*now))
	if _, ok := f.Get("claude", "k"); ok {
		t.Fatal("hit without a file")
	}
}

func TestCacheDisabledAndBadHarness(t *testing.T) {
	f, now := fetcher(t)
	f.Put("../evil", "k", okResult(*now))
	if _, err := os.Stat(filepath.Join(filepath.Dir(f.CacheDir), "evil.json")); err == nil {
		t.Fatal("path escaped")
	}
	f.CacheDir = ""
	f.Put("claude", "k", okResult(*now))
	if _, ok := f.Get("claude", "k"); ok {
		t.Fatal("hit without dir")
	}
}

// The client of the plan APIs speaks HTTP/1.1 even to a server that offers
// HTTP/2: the HTTP/2 transport of Go logs every header under GODEBUG=http2debug.
func TestPlanClientNeverSpeaksHTTP2(t *testing.T) {
	proto := make(chan int, 1)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { proto <- r.ProtoMajor }))
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(s.Close)
	c := NewPlanClient()
	// Only the CA of the test server is added: the rest of the TLS config, the
	// protocols offered by ALPN included, is the client's own.
	pool := x509.NewCertPool()
	pool.AddCert(s.Certificate())
	c.Transport.(*http.Transport).TLSClientConfig.RootCAs = pool //nolint:forcetypeassert // set by NewPlanClient
	f := &PlanFetcher{Client: c}
	if _, reason := f.Fetch(context.Background(), s.URL, nil); reason != "" {
		t.Fatalf("reason %q", reason)
	}
	if got := <-proto; got != 1 {
		t.Errorf("HTTP/%d", got)
	}
}
