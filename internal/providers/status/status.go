// Package status reads what the public status pages of the model providers
// say, without credentials. Both serve the Statuspage format
// (/api/v2/summary.json).
//
// Mapping to Level: the page indicator decides (none is operational, minor is
// degraded, major and critical are outage). A component that is not
// operational raises an operational page to degraded, never higher: only the
// indicator says outage. Open incidents are listed, they do not change the
// level. An indicator we do not know, or an answer we cannot read, is unknown.
package status

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Level is the state of a provider as far as its status page says.
type Level string

// The levels a provider can have.
const (
	Operational Level = "operational"
	Degraded    Level = "degraded"
	Outage      Level = "outage"
	Unknown     Level = "unknown"
)

const (
	// DefaultTimeout is how long each source may take.
	DefaultTimeout = 5 * time.Second
	maxBody        = 1 << 20
	maxText        = 200
	maxListed      = 20
)

// Incident is an open incident of a provider.
type Incident struct {
	Title  string `json:"title"`
	Status string `json:"status"`
	Link   string `json:"link,omitempty"` // https only
}

// Component is a part of a provider that is not operational.
type Component struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// Provider is what one status page said, or why it could not be read.
type Provider struct {
	Name       string      `json:"provider"`
	Status     Level       `json:"status"`
	Reason     string      `json:"reason,omitempty"` // only when unknown
	Incidents  []Incident  `json:"incidents"`
	Components []Component `json:"components"`
}

// Report is the result of reading every source.
type Report struct {
	Providers []Provider `json:"providers"`
}

// AnyRead reports whether at least one provider's status was read.
func (r Report) AnyRead() bool {
	for _, p := range r.Providers {
		if p.Status != Unknown {
			return true
		}
	}
	return false
}

// Source is a status page to read.
type Source struct {
	Name string
	URL  string
}

// Client reads sources in parallel. The zero value is not useful: use NewClient.
type Client struct {
	Sources []Source
	Timeout time.Duration
	HTTP    *http.Client
}

// NewClient reads Anthropic and OpenAI at their public status pages.
func NewClient() *Client {
	return &Client{
		Sources: []Source{
			{Name: "anthropic", URL: "https://status.claude.com/api/v2/summary.json"},
			{Name: "openai", URL: "https://status.openai.com/api/v2/summary.json"},
		},
		Timeout: DefaultTimeout,
		// A status page that redirects is not followed: it is unknown.
		HTTP: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

// Fetch reads every source at once, each under its own timeout. It never
// fails: a source that cannot be read is unknown, with a short reason.
func (c *Client) Fetch(ctx context.Context) Report {
	out := make([]Provider, len(c.Sources))
	var wg sync.WaitGroup
	for i, src := range c.Sources {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = c.read(ctx, src)
		}()
	}
	wg.Wait()
	return Report{Providers: out}
}

func (c *Client) read(ctx context.Context, src Source) Provider {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	body, reason := c.get(ctx, src.URL)
	if reason != "" {
		return unknown(src.Name, reason)
	}
	return parse(src.Name, body)
}

func (c *Client) get(ctx context.Context, rawURL string) ([]byte, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		return nil, "invalid address"
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, transportReason(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Sprintf("HTTP %d", resp.StatusCode)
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

func unknown(name, reason string) Provider {
	return Provider{Name: name, Status: Unknown, Reason: reason, Incidents: []Incident{}, Components: []Component{}}
}

type summary struct {
	Page struct {
		URL string `json:"url"`
	} `json:"page"`
	Status struct {
		Indicator string `json:"indicator"`
	} `json:"status"`
	Components []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"components"`
	Incidents []struct {
		Name      string `json:"name"`
		Status    string `json:"status"`
		Shortlink string `json:"shortlink"`
	} `json:"incidents"`
}

func parse(name string, body []byte) Provider {
	var s summary
	if err := json.Unmarshal(body, &s); err != nil {
		return unknown(name, "not a status page")
	}
	level, ok := fromIndicator(s.Status.Indicator)
	if !ok {
		return unknown(name, "unrecognised indicator")
	}
	p := Provider{Name: name, Status: level, Incidents: []Incident{}, Components: []Component{}}
	for _, c := range s.Components {
		if c.Status == "operational" || len(p.Components) == maxListed {
			continue
		}
		p.Components = append(p.Components, Component{Name: clean(c.Name), Status: clean(c.Status)})
		if p.Status == Operational {
			p.Status = Degraded
		}
	}
	for _, i := range s.Incidents {
		if i.Status == "resolved" || i.Status == "postmortem" || len(p.Incidents) == maxListed {
			continue
		}
		p.Incidents = append(p.Incidents, Incident{Title: clean(i.Name), Status: clean(i.Status), Link: link(i.Shortlink, s.Page.URL)})
	}
	return p
}

func fromIndicator(indicator string) (Level, bool) {
	switch indicator {
	case "none":
		return Operational, true
	case "minor":
		return Degraded, true
	case "major", "critical":
		return Outage, true
	}
	return "", false
}

// link is the shortlink of the incident, or the page of the provider, if https.
func link(shortlink, page string) string {
	for _, candidate := range []string{shortlink, page} {
		if candidate != clean(candidate) {
			continue // a link with characters a terminal would act on, or too long to keep whole
		}
		if u, err := url.Parse(candidate); err == nil && u.Scheme == "https" && u.Host != "" {
			return candidate
		}
	}
	return ""
}

// clean drops control characters, those that reorder text among them, and cuts
// what a page can make arbitrarily long.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > maxText {
		return string(r[:maxText])
	}
	return s
}
