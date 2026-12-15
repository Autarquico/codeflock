//go:build linux || darwin

package mcp_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/mcp"
)

func newToken(t *testing.T) mcp.Token {
	t.Helper()
	tok := mcp.Token{Path: filepath.Join(t.TempDir(), "cflk", "mcp-token")}
	if err := tok.Ensure(); err != nil {
		t.Fatal(err)
	}
	return tok
}

// lockedBuffer is the stderr of a server that tools write to while the test reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func serveHTTP(t *testing.T, profile mcp.Profile, jobs mcp.Jobs, tok mcp.Token) (url string, log *lockedBuffer) {
	t.Helper()
	log = &lockedBuffer{}
	srv := httptest.NewServer(mcp.Handler(mcp.NewRemoteServer(profile, jobs, log), tok))
	t.Cleanup(srv.Close)
	return srv.URL, log
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func connectHTTP(t *testing.T, url, token string) (*sdk.ClientSession, error) {
	t.Helper()
	transport := &sdk.StreamableClientTransport{Endpoint: url, HTTPClient: &http.Client{Transport: bearer{token}}, MaxRetries: -1}
	s, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(), transport, nil)
	if err == nil {
		t.Cleanup(func() { _ = s.Close() })
	}
	return s, err
}

func mustRead(t *testing.T, tok mcp.Token) string {
	t.Helper()
	v, err := tok.Read()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestWithoutTheTokenNothingIsServed(t *testing.T) {
	tok := newToken(t)
	jobs := &fakeJobs{state: "running"}
	url, _ := serveHTTP(t, mcp.Write, jobs, tok)
	good := mustRead(t, tok)
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		for name, tt := range map[string]struct {
			header map[string]string
			want   int
		}{
			"no token":      {nil, http.StatusUnauthorized},
			"another token": {map[string]string{"Authorization": "Bearer " + strings.Repeat("a", 64)}, http.StatusUnauthorized},
			"not bearer":    {map[string]string{"Authorization": "Basic " + good}, http.StatusUnauthorized},
			"a browser":     {map[string]string{"Authorization": "Bearer " + good, "Origin": "http://evil.example"}, http.StatusForbidden},
		} {
			req, _ := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"jobs_stop","arguments":{"job":"job-aaaaaaaaaa"}}}`))
			for k, v := range tt.header {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tt.want {
				t.Errorf("%s %s: %d, want %d", method, name, resp.StatusCode, tt.want)
			}
		}
	}
	if jobs.state != "running" {
		t.Error("a tool ran")
	}
}

func TestOverHTTPTheToolsAreThoseOfStdioWithoutAttach(t *testing.T) {
	tok := newToken(t)
	url, log := serveHTTP(t, mcp.Write, &fakeJobs{state: "running"}, tok)
	s, err := connectHTTP(t, url, mustRead(t, tok))
	if err != nil {
		t.Fatal(err)
	}
	remote := toolNames(t, s)
	stdio := slices.DeleteFunc(toolNames(t, connect(t, mcp.Write, &fakeJobs{})), func(n string) bool { return n == "jobs_attach" })
	if !slices.Equal(remote, stdio) {
		t.Errorf("over HTTP %v, over stdio without attach %v", remote, stdio)
	}
	args := map[string]any{"job": "job-aaaaaaaaaa"}
	overHTTP, overStdio := structured(t, call(t, s, "jobs_get", args)), structured(t, call(t, connect(t, mcp.Write, &fakeJobs{state: "running"}), "jobs_get", args))
	if overHTTP["state"] != "running" || !reflect.DeepEqual(overHTTP, overStdio) {
		t.Errorf("jobs_get over HTTP %v, over stdio %v", overHTTP, overStdio)
	}
	if !strings.Contains(log.String(), "cflk mcp: jobs_get ok") || strings.Contains(log.String(), "job-aaaaaaaaaa") {
		t.Errorf("log = %q", log.String())
	}
}

func TestTheReadProfileChangesNothingOverHTTP(t *testing.T) {
	tok := newToken(t)
	url, _ := serveHTTP(t, mcp.Read, &fakeJobs{}, tok)
	s, err := connectHTTP(t, url, mustRead(t, tok))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range toolNames(t, s) {
		if slices.Contains([]string{"jobs_run", "jobs_send", "jobs_stop", "jobs_resume", "jobs_move", "jobs_pull", "jobs_clean", "jobs_attach"}, name) {
			t.Errorf("read offers %s", name)
		}
	}
}

func TestARotatedTokenStopsTheOldOneAtOnce(t *testing.T) {
	tok := newToken(t)
	url, _ := serveHTTP(t, mcp.Read, &fakeJobs{}, tok)
	old := mustRead(t, tok)
	if _, err := connectHTTP(t, url, old); err != nil {
		t.Fatal(err)
	}
	if err := tok.Rotate(); err != nil {
		t.Fatal(err)
	}
	if _, err := connectHTTP(t, url, old); err == nil {
		t.Error("the old token still connects")
	}
	if _, err := connectHTTP(t, url, mustRead(t, tok)); err != nil {
		t.Errorf("the new token: %v", err)
	}
}

func TestATokenFileOthersCanReadIsRefused(t *testing.T) {
	tok := newToken(t)
	if err := os.Chmod(tok.Path, 0o644); err != nil { //nolint:gosec // the point of the test
		t.Fatal(err)
	}
	if _, err := tok.Read(); err == nil {
		t.Error("a 0644 token was read")
	}
	if info, err := os.Stat(newToken(t).Path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("a new token: %v, %v", info.Mode(), err)
	}
}

func TestOnlyLoopbackAndTheTailnetWithoutAnyAddress(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:7391": true, "[::1]:7391": true, "100.101.102.103:7391": true, "[fd7a:115c:a1e0::1]:7391": true,
		"0.0.0.0:7391": false, "[::]:7391": false, "192.168.1.10:7391": false, "8.8.8.8:7391": false,
	} {
		tcp, err := net.ResolveTCPAddr("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		err = mcp.CheckAddr(tcp, false)
		if (err == nil) != ok {
			t.Errorf("%s: %v", addr, err)
		}
		var coded *domain.Error
		if err != nil && (!strings.Contains(err.Error(), "--any-address") || !errors.As(err, &coded) || coded.Code != domain.CodeInvalidRequest) {
			t.Errorf("%s does not say why: %v", addr, err)
		}
		if mcp.CheckAddr(tcp, true) != nil {
			t.Errorf("%s with --any-address was refused", addr)
		}
	}
}

func TestAFailingToolOverHTTPLeaksNoTokenAndNoErrorText(t *testing.T) {
	tok := newToken(t)
	const sentinel = "peer-said-something-secret"
	jobs := &fakeJobs{attach: domain.NewError(domain.CodeInternal, sentinel, nil)}
	url, log := serveHTTP(t, mcp.Write, &erroringShow{fakeJobs: jobs, err: domain.NewError(domain.CodeNotFound, sentinel+" "+mustRead(t, tok), nil)}, tok)
	s, err := connectHTTP(t, url, mustRead(t, tok))
	if err != nil {
		t.Fatal(err)
	}
	call(t, s, "jobs_get", map[string]any{"job": "job-aaaaaaaaaa"})
	if got := log.String(); strings.Contains(got, sentinel) || strings.Contains(got, mustRead(t, tok)) || !strings.Contains(got, "jobs_get "+string(domain.CodeNotFound)) {
		t.Errorf("log = %q", got)
	}
}

// An error without a code is logged as CF_INTERNAL, without its text.
func TestAnUncodedErrorOverHTTPLogsNoText(t *testing.T) {
	tok := newToken(t)
	const sentinel = "ssh said: something private"
	url, log := serveHTTP(t, mcp.Write, &erroringShow{fakeJobs: &fakeJobs{}, err: errors.New(sentinel)}, tok)
	s, err := connectHTTP(t, url, mustRead(t, tok))
	if err != nil {
		t.Fatal(err)
	}
	call(t, s, "jobs_get", map[string]any{"job": "job-aaaaaaaaaa"})
	if got := log.String(); strings.Contains(got, sentinel) || !strings.Contains(got, "jobs_get "+string(domain.CodeInternal)) {
		t.Errorf("log = %q", got)
	}
}

// erroringShow is a network whose Show fails with err.
type erroringShow struct {
	*fakeJobs
	err error
}

func (e *erroringShow) Show(context.Context, string) (cli.JobView, error) {
	return cli.JobView{}, e.err
}
