package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/peer/sessions/usage"
	"github.com/Autarquico/codeflock/internal/peer/wire"
)

// quota is the quota of the harnesses installed here, as their files last said
// it. A harness whose quota cannot be had is an answer (unknown, unsupported),
// not an error.
func (l *localJobs) quota(context.Context) (wire.Quota, error) {
	p, err := l.open()
	if err != nil {
		return wire.Quota{}, err
	}
	out := wire.Quota{Harnesses: []wire.HarnessQuota{}}
	if p.installed("claude") {
		out.Harnesses = append(out.Harnesses, quotaWithout("claude", wire.QuotaUnsupported, "Claude Code no escribe su cuota en ningún fichero local"))
	}
	if p.installed("codex") {
		out.Harnesses = append(out.Harnesses, p.codexQuota())
	}
	return out, nil
}

func quotaWithout(harness, status, reason string) wire.HarnessQuota {
	reason = strings.ToValidUTF8(strings.Join(strings.Fields(reason), " "), "")
	if len(reason) > maxReason {
		reason = strings.ToValidUTF8(reason[:maxReason], "")
	}
	return wire.HarnessQuota{Harness: harness, Status: status, Reason: reason, Source: wire.QuotaSourceHarness}
}

func (p *peer) codexQuota() wire.HarnessQuota {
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
	return wireQuota("codex", q)
}

// wireQuota is the quota the wire carries; what it would refuse is a quota this
// peer does not report.
func wireQuota(harness string, q usage.Quota) wire.HarnessQuota {
	out := wire.HarnessQuota{
		Harness: harness, Status: wire.QuotaOK, Source: wire.QuotaSourceHarness,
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
		out.Harnesses[i] = cli.HarnessQuota{Harness: h, Status: wire.QuotaUnknown, Reason: reason, Source: wire.QuotaSourceHarness}
	}
	return out
}
