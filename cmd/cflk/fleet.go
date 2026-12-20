package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
	"github.com/Autarquico/codeflock/internal/adapters/runtime"
	"github.com/Autarquico/codeflock/internal/attachwindow"
	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/remote"
	"github.com/Autarquico/codeflock/internal/peer/runner"
	"github.com/Autarquico/codeflock/internal/peer/server"
	"github.com/Autarquico/codeflock/internal/peer/wire"
)

// queryTimeout is how long a peer has to answer a question (ps, show, hello)
// before it counts as unreachable: a fleet listing must not wait for a dead peer.
const queryTimeout = 4 * time.Second

// listBudget is how long `cflk ps` may take in all: discovery and the peers
// share it, and the local Jobs are read meanwhile.
const listBudget = 4500 * time.Millisecond

// findTimeout is how long a peer has to say whether it has a Job that a command
// names (attach, send, move...): a person waits for that one Job, and a tailnet
// can take seconds to open a connection. All the peers are asked at once and
// all are waited for, so a peer that hangs adds up to this much to every
// command on a Job that is not here: the price of not missing a slow owner.
const findTimeout = 15 * time.Second

// fleet is cli.Jobs over this peer and the others: every command works on a Job
// wherever it is. The peers are the discovered ones, and a peer is only ever
// reached through the Transport.
type fleet struct {
	local     *localJobs
	transport remote.Transport
	discover  func(context.Context) (discovery.Result, error)
	windows   attachwindow.Runner
	// timeout is how long a peer has to answer a question.
	timeout time.Duration
	// findTimeout is how long a peer has to answer whether it has a Job a
	// command names; zero is timeout.
	findTimeout time.Duration
	// budget is how long a listing may take in all; zero is listBudget.
	budget time.Duration
	// orderTimeout is how long a peer has to carry out an order (stop, send,
	// screen, resume); zero is remote.DefaultOrderTimeout.
	orderTimeout time.Duration
}

var _ cli.Jobs = (*fleet)(nil)

// discoverPeers is discovery over the real Tailscale and the config file of the
// user. Tailscale answering slowly must not hold a command.
func discoverPeers(ctx context.Context) (discovery.Result, error) {
	path, err := discovery.DefaultConfigPath()
	if err != nil {
		return discovery.Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	return discovery.Discover(ctx, discovery.Options{ConfigPath: path})
}

type reply struct {
	peer discovery.Peer
	resp wire.Response
	body []byte
	err  error
}

// ask sends req to every peer at once, each with timeout, and returns the
// answers in the order of the peers. A peer that Tailscale says is offline is
// not dialed.
func (f *fleet) ask(ctx context.Context, peers []discovery.Peer, req wire.Request, timeout time.Duration) []reply {
	replies := make([]reply, len(peers))
	var wg sync.WaitGroup
	for i, p := range peers {
		replies[i].peer = p
		if !p.Online {
			replies[i].err = domain.NewError(domain.CodePeerUnreachable, "offline (Tailscale)", nil)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			replies[i].resp, replies[i].body, replies[i].err = remote.Call(ctx, f.transport, p, req, nil)
		}()
	}
	wg.Wait()
	return replies
}

func (f *fleet) selfName() (string, error) {
	p, err := f.local.open()
	if err != nil {
		return "", err
	}
	return p.name, nil
}

// identity is how this peer names itself to the others: its stable Tailscale
// node ID, which they resolve in their own discovery whatever the hostnames are,
// and the names it also goes by (its hostname, the name Tailscale gives it), for
// an owner that knows it only by those. Without Tailscale the hostname is all
// there is, and the others must list it.
func (f *fleet) identity(ctx context.Context) (to string, names []string, err error) {
	res, err := f.discover(ctx)
	if err != nil {
		return "", nil, err
	}
	host, err := f.selfName()
	if err != nil {
		return "", nil, err
	}
	to = host
	if wire.ValidName(res.Self.ID) {
		to = res.Self.ID
	}
	for _, n := range []string{host, res.Self.Name, res.Self.Host} {
		if n != to && wire.ValidName(n) && !slices.Contains(names, n) && len(names) < wire.MaxToNames {
			names = append(names, n)
		}
	}
	return to, names, nil
}

func (f *fleet) isThis(name string) (bool, error) {
	self, err := f.selfName()
	return name == "local" || strings.EqualFold(name, self), err
}

// List is the Jobs of this peer and the others. Discovery and the peers share
// one budget; this peer's Jobs are read while the others answer.
func (f *fleet) List(ctx context.Context, only string) (cli.JobList, error) {
	list, _, err := f.list(ctx, only)
	return list, err
}

// list is List and where each Job listed lives: nil is this peer.
func (f *fleet) list(ctx context.Context, only string) (cli.JobList, map[jobKey]*discovery.Peer, error) {
	budget, cancel := context.WithTimeout(ctx, cmp.Or(f.budget, listBudget))
	defer cancel()
	res, err := f.discover(budget)
	if err != nil {
		return cli.JobList{}, nil, err
	}
	wantLocal, peers := true, res.Peers
	if only != "" {
		this, err := f.isThis(only)
		if err != nil {
			return cli.JobList{}, nil, err
		}
		wantLocal, peers = this, nil
		if !this {
			p, err := findPeer(res, only)
			if err != nil {
				return cli.JobList{}, nil, err
			}
			peers = []discovery.Peer{p}
		}
	}
	type localRead struct {
		views []cli.JobView
		err   error
	}
	localDone := make(chan localRead, 1)
	if wantLocal {
		go func() {
			var r localRead
			r.views, r.err = f.local.List(ctx)
			localDone <- r
		}()
	}
	replies := f.ask(budget, peers, wire.Request{Op: wire.OpPS}, f.timeout)
	var local localRead
	if wantLocal {
		select {
		case local = <-localDone:
		case <-budget.Done():
			// A command that holds a Job's lock (a stop that waits for its agent)
			// must not hold the listing: show the records as they are on disk.
			local.views, local.err = f.local.Stored(localBusy)
		}
	}
	if local.err != nil {
		return cli.JobList{}, nil, local.err
	}
	for i := range local.views {
		local.views[i].History = nil // a listing is many Jobs: their history is in show, as for the other peers
	}
	list := cli.JobList{Jobs: local.views}
	origin := map[jobKey]*discovery.Peer{}
	for _, v := range local.views {
		origin[keyOf(v)] = nil
	}
	for _, r := range replies {
		if r.err != nil {
			version, outdated := outdatedVersion(r.err)
			list.Unreachable = append(list.Unreachable, cli.UnreachablePeer{Peer: r.peer.Name, Problem: r.err.Error(), Outdated: outdated, Version: version})
			continue
		}
		for _, v := range r.resp.Jobs {
			list.Jobs = append(list.Jobs, cli.JobView(v))
			origin[keyOf(cli.JobView(v))] = &r.peer
		}
	}
	answered := map[string]bool{}
	alias := map[string]string{} // the name a peer gives itself → its discovery name
	if wantLocal {
		if self, err := f.selfName(); err == nil {
			answered[self] = true
			for _, v := range local.views {
				alias[strings.ToLower(v.Peer)] = strings.ToLower(self)
			}
		}
	}
	for _, r := range replies {
		answered[r.peer.Name] = r.err == nil
		if r.err == nil {
			for _, v := range r.resp.Jobs {
				alias[strings.ToLower(v.Peer)] = strings.ToLower(r.peer.Name)
			}
		}
	}
	list.Jobs = hideMoved(list.Jobs, answered, alias)
	return list, origin, nil
}

// jobKey is a row of a listing: a Job as one peer says it holds it.
type jobKey struct {
	id, peer string
	gen      int
}

func keyOf(v cli.JobView) jobKey { return jobKey{v.ID, v.Peer, v.Gen} }

// hideMoved leaves out the record of a Job that moved when it adds nothing: the
// peer that has the Job now is listed too (one row per Job), or the peer it
// moved to answered and holds no record of it, because it was cleaned there.
// A pointer is kept, and says it is unconfirmed, when the peer it names did not
// answer or was not asked; a chain of moves is followed to its end, so a pointer
// to a peer that kept only a pointer to nowhere goes too.
func hideMoved(jobs []cli.JobView, answered map[string]bool, alias map[string]string) []cli.JobView {
	// A peer has two names: the one discovery gives it, which a move records in
	// MovedTo, and the one it gives itself in its rows (a Tailscale name against
	// a hostname, an ssh alias). Both are compared as the discovery name.
	key := func(name string) string {
		lower := strings.ToLower(name)
		return cmp.Or(alias[lower], lower)
	}
	heard := map[string]bool{}
	for name, ok := range answered {
		heard[key(name)] = heard[key(name)] || ok
	}
	live := map[string]bool{}
	held := map[[2]string]bool{}
	for _, v := range jobs {
		held[[2]string{key(v.Peer), v.ID}] = true
		if v.State != string(job.Moved) {
			live[v.ID] = true
		}
	}
	orphan := func(v cli.JobView) bool {
		return v.State == string(job.Moved) && !live[v.ID] && heard[key(v.MovedTo)] && !held[[2]string{key(v.MovedTo), v.ID}]
	}
	for changed := true; changed; {
		changed = false
		for _, v := range jobs {
			if held[[2]string{key(v.Peer), v.ID}] && orphan(v) {
				delete(held, [2]string{key(v.Peer), v.ID})
				changed = true
			}
		}
	}
	out := jobs[:0:0]
	for _, v := range jobs {
		if v.State == string(job.Moved) {
			if live[v.ID] || !held[[2]string{key(v.Peer), v.ID}] {
				continue
			}
			if !heard[key(v.MovedTo)] {
				v.Problem = "in " + v.MovedTo + ", unconfirmed"
			}
		}
		out = append(out, v)
	}
	return out
}

// localBusy is the problem shown on a local Job that the listing could not
// reconcile in time.
const localBusy = "not checked: busy, showing the last record"

// Peers lists the peers with their quota.
func (f *fleet) Peers(ctx context.Context) ([]cli.PeerView, error) {
	views, reachable, err := f.roster(ctx)
	if err != nil {
		return nil, err
	}
	// This peer's quota may take seconds at the provider: it runs while the others
	// answer, so the total is the slowest of the two, not their sum.
	type localQuota struct {
		q   wire.Quota
		err error
	}
	local := make(chan localQuota, 1)
	go func() {
		q, err := f.local.quota(ctx)
		local <- localQuota{q, err}
	}()
	f.addQuotas(ctx, views[1:], reachable)
	if l := <-local; l.err != nil {
		views[0].Quota = quotaUnknown(views[0].Harnesses, l.err)
	} else {
		views[0].Quota = cliQuota(l.q)
	}
	return views, nil
}

// Roster lists the peers and whether they answer, without asking anyone's
// quota: what the doctor needs, and quota may reach out to the providers.
func (f *fleet) Roster(ctx context.Context) ([]cli.PeerView, error) {
	views, _, err := f.roster(ctx)
	return views, err
}

// roster is this peer followed by the others, as a hello says it, and the
// peers that can be asked more (an outdated one is asked nothing but hello).
func (f *fleet) roster(ctx context.Context) ([]cli.PeerView, []discovery.Peer, error) {
	res, err := f.discover(ctx)
	if err != nil {
		return nil, nil, err
	}
	self, err := f.selfName()
	if err != nil {
		return nil, nil, err
	}
	hello, err := peerService{f.local}.Hello(ctx)
	if err != nil {
		return nil, nil, err
	}
	views := []cli.PeerView{{Name: self, This: true, Reachable: true, Version: remote.Version, Harnesses: hello.Harnesses, Jobs: hello.Jobs}}
	var reachable []discovery.Peer
	for _, r := range f.ask(ctx, res.Peers, wire.Request{Op: wire.OpHello}, f.timeout) {
		v := cli.PeerView{Name: r.peer.Name, Probe: "ssh " + r.peer.Host + " " + cmp.Or(r.peer.Cflk, discovery.DefaultCflk) + " peer"}
		if r.err != nil {
			v.Problem = r.err.Error()
		} else if h := r.resp.Hello; h != nil {
			v.Reachable, v.Version, v.Harnesses, v.Jobs = true, h.Version, h.Harnesses, h.Jobs
			if !wire.Compatible(h.Version, remote.Version) {
				v.Outdated, v.Problem = true, remote.UpdateHint(r.peer.Name, h.Version)
			} else {
				reachable = append(reachable, r.peer)
			}
		}
		views = append(views, v)
	}
	return views, reachable, nil
}

// addQuotas asks the peers that answered for their quota. One whose answer is
// not there or not valid has an unknown quota with the reason, never a missing one.
func (f *fleet) addQuotas(ctx context.Context, views []cli.PeerView, peers []discovery.Peer) {
	replies := f.ask(ctx, peers, wire.Request{Op: wire.OpQuota}, f.timeout)
	next := 0
	for i := range views {
		if !views[i].Reachable || views[i].Outdated {
			continue
		}
		r := replies[next]
		next++
		switch {
		case r.err != nil:
			views[i].Quota = quotaUnknown(views[i].Harnesses, r.err)
		case r.resp.Quota == nil:
			views[i].Quota = quotaUnknown(views[i].Harnesses, errors.New("the peer answered quota without one"))
		default:
			views[i].Quota = cliQuota(*r.resp.Quota)
		}
	}
}

// findPeer is the discovered peer a person named; the name never becomes a host
// unless discovery lists it.
func findPeer(res discovery.Result, name string, alsoKnownAs ...string) (discovery.Peer, error) {
	for _, n := range append([]string{name}, alsoKnownAs...) {
		if p, ok := res.Find(n); ok {
			return p, nil
		}
	}
	known := make([]string, len(res.Peers))
	for i, p := range res.Peers {
		known[i] = p.Name
	}
	msg := fmt.Sprintf("no peer named %q (peers: %s)", name, strings.Join(known, ", "))
	if len(res.Warnings) > 0 {
		msg += "; " + strings.Join(res.Warnings, "; ")
	}
	return discovery.Peer{}, domain.NewError(domain.CodeInvalidRequest, msg, nil)
}

// codeOf is the code of a domain error, or empty.
func codeOf(err error) domain.Code {
	var coded *domain.Error
	if errors.As(err, &coded) {
		return coded.Code
	}
	return ""
}

// owner is where a Job lives: this peer (peer is nil) or another.
type owner struct {
	peer *discovery.Peer
	view cli.JobView
}

// locate finds the peer that owns the Job. This peer is asked first and, if it
// has the Job and does not say it moved, it is the owner: no other peer is
// asked. Otherwise all the others are, at once, and the owner is the one that
// has it with the highest generation and not moved.
func (f *fleet) locate(ctx context.Context, id string) (owner, error) {
	if !job.ValidID(id) {
		return owner{}, invalid("%q is not a Job id (job-xxxxxxxxxx)", id)
	}
	v, err := f.local.Show(ctx, id)
	movedTo := ""
	switch {
	case err == nil && v.State != string(job.Moved):
		return owner{view: v}, nil
	case err != nil && codeOf(err) != domain.CodeNotFound:
		return owner{}, err
	case err == nil:
		movedTo = v.MovedTo
	}
	replies, err := f.showEverywhere(ctx, id)
	if err != nil {
		return owner{}, err
	}
	return ownerAmong(id, movedTo, replies)
}

// showEverywhere asks every peer for the Job, each with findTimeout.
func (f *fleet) showEverywhere(ctx context.Context, id string) ([]reply, error) {
	res, err := f.discover(ctx)
	if err != nil {
		return nil, err
	}
	return f.ask(ctx, res.Peers, wire.Request{Op: wire.OpShow, Job: id}, cmp.Or(f.findTimeout, f.timeout)), nil
}

// ownerAmong is the owner of the Job among the answers of the other peers: the
// one that has it with the highest generation and not moved.
func ownerAmong(id, movedTo string, replies []reply) (owner, error) {
	var found *owner
	var silent, outdated, refusals []string
	for _, r := range replies {
		switch {
		case codeOf(r.err) == domain.CodeNotFound:
		case codeOf(r.err) == domain.CodeVersionIncompatible:
			outdated = append(outdated, r.peer.Name)
			refusals = append(refusals, messageOf(r.err))
		case r.err != nil || r.resp.Job == nil || r.resp.Job.ID != id:
			silent = append(silent, r.peer.Name)
		case r.resp.Job.State == string(job.Moved):
		case found == nil || r.resp.Job.Gen > found.view.Gen:
			found = &owner{peer: &r.peer, view: cli.JobView(*r.resp.Job)}
		}
	}
	if found != nil {
		return *found, nil
	}
	if len(outdated) > 0 && len(silent) == 0 {
		return owner{}, domain.NewError(domain.CodeVersionIncompatible,
			fmt.Sprintf("job %s is not on a peer of this minor version; %s", id, strings.Join(refusals, "; ")), nil)
	}
	for _, name := range outdated {
		silent = append(silent, name+" (another minor version)")
	}
	if len(silent) > 0 {
		hint := ""
		if movedTo != "" {
			hint = fmt.Sprintf(" (it moved to %s, unconfirmed)", movedTo)
		}
		return owner{}, domain.NewError(domain.CodePeerNoAnswer,
			fmt.Sprintf("job %s is not on a peer that answered%s (no answer from: %s)", id, hint, strings.Join(silent, ", ")), nil)
	}
	return owner{}, domain.NewError(domain.CodeNotFound, fmt.Sprintf("no peer has job %s", id), nil)
}

// locatePending is locate for a move that waits to be resolved: the peer that
// holds the `moving` record is the one that resolves it, though the destination
// may already hold a later generation of the Job.
func (f *fleet) locatePending(ctx context.Context, id string) (owner, error) {
	if !job.ValidID(id) {
		return owner{}, invalid("%q is not a Job id (job-xxxxxxxxxx)", id)
	}
	v, showErr := f.local.Show(ctx, id)
	if showErr != nil && codeOf(showErr) != domain.CodeNotFound {
		return owner{}, showErr
	}
	here := showErr == nil
	if here && v.State == string(job.Moving) {
		return owner{view: v}, nil
	}
	// One round of questions serves both: a peer holding the `moving` record,
	// else the owner as locate would find it.
	replies, askErr := f.showEverywhere(ctx, id)
	for _, r := range replies {
		if r.err == nil && r.resp.Job != nil && r.resp.Job.ID == id && r.resp.Job.State == string(job.Moving) {
			return owner{peer: &r.peer, view: cli.JobView(*r.resp.Job)}, nil
		}
	}
	if here && v.State != string(job.Moved) {
		return owner{view: v}, nil
	}
	if askErr != nil {
		return owner{}, askErr
	}
	movedTo := ""
	if here {
		movedTo = v.MovedTo
	}
	return ownerAmong(id, movedTo, replies)
}

// stopTimeout is how long a peer has to stop a Job: the windows the stopper
// itself gives the agent (the wrapper's grace, the margin after it, the wait
// after the kill) and the usual time of an order for the rest.
const stopTimeout = runner.WrapperGrace + runner.GraceMargin + runner.DefaultKillWait + remote.DefaultOrderTimeout

// timeoutOf is how long a peer has to carry out op: orderTimeout if set, else
// the default of the op.
func (f *fleet) timeoutOf(op wire.Op) time.Duration {
	switch op {
	case wire.OpStop:
		return cmp.Or(f.orderTimeout, stopTimeout)
	case wire.OpMove, wire.OpMoveRetry, wire.OpMoveAbort, wire.OpFinish, wire.OpSnapshot, wire.OpForkSession:
		return cmp.Or(f.orderTimeout, moveTimeout)
	}
	return cmp.Or(f.orderTimeout, remote.DefaultOrderTimeout)
}

// call is op on the Job at its owner, expecting the generation that was found.
func (f *fleet) call(ctx context.Context, o owner, op wire.Op, body []byte) (wire.Response, []byte, error) {
	return f.callWith(ctx, o, wire.Request{Op: op}, body)
}

// callWith is call for a request with more than the op: the Job and the generation are filled in.
func (f *fleet) callWith(ctx context.Context, o owner, req wire.Request, body []byte) (wire.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, f.timeoutOf(req.Op))
	defer cancel()
	req.Job, req.Gen = o.view.ID, o.view.Gen
	return remote.Call(ctx, f.transport, *o.peer, req, body)
}

// jobOp runs a command that answers a Job: here, or at its owner.
func (f *fleet) jobOp(ctx context.Context, id string, op wire.Op, body []byte, here func() (cli.JobView, error)) (cli.JobView, error) {
	o, err := f.locate(ctx, id)
	if err != nil {
		return cli.JobView{}, err
	}
	if o.peer == nil {
		return here()
	}
	resp, _, err := f.call(ctx, o, op, body)
	if err != nil {
		return cli.JobView{}, err
	}
	if resp.Job == nil {
		return cli.JobView{}, fmt.Errorf("peer %s answered %s without a Job", o.peer.Name, op)
	}
	return cli.JobView(*resp.Job), nil
}

func (f *fleet) Show(ctx context.Context, id string) (cli.JobView, error) {
	o, err := f.locate(ctx, id)
	return o.view, err
}

func (f *fleet) Stop(ctx context.Context, id string) (cli.JobView, error) {
	return f.jobOp(ctx, id, wire.OpStop, nil, func() (cli.JobView, error) { return f.local.Stop(ctx, id) })
}

func (f *fleet) Resume(ctx context.Context, id string) (cli.JobView, error) {
	return f.jobOp(ctx, id, wire.OpResume, nil, func() (cli.JobView, error) { return f.local.Resume(ctx, id) })
}

// ResumeForce resumes a Job that is moving, though its move may have started it elsewhere.
func (f *fleet) ResumeForce(ctx context.Context, id string) (cli.JobView, error) {
	o, err := f.locate(ctx, id)
	if err != nil {
		return cli.JobView{}, err
	}
	if o.peer == nil {
		return f.local.ResumeForce(ctx, id)
	}
	resp, _, err := f.callWith(ctx, o, wire.Request{Op: wire.OpResume, Force: true}, nil)
	if err != nil {
		return cli.JobView{}, err
	}
	if resp.Job == nil {
		return cli.JobView{}, fmt.Errorf("peer %s answered resume without a Job", o.peer.Name)
	}
	return cli.JobView(*resp.Job), nil
}

// Move moves a Job to another peer, or resolves a move that was left unconfirmed.
// The peer that owns the Job does the work: it stops the Job, seals it and sends
// it to the destination.
func (f *fleet) Move(ctx context.Context, req cli.MoveRequest) (cli.JobView, error) {
	return f.move(ctx, req, nil)
}

// move is Move for a destination that goes by more than one name.
func (f *fleet) move(ctx context.Context, req cli.MoveRequest, names []string) (cli.JobView, error) {
	locate := f.locate
	if req.Retry || req.Abort {
		locate = f.locatePending
	}
	o, err := locate(ctx, req.ID)
	if err != nil {
		return cli.JobView{}, err
	}
	mode, op := server.MoveStart, wire.OpMove
	switch {
	case req.Retry:
		mode, op = server.MoveRetry, wire.OpMoveRetry
	case req.Abort:
		mode, op = server.MoveAbort, wire.OpMoveAbort
	}
	if o.peer == nil {
		return f.local.move(ctx, server.MoveInput{Job: req.ID, Gen: o.view.Gen, To: req.To, ToNames: names, Mode: mode})
	}
	to := req.To
	if mode != server.MoveStart {
		to, names = "", nil
	}
	resp, _, err := f.callWith(ctx, o, wire.Request{Op: op, To: to, ToNames: names}, nil)
	if err != nil {
		return cli.JobView{}, err
	}
	if resp.Job == nil {
		return cli.JobView{}, fmt.Errorf("peer %s answered %s without a Job", o.peer.Name, op)
	}
	return cli.JobView(*resp.Job), nil
}

// Clean cleans this peer only: what other peers keep is theirs to clean. A Job
// this peer does not hold is looked up, to say where it is and what to do: clean
// it there when it is over, stop it first when it is still active. If the peers
// that might hold it did not answer, that is the error, not a plain not-found.
func (f *fleet) Clean(ctx context.Context, id string, force bool) (cli.JobView, error) {
	v, err := f.local.Clean(ctx, id, force)
	if codeOf(err) != domain.CodeNotFound {
		return v, err
	}
	replies, askErr := f.showEverywhere(ctx, id)
	if askErr != nil {
		return v, err
	}
	o, locErr := ownerAmong(id, "", replies)
	if codeOf(locErr) == domain.CodePeerNoAnswer {
		return v, locErr
	}
	if locErr != nil {
		// No peer has it live, but one may keep the record of a move, which
		// is cleaned there.
		if o = movedAmong(id, replies); o.peer == nil {
			return v, err
		}
	}
	where := fmt.Sprintf("job %s is not on this peer: it is on %s (%s). ", id, o.peer.Name, o.view.State)
	cflk := cmp.Or(o.peer.Cflk, discovery.DefaultCflk)
	switch job.State(o.view.State) {
	case job.Moved, job.Done, job.Stopped, job.Failed, job.Lost:
		return v, domain.NewError(domain.CodeNotFound, where+fmt.Sprintf(
			"Clean it there: ssh %s %s clean %s", o.peer.Host, cflk, id), nil)
	case job.Running, job.Waiting:
		return v, domain.NewError(domain.CodeNotFound, where+fmt.Sprintf(
			"It is still active there: stop it first (ssh %s %s stop %s), then clean it", o.peer.Host, cflk, id), nil)
	default:
		return v, domain.NewError(domain.CodeNotFound, where+fmt.Sprintf(
			"clean takes a Job that is moved, done, stopped, failed or lost; see it with: ssh %s %s show %s", o.peer.Host, cflk, id), nil)
	}
}

// movedAmong is a peer that answered with the moved record of the Job, if any.
func movedAmong(id string, replies []reply) owner {
	for _, r := range replies {
		if r.err == nil && r.resp.Job != nil && r.resp.Job.ID == id && r.resp.Job.State == string(job.Moved) {
			return owner{peer: &r.peer, view: cli.JobView(*r.resp.Job)}
		}
	}
	return owner{}
}

func (f *fleet) Send(ctx context.Context, id, text string) (cli.JobView, error) {
	return f.jobOp(ctx, id, wire.OpSend, []byte(text), func() (cli.JobView, error) { return f.local.Send(ctx, id, text) })
}

func (f *fleet) Screen(ctx context.Context, id string) (string, error) {
	o, err := f.locate(ctx, id)
	if err != nil {
		return "", err
	}
	if o.peer == nil {
		return f.local.Screen(ctx, id)
	}
	_, body, err := f.call(ctx, o, wire.OpScreen, nil)
	return string(body), err
}

func (f *fleet) Attach(ctx context.Context, id string, readOnly bool) error {
	o, err := f.locate(ctx, id)
	if err != nil {
		return err
	}
	if o.peer == nil {
		return f.local.Attach(ctx, id, readOnly)
	}
	if state := job.State(o.view.State); !runsAgent(state) {
		return notRunning(id, state, domain.CodeRunNotAttachable)
	}
	argv, err := f.transport.AttachArgv(*o.peer, id, readOnly)
	if err != nil {
		return err
	}
	return enter(ctx, f.windows, runtime.Command{Path: argv[0], Args: argv[1:]}, id)
}

// wireHarness is the name of a harness in a request to a peer.
func wireHarness(name string) (string, error) {
	switch harnessIDs[name] {
	case claude.ID:
		return "claude", nil
	case codex.ID:
		return "codex", nil
	}
	return "", invalid("unknown harness %q: use claude or codex", name)
}

func (f *fleet) Run(ctx context.Context, req cli.RunRequest) (cli.JobView, error) {
	if req.Prompt == "" {
		return cli.JobView{}, invalid("the prompt is empty: say what the agent should do")
	}
	this, err := f.isThis(req.On)
	if err != nil {
		return cli.JobView{}, err
	}
	if req.ID != "" {
		switch {
		case !job.ValidID(req.ID):
			return cli.JobView{}, invalid("%q is not a Job id (job-xxxxxxxxxx)", req.ID)
		case req.On == "" || req.On == "any" || this:
			return cli.JobView{}, invalid("--id retries a delegation: name with --on the other peer it went to")
		}
	}
	if req.On == "" || this {
		return f.local.Run(ctx, req)
	}
	harness, err := wireHarness(req.Harness)
	if err != nil {
		return cli.JobView{}, err
	}
	if len(req.Prompt) > wire.MaxBody {
		return cli.JobView{}, invalid("the prompt is %d bytes: a Job sent to a peer takes at most %d", len(req.Prompt), wire.MaxBody)
	}
	createdBy, err := f.selfName()
	if err != nil {
		return cli.JobView{}, err
	}
	if !wire.ValidName(createdBy) {
		return cli.JobView{}, invalid("the name of this machine, %q, cannot travel to a peer: use letters, digits, '.', '_' and '-' (hostname or CFLK machine name)", createdBy)
	}
	res, err := f.discover(ctx)
	if err != nil {
		return cli.JobView{}, err
	}
	target, err := f.target(ctx, res, req.On, harness)
	if err != nil {
		return cli.JobView{}, err
	}
	if target == nil {
		req.On = ""
		return f.local.Run(ctx, req)
	}
	src, err := sourceOf(ctx, req.Branch)
	if err != nil {
		return cli.JobView{}, err
	}
	v, err := remote.Delegate(ctx, f.transport, *target, remote.Delegation{
		RepoDir: src.dir, Repo: src.repo, Commit: src.commit, Harness: harness, CreatedBy: createdBy, Prompt: req.Prompt,
		OrderTimeout: f.orderTimeout, RunTimeout: runTimeout, ID: req.ID,
	})
	return cli.JobView(v), err
}

// target is the peer a run goes to: the one named, or for "any" the reachable
// peer of this minor version with the fewest Jobs that has the harness (this
// peer counts, and is nil).
func (f *fleet) target(ctx context.Context, res discovery.Result, on, harness string) (*discovery.Peer, error) {
	if on != "any" {
		p, err := findPeer(res, on)
		if err != nil {
			return nil, err
		}
		if !p.Online {
			return nil, domain.NewError(domain.CodePeerUnreachable, fmt.Sprintf("peer %s is offline (Tailscale)", p.Name), nil)
		}
		return &p, nil
	}
	var best *discovery.Peer
	fewest := -1
	if hello, err := (peerService{f.local}).Hello(ctx); err == nil && slices.Contains(hello.Harnesses, harness) {
		fewest = hello.Jobs
	}
	for _, r := range f.ask(ctx, res.Peers, wire.Request{Op: wire.OpHello}, f.timeout) {
		h := r.resp.Hello
		if r.err == nil && h != nil && wire.Compatible(h.Version, remote.Version) && slices.Contains(h.Harnesses, harness) && (fewest < 0 || h.Jobs < fewest) {
			best, fewest = &r.peer, h.Jobs
		}
	}
	if fewest < 0 {
		return nil, domain.NewError(domain.CodeNoCandidatePeer, "no reachable peer has "+harness, nil)
	}
	return best, nil
}

// connectTimeout is how long ssh has to reach a peer: over a tailnet it has
// taken from 4 to 11 seconds. A listing is bounded by its own budget, and a
// question by findTimeout, not by this.
const connectTimeout = 15 * time.Second

// newFleet is the fleet of this binary: the peers of Tailscale and the config
// file, reached over ssh.
func newFleet(local *localJobs) *fleet {
	f := &fleet{
		local:       local,
		transport:   remote.SSH{ConnectTimeout: connectTimeout},
		discover:    discoverPeers,
		windows:     attachwindow.ExecRunner{},
		timeout:     queryTimeout,
		findTimeout: findTimeout,
	}
	local.net = &network{transport: f.transport, discover: f.discover}
	return f
}

// outdatedVersion is, for the error of a peer of another minor version, the
// version it runs (empty if it did not say) and true.
func outdatedVersion(err error) (string, bool) {
	var e *domain.Error
	if !errors.As(err, &e) || e.Code != domain.CodeVersionIncompatible {
		return "", false
	}
	version, _ := e.Details["version"].(string)
	return version, true
}

// messageOf is the message of a domain error, or its text.
func messageOf(err error) string {
	var e *domain.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return err.Error()
}
