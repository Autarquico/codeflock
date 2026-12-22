package main

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/sessions/usage"
	"github.com/Autarquico/codeflock/internal/peer/wire"
)

// planBudget is how long the quota waits for the plan APIs: what comes later is
// left out, and the answer is the one of the files (Codex) or a timeout (Claude).
const planBudget = 2 * time.Second

// planSeams is what a test of this package swaps in the plan APIs of the quota:
// where they are, how they are reached, the environment, the system and the
// keychain they read the login from, and the clock. The zero value is production.
type planSeams struct {
	claudeURL, codexURL string
	client              *http.Client
	getenv              func(string) string
	goos                string
	keychain            func(context.Context) ([]byte, error)
	now                 func() time.Time
	budget              time.Duration
}

// planSwitch is what [quota] says of a plan API.
type planSwitch int

const (
	planOn planSwitch = iota
	planOff
	planBadKey    // its value is not a boolean
	planBadConfig // the config cannot be read, or is not TOML
)

// planSwitches reads the [quota] table of the config: claude_api and codex_api,
// booleans, true when absent. With a value that is not a boolean, or a config
// that cannot be read, the login it guards is never read.
func (l *localJobs) planSwitches() (claude, codexAPI planSwitch) {
	path := l.over.config
	if path == "" {
		var err error
		if path, err = discovery.DefaultConfigPath(); err != nil {
			return planOn, planOn
		}
	}
	raw, err := os.ReadFile(path) //nolint:gosec // the user's own config file
	if os.IsNotExist(err) {
		return planOn, planOn
	}
	if err != nil {
		return planBadConfig, planBadConfig
	}
	var cfg struct {
		Quota struct {
			Claude any `toml:"claude_api"`
			Codex  any `toml:"codex_api"`
		} `toml:"quota"`
	}
	if toml.Unmarshal(raw, &cfg) != nil {
		return planBadConfig, planBadConfig
	}
	return switchOf(cfg.Quota.Claude), switchOf(cfg.Quota.Codex)
}

func switchOf(v any) planSwitch {
	switch b := v.(type) {
	case nil:
		return planOn
	case bool:
		if b {
			return planOn
		}
		return planOff
	}
	return planBadKey
}

// quota is the quota of the harnesses installed here: what the plan API of each
// says, or, for Codex when it says nothing, what its rollouts last said. A
// harness whose quota cannot be had is an answer (unknown, unsupported), not an
// error.
func (l *localJobs) quota(ctx context.Context) (wire.Quota, error) {
	p, err := l.open()
	if err != nil {
		return wire.Quota{}, err
	}
	claudeSwitch, codexSwitch := l.planSwitches()
	hasClaude, hasCodex := p.installed("claude"), p.installed("codex")
	rollouts := wire.HarnessQuota{}
	if hasCodex {
		rollouts = p.codexRollouts()
	}
	apiCtx, cancel := context.WithTimeout(ctx, cmp.Or(l.over.plan.budget, planBudget))
	defer cancel()
	fetcher := l.planFetcher(p)
	var claudeAnswer func() wire.HarnessQuota
	if hasClaude {
		claudeAnswer = l.askClaude(apiCtx, p, fetcher, claudeSwitch)
	}
	codexAnswer := func() (wire.HarnessQuota, bool) { return wire.HarnessQuota{}, false }
	if hasCodex {
		codexAnswer = l.askCodex(apiCtx, p, fetcher, codexSwitch)
	}

	out := wire.Quota{Harnesses: []wire.HarnessQuota{}}
	if hasClaude {
		out.Harnesses = append(out.Harnesses, claudeAnswer())
	}
	if hasCodex {
		if q, ok := codexAnswer(); ok {
			rollouts = q
		}
		out.Harnesses = append(out.Harnesses, rollouts)
	}
	return out, nil
}

func (l *localJobs) planFetcher(p *peer) *usage.PlanFetcher {
	f := usage.NewPlanFetcher(filepath.Join(p.root, "quota"))
	if c := l.over.plan.client; c != nil {
		f.Client = c
	}
	if n := l.over.plan.now; n != nil {
		f.Now = n
	}
	return f
}

// awaitAnswer is the answer on got, unless ctx ends before it arrives. An answer
// already there wins over a deadline already passed.
func awaitAnswer[T any](ctx context.Context, got <-chan T) (T, bool) {
	select {
	case v := <-got:
		return v, true
	default:
	}
	select {
	case v := <-got:
		return v, true
	case <-ctx.Done():
		var none T
		return none, false
	}
}

// askClaude starts the question to Anthropic (unless the config forbids it) and
// returns what waits for its answer until ctx ends.
func (l *localJobs) askClaude(ctx context.Context, p *peer, f *usage.PlanFetcher, sw planSwitch) func() wire.HarnessQuota {
	switch sw {
	case planOff:
		return func() wire.HarnessQuota {
			return quotaWithout("claude", wire.QuotaUnsupported, "desactivado en este peer")
		}
	case planBadKey:
		return badConfig("[quota] claude_api")
	case planBadConfig:
		return badConfig("config.toml")
	}
	seams := l.over.plan
	dir, err := p.sessions.ConfigDir(claude.ID)
	if err != nil {
		dir = ""
	}
	reader := usage.ClaudePlan{Fetcher: f, URL: seams.claudeURL, Getenv: seams.getenv, GOOS: seams.goos, ConfigDir: dir, Keychain: seams.keychain}
	got := make(chan usage.PlanResult, 1)
	go func() { got <- reader.Quota(ctx) }()
	return func() wire.HarnessQuota {
		r, ok := awaitAnswer(ctx, got)
		if !ok {
			r = usage.UnknownPlan(usage.ReasonTimeout)
		}
		return planQuota("claude", r)
	}
}

// badConfig is Claude's answer when the config does not let it be asked.
func badConfig(what string) func() wire.HarnessQuota {
	return func() wire.HarnessQuota {
		return quotaWithout("claude", wire.QuotaUnknown, string(usage.ReasonBadConfig)+": "+what)
	}
}

// askCodex starts the question to ChatGPT; what it returns waits for the answer
// until ctx ends and says whether there is one to show instead of the rollouts.
func (l *localJobs) askCodex(ctx context.Context, p *peer, f *usage.PlanFetcher, sw planSwitch) func() (wire.HarnessQuota, bool) {
	dir, err := p.sessions.ConfigDir(codex.ID)
	if sw != planOn || err != nil {
		return func() (wire.HarnessQuota, bool) { return wire.HarnessQuota{}, false }
	}
	reader := usage.CodexPlan{Fetcher: f, URL: l.over.plan.codexURL, ConfigDir: dir}
	type answer struct {
		res   usage.PlanResult
		asked bool
	}
	got := make(chan answer, 1)
	go func() {
		res, asked := reader.Quota(ctx)
		got <- answer{res, asked}
	}()
	return func() (wire.HarnessQuota, bool) {
		a, ok := awaitAnswer(ctx, got)
		if !ok || !a.asked || a.res.State != usage.PlanOK {
			return wire.HarnessQuota{}, false
		}
		q := planQuota("codex", a.res)
		return q, q.Status == wire.QuotaOK
	}
}

// planQuota is what a plan API said as the wire carries it; a result that is
// not ok is unknown.
func planQuota(harness string, r usage.PlanResult) wire.HarnessQuota {
	if r.State != usage.PlanOK {
		return quotaWithout(harness, wire.QuotaUnknown, string(r.Reason))
	}
	return wireQuota(harness, usage.Quota{Windows: r.Windows, ObservedAt: r.ObservedAt}, wire.QuotaSourceAPI)
}

// quotaSource is where the quota of a harness comes from when nothing says
// otherwise: Claude Code is only ever asked of its API, Codex has its files.
func quotaSource(harness string) string {
	if harness == "claude" { // the name the wire gives it, not the id of its adapter
		return wire.QuotaSourceAPI
	}
	return wire.QuotaSourceHarness
}

func quotaWithout(harness, status, reason string) wire.HarnessQuota {
	reason = strings.ToValidUTF8(strings.Join(strings.Fields(reason), " "), "")
	if len(reason) > maxReason {
		reason = strings.ToValidUTF8(reason[:maxReason], "")
	}
	return wire.HarnessQuota{Harness: harness, Status: status, Reason: reason, Source: quotaSource(harness)}
}

// codexRollouts is the quota Codex last wrote in its rollouts.
func (p *peer) codexRollouts() wire.HarnessQuota {
	dir, err := p.sessions.ConfigDir(codex.ID)
	if err != nil {
		return quotaWithout("codex", wire.QuotaUnknown, "no se encuentra la configuración de Codex en este peer")
	}
	jobs, err := p.store.List()
	if err != nil {
		return quotaWithout("codex", wire.QuotaUnknown, "no se pueden leer los Jobs de este peer")
	}
	imported := map[string]int64{}
	for _, j := range jobs {
		if j.Harness == codex.ID && j.Imported != nil {
			imported[j.Imported.SessionID] = j.Imported.Bytes
		}
	}
	q, err := usage.CodexQuota(dir, imported)
	var unseen *usage.NotObservable
	if errors.As(err, &unseen) {
		return quotaWithout("codex", wire.QuotaUnknown, unseen.Reason)
	}
	if err != nil { // its text may name files of this peer: it stays here
		return quotaWithout("codex", wire.QuotaUnknown, "no se pueden leer las sesiones de Codex de este peer")
	}
	return wireQuota("codex", q, wire.QuotaSourceHarness)
}

// wireQuota is the quota the wire carries; what it would refuse is a quota this
// peer does not report.
func wireQuota(harness string, q usage.Quota, source string) wire.HarnessQuota {
	out := wire.HarnessQuota{
		Harness: harness, Status: wire.QuotaOK, Source: source,
		ObservedAt: q.ObservedAt.UTC().Format(time.RFC3339),
	}
	for _, w := range q.Windows {
		ww := wire.QuotaWindow{UsedPercent: w.UsedPercent, WindowMinutes: w.WindowMinutes, Clamped: w.Clamped}
		if !w.ResetsAt.IsZero() {
			ww.ResetsAt = w.ResetsAt.UTC().Format(time.RFC3339)
		}
		out.Windows = append(out.Windows, ww)
	}
	if (wire.Quota{Harnesses: []wire.HarnessQuota{out}}).Validate() != nil {
		return quotaWithout(harness, wire.QuotaUnknown, "formato desconocido")
	}
	return out
}

func (s peerService) Quota(ctx context.Context) (wire.Quota, error) { return s.l.quota(ctx) }

// cliQuota is the quota a person sees: the one a peer answered.
func cliQuota(q wire.Quota) *cli.Quota {
	out := &cli.Quota{Harnesses: make([]cli.HarnessQuota, len(q.Harnesses))}
	for i, h := range q.Harnesses {
		c := cli.HarnessQuota{Harness: h.Harness, Status: h.Status, Reason: h.Reason, Source: h.Source, ObservedAt: h.ObservedAt}
		for _, w := range h.Windows {
			c.Windows = append(c.Windows, cli.QuotaWindow(w))
		}
		out.Harnesses[i] = c
	}
	return out
}

// quotaUnknown is the quota of a peer that answered but whose quota could not
// be had (it did not answer the op, or its answer was not valid): unknown, for
// each harness the peer says it has.
func quotaUnknown(harnesses []string, err error) *cli.Quota {
	out := &cli.Quota{Harnesses: make([]cli.HarnessQuota, len(harnesses))}
	reason := quotaWithout("", "", err.Error()).Reason
	for i, h := range harnesses {
		out.Harnesses[i] = cli.HarnessQuota{Harness: h, Status: wire.QuotaUnknown, Reason: reason, Source: quotaSource(h)}
	}
	return out
}
