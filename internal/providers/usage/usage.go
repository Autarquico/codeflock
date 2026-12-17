// Package usage reads what the model providers say their organization used:
// tokens per model and cost, with an admin key from the environment.
//
// The keys are read from the environment and nowhere else, never stored, and
// go only to the fixed https origin of their provider (NewClient). A request
// with a key does not follow redirects. A failure names the HTTP code and a
// message of ours, never the body of the answer.
//
// What the provider reports is its own: it is not summed with the tokens of
// the Jobs. Without a key a provider is unsupported, never zero; a source that
// fails is unknown with the reason, and it does not hide the other provider.
package usage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Autarquico/codeflock/internal/support/redact"
)

// Environment variables that hold the admin keys. They are read here and
// removed from the environment of every agent (runner.ScrubAgentSession).
const (
	AnthropicKeyEnv = "ANTHROPIC_ADMIN_KEY"
	OpenAIKeyEnv    = "OPENAI_ADMIN_KEY"
)

const (
	// DefaultTimeout is how long each source may take.
	DefaultTimeout = 5 * time.Second
	// MaxSince is the longest range: the most Anthropic answers in one request.
	MaxSince = 31 * 24 * time.Hour

	maxBody  = 1 << 20
	maxPages = 10
	maxText  = 200
	maxModel = 100
)

// State says whether a provider's usage was read.
type State string

// The states of a provider's usage.
const (
	OK          State = "ok"
	Unsupported State = "unsupported" // no admin key
	Unknown     State = "unknown"     // the source failed
)

// Tokens are the tokens of a model, as the provider counts them.
type Tokens struct {
	Input      int64 `json:"input_uncached"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
}

// Model is the usage of one model. CostUSD is empty where the provider does
// not split its cost by model.
type Model struct {
	Name    string `json:"model"`
	CostUSD string `json:"cost_usd,omitempty"`
	Tokens
}

// Provider is the organization usage of one provider, or why there is none.
type Provider struct {
	Name         string  `json:"provider"`
	State        State   `json:"state"`
	Reason       string  `json:"reason,omitempty"` // unless ok
	Models       []Model `json:"models"`
	TotalCostUSD string  `json:"total_cost_usd,omitempty"`
	RefreshedAt  string  `json:"data_refreshed_at,omitempty"` // later data is missing or partial
}

// Report is the usage of every provider over [From, To).
type Report struct {
	From      time.Time  `json:"from"`
	To        time.Time  `json:"to"`
	Providers []Provider `json:"providers"`
}

// Origins are the places the keys are sent to, one per provider.
type Origins struct {
	Anthropic string
	OpenAI    string
}

// Client reads the usage of both providers. The zero value is not useful: use
// NewClient.
type Client struct {
	// Origins is fixed by NewClient to the https origin of each provider. Nothing
	// in the environment or the configuration changes it; only a test replaces it.
	Origins Origins
	Timeout time.Duration
	Now     func() time.Time

	keys keys
	http *http.Client
}

type keys struct{ anthropic, openai string }

func (k keys) all() []string { return []string{k.anthropic, k.openai} }

// NewClient reads the admin keys of the environment and talks to the providers
// at their own origin.
func NewClient() *Client {
	return &Client{
		Origins: Origins{Anthropic: "https://api.anthropic.com", OpenAI: "https://api.openai.com"},
		Timeout: DefaultTimeout,
		Now:     time.Now,
		keys: keys{
			anthropic: strings.TrimSpace(os.Getenv(AnthropicKeyEnv)),
			openai:    strings.TrimSpace(os.Getenv(OpenAIKeyEnv)),
		},
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect }},
	}
}

var errRedirect = errors.New("redirect")

// Fetch reads both providers at once, each under its own timeout. It never
// fails: a provider that cannot be read is unknown, with a short reason.
func (c *Client) Fetch(ctx context.Context, since time.Duration) Report {
	to := c.Now().UTC().Truncate(time.Second)
	from := to.Add(-since)
	rep := Report{From: from, To: to, Providers: make([]Provider, 2)}
	var wg sync.WaitGroup
	for i, read := range []func(context.Context, time.Time, time.Time) Provider{c.anthropic, c.openai} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(ctx, c.Timeout)
			defer cancel()
			p := read(ctx, from, to)
			p.Reason = clean(redact.Secrets(p.Reason, c.keys.all()...))
			rep.Providers[i] = p
		}()
	}
	wg.Wait()
	return rep
}

func unsupported(name string) Provider {
	return Provider{Name: name, State: Unsupported, Reason: "sin admin key", Models: []Model{}}
}

func unknown(name, reason string) Provider {
	return Provider{Name: name, State: Unknown, Reason: reason, Models: []Model{}}
}

// both runs the two requests of a provider at once and returns the first
// failure, in a fixed order.
func both(a, b func() string) string {
	var ra, rb string
	var wg sync.WaitGroup
	wg.Go(func() { ra = a() })
	wg.Go(func() { rb = b() })
	wg.Wait()
	if ra != "" {
		return ra
	}
	return rb
}

// walk reads the pages of a listing, at most maxPages. visit returns the
// cursor of the next page, empty on the last. It returns the reason of a
// failure, empty if every page was read.
func (c *Client) walk(ctx context.Context, build func(cursor string) (*http.Request, error), visit func(body []byte) (next string, reason string)) string {
	cursor := ""
	for range maxPages {
		req, err := build(cursor)
		if err != nil {
			return "invalid address"
		}
		body, reason := c.do(ctx, req)
		if reason != "" {
			return reason
		}
		if cursor, reason = visit(body); reason != "" {
			return reason
		}
		if cursor == "" {
			return ""
		}
	}
	return fmt.Sprintf("more than %d pages", maxPages)
}

func (c *Client) do(ctx context.Context, req *http.Request) ([]byte, string) {
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req.WithContext(ctx))
	if err != nil {
		if resp != nil && errors.Is(err, errRedirect) {
			return nil, fmt.Sprintf("HTTP %d (redirect not followed)", resp.StatusCode)
		}
		return nil, transportReason(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, statusReason(resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	switch {
	case len(body) > maxBody:
		return nil, "response over 1 MiB"
	case err != nil:
		return nil, transportReason(ctx, err)
	}
	return body, ""
}

// statusReason is the code and a message of ours: never what the body says.
func statusReason(code int) string {
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Sprintf("HTTP %d (admin key not accepted)", code)
	case http.StatusTooManyRequests:
		return fmt.Sprintf("HTTP %d (rate limited)", code)
	}
	return fmt.Sprintf("HTTP %d", code)
}

// transportReason names a failure without the text of the error, which can
// carry the address.
func transportReason(ctx context.Context, err error) string {
	var netErr net.Error
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()):
		return "no answer in time"
	case ctx.Err() != nil:
		return "cancelled"
	}
	return "not reachable"
}

const unexpectedAnswer = "unexpected answer"

func get(ctx context.Context, origin, path string, query url.Values) (*http.Request, error) {
	return http.NewRequestWithContext(ctx, http.MethodGet, origin+path+"?"+query.Encode(), http.NoBody)
}

// usd is an amount of dollars with four decimals.
func usd(r *big.Rat) string { return r.FloatString(4) }

// clean drops control characters, those that reorder text among them, and cuts
// what an answer can make arbitrarily long.
func clean(s string) string { return cut(s, maxText) }

func cut(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > limit {
		return string(r[:limit])
	}
	return s
}
