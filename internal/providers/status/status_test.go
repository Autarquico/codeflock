package status_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/providers/status"
)

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

func fixture(t *testing.T, name string) http.HandlerFunc {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name) //nolint:gosec // a fixture of this package
	if err != nil {
		t.Fatal(err)
	}
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) }
}

func fetch(t *testing.T, timeout time.Duration, sources ...status.Source) status.Report {
	t.Helper()
	c := status.NewClient()
	c.Sources, c.Timeout = sources, timeout
	return c.Fetch(context.Background())
}

func TestFixturesMapToLevels(t *testing.T) {
	rep := fetch(t, time.Second,
		status.Source{Name: "anthropic", URL: serve(t, fixture(t, "anthropic-summary.json"))},
		status.Source{Name: "openai", URL: serve(t, fixture(t, "openai-summary.json"))})
	a, o := rep.Providers[0], rep.Providers[1]
	if a.Status != status.Operational || len(a.Incidents) != 0 || len(a.Components) != 0 {
		t.Errorf("anthropic = %+v", a)
	}
	if o.Status != status.Degraded || len(o.Components) != 3 || len(o.Incidents) != 2 {
		t.Fatalf("openai = %+v", o)
	}
	if o.Incidents[0].Title == "" || !strings.HasPrefix(o.Incidents[0].Link, "https://") {
		t.Errorf("incident = %+v", o.Incidents[0])
	}
	if !rep.AnyRead() {
		t.Error("AnyRead is false")
	}
}

func page(indicator, extra string) string {
	return `{"page":{"url":"https://status.example.com/"},"status":{"indicator":"` + indicator + `"},` + extra + `}`
}

func TestIndicatorAndComponentMapping(t *testing.T) {
	degradedComponent := `"components":[{"name":"API","status":"partial_outage"}],"incidents":[]`
	none := `"components":[],"incidents":[]`
	for _, tc := range []struct {
		body string
		want status.Level
	}{
		{page("none", none), status.Operational},
		{page("minor", none), status.Degraded},
		{page("major", none), status.Outage},
		{page("critical", none), status.Outage},
		{page("none", degradedComponent), status.Degraded},
		{page("critical", degradedComponent), status.Outage},
		{page("surprise", none), status.Unknown},
		{`[]`, status.Unknown},
	} {
		url := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tc.body)) })
		if got := fetch(t, time.Second, status.Source{Name: "p", URL: url}).Providers[0].Status; got != tc.want {
			t.Errorf("%s: %s, want %s", tc.body, got, tc.want)
		}
	}
}

func TestOnlyOpenIncidentsAndOnlyHTTPSLinks(t *testing.T) {
	body := page("minor", `"components":[],"incidents":[`+
		`{"name":"open","status":"investigating","shortlink":"http://stspg.io/x"},`+
		`{"name":"done","status":"resolved","shortlink":"https://stspg.io/y"},`+
		`{"name":"review","status":"postmortem","shortlink":"https://stspg.io/z"},`+
		`{"name":"short","status":"monitoring","shortlink":"https://stspg.io/w"}]`)
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
	inc := fetch(t, time.Second, status.Source{Name: "p", URL: url}).Providers[0].Incidents
	if len(inc) != 2 || inc[0].Link != "https://status.example.com/" || inc[1].Link != "https://stspg.io/w" {
		t.Errorf("incidents = %+v", inc)
	}
}

func TestHungSourceIsUnknownAndTheOtherIsShown(t *testing.T) {
	hung := serve(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	start := time.Now()
	rep := fetch(t, 200*time.Millisecond,
		status.Source{Name: "anthropic", URL: serve(t, fixture(t, "anthropic-summary.json"))},
		status.Source{Name: "openai", URL: hung})
	if time.Since(start) > 3*time.Second {
		t.Errorf("took %s", time.Since(start))
	}
	if rep.Providers[0].Status != status.Operational {
		t.Errorf("anthropic = %+v", rep.Providers[0])
	}
	if o := rep.Providers[1]; o.Status != status.Unknown || o.Reason == "" {
		t.Errorf("openai = %+v", o)
	}
}

func TestHostileAnswers(t *testing.T) {
	t.Run("5 MiB is unknown", func(t *testing.T) {
		url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat(" ", 5<<20)))
		})
		if p := fetch(t, time.Second, status.Source{Name: "p", URL: url}).Providers[0]; p.Status != status.Unknown || !strings.Contains(p.Reason, "1 MiB") {
			t.Errorf("p = %+v", p)
		}
	})
	t.Run("the body of an error is not in the reason", func(t *testing.T) {
		url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("secret-body"))
		})
		if p := fetch(t, time.Second, status.Source{Name: "p", URL: url}).Providers[0]; p.Reason != "HTTP 500" {
			t.Errorf("reason = %q", p.Reason)
		}
	})
	t.Run("a redirect is not followed", func(t *testing.T) {
		url := serve(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://127.0.0.1:1/", http.StatusMovedPermanently)
		})
		if p := fetch(t, time.Second, status.Source{Name: "p", URL: url}).Providers[0]; p.Status != status.Unknown || p.Reason != "HTTP 301" {
			t.Errorf("p = %+v", p)
		}
	})
	t.Run("characters that reorder text are dropped, and a link with one is not kept", func(t *testing.T) {
		body := page("minor", `"components":[],"incidents":[{"name":"ok\u202egnp.exe","status":"investigating","shortlink":"https://a.b/\u2066x"}]`)
		url := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
		inc := fetch(t, time.Second, status.Source{Name: "p", URL: url}).Providers[0].Incidents[0]
		if inc.Title != "okgnp.exe" || inc.Link != "https://status.example.com/" {
			t.Errorf("incident = %+v", inc)
		}
	})
	t.Run("a link too long to keep whole is not cut into another", func(t *testing.T) {
		long := "https://a.b/" + strings.Repeat("x", 300)
		body := page("minor", `"components":[],"incidents":[{"name":"x","status":"investigating","shortlink":"`+long+`"}]`)
		url := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
		if l := fetch(t, time.Second, status.Source{Name: "p", URL: url}).Providers[0].Incidents[0].Link; l != "https://status.example.com/" {
			t.Errorf("link = %q", l)
		}
	})
	t.Run("control characters are dropped", func(t *testing.T) {
		body := page("minor", `"components":[{"name":"A\u001b[31mPI","status":"degraded_performance"}],"incidents":[{"name":"x\u001b]0;pwned\u0007y\nz","status":"investigating","shortlink":"https://a.b/\u001b"}]`)
		url := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
		p := fetch(t, time.Second, status.Source{Name: "p", URL: url}).Providers[0]
		for _, s := range []string{p.Components[0].Name, p.Incidents[0].Title, p.Incidents[0].Link} {
			if strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
				t.Errorf("%q has control characters", s)
			}
		}
	})
}

func TestUnreachableIsUnknown(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	rep := fetch(t, time.Second, status.Source{Name: "p", URL: url})
	if rep.Providers[0].Status != status.Unknown || rep.AnyRead() {
		t.Errorf("rep = %+v", rep)
	}
}
