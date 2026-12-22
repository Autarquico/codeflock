package usage

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/Autarquico/codeflock/internal/support/atomicfile"
)

const (
	// planBodyLimit is how much of a response is read; more is a format error.
	planBodyLimit = 256 << 10
	// planCacheTTL is how long a stored result answers, counted from stored_at.
	planCacheTTL = 5 * time.Minute
	// planKeyBytes is how many bytes of the sha256 the cache key keeps.
	planKeyBytes = 8
)

// Plan states of a PlanResult.
const (
	PlanOK      = "ok"
	PlanUnknown = "unknown"
)

// Reason is why a plan quota is not known. It is always one of the constants
// below: never the text of a net/http error and never a response body, so it can
// travel and be shown.
type Reason string

// Why a plan quota is unknown or unavailable; the text is shown to the user.
const (
	ReasonNoToken     Reason = "sin login de Claude (claude /login)" //nolint:gosec // a message, not a credential
	ReasonExpired     Reason = "login caducado"
	ReasonDenied      Reason = "el login no da acceso a la cuota"
	ReasonRateLimited Reason = "límite de peticiones del servicio"
	ReasonStatus      Reason = "respuesta inesperada del servicio"
	ReasonNetwork     Reason = "sin red"
	ReasonTimeout     Reason = "sin respuesta a tiempo"
	ReasonFormat      Reason = "formato desconocido"
	ReasonNoWindows   Reason = "sin ventanas abiertas"
	ReasonBadConfig   Reason = "configuración inválida"
	ReasonBadRequest  Reason = "petición inválida"
)

var knownReasons = []Reason{
	ReasonNoToken, ReasonExpired, ReasonDenied, ReasonRateLimited, ReasonStatus,
	ReasonNetwork, ReasonTimeout, ReasonFormat, ReasonNoWindows,
	ReasonBadConfig, ReasonBadRequest,
}

// PlanResult is what a plan API said about a quota. Reason is empty when State
// is PlanOK, and one of the Reason constants when it is PlanUnknown.
type PlanResult struct {
	State      string
	Reason     Reason
	Windows    []Window
	ObservedAt time.Time
}

// Cacheable says whether the result is worth keeping: one that failed for want
// of time says nothing about the account, and is asked again.
func (r PlanResult) Cacheable() bool {
	return r.State != PlanUnknown || r.Reason != ReasonTimeout
}

// PlanFetcher asks a plan quota API and keeps what it answers. Everything it
// depends on is a field, so a test swaps it; the zero value of Client and Now
// is the production one. Safe for concurrent use.
type PlanFetcher struct {
	Client *http.Client
	Now    func() time.Time
	// CacheDir is where <harness>.json lives; empty means no cache.
	CacheDir string
}

// NewPlanFetcher is the production fetcher: system roots, HTTP/1.1 only by ALPN, no redirect followed.
func NewPlanFetcher(cacheDir string) *PlanFetcher {
	return &PlanFetcher{Client: NewPlanClient(), Now: time.Now, CacheDir: cacheDir}
}

var errRedirect = errors.New("redirect not followed")

// NewPlanClient is an http.Client that follows no redirection, so the token
// goes to the address in the code and nowhere else, and speaks only HTTP/1.1:
// the HTTP/2 transport of Go logs every header under GODEBUG=http2debug.
func NewPlanClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // the default of net/http
	t.ForceAttemptHTTP2 = false
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	// Clone configures HTTP/2 on the default transport first, so the inherited
	// TLS config offers h2 by ALPN; a server that takes it answers in frames this
	// transport cannot read.
	if t.TLSClientConfig == nil {
		t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	t.TLSClientConfig.NextProtos = []string{"http/1.1"}
	return &http.Client{
		Transport:     t,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect },
	}
}

func (f *PlanFetcher) now() time.Time {
	if f.Now == nil {
		return time.Now()
	}
	return f.Now()
}

// Fetch GETs url with headers and returns the body of a 200. Otherwise it
// returns the Reason; nothing of the error or the body is kept.
func (f *PlanFetcher) Fetch(ctx context.Context, url string, headers http.Header) ([]byte, Reason) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, ReasonBadRequest
	}
	req.Header = headers.Clone()
	if req.Header == nil {
		req.Header = http.Header{}
	}
	req.Header.Set("Accept", "application/json")
	client := f.Client
	if client == nil {
		client = NewPlanClient()
	}
	resp, err := client.Do(req) //nolint:gosec // the URL is fixed in the code of the caller
	if err != nil {
		return nil, fetchFailure(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return nil, ReasonDenied
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, ReasonRateLimited
	case resp.StatusCode != http.StatusOK:
		return nil, ReasonStatus
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, planBodyLimit+1))
	if err != nil {
		return nil, fetchFailure(ctx, err)
	}
	if len(body) > planBodyLimit {
		return nil, ReasonFormat
	}
	return body, ""
}

func fetchFailure(ctx context.Context, err error) Reason {
	var netErr net.Error
	switch {
	case ctx.Err() != nil, errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return ReasonTimeout
	case errors.Is(err, errRedirect):
		return ReasonStatus
	}
	return ReasonNetwork
}

// PlanKey identifies the credential a result was had with: the first bytes of a
// sha256 over the fields, each preceded by its length so they cannot be
// confused. The token cannot be had back from it.
func PlanKey(fields ...string) string {
	h := sha256.New()
	for _, s := range fields {
		_, _ = h.Write([]byte(strconv.Itoa(len(s)) + ":"))
		_, _ = h.Write([]byte(s))
	}
	return hex.EncodeToString(h.Sum(nil)[:planKeyBytes])
}

// planWindowFile is a window of the cache; what a window cannot lack is a
// pointer, so that a field missing from the file is not read as a zero.
type planWindowFile struct {
	UsedPercent   *float64   `json:"used_percent"`
	WindowMinutes *int       `json:"window_minutes"`
	ResetsAt      *time.Time `json:"resets_at"`
	Clamped       bool       `json:"clamped,omitempty"`
}

// planFile is the cache file: the key and the result, never the token or the
// response.
type planFile struct {
	Key        string           `json:"key"`
	State      string           `json:"state"`
	Reason     string           `json:"reason,omitempty"`
	Windows    []planWindowFile `json:"windows,omitempty"`
	ObservedAt time.Time        `json:"observed_at"`
	StoredAt   time.Time        `json:"stored_at"`
}

var harnessName = regexp.MustCompile(`^[a-z0-9_-]+$`)

func (f *PlanFetcher) path(harness string) (string, bool) {
	if f.CacheDir == "" || !harnessName.MatchString(harness) {
		return "", false
	}
	return filepath.Join(f.CacheDir, harness+".json"), true
}

// Get is the result stored for harness under key, if it is younger than five
// minutes. A file that is missing, unreadable, invalid or of another key is no
// result.
func (f *PlanFetcher) Get(harness, key string) (PlanResult, bool) {
	path, ok := f.path(harness)
	if !ok {
		return PlanResult{}, false
	}
	raw, err := os.ReadFile(path) //nolint:gosec // under the cache dir of the peer
	if err != nil {
		return PlanResult{}, false
	}
	var p planFile
	if json.Unmarshal(raw, &p) != nil || p.Key != key {
		return PlanResult{}, false
	}
	age := f.now().Sub(p.StoredAt)
	if p.StoredAt.IsZero() || age < 0 || age >= planCacheTTL {
		return PlanResult{}, false
	}
	return p.result()
}

// result is the PlanResult of a file, or false when it is not one this code
// could have written.
func (p planFile) result() (PlanResult, bool) {
	r := PlanResult{State: p.State, Reason: Reason(p.Reason), ObservedAt: p.ObservedAt}
	switch p.State {
	case PlanOK:
		if p.Reason != "" || len(p.Windows) == 0 || p.ObservedAt.IsZero() {
			return PlanResult{}, false
		}
	case PlanUnknown:
		if !slices.Contains(knownReasons, r.Reason) || len(p.Windows) != 0 {
			return PlanResult{}, false
		}
	default:
		return PlanResult{}, false
	}
	for _, w := range p.Windows {
		if w.UsedPercent == nil || w.WindowMinutes == nil || w.ResetsAt == nil ||
			*w.UsedPercent < 0 || *w.UsedPercent > 100 || *w.WindowMinutes < 1 {
			return PlanResult{}, false
		}
		r.Windows = append(r.Windows, Window{UsedPercent: *w.UsedPercent, WindowMinutes: *w.WindowMinutes, ResetsAt: *w.ResetsAt, Clamped: w.Clamped})
	}
	return r, true
}

// Put stores r for harness under key. A result that is not Cacheable is not
// stored, and a write that fails is ignored: the answer does not depend on it.
func (f *PlanFetcher) Put(harness, key string, r PlanResult) {
	path, ok := f.path(harness)
	if !ok || !r.Cacheable() {
		return
	}
	p := planFile{
		Key: key, State: r.State, Reason: string(r.Reason),
		ObservedAt: r.ObservedAt, StoredAt: f.now().UTC(),
	}
	for _, w := range r.Windows {
		p.Windows = append(p.Windows, planWindowFile{UsedPercent: &w.UsedPercent, WindowMinutes: &w.WindowMinutes, ResetsAt: &w.ResetsAt, Clamped: w.Clamped})
	}
	raw, err := json.Marshal(p)
	if err != nil || os.MkdirAll(f.CacheDir, 0o700) != nil {
		return
	}
	_ = atomicfile.Write(path, raw, 0o600)
}
