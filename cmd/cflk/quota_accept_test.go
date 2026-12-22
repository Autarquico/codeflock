//go:build linux || darwin

package main

// Acceptance tests of docs/specs/claude-plan-quota.md, one per scenario of
// "Criterios de aceptación", through the peer, the fleet, the CLI and the MCP
// tools. What the readers of internal/peer/sessions/usage already prove (the
// mapping table, the keychain, the body limit, the redirect) is not repeated.
//
// Nothing here reaches the network or a real login: every test goes through
// quotaPeerWith, which isolates HOME, CLAUDE_CONFIG_DIR, CODEX_HOME, the
// environment and the keychain, and gives the readers a client and URLs that
// stay on this machine.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/mcp"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/remote/remotetest"
	"github.com/Autarquico/codeflock/internal/peer/wire"
)

const (
	acceptAccess  = "sk-ant-oat01-SENTINEL-access"
	acceptRefresh = "sk-ant-ort01-SENTINEL-refresh"

	codexAccess   = "codex-SENTINEL-access-token"
	codexRefresh  = "codex-SENTINEL-refresh-token"
	codexIDToken  = "codex-SENTINEL-id-token"
	codexEmail    = "peer@example.invalid"
	codexUserID   = "user-0000000000000000000000"
	codexAccount  = "00000000-0000-4000-8000-000000000000"
	usageTestdata = "../../internal/peer/sessions/usage/testdata/"
)

// --- fixtures -------------------------------------------------------------

// claudeFixture is the response of the spike with its reset in the future, so
// that the quota is not taken for reset whenever the test runs.
func claudeFixture(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(usageTestdata + "claude-oauth-usage.json")
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(raw), "2026-12-21T20:00:00+00:00", time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339))
}

func codexFixture(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(usageTestdata + "codex-wham-usage.json")
	if err != nil {
		t.Fatal(err)
	}
	out := strings.ReplaceAll(string(raw), "1797790736", fmt.Sprint(time.Now().Add(5*time.Hour).Unix()))
	return strings.ReplaceAll(out, "1798357850", fmt.Sprint(time.Now().Add(7*24*time.Hour).Unix()))
}

func claudeWindows(fiveHour, sevenDay int) string {
	resets := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	return fmt.Sprintf(`{"five_hour":{"utilization":%d,"resets_at":%q},"seven_day":{"utilization":%d,"resets_at":%q}}`, fiveHour, resets, sevenDay, resets)
}

// --- the endpoints --------------------------------------------------------

// planAPI is both endpoints on one local server: /claude and /codex.
type planAPI struct {
	*httptest.Server
	mu   sync.Mutex
	hits map[string]int
}

func newPlanAPI(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, n int)) *planAPI {
	t.Helper()
	a := &planAPI{hits: map[string]int{}}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.hits[r.URL.Path]++
		n := a.hits[r.URL.Path]
		a.mu.Unlock()
		handle(w, r, n)
	}))
	t.Cleanup(a.Close)
	return a
}

// fixtures answers the response of each path.
func fixtures(claudeBody, codexBody string) func(http.ResponseWriter, *http.Request, int) {
	return func(w http.ResponseWriter, r *http.Request, _ int) {
		if r.URL.Path == "/codex" {
			_, _ = w.Write([]byte(codexBody))
			return
		}
		_, _ = w.Write([]byte(claudeBody))
	}
}

func (a *planAPI) count(path string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hits[path]
}

func (a *planAPI) total() int { return a.count("/claude") + a.count("/codex") }

// hold keeps the request for d, or until the client gives up.
func hold(r *http.Request, d time.Duration) {
	select {
	case <-time.After(d):
	case <-r.Context().Done():
	}
}

// seams reads the Claude login as Linux does, from .credentials.json, on any
// runner: on darwin the keychain would come first.
func (a *planAPI) seams() planSeams {
	return planSeams{claudeURL: a.URL + "/claude", codexURL: a.URL + "/codex", client: a.Client(), goos: "linux"}
}

// withToken is the login CLAUDE_CODE_OAUTH_TOKEN gives, read through the
// getenv of the peer, never the real environment.
func (s planSeams) withToken(token func() string) planSeams {
	s.getenv = func(k string) string {
		if k == "CLAUDE_CODE_OAUTH_TOKEN" {
			return token()
		}
		return ""
	}
	return s
}

func fixed(token string) func() string { return func() string { return token } }

// clock is a time the test moves.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Now()} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// --- the peer -------------------------------------------------------------

type acceptPeer struct {
	*localJobs
	codexHome, claudeDir, root string
}

func newAcceptPeer(t *testing.T, config string, plan planSeams, have ...string) acceptPeer {
	t.Helper()
	home := t.TempDir()
	l := quotaPeerWith(t, home, config, plan, have...)
	p, err := l.open()
	if err != nil {
		t.Fatal(err)
	}
	return acceptPeer{localJobs: l, codexHome: home, claudeDir: os.Getenv("CLAUDE_CONFIG_DIR"), root: p.root}
}

// fleet is the peer alone, as `cflk peers` sees it.
func (a acceptPeer) fleet() *fleet {
	return &fleet{
		local: a.localJobs, timeout: 400 * time.Millisecond,
		discover: func(context.Context) (discovery.Result, error) { return discovery.Result{}, nil },
	}
}

func (a acceptPeer) quota(t *testing.T, harness string) wire.HarnessQuota {
	t.Helper()
	return quotaOf(t, a.localJobs)[harness]
}

func writeClaudeLogin(t *testing.T, dir, access string, expiresAt time.Time) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".credentials.json")
	login := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"refreshToken":%q,"expiresAt":%d}}`, access, acceptRefresh, expiresAt.UnixMilli())
	if err := os.WriteFile(path, []byte(login), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeCodexLogin(t *testing.T, home, mode string) {
	t.Helper()
	login := fmt.Sprintf(`{"auth_mode":%q,"tokens":{"access_token":%q,"refresh_token":%q,"id_token":%q,"account_id":%q}}`, mode, codexAccess, codexRefresh, codexIDToken, codexAccount)
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(login), 0o600); err != nil {
		t.Fatal(err)
	}
}

// --- the surfaces ---------------------------------------------------------

func cflk(t *testing.T, f *fleet, args ...string) (stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	if code := cli.RunContextWith(t.Context(), cli.Options{Jobs: f}, args, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("cflk %v = %d: %s %s", args, code, out.String(), errOut.String())
	}
	return out.String(), errOut.String()
}

// peersJSON is `cflk peers --json` as a person's script reads it.
func peersJSON(t *testing.T, f *fleet) (map[string]cli.HarnessQuota, string) {
	t.Helper()
	out, errOut := cflk(t, f, "peers", "--json")
	var peers []cli.PeerView
	if err := json.Unmarshal([]byte(out), &peers); err != nil || len(peers) == 0 || peers[0].Quota == nil {
		t.Fatalf("peers --json = %q: %v", out, err)
	}
	got := map[string]cli.HarnessQuota{}
	for _, h := range peers[0].Quota.Harnesses {
		got[h.Harness] = h
	}
	return got, out + errOut
}

func mcpSession(t *testing.T, f *fleet) *sdk.ClientSession {
	t.Helper()
	server, client := sdk.NewInMemoryTransports()
	if _, err := mcp.NewServer(mcp.Stdio, mcp.Read, f, io.Discard).Connect(t.Context(), server, nil); err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(), client, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// mcpCall is what a tool answers, whole, as the agent receives it.
func mcpCall(t *testing.T, s *sdk.ClientSession, tool string) string {
	t.Helper()
	res, err := s.CallTool(t.Context(), &sdk.CallToolParams{Name: tool})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// everySurface is what a person or an agent can read of the quota of the peer.
func everySurface(t *testing.T, f *fleet) map[string]string {
	t.Helper()
	text, textErr := cflk(t, f, "peers")
	_, jsonOut := peersJSON(t, f)
	s := mcpSession(t, f)
	return map[string]string{
		"peers": text + textErr, "peers --json": jsonOut,
		"peers_list": mcpCall(t, s, "peers_list"), "peers_quota": mcpCall(t, s, "peers_quota"),
	}
}

func assertHidden(t *testing.T, where, haystack string, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if strings.Contains(haystack, s) {
			t.Errorf("%s shows %q", where, s)
		}
	}
}

// assertNothingOnDisk walks root: no file of it holds any of the secrets.
func assertNothingOnDisk(t *testing.T, root string, secrets ...string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&fs.ModeSocket != 0 {
			return nil //nolint:nilerr // what cannot be read holds nothing the test can see
		}
		raw, err := os.ReadFile(path) //nolint:gosec // the state of the peer of this test
		if err != nil {
			return nil //nolint:nilerr // see above
		}
		assertHidden(t, path, string(raw), secrets...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// --- Scenario: Cuota del plan ---------------------------------------------

func TestPlanQuota_CuotaDelPlan(t *testing.T) {
	api := newPlanAPI(t, fixtures(claudeFixture(t), ""))
	p := newAcceptPeer(t, planConfig(t, ""), api.seams(), "claude")
	writeClaudeLogin(t, p.claudeDir, acceptAccess, time.Now().Add(time.Hour))
	f := p.fleet()

	text, _ := cflk(t, f, "peers")
	if !strings.Contains(text, "claude 36%/7d · hace") || strings.Contains(text, "5h") {
		t.Errorf("cflk peers = %q", text)
	}
	h, _ := peersJSON(t, f)
	c := h["claude"]
	if c.Status != "ok" || c.Source != "api" || len(c.Windows) != 1 || c.Windows[0].WindowMinutes != 10080 || c.Windows[0].UsedPercent != 36 {
		t.Errorf("claude = %+v", c)
	}
	if api.total() != 1 {
		t.Errorf("%d requests, want 1", api.total())
	}
}

// --- Scenario: Las dos ventanas, la más llena primero ---------------------

func TestPlanQuota_LasDosVentanasLaMasLlenaPrimero(t *testing.T) {
	for want, body := range map[string]string{
		"claude 80%/5h 36%/7d": claudeWindows(80, 36),
		"claude 80%/7d 36%/5h": claudeWindows(36, 80),
	} {
		api := newPlanAPI(t, fixtures(body, ""))
		p := newAcceptPeer(t, planConfig(t, ""), api.seams().withToken(fixed("tok")), "claude")
		text, _ := cflk(t, p.fleet(), "peers")
		if !strings.Contains(text, want+" · hace") {
			t.Errorf("cflk peers = %q, want %q", text, want)
		}
	}
}

// --- Scenario: Login caducado ---------------------------------------------

func TestPlanQuota_LoginCaducado(t *testing.T) {
	api := newPlanAPI(t, fixtures(claudeFixture(t), ""))
	p := newAcceptPeer(t, planConfig(t, ""), api.seams(), "claude")
	path := writeClaudeLogin(t, p.claudeDir, acceptAccess, time.Now().Add(-time.Hour))
	before, _ := os.ReadFile(path) //nolint:gosec // a file of the test
	got := p.quota(t, "claude")
	after, _ := os.ReadFile(path) //nolint:gosec // a file of the test
	if got.Status != wire.QuotaUnknown || got.Reason != "login caducado" || api.total() != 0 || !bytes.Equal(before, after) {
		t.Errorf("claude = %+v, %d requests, file changed: %v", got, api.total(), !bytes.Equal(before, after))
	}
}

func TestPlanQuota_LoginCaducadoNoSacaLaCacheVigente(t *testing.T) {
	clk := newClock()
	api := newPlanAPI(t, fixtures(claudeFixture(t), ""))
	plan := api.seams()
	plan.now = clk.now
	p := newAcceptPeer(t, planConfig(t, ""), plan, "claude")
	writeClaudeLogin(t, p.claudeDir, acceptAccess, clk.now().Add(3*time.Minute))
	if got := p.quota(t, "claude"); got.Status != wire.QuotaOK {
		t.Fatalf("while valid: %+v", got)
	}
	clk.advance(4 * time.Minute) // the cache lives 5 min, the login 3
	if got := p.quota(t, "claude"); got.Status != wire.QuotaUnknown || got.Reason != "login caducado" || api.total() != 1 {
		t.Errorf("claude = %+v, %d requests", got, api.total())
	}
}

// --- Scenario: El token no se deja ver ------------------------------------

func TestPlanQuota_ElTokenNoSeDejaVer(t *testing.T) {
	var mode atomic.Value
	api := newPlanAPI(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		auth := r.Header.Get("Authorization")
		w.Header().Set("X-Echo", auth)
		switch mode.Load() {
		case "401":
			http.Error(w, auth, http.StatusUnauthorized)
		case "500":
			http.Error(w, auth+acceptRefresh, http.StatusInternalServerError)
		case "timeout":
			hold(r, 5*time.Second)
		case "broken":
			_, _ = w.Write([]byte(`{"five_hour": ` + auth)) //nolint:gosec // test handler: a fixture, not served to a browser
		case "echo":
			_, _ = w.Write([]byte(strings.Replace(claudeFixture(t), `{`, `{"echo":"`+auth+acceptRefresh+`",`, 1))) //nolint:gosec // test handler: a fixture, not served to a browser
		default:
			_, _ = w.Write([]byte(claudeFixture(t)))
		}
	})
	for _, m := range []string{"200", "401", "500", "timeout", "broken", "echo"} {
		mode.Store(m)
		plan := api.seams()
		plan.budget = 300 * time.Millisecond
		p := newAcceptPeer(t, planConfig(t, ""), plan, "claude")
		writeClaudeLogin(t, p.claudeDir, acceptAccess, time.Now().Add(time.Hour))
		for where, out := range everySurface(t, p.fleet()) {
			assertHidden(t, m+": "+where, out, acceptAccess, acceptRefresh)
		}
		got := p.quota(t, "claude")
		assertHidden(t, m+": reason", got.Reason, acceptAccess, acceptRefresh)
		assertNothingOnDisk(t, p.root, acceptAccess, acceptRefresh)
	}
}

// --- Scenario: Acceso denegado --------------------------------------------

func TestPlanQuota_AccesoDenegado(t *testing.T) {
	api := newPlanAPI(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		http.Error(w, "BODY-OF-THE-DENIAL", http.StatusForbidden)
	})
	p := newAcceptPeer(t, planConfig(t, ""), api.seams().withToken(fixed("tok")), "claude")
	got := p.quota(t, "claude")
	if got.Status != wire.QuotaUnknown || got.Reason != "el login no da acceso a la cuota" || len(got.Windows) != 0 {
		t.Errorf("claude = %+v", got)
	}
}

// --- Scenario: Formato cambiado -------------------------------------------

func TestPlanQuota_FormatoCambiadoNuncaSeConvierteEnUnCeroPorCiento(t *testing.T) {
	for body, reason := range map[string]string{
		`{}`:                                  "formato desconocido",
		`{"five_hour":null,"seven_day":null}`: "sin ventanas abiertas",
		`{"seven_day":{"utilization":"x"}}`:   "formato desconocido",
		`not json`:                            "formato desconocido",
	} {
		api := newPlanAPI(t, fixtures(body, ""))
		p := newAcceptPeer(t, planConfig(t, ""), api.seams().withToken(fixed("tok")), "claude")
		got := p.quota(t, "claude")
		if got.Status != wire.QuotaUnknown || got.Reason != reason || len(got.Windows) != 0 {
			t.Errorf("%q: claude = %+v, want unknown (%s)", body, got, reason)
		}
	}
}

// --- Scenario: Endpoint lento ---------------------------------------------

// slowEndpointPeer answers after delay; budget 0 keeps the 2 s of the product.
func slowEndpointPeer(t *testing.T, delay, budget time.Duration) (acceptPeer, *planAPI) {
	t.Helper()
	api := newPlanAPI(t, func(w http.ResponseWriter, r *http.Request, n int) {
		hold(r, delay)
		fixtures(claudeFixture(t), codexFixture(t))(w, r, n)
	})
	plan := api.seams().withToken(fixed("tok"))
	plan.budget = budget
	p := newAcceptPeer(t, planConfig(t, ""), plan, "claude", "codex")
	writeCodexLogin(t, p.codexHome, "chatgpt")
	writeRollout(t, p.codexHome, tokenCount("2026-01-02T10:00:00Z", 42))
	return p, api
}

func TestPlanQuota_EndpointLentoQueLlegaDaLaCuotaDeClaude(t *testing.T) {
	p, _ := slowEndpointPeer(t, 500*time.Millisecond, 4*time.Second) // what arrives within the budget
	got := p.quota(t, "claude")
	if got.Status != wire.QuotaOK || got.Source != "api" || got.Windows[0].UsedPercent != 36 {
		t.Errorf("claude = %+v", got)
	}
}

func TestPlanQuota_EndpointLentoClaudeUnknownALos2sYCodexPorSusRollouts(t *testing.T) {
	p, _ := slowEndpointPeer(t, time.Hour, 300*time.Millisecond) // the 2 s of the spec are in quota_timing_test.go
	got := quotaOf(t, p.localJobs)
	if c := got["claude"]; c.Status != wire.QuotaUnknown || c.Reason != "sin respuesta a tiempo" || c.Source != "api" {
		t.Errorf("claude = %+v", c)
	}
	if c := got["codex"]; c.Status != wire.QuotaOK || c.Source != "harness" || c.Windows[0].UsedPercent != 42 {
		t.Errorf("codex = %+v", c)
	}
}

// An answer of Codex that arrived within the budget is kept while Claude takes
// all of it, every time.
func TestPlanQuota_EndpointLentoDeClaudeNoPierdeLoQueCodexContestoATiempo(t *testing.T) {
	api := newPlanAPI(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if r.URL.Path == "/claude" {
			hold(r, time.Hour)
		}
		fixtures(claudeFixture(t), codexFixture(t))(w, r, n)
	})
	plan := api.seams().withToken(fixed("tok"))
	plan.budget = 200 * time.Millisecond
	p := newAcceptPeer(t, planConfig(t, ""), plan, "claude", "codex")
	writeCodexLogin(t, p.codexHome, "chatgpt")
	writeRollout(t, p.codexHome, tokenCount("2026-01-02T10:00:00Z", 42))
	for i := range 5 {
		got := quotaOf(t, p.localJobs)
		if c := got["claude"]; c.Reason != "sin respuesta a tiempo" {
			t.Fatalf("round %d: claude = %+v", i, c)
		}
		if c := got["codex"]; c.Status != wire.QuotaOK || c.Source != "api" {
			t.Fatalf("round %d: codex = %+v", i, c)
		}
	}
}

func TestPlanQuota_EndpointLentoDeCodexDejaAClaudeSuCuotaYCodexSusRollouts(t *testing.T) {
	api := newPlanAPI(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if r.URL.Path == "/codex" {
			hold(r, time.Hour)
			return
		}
		fixtures(claudeFixture(t), "")(w, r, n)
	})
	plan := api.seams().withToken(fixed("tok"))
	plan.budget = time.Second
	p := newAcceptPeer(t, planConfig(t, ""), plan, "claude", "codex")
	writeCodexLogin(t, p.codexHome, "chatgpt")
	writeRollout(t, p.codexHome, tokenCount("2026-01-02T10:00:00Z", 42))
	got := quotaOf(t, p.localJobs)
	if c := got["claude"]; c.Status != wire.QuotaOK || c.Source != "api" || len(c.Windows) != 1 || c.Windows[0].UsedPercent != 36 {
		t.Errorf("claude = %+v", c)
	}
	if c := got["codex"]; c.Status != wire.QuotaOK || c.Source != "harness" || c.Windows[0].UsedPercent != 42 || api.count("/codex") != 1 {
		t.Errorf("codex = %+v, %d requests", c, api.count("/codex"))
	}
}

// --- Scenarios: Arranque lento por ssh, Sin arranque lento ----------------

// slowQuota is a peer that takes delay to start answering the op quota (the
// hello goes at once, as the dial of the other ops does).
func slowQuota(serve remotetest.ServeFunc, delay time.Duration) remotetest.ServeFunc {
	return func(ctx context.Context, in io.Reader, out io.Writer) error {
		req, body, err := wire.ReadRequest(in)
		if err != nil {
			return err
		}
		if req.Op == wire.OpQuota {
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		var replay bytes.Buffer
		if err := wire.WriteRequest(&replay, req, body); err != nil {
			return err
		}
		// Like ssh, whose process dies with the deadline: what the peer was still
		// saying when it passed is not heard.
		var answer bytes.Buffer
		if err := serve(ctx, &replay, &answer); err != nil || ctx.Err() != nil {
			return cmp.Or(err, ctx.Err())
		}
		_, err = answer.WriteTo(out)
		return err
	}
}

// remoteQuota is the quota the laptop shows of "mini", a peer with Claude and
// Codex whose endpoint never answers and whose op quota starts after delay,
// under the 4 s that the fleet gives a peer.
func remoteQuota(t *testing.T, delay time.Duration) map[string]cli.HarnessQuota {
	t.Helper()
	got, _ := remoteQuotaTimed(t, quotaPeer(t, t.TempDir(), "claude", "codex"), delay)
	return got
}

// remoteQuotaTimed is remoteQuota with the laptop given, and the time that
// Peers took (measured here, bounded only by quota_timing_test.go).
func remoteQuotaTimed(t *testing.T, laptop *localJobs, delay time.Duration) (map[string]cli.HarnessQuota, time.Duration) {
	t.Helper()
	api := newPlanAPI(t, func(_ http.ResponseWriter, r *http.Request, _ int) {
		hold(r, time.Hour)
	})
	mini := newAcceptPeer(t, planConfig(t, ""), api.seams().withToken(fixed("tok")), "claude", "codex")
	writeCodexLogin(t, mini.codexHome, "chatgpt")
	writeRollout(t, mini.codexHome, tokenCount("2026-01-02T10:00:00Z", 42))
	dialer := &remotetest.Dialer{Peers: map[string]remotetest.ServeFunc{"mini": slowQuota(mini.servePeer, delay)}}
	f := &fleet{
		local: laptop, transport: sshAttach{dialer}, windows: &windowLog{}, timeout: 4 * time.Second,
		discover: func(context.Context) (discovery.Result, error) {
			return discovery.Result{Peers: []discovery.Peer{{ID: "nmini", Name: "mini", Host: "mini.ts.net", Online: true}}}, nil
		},
	}
	start := time.Now()
	peers, err := f.Peers(t.Context())
	took := time.Since(start)
	if err != nil || len(peers) != 2 || !peers[1].Reachable || peers[1].Quota == nil {
		t.Fatalf("peers = %+v, %v", peers, err)
	}
	got := map[string]cli.HarnessQuota{}
	for _, h := range peers[1].Quota.Harnesses {
		got[h.Harness] = h
	}
	return got, took
}

func TestPlanQuota_ArranqueLentoPorSshElPeerSaleUnknownEnTodosSusHarnesses(t *testing.T) {
	got := remoteQuota(t, 2500*time.Millisecond) // 2.5 s + the 2 s of the endpoint > 4 s
	if c := got["claude"]; c.Status != wire.QuotaUnknown || c.Source != "api" || len(c.Windows) != 0 {
		t.Errorf("claude = %+v", c)
	}
	if c := got["codex"]; c.Status != wire.QuotaUnknown || c.Source != "harness" || len(c.Windows) != 0 {
		t.Errorf("codex = %+v", c)
	}
}

func TestPlanQuota_SinArranqueLentoCodexSaleConSuCuotaYClaudeUnknown(t *testing.T) {
	got := remoteQuota(t, 500*time.Millisecond) // 0.5 s + 2 s < 4 s
	if c := got["claude"]; c.Status != wire.QuotaUnknown || c.Reason != "sin respuesta a tiempo" || c.Source != "api" {
		t.Errorf("claude = %+v", c)
	}
	if c := got["codex"]; c.Status != wire.QuotaOK || c.Source != "harness" || c.Windows[0].UsedPercent != 42 {
		t.Errorf("codex = %+v", c)
	}
}

// --- Scenario: Caché entre procesos ---------------------------------------

func TestPlanQuota_CacheEntreProcesos(t *testing.T) {
	clk := newClock()
	api := newPlanAPI(t, fixtures(claudeFixture(t), ""))
	plan := api.seams().withToken(fixed("tok"))
	plan.now = clk.now
	first := newAcceptPeer(t, planConfig(t, ""), plan, "claude")
	asked := first.quota(t, "claude")
	if asked.Status != wire.QuotaOK || api.total() != 1 {
		t.Fatalf("claude = %+v, %d requests", asked, api.total())
	}

	clk.advance(2 * time.Minute)
	other := newLocalJobs("/cflk", first.over) // another process: same state directory
	if got := quotaOf(t, other)["claude"]; got.Status != wire.QuotaOK || got.ObservedAt != asked.ObservedAt || api.total() != 1 {
		t.Errorf("after 2 min: %+v, %d requests", got, api.total())
	}

	clk.advance(3*time.Minute + time.Second)
	later := newLocalJobs("/cflk", first.over)
	if got := quotaOf(t, later)["claude"]; got.Status != wire.QuotaOK || api.total() != 2 {
		t.Errorf("after 5 min: %+v, %d requests", got, api.total())
	}
}

// --- Scenario: Cuota de Codex por la API ----------------------------------

func codexPeer(t *testing.T, body string) (acceptPeer, *planAPI) {
	t.Helper()
	api := newPlanAPI(t, fixtures("", body))
	p := newAcceptPeer(t, planConfig(t, ""), api.seams(), "codex")
	writeCodexLogin(t, p.codexHome, "chatgpt")
	return p, api
}

func TestPlanQuota_CuotaDeCodexPorLaAPI(t *testing.T) {
	p, _ := codexPeer(t, codexFixture(t))
	f := p.fleet()
	text, _ := cflk(t, f, "peers")
	if !strings.Contains(text, "codex 6%/7d 0%/5h · hace") {
		t.Errorf("cflk peers = %q", text)
	}
	h, _ := peersJSON(t, f)
	c := h["codex"]
	if c.Status != "ok" || c.Source != "api" || len(c.Windows) != 2 {
		t.Fatalf("codex = %+v", c)
	}
	if c.Windows[0].WindowMinutes != 300 || c.Windows[1].WindowMinutes != 10080 {
		t.Errorf("windows = %+v", c.Windows)
	}
}

// --- Scenario: Codex sin API ----------------------------------------------

func TestPlanQuota_CodexSinAPIConAPIKeyLeeSusRollouts(t *testing.T) {
	p, api := codexPeer(t, codexFixture(t))
	writeCodexLogin(t, p.codexHome, "apikey")
	writeRollout(t, p.codexHome, tokenCount("2026-01-02T10:00:00Z", 42))
	got := p.quota(t, "codex")
	if got.Status != wire.QuotaOK || got.Source != "harness" || got.Windows[0].UsedPercent != 42 || api.total() != 0 {
		t.Errorf("codex = %+v, %d requests", got, api.total())
	}
	if err := os.Remove(filepath.Join(p.codexHome, "auth.json")); err != nil {
		t.Fatal(err)
	}
	got = p.quota(t, "codex")
	if got.Status != wire.QuotaOK || got.Source != "harness" || got.Windows[0].UsedPercent != 42 || api.total() != 0 {
		t.Errorf("without auth.json: codex = %+v, %d requests", got, api.total())
	}
}

func TestPlanQuota_CodexSinAPIConUn401LeeSusRollouts(t *testing.T) {
	api := newPlanAPI(t, func(w http.ResponseWriter, _ *http.Request, _ int) { w.WriteHeader(http.StatusUnauthorized) })
	p := newAcceptPeer(t, planConfig(t, ""), api.seams(), "codex")
	writeCodexLogin(t, p.codexHome, "chatgpt")
	writeRollout(t, p.codexHome, tokenCount("2026-01-02T10:00:00Z", 42))
	got := p.quota(t, "codex")
	if got.Status != wire.QuotaOK || got.Source != "harness" || got.Windows[0].UsedPercent != 42 || api.count("/codex") != 1 {
		t.Errorf("codex = %+v, %d requests", got, api.count("/codex"))
	}
}

// A quota of the API that the wire would refuse (a window of 367 days) is no
// quota: Codex keeps its rollouts.
func TestPlanQuota_CodexConUnaCuotaQueElWireRechazaLeeSusRollouts(t *testing.T) {
	body := strings.Replace(codexFixture(t), `"limit_window_seconds": 604800`, `"limit_window_seconds": 31708800`, 1)
	if body == codexFixture(t) {
		t.Fatal("fixture without the weekly window")
	}
	p, api := codexPeer(t, body)
	writeRollout(t, p.codexHome, tokenCount("2026-01-02T10:00:00Z", 42))
	got := p.quota(t, "codex")
	if got.Status != wire.QuotaOK || got.Source != "harness" || got.Windows[0].UsedPercent != 42 || api.count("/codex") != 1 {
		t.Errorf("codex = %+v, %d requests", got, api.count("/codex"))
	}
}

// --- Scenario: Codex sin nada ---------------------------------------------

func TestPlanQuota_CodexSinNadaEsUnknownConElMotivoDeLosRollouts(t *testing.T) {
	api := newPlanAPI(t, fixtures("", codexFixture(t)))
	p := newAcceptPeer(t, planConfig(t, ""), api.seams(), "codex") // no auth.json, no rollouts
	got := p.quota(t, "codex")
	rollouts := quotaOf(t, quotaPeer(t, t.TempDir(), "codex"))["codex"].Reason
	if got.Status != wire.QuotaUnknown || got.Source != "harness" || len(got.Windows) != 0 || got.Reason == "" || got.Reason != rollouts || api.total() != 0 {
		t.Errorf("codex = %+v (rollouts say %q), %d requests", got, rollouts, api.total())
	}
}

// --- Scenario: Datos personales de Codex ----------------------------------

func TestPlanQuota_DatosPersonalesDeCodexNoSalenNiSeGuardan(t *testing.T) {
	p, _ := codexPeer(t, codexFixture(t))
	secrets := []string{codexEmail, codexUserID, codexAccount, codexAccess, codexRefresh, codexIDToken}
	for where, out := range everySurface(t, p.fleet()) {
		assertHidden(t, where, out, secrets...)
	}
	if got := p.quota(t, "codex"); got.Status != wire.QuotaOK {
		t.Fatalf("codex = %+v", got)
	}
	assertNothingOnDisk(t, p.root, secrets...)
	if _, err := os.Stat(filepath.Join(p.root, "quota", "codex.json")); err != nil {
		t.Errorf("the cache the scan is meant to read is not there: %v", err)
	}
}

// --- Scenario: Otra cuenta ------------------------------------------------

// byAccount answers 36 % to the token of A and 80 % to the one of B.
func byAccount(t *testing.T) *planAPI {
	return newPlanAPI(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		switch r.Header.Get("Authorization") {
		case "Bearer account-A":
			_, _ = w.Write([]byte(claudeWindows(1, 36)))
		case "Bearer account-B":
			_, _ = w.Write([]byte(claudeWindows(1, 80)))
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	})
}

func sevenDays(t *testing.T, q wire.HarnessQuota) float64 {
	t.Helper()
	for _, w := range q.Windows {
		if w.WindowMinutes == 10080 {
			return w.UsedPercent
		}
	}
	t.Fatalf("no window of 7 days in %+v", q)
	return 0
}

func TestPlanQuota_OtraCuentaNuncaSaleLaCuotaDeLaCuentaA(t *testing.T) {
	cases := map[string]func(token *string, p acceptPeer){
		"the token of another account": func(token *string, _ acceptPeer) { *token = "account-B" },
		"another CLAUDE_CONFIG_DIR":    func(_ *string, _ acceptPeer) { t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir()) },
	}
	wants := map[string]float64{"the token of another account": 80, "another CLAUDE_CONFIG_DIR": 36}
	for name, change := range cases {
		api := byAccount(t)
		clk := newClock()
		token := "account-A"
		plan := api.seams().withToken(func() string { return token })
		plan.now = clk.now
		p := newAcceptPeer(t, planConfig(t, ""), plan, "claude")
		if got := sevenDays(t, p.quota(t, "claude")); got != 36 {
			t.Fatalf("%s: account A = %v", name, got)
		}
		clk.advance(time.Minute)
		change(&token, p)
		got := sevenDays(t, p.quota(t, "claude"))
		if got != wants[name] || api.total() != 2 {
			t.Errorf("%s: %v %% after %d requests, want %v after 2", name, got, api.total(), wants[name])
		}
	}
}

func TestPlanQuota_OtraCuentaUnLoginNuevoTrasUnUnknownGuardadoPreguntaDeNuevo(t *testing.T) {
	api := byAccount(t)
	clk := newClock()
	token := "account-expired"
	plan := api.seams().withToken(func() string { return token })
	plan.now = clk.now
	p := newAcceptPeer(t, planConfig(t, ""), plan, "claude")
	if got := p.quota(t, "claude"); got.Status != wire.QuotaUnknown {
		t.Fatalf("before the login: %+v", got)
	}
	clk.advance(time.Minute)
	token = "account-A"
	if got := p.quota(t, "claude"); got.Status != wire.QuotaOK || sevenDays(t, got) != 36 || api.total() != 2 {
		t.Errorf("after the login: %+v, %d requests", got, api.total())
	}
}

// --- Scenario: Caché del unknown ------------------------------------------

func TestPlanQuota_UnUnknownDeUn403SeGuardaYSoloHayUnaPeticion(t *testing.T) {
	api := newPlanAPI(t, func(w http.ResponseWriter, _ *http.Request, _ int) { w.WriteHeader(http.StatusForbidden) })
	p := newAcceptPeer(t, planConfig(t, ""), api.seams().withToken(fixed("tok")), "claude")
	for range 2 {
		if got := p.quota(t, "claude"); got.Status != wire.QuotaUnknown {
			t.Fatalf("claude = %+v", got)
		}
	}
	if api.total() != 1 {
		t.Errorf("%d requests, want 1", api.total())
	}
}

func TestPlanQuota_UnPlazoVencidoNoSeGuardaYSeVuelveAPreguntar(t *testing.T) {
	api := newPlanAPI(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 1 {
			hold(r, time.Hour)
			return
		}
		_, _ = w.Write([]byte(claudeFixture(t)))
	})
	plan := api.seams().withToken(fixed("tok"))
	plan.budget = 300 * time.Millisecond
	p := newAcceptPeer(t, planConfig(t, ""), plan, "claude")
	if got := p.quota(t, "claude"); got.Status != wire.QuotaUnknown || got.Reason != "sin respuesta a tiempo" {
		t.Fatalf("first = %+v", got)
	}
	if got := p.quota(t, "claude"); got.Status != wire.QuotaOK || api.total() != 2 {
		t.Errorf("second = %+v, %d requests", got, api.total())
	}
}

// --- Scenario: Doctor no pregunta -----------------------------------------

func TestPlanQuota_DoctorNoPregunta(t *testing.T) {
	api := newPlanAPI(t, fixtures(claudeFixture(t), codexFixture(t)))
	p := newAcceptPeer(t, planConfig(t, ""), api.seams().withToken(fixed("tok")), "claude", "codex")
	writeCodexLogin(t, p.codexHome, "chatgpt")
	f := p.fleet()

	views, err := f.Roster(t.Context()) // what `cflk doctor` lists
	if err != nil || len(views) != 1 || views[0].Quota != nil {
		t.Fatalf("roster = %+v, %v", views, err)
	}
	if _, err := os.Stat(filepath.Join(p.root, "quota")); !os.IsNotExist(err) || api.total() != 0 {
		t.Errorf("the doctor left %d requests and quota dir (%v)", api.total(), err)
	}

	// The same peer, asked for its quota, does ask and write: the test is live.
	if _, err := f.Peers(t.Context()); err != nil || api.total() != 2 {
		t.Errorf("peers: %d requests, %v", api.total(), err)
	}
	if _, err := os.Stat(filepath.Join(p.root, "quota")); err != nil {
		t.Errorf("peers wrote no cache: %v", err)
	}
}

// --- Scenario: MCP lo dice ------------------------------------------------

func TestPlanQuota_MCPLoDiceYPeersListYPeersQuotaSeguidosPreguntanUnaVez(t *testing.T) {
	api := newPlanAPI(t, fixtures(claudeFixture(t), ""))
	p := newAcceptPeer(t, planConfig(t, ""), api.seams().withToken(fixed("tok")), "claude")
	s := mcpSession(t, p.fleet())

	tools, err := s.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	said := map[string]string{}
	for _, tool := range tools.Tools {
		said[tool.Name] = tool.Description
	}
	guide, err := os.ReadFile("../../docs/guide/cli.md")
	if err != nil {
		t.Fatal(err)
	}
	said["guide"] = string(guide)
	for _, where := range []string{"peers_quota", "peers_list", "guide"} {
		for _, want := range []string{"api.anthropic.com", "chatgpt.com", "5 minutes", "claude_api"} {
			if !strings.Contains(said[where], want) {
				t.Errorf("%s does not say %q", where, want)
			}
		}
	}

	mcpCall(t, s, "peers_list")
	mcpCall(t, s, "peers_quota")
	if api.total() != 1 {
		t.Errorf("%d requests for peers_list and peers_quota, want 1", api.total())
	}
}

// --- Scenarios: Configuración inválida, Desactivado -----------------------

// loginReads counts what the peer reads of the login from the environment and
// the keychain.
type loginReads struct{ env, keychain atomic.Int32 }

func (r *loginReads) seams(api *planAPI) planSeams {
	s := api.seams()
	s.getenv = func(string) string { r.env.Add(1); return "tok" }
	s.keychain = func(context.Context) ([]byte, error) { r.keychain.Add(1); return nil, os.ErrNotExist }
	return s
}

func claudeWith(t *testing.T, config string) (wire.HarnessQuota, *loginReads, *planAPI) {
	t.Helper()
	api := newPlanAPI(t, fixtures(claudeFixture(t), ""))
	reads := &loginReads{}
	p := newAcceptPeer(t, planConfig(t, config), reads.seams(api), "claude")
	return p.quota(t, "claude"), reads, api
}

func TestPlanQuota_ConfiguracionInvalidaNoLeeElLoginNiPregunta(t *testing.T) {
	if got, reads, api := claudeWith(t, ""); got.Status != wire.QuotaOK || reads.env.Load() == 0 || api.total() != 1 {
		t.Fatalf("with the switch on the login is read and asked: %+v, %d reads, %d requests", got, reads.env.Load(), api.total())
	}
	for config, reason := range map[string]string{
		"[quota]\nclaude_api = \"no\"\n": "configuración inválida: [quota] claude_api",
		"[quota]\nclaude_api = 0\n":      "configuración inválida: [quota] claude_api",
		"[quota\n":                       "configuración inválida: config.toml",
	} {
		got, reads, api := claudeWith(t, config)
		if got.Status != wire.QuotaUnknown || got.Reason != reason || reads.env.Load() != 0 || reads.keychain.Load() != 0 || api.total() != 0 {
			t.Errorf("%q: claude = %+v, %d env reads, %d keychain reads, %d requests", config, got, reads.env.Load(), reads.keychain.Load(), api.total())
		}
	}
}

func TestPlanQuota_DesactivadoEsUnsupportedSinLeerElLogin(t *testing.T) {
	got, reads, api := claudeWith(t, "[quota]\nclaude_api = false\n")
	if got.Status != wire.QuotaUnsupported || got.Reason != "desactivado en este peer" || got.Source != "api" || reads.env.Load() != 0 || reads.keychain.Load() != 0 || api.total() != 0 {
		t.Errorf("claude = %+v, %d env reads, %d keychain reads, %d requests", got, reads.env.Load(), reads.keychain.Load(), api.total())
	}
}

// fifoCodexLogin is an auth.json that tells whether it was opened: a named pipe
// whose writer only gets through once somebody reads it, and then hands over a
// valid ChatGPT login.
func fifoCodexLogin(t *testing.T, home string) (opened *atomic.Bool) {
	t.Helper()
	path := filepath.Join(home, "auth.json")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	opened = &atomic.Bool{}
	var closing atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		w, err := os.OpenFile(path, os.O_WRONLY, 0) //nolint:gosec // a file of the test
		if err != nil {
			return
		}
		defer func() { _ = w.Close() }()
		if closing.Load() {
			return
		}
		opened.Store(true)
		_, _ = fmt.Fprintf(w, `{"auth_mode":"chatgpt","tokens":{"access_token":%q}}`, codexAccess)
	}()
	t.Cleanup(func() {
		closing.Store(true)
		// Lets the writer go when nobody read: a reader that does not wait.
		if r, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil { //nolint:gosec // a file of the test
			defer func() { <-done; _ = r.Close() }()
		}
	})
	return opened
}

func TestPlanQuota_DesactivadoEnCodexLeeSusRolloutsSinAuthNiPreguntar(t *testing.T) {
	for _, config := range []string{"[quota]\ncodex_api = false\n", "[quota]\ncodex_api = 1\n"} {
		api := newPlanAPI(t, fixtures("", codexFixture(t)))
		p := newAcceptPeer(t, planConfig(t, config), api.seams(), "codex")
		opened := fifoCodexLogin(t, p.codexHome)
		writeRollout(t, p.codexHome, tokenCount("2026-01-02T10:00:00Z", 42))
		got := p.quota(t, "codex")
		if got.Status != wire.QuotaOK || got.Source != "harness" || got.Windows[0].UsedPercent != 42 || api.total() != 0 || opened.Load() {
			t.Errorf("%q: codex = %+v, %d requests, auth.json read: %v", config, got, api.total(), opened.Load())
		}
	}
}
