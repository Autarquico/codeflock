package usage

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	claudePlanURL     = "https://api.anthropic.com/api/oauth/usage"
	claudePlanHarness = "claude"
	claudeEnvToken    = "CLAUDE_CODE_OAUTH_TOKEN" //nolint:gosec // a keychain item name, not a credential
	claudeKeychain    = "Claude Code-credentials"
	claudeBeta        = "oauth-2025-04-20"
	// keychainKillDelay is how long a killed `security` has to let go of its pipes.
	keychainKillDelay = 100 * time.Millisecond
)

// ClaudePlan reads the quota of the Claude Code plan from Anthropic's OAuth
// usage API with the login the peer already has. The zero value of every field
// but Fetcher is the production one. Nothing of the credential leaves Quota.
type ClaudePlan struct {
	Fetcher *PlanFetcher
	// URL is a test seam; empty is the production endpoint.
	URL string
	// Getenv defaults to os.Getenv; GOOS to runtime.GOOS.
	Getenv func(string) string
	GOOS   string
	// ConfigDir is CLAUDE_CONFIG_DIR or ~/.claude, resolved by the caller.
	ConfigDir string
	// Keychain returns the keychain item as `security -w` prints it; nil runs
	// `security`.
	Keychain func(ctx context.Context) ([]byte, error)
}

type claudeCredential struct {
	origin    string
	token     string
	expiresAt *time.Time // nil when the source does not say
}

// Quota is the plan quota, or why it is not known. The first credential found
// is the only one tried: a rejection does not fall through to the next.
func (c ClaudePlan) Quota(ctx context.Context) PlanResult {
	f := c.Fetcher
	if f == nil {
		f = NewPlanFetcher("")
	}
	cred, reason := c.credential(ctx)
	if reason != "" {
		return UnknownPlan(reason)
	}
	if cred.expiresAt != nil && !f.now().Before(*cred.expiresAt) {
		return UnknownPlan(ReasonExpired)
	}
	key := PlanKey(cred.origin, c.ConfigDir, cred.token)
	if r, ok := f.Get(claudePlanHarness, key); ok {
		return r
	}
	url := c.URL
	if url == "" {
		url = claudePlanURL
	}
	body, reason := f.Fetch(ctx, url, http.Header{
		"Authorization":  {"Bearer " + cred.token},
		"Anthropic-Beta": {claudeBeta},
	})
	r := UnknownPlan(reason)
	if reason == "" {
		r = mapClaudePlan(body, f.now())
	}
	f.Put(claudePlanHarness, key, r)
	return r
}

// UnknownPlan is a plan quota that is not known, and why.
func UnknownPlan(reason Reason) PlanResult {
	return PlanResult{State: PlanUnknown, Reason: reason}
}

func (c ClaudePlan) credential(ctx context.Context) (claudeCredential, Reason) {
	getenv := c.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if t := strings.TrimSpace(getenv(claudeEnvToken)); t != "" {
		return claudeCredential{origin: "env", token: t}, ""
	}
	goos := c.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	var raw []byte
	origin := "file"
	if goos == "darwin" {
		origin = "keychain"
		read := c.Keychain
		if read == nil {
			read = securityKeychain
		}
		var err error
		if raw, err = read(ctx); err != nil {
			if ctx.Err() != nil {
				return claudeCredential{}, ReasonTimeout
			}
			return claudeCredential{}, ReasonNoToken
		}
	} else {
		if c.ConfigDir == "" {
			return claudeCredential{}, ReasonNoToken
		}
		var err error
		if raw, err = os.ReadFile(filepath.Join(c.ConfigDir, ".credentials.json")); err != nil { //nolint:gosec // the login of the peer
			return claudeCredential{}, ReasonNoToken
		}
	}
	return parseClaudeLogin(origin, raw)
}

// parseClaudeLogin takes accessToken and expiresAt from the JSON that
// .credentials.json and the keychain item share.
func parseClaudeLogin(origin string, raw []byte) (claudeCredential, Reason) {
	var doc struct {
		OAuth *struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   *int64 `json:"expiresAt"`
		} `json:"claudeAiOauth"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.OAuth == nil || strings.TrimSpace(doc.OAuth.AccessToken) == "" {
		return claudeCredential{}, ReasonNoToken
	}
	cred := claudeCredential{origin: origin, token: strings.TrimSpace(doc.OAuth.AccessToken)}
	if doc.OAuth.ExpiresAt != nil {
		at := time.UnixMilli(*doc.OAuth.ExpiresAt)
		cred.expiresAt = &at
	}
	return cred, ""
}

func securityKeychain(ctx context.Context) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "security", "find-generic-password", "-s", claudeKeychain, "-w")
	cmd.WaitDelay = keychainKillDelay
	return cmd.Output()
}

type claudeWindowSpec struct {
	field   string
	minutes int
}

var claudeWindows = []claudeWindowSpec{{"five_hour", 300}, {"seven_day", 10080}}

// mapClaudePlan applies the mapping table of the spec: a window that is null or
// absent is skipped, one that is malformed discards the whole response.
func mapClaudePlan(body []byte, now time.Time) PlanResult {
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil || doc == nil {
		return UnknownPlan(ReasonFormat)
	}
	var windows []Window
	present := 0
	for _, spec := range claudeWindows {
		raw, ok := doc[spec.field]
		if !ok {
			continue
		}
		present++
		if string(raw) == "null" {
			continue
		}
		w, ok := parseClaudeWindow(raw, spec.minutes)
		if !ok {
			return UnknownPlan(ReasonFormat)
		}
		windows = append(windows, w)
	}
	switch {
	case present == 0:
		return UnknownPlan(ReasonFormat)
	case len(windows) == 0:
		return UnknownPlan(ReasonNoWindows)
	}
	return PlanResult{State: PlanOK, Windows: windows, ObservedAt: now}
}

func parseClaudeWindow(raw json.RawMessage, minutes int) (Window, bool) {
	var in struct {
		Utilization *float64 `json:"utilization"`
		ResetsAt    *string  `json:"resets_at"`
	}
	if json.Unmarshal(raw, &in) != nil || in.Utilization == nil || in.ResetsAt == nil || *in.Utilization < 0 {
		return Window{}, false
	}
	resets, err := time.Parse(time.RFC3339, *in.ResetsAt)
	if err != nil {
		return Window{}, false
	}
	w := Window{UsedPercent: *in.Utilization, WindowMinutes: minutes, ResetsAt: resets}
	if w.UsedPercent > 100 {
		w.UsedPercent, w.Clamped = 100, true
	}
	return w, true
}
