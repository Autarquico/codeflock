package main

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/job"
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
	agg := stats.Aggregate(req.By, answers, len(report.Unreachable) > 0, func(unowned []string) map[string]string {
		return f.pointers(ctx, res.Peers, self, answers, unowned)
	})
	report.By, report.TruncatedPeers = agg.By, agg.TruncatedPeers
	report.Groups = make([]cli.StatsGroup, len(agg.Groups))
	for i, g := range agg.Groups {
		report.Groups[i] = cli.StatsGroup(g)
	}
	return report, nil
}

// pointers says where the Jobs that no peer that answered owns moved to. The
// summaries do not carry it (a peer of this minor version that predates the
// field would refuse them); the listing does. Only the peers whose answer holds
// a summary of one of those Jobs are asked, so a peer that did not answer stats
// is not asked again, and the pointer is read as the peer says it, not through
// the listing's view of the fleet. A peer that fails leaves its Jobs unknown.
func (f *fleet) pointers(ctx context.Context, peers []discovery.Peer, self string, answers []stats.PeerSummaries, unowned []string) map[string]string {
	wanted := map[string]bool{}
	for _, id := range unowned {
		wanted[id] = true
	}
	holders := map[string]bool{}
	for _, a := range answers {
		if slices.ContainsFunc(a.Summaries, func(s stats.Summary) bool { return wanted[s.Job] }) {
			holders[a.Peer] = true
		}
	}
	var views []cli.JobView
	if holders[self] {
		if local, err := f.local.Stored(""); err == nil {
			views = local
		}
	}
	asked := slices.DeleteFunc(slices.Clone(peers), func(p discovery.Peer) bool { return !holders[p.Name] })
	for _, r := range f.ask(ctx, asked, wire.Request{Op: wire.OpPS}, f.timeout) {
		if r.err == nil {
			for _, v := range r.resp.Jobs {
				views = append(views, cli.JobView(v))
			}
		}
	}
	to, gen := map[string]string{}, map[string]int{}
	for _, v := range views {
		if v.State == string(job.Moved) && wanted[v.ID] && v.MovedTo != "" && v.Gen >= gen[v.ID] {
			to[v.ID], gen[v.ID] = v.MovedTo, v.Gen
		}
	}
	return to
}
