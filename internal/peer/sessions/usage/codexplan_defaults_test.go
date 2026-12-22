package usage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func codexLogin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	auth := `{"auth_mode":"chatgpt","tokens":{"access_token":"tok"}}`
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(auth), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCodexPlanWithoutURLAsksTheProductionEndpoint(t *testing.T) {
	var asked string
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		asked = r.URL.String()
		return &http.Response{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}

	res, ok := CodexPlan{Fetcher: &PlanFetcher{Client: client}, ConfigDir: codexLogin(t)}.Quota(context.Background())

	if !ok || asked != CodexPlanURL || res.Reason != ReasonRateLimited {
		t.Errorf("asked %q, result %+v, %v", asked, res, ok)
	}
}

func TestCodexPlanWithoutFetcherStillAsks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	res, ok := CodexPlan{URL: srv.URL, ConfigDir: codexLogin(t)}.Quota(context.Background())

	if !ok || res.Reason != ReasonDenied {
		t.Errorf("result %+v, %v", res, ok)
	}
}
