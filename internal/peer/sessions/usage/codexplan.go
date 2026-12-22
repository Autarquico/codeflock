package usage

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const (
	codexHarness = "codex"
	// CodexPlanURL is where the ChatGPT login of Codex is asked for its quota.
	CodexPlanURL = "https://chatgpt.com/backend-api/wham/usage"
)

// CodexPlan reads the quota of a Codex account from the usage endpoint of its
// ChatGPT login. It never refreshes the login: it only reads auth.json.
type CodexPlan struct {
	Fetcher *PlanFetcher
	// URL is the endpoint; production is CodexPlanURL, a test points it elsewhere.
	URL string
	// ConfigDir is CODEX_HOME, where auth.json lives.
	ConfigDir string
}

type codexAuth struct {
	AuthMode string `json:"auth_mode"`
	Tokens   struct {
		AccessToken string `json:"access_token"`
		AccountID   string `json:"account_id"`
	} `json:"tokens"`
}

// login is the ChatGPT credential of auth.json; false when there is none (no
// file, not readable, an API key, or no access token).
func (c CodexPlan) login() (codexAuth, bool) {
	raw, err := os.ReadFile(filepath.Join(c.ConfigDir, "auth.json")) //nolint:gosec // CODEX_HOME of the user
	if err != nil {
		return codexAuth{}, false
	}
	var a codexAuth
	if json.Unmarshal(raw, &a) != nil || a.AuthMode != "chatgpt" || a.Tokens.AccessToken == "" {
		return codexAuth{}, false
	}
	return a, true
}

// Quota asks the plan quota. An empty URL is CodexPlanURL and a nil Fetcher one
// without a cache. asked is false when there is no ChatGPT login: the
// caller falls back to the rollouts. When asked is true the result is the answer
// or the reason there is none.
func (c CodexPlan) Quota(ctx context.Context) (res PlanResult, asked bool) {
	a, ok := c.login()
	if !ok {
		return PlanResult{}, false
	}
	f := c.Fetcher
	if f == nil {
		f = NewPlanFetcher("")
	}
	url := c.URL
	if url == "" {
		url = CodexPlanURL
	}
	key := PlanKey(url, c.ConfigDir, a.Tokens.AccessToken, a.Tokens.AccountID)
	if r, hit := f.Get(codexHarness, key); hit {
		return r, true
	}
	headers := http.Header{"Authorization": {"Bearer " + a.Tokens.AccessToken}}
	if a.Tokens.AccountID != "" {
		headers.Set("ChatGPT-Account-Id", a.Tokens.AccountID)
	}
	body, reason := f.Fetch(ctx, url, headers)
	if reason != "" {
		res = UnknownPlan(reason)
		res.ObservedAt = f.now()
	} else {
		res = codexResult(body, f.now())
	}
	f.Put(codexHarness, key, res)
	return res, true
}

type codexWindow struct {
	UsedPercent *float64 `json:"used_percent"`
	Seconds     *float64 `json:"limit_window_seconds"`
	ResetAt     *float64 `json:"reset_at"`
}

// codexResult maps the response; only the two windows are read from it.
func codexResult(body []byte, now time.Time) PlanResult {
	var resp struct {
		RateLimit *struct {
			Primary   *codexWindow `json:"primary_window"`
			Secondary *codexWindow `json:"secondary_window"`
		} `json:"rate_limit"`
	}
	unknown := func(r Reason) PlanResult {
		res := UnknownPlan(r)
		res.ObservedAt = now
		return res
	}
	if json.Unmarshal(body, &resp) != nil || resp.RateLimit == nil {
		return unknown(ReasonFormat)
	}
	var windows []Window
	for _, cw := range []*codexWindow{resp.RateLimit.Primary, resp.RateLimit.Secondary} {
		if cw == nil {
			continue
		}
		w, ok := cw.window()
		if !ok {
			return unknown(ReasonFormat)
		}
		windows = append(windows, w)
	}
	if len(windows) == 0 {
		return unknown(ReasonFormat)
	}
	return PlanResult{State: PlanOK, Windows: windows, ObservedAt: now}
}

func (cw codexWindow) window() (Window, bool) {
	if cw.UsedPercent == nil || cw.Seconds == nil || cw.ResetAt == nil {
		return Window{}, false
	}
	used, minutes := *cw.UsedPercent, int(*cw.Seconds/60)
	if used < 0 || minutes < 1 || *cw.ResetAt < 0 {
		return Window{}, false
	}
	w := Window{UsedPercent: used, WindowMinutes: minutes, ResetsAt: time.Unix(int64(*cw.ResetAt), 0).UTC()}
	if used > 100 {
		w.UsedPercent, w.Clamped = 100, true
	}
	return w, true
}
