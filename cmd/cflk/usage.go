package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/server"
	"github.com/Autarquico/codeflock/internal/peer/sessions/usage"
	"github.com/Autarquico/codeflock/internal/peer/wire"
)

// usagePerPeer is how many usage ops one peer is asked at once by a listing.
const usagePerPeer = 4

// maxReason bounds the reason of a usage this peer writes.
const maxReason = 200

// usageCache is where a Job keeps the usage of its session.
const usageCache = "usage.json"

// usage is what the session of the Job spent, for an order that expects the Job
// in generation gen. The check and the read are one hold of the Job's lock. A
// session that cannot be read is an answer (not observable), not an error.
func (l *localJobs) usage(ctx context.Context, id string, gen int) (wire.Usage, error) {
	p, err := l.open()
	if err != nil {
		return wire.Usage{}, err
	}
	var out wire.Usage
	err = p.store.WithLock(id, func(j *job.Job) error {
		if err := j.ExpectGen(gen); err != nil {
			return err
		}
		u, _, err := usage.ReadCached(ctx, p.sessions, filepath.Join(p.store.Dir(id), usageCache), j.SessionID, j.Harness)
		var unseen *usage.NotObservable
		if errors.As(err, &unseen) {
			out = notObservable(unseen.Reason)
			return nil
		}
		if err != nil {
			return err
		}
		out = wireUsage(u)
		return nil
	})
	return out, mapErr(err)
}

func notObservable(reason string) wire.Usage {
	reason = strings.ToValidUTF8(strings.Join(strings.Fields(reason), " "), "")
	if len(reason) > maxReason {
		reason = strings.ToValidUTF8(reason[:maxReason], "")
	}
	return wire.Usage{Status: wire.UsageNotObservable, Reason: reason}
}

// wireUsage is the usage the wire carries; what it would refuse (a model it
// cannot name, too many models) is a session this peer does not report.
func wireUsage(u usage.Usage) wire.Usage {
	out := wire.Usage{Status: wire.UsageOK, Models: make([]wire.UsageModel, len(u.Models))}
	for i, m := range u.Models {
		out.Models[i] = wire.UsageModel{Model: m.Model, Input: m.Input, Output: m.Output, CacheRead: m.CacheRead, CacheWrite: m.CacheWrite}
	}
	if err := out.Validate(); err != nil {
		return notObservable("the session has figures this peer does not report")
	}
	return out
}

func (s peerService) Usage(ctx context.Context, id string, gen int) (wire.Usage, error) {
	return s.l.usage(ctx, id, gen)
}

var _ server.Local = peerService{}

func cliUsage(u wire.Usage) cli.JobUsage {
	out := cli.JobUsage{Status: u.Status, Reason: u.Reason}
	if u.Status != wire.UsageOK {
		return out
	}
	out.Models = make([]cli.ModelUsage, len(u.Models))
	for i, m := range u.Models {
		out.Models[i] = cli.ModelUsage{Model: m.Model, Tokens: cli.Tokens{Input: m.Input, Output: m.Output, CacheRead: m.CacheRead, CacheWrite: m.CacheWrite}}
	}
	total := cli.SumTokens(out.Models)
	out.Total = &total
	return out
}

func usageError(err error) cli.JobUsage {
	reason := strings.Join(strings.Fields(err.Error()), " ")
	if len(reason) > maxReason {
		reason = strings.ToValidUTF8(reason[:maxReason], "")
	}
	return cli.JobUsage{Status: cli.UsageError, Reason: reason}
}

// usageAt asks the owner of the Job what its session spent.
func (f *fleet) usageAt(ctx context.Context, o owner) cli.JobUsage {
	if job.State(o.view.State) == job.Moved {
		return cli.JobUsage{Status: cli.UsageNotObservable, Reason: fmt.Sprintf("the Job moved to %s: ask there", o.view.MovedTo)}
	}
	var u wire.Usage
	var err error
	if o.peer == nil {
		u, err = f.local.usage(ctx, o.view.ID, o.view.Gen)
	} else {
		var resp wire.Response
		resp, _, err = f.call(ctx, o, wire.OpUsage, nil)
		if err == nil && resp.Usage == nil {
			err = fmt.Errorf("peer %s answered usage without one", o.peer.Name)
		}
		if err == nil {
			u = *resp.Usage
		}
	}
	if err != nil {
		return usageError(err)
	}
	return cliUsage(u)
}

func (f *fleet) ShowUsage(ctx context.Context, id string) (cli.JobWithUsage, error) {
	o, err := f.locate(ctx, id)
	if err != nil {
		return cli.JobWithUsage{}, err
	}
	return cli.JobWithUsage{JobView: o.view, Usage: f.usageAt(ctx, o)}, nil
}

// ListUsage is List with the usage of each Job, asked of its owner: at most
// usagePerPeer ops at once to each peer, and all the peers at once.
func (f *fleet) ListUsage(ctx context.Context, only string) (cli.UsageList, error) {
	list, origin, err := f.list(ctx, only)
	if err != nil {
		return cli.UsageList{}, err
	}
	out := cli.UsageList{Jobs: make([]cli.JobWithUsage, len(list.Jobs)), Unreachable: list.Unreachable}
	slots := map[string]chan struct{}{}
	var wg sync.WaitGroup
	for i, v := range list.Jobs {
		out.Jobs[i].JobView = v
		o := owner{view: v, peer: origin[keyOf(v)]}
		name := ""
		if o.peer != nil {
			name = o.peer.Name
		}
		if slots[name] == nil {
			slots[name] = make(chan struct{}, usagePerPeer)
		}
		slot := slots[name]
		wg.Add(1)
		go func() {
			defer wg.Done()
			slot <- struct{}{}
			defer func() { <-slot }()
			out.Jobs[i].Usage = f.usageAt(ctx, o)
		}()
	}
	wg.Wait()
	return out, nil
}
