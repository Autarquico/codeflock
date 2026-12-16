package main

import (
	"cmp"
	"context"
	"time"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/peer/stats"
	"github.com/Autarquico/codeflock/internal/peer/wire"
)

// Stats is the summary of the Jobs of this peer within since: the ones in jobs/
// and the ones `clean` forgot.
func (l *localJobs) Stats(_ context.Context, since time.Time) ([]stats.Summary, error) {
	p, err := l.open()
	if err != nil {
		return nil, err
	}
	return stats.Collect(p.store, since)
}

func (s peerService) Stats(ctx context.Context, since time.Time) ([]stats.Summary, error) {
	return s.l.Stats(ctx, since)
}

// Stats asks every peer for the summaries of its Jobs and puts them together
// here. A peer that does not answer is listed, and the others are still counted.
func (f *fleet) Stats(ctx context.Context, req cli.StatsRequest) (cli.StatsReport, error) {
	res, err := f.discover(ctx)
	if err != nil {
		return cli.StatsReport{}, err
	}
	self, err := f.selfName()
	if err != nil {
		return cli.StatsReport{}, err
	}
	local, err := f.local.Stats(ctx, req.Since)
	if err != nil {
		return cli.StatsReport{}, err
	}
	page, truncated := wire.Page(local)
	answers := []stats.PeerSummaries{{Peer: self, Summaries: page, Truncated: truncated}}
	ask := wire.Request{Op: wire.OpStats}
	if !req.Since.IsZero() {
		ask.Since = req.Since.UTC().Format(time.RFC3339)
	}
	report := cli.StatsReport{Unreachable: []cli.UnreachablePeer{}}
	for _, r := range f.ask(ctx, res.Peers, ask, cmp.Or(f.findTimeout, f.timeout)) {
		if r.err != nil {
			report.Unreachable = append(report.Unreachable, cli.UnreachablePeer{Peer: r.peer.Name, Problem: r.err.Error()})
			continue
		}
		answers = append(answers, stats.PeerSummaries{Peer: r.peer.Name, Summaries: r.resp.Summaries, Truncated: r.resp.Stats.Truncated})
	}
	agg := stats.Aggregate(req.By, answers, len(report.Unreachable) > 0)
	report.By, report.TruncatedPeers = agg.By, agg.TruncatedPeers
	report.Groups = make([]cli.StatsGroup, len(agg.Groups))
	for i, g := range agg.Groups {
		report.Groups[i] = cli.StatsGroup(g)
	}
	return report, nil
}
