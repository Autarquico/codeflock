package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/remote"
	"github.com/Autarquico/codeflock/internal/peer/server"
	"github.com/Autarquico/codeflock/internal/peer/wire"
	"github.com/Autarquico/codeflock/internal/support/atomicfile"
)

// forkPrompt is what the agent of a fork is told when no prompt is given.
const forkPrompt = "Continue the work in this worktree: it is a copy of another agent's work in progress."

// forkRecord is a fork under way, kept by the peer that asked for it until the
// peer it goes to has the Job: what `--retry` sends again and `--abort` undoes.
// The commit stays under refs/cflk/<id>/fork in this peer's mirror meanwhile.
type forkRecord struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	Target  string `json:"target"` // the discovery name of the peer; empty is this one
	Repo    string `json:"repo"`
	Commit  string `json:"commit"`
	Harness string `json:"harness"`
	Prompt  string `json:"prompt"`
	// Session: the fork carries the conversation, and the owner of From makes
	// it, by the transfer Transfer, created at CreatedAt. ToNames are the other
	// names of this peer when it is where the fork goes.
	Session   bool     `json:"session,omitempty"`
	Transfer  string   `json:"transfer,omitempty"`
	CreatedAt string   `json:"created_at,omitempty"`
	ToNames   []string `json:"to_names,omitempty"`
}

func (p *peer) forkFile(id string) string { return filepath.Join(p.root, "forks", id+".json") }

func forkRef(id string) string { return "refs/cflk/" + id + "/fork" }

func (p *peer) readFork(id string) (forkRecord, bool, error) {
	raw, err := os.ReadFile(p.forkFile(id)) //nolint:gosec // a record of this peer, by a valid Job id
	if errors.Is(err, os.ErrNotExist) {
		return forkRecord{}, false, nil
	}
	if err != nil {
		return forkRecord{}, false, err
	}
	var rec forkRecord
	return rec, true, json.Unmarshal(raw, &rec)
}

func (p *peer) writeFork(ctx context.Context, rec forkRecord) error {
	if err := os.MkdirAll(filepath.Dir(p.forkFile(rec.ID)), 0o700); err != nil {
		return err
	}
	if rec.Commit != "" { // a fork with the conversation keeps its commit at the owner
		if _, err := git(ctx, p.mirrorDir(rec.Repo), "update-ref", forkRef(rec.ID), rec.Commit); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return atomicfile.Write(p.forkFile(rec.ID), raw, 0o600)
}

func (p *peer) dropFork(ctx context.Context, rec forkRecord) {
	_, _ = git(context.WithoutCancel(ctx), p.mirrorDir(rec.Repo), "update-ref", "-d", forkRef(rec.ID))
	_ = os.Remove(p.forkFile(rec.ID))
}

// Fork starts a new Job from a snapshot of the work of another, on the peer
// asked (this one by default). With the same harness the conversation goes too,
// and the owner of the Job makes the fork; with another one the new Job starts
// afresh with a prompt. The Job forked goes on as it was. The fork's id is drawn and recorded before anything is sent, so that
// a fork whose answer was lost is asked for again (`--retry`), never made twice.
func (f *fleet) Fork(ctx context.Context, req cli.ForkRequest) (cli.JobView, error) {
	switch {
	case req.Retry != "" && req.Abort != "":
		return cli.JobView{}, invalid("retry and abort are alternatives")
	case req.Retry != "":
		return f.forkRetry(ctx, req.Retry)
	case req.Abort != "":
		return f.forkAbort(ctx, req.Abort)
	}
	o, err := f.locate(ctx, req.Job)
	if err != nil {
		return cli.JobView{}, err
	}
	from, err := wireHarness(o.view.Harness)
	if err != nil {
		return cli.JobView{}, err
	}
	harness := from
	if req.Harness != "" {
		if harness, err = wireHarness(req.Harness); err != nil {
			return cli.JobView{}, err
		}
	}
	rec := forkRecord{ID: job.NewID(), From: o.view.ID, Repo: o.view.Repo, Harness: harness, Prompt: req.Prompt, Session: harness == from}
	switch {
	case rec.Session && rec.Prompt != "":
		return cli.JobView{}, invalid("a fork with the harness of %s resumes its conversation as it is: once it runs, `cflk send` tells it more (or fork with another --harness and a prompt)", o.view.ID)
	case rec.Prompt == "" && !rec.Session:
		rec.Prompt = forkPrompt
	}
	if rec.Target, err = f.forkTarget(ctx, req.On, harness); err != nil {
		return cli.JobView{}, err
	}
	self, names, err := f.identity(ctx)
	if err != nil {
		return cli.JobView{}, err
	}
	p, err := f.local.open()
	if err != nil {
		return cli.JobView{}, err
	}
	if rec.Session {
		rec.Transfer = job.NewTransferID()
		if rec.Target == "" {
			rec.ToNames = names
		}
		if err := p.writeFork(ctx, rec); err != nil {
			return cli.JobView{}, err
		}
		return f.sendSessionFork(ctx, p, rec, o, self)
	}
	snap, err := f.snapshotOf(ctx, o, self, names)
	if err != nil {
		return cli.JobView{}, err
	}
	rec.Commit = snap.Commit
	err = p.writeFork(ctx, rec)
	_, _ = git(context.WithoutCancel(ctx), p.mirrorDir(rec.Repo), "update-ref", "-d", snap.Ref)
	if err != nil {
		return cli.JobView{}, err
	}
	return f.sendFork(ctx, p, rec)
}

// sendSessionFork asks the owner of the Job forked to make the fork with its
// conversation. The record goes once the fork is made.
func (f *fleet) sendSessionFork(ctx context.Context, p *peer, rec forkRecord, o owner, self string) (cli.JobView, error) {
	retry := fmt.Sprintf("the fork is kept: `cflk fork --retry %s` asks again, `cflk fork --abort %s` undoes it", rec.ID, rec.ID)
	in := server.ForkInput{Job: o.view.ID, Gen: o.view.Gen, Fork: rec.ID, Transfer: rec.Transfer, To: rec.Target}
	if rec.Target == "" {
		in.To, in.ToNames = self, rec.ToNames
	}
	var v cli.JobView
	var err error
	if o.peer == nil {
		if rec.Target == "" {
			in.To = ""
		}
		v, err = f.local.forkSession(ctx, in)
	} else {
		var resp wire.Response
		resp, _, err = f.callWith(ctx, o, wire.Request{Op: wire.OpForkSession, ForkID: in.Fork, Transfer: in.Transfer, To: in.To, ToNames: in.ToNames}, nil)
		if err == nil {
			v = cli.JobView(*resp.Job)
		}
	}
	switch {
	case codeOf(err) == wire.CodeTransferAborted:
		p.dropFork(ctx, rec)
		return cli.JobView{}, err
	case err != nil && v.ID == "":
		return cli.JobView{}, fmt.Errorf("%w (%s)", err, retry)
	}
	p.dropFork(ctx, rec)
	return v, err
}

// forgetSessionFork tells the owner of the Job forked to forget the fork it
// was sending, so that it does not send it after the abort.
func (f *fleet) forgetSessionFork(ctx context.Context, rec forkRecord) error {
	o, err := f.locate(ctx, rec.From)
	if err != nil {
		return err
	}
	if o.peer == nil {
		return f.local.forkAbortHere(ctx, rec.ID, rec.Repo)
	}
	_, _, err = remote.Call(ctx, f.transport, *o.peer, wire.Request{Op: wire.OpForkAbort, Job: rec.ID, Repo: rec.Repo}, nil)
	return err
}

// forkTarget is the discovery name of the peer a fork goes to; empty is this one.
func (f *fleet) forkTarget(ctx context.Context, on, harness string) (string, error) {
	this, err := f.isThis(on)
	if err != nil || on == "" || this {
		return "", err
	}
	res, err := f.discover(ctx)
	if err != nil {
		return "", err
	}
	target, err := f.target(ctx, res, on, harness)
	if err != nil || target == nil {
		return "", err
	}
	return target.Name, nil
}

// sendFork asks the peer of a fork to start it: a run from a commit, which
// answers the Job it has when it was asked already. The record goes once it does.
func (f *fleet) sendFork(ctx context.Context, p *peer, rec forkRecord) (cli.JobView, error) {
	retry := fmt.Sprintf("the fork is kept: `cflk fork --retry %s` asks again, `cflk fork --abort %s` undoes it", rec.ID, rec.ID)
	var v cli.JobView
	var err error
	if rec.Target == "" {
		v, err = f.forkHere(ctx, p, rec)
	} else {
		var target discovery.Peer
		if target, err = f.local.reachable(ctx, rec.Target, nil); err == nil {
			var w wire.JobView
			w, err = remote.Delegate(ctx, f.transport, target, remote.Delegation{
				RepoDir: p.mirrorDir(rec.Repo), Repo: rec.Repo, Commit: rec.Commit, Harness: rec.Harness, CreatedBy: p.name,
				Prompt: rec.Prompt, OrderTimeout: f.orderTimeout, ID: rec.ID, ForkedFrom: rec.From, Retry: "`cflk fork --retry " + rec.ID + "`",
			})
			v = cli.JobView(w)
		}
	}
	if err != nil {
		return cli.JobView{}, fmt.Errorf("%w (%s)", err, retry)
	}
	p.dropFork(ctx, rec)
	return v, nil
}

// forkHere starts the fork on this peer as a run from its mirror, as a peer that
// receives one does: the same id twice is the same Job.
func (f *fleet) forkHere(ctx context.Context, p *peer, rec forkRecord) (cli.JobView, error) {
	ref, err := wire.MirrorRef(rec.ID, 1)
	if err != nil {
		return cli.JobView{}, err
	}
	if _, err := git(ctx, p.mirrorDir(rec.Repo), "update-ref", ref, rec.Commit); err != nil {
		return cli.JobView{}, err
	}
	w, err := peerService{l: f.local}.RunFromMirror(ctx, server.RunInput{
		Job: rec.ID, Harness: rec.Harness, Repo: rec.Repo, Commit: rec.Commit, CreatedBy: p.name, Prompt: rec.Prompt, ForkedFrom: rec.From,
	})
	return cli.JobView(w), err
}

// forkRetry asks again for a fork this peer recorded, or shows the fork with
// that id when it was made.
func (f *fleet) forkRetry(ctx context.Context, id string) (cli.JobView, error) {
	if !job.ValidID(id) {
		return cli.JobView{}, invalid("%q is not a fork id (job-xxxxxxxxxx)", id)
	}
	p, err := f.local.open()
	if err != nil {
		return cli.JobView{}, err
	}
	rec, kept, err := p.readFork(id)
	if err != nil {
		return cli.JobView{}, err
	}
	switch {
	case kept && rec.Session:
		o, err := f.locate(ctx, rec.From)
		if err != nil {
			return cli.JobView{}, err
		}
		self, _, err := f.identity(ctx)
		if err != nil {
			return cli.JobView{}, err
		}
		return f.sendSessionFork(ctx, p, rec, o, self)
	case kept:
		return f.sendFork(ctx, p, rec)
	}
	o, err := f.locate(ctx, id)
	if codeOf(err) == domain.CodeNotFound {
		return cli.JobView{}, domain.NewError(domain.CodeNotFound, fmt.Sprintf("this peer has no fork %s under way and no peer has a Job %s: fork again", id, id), nil)
	}
	if err != nil {
		return cli.JobView{}, err
	}
	if o.view.ForkedFrom == "" {
		return cli.JobView{}, invalid("%s is not a fork", id)
	}
	return o.view, nil
}

// forkAbort undoes a fork: the peer it went to stops and cleans it, made or
// half made, and this peer forgets it. The work of the fork is lost.
func (f *fleet) forkAbort(ctx context.Context, id string) (cli.JobView, error) {
	if !job.ValidID(id) {
		return cli.JobView{}, invalid("%q is not a fork id (job-xxxxxxxxxx)", id)
	}
	p, err := f.local.open()
	if err != nil {
		return cli.JobView{}, err
	}
	rec, kept, err := p.readFork(id)
	if err != nil {
		return cli.JobView{}, err
	}
	if !kept {
		o, err := f.locate(ctx, id)
		if err != nil {
			return cli.JobView{}, err
		}
		if o.view.ForkedFrom == "" {
			return cli.JobView{}, invalid("%s is not a fork", id)
		}
		rec = forkRecord{ID: id, Repo: o.view.Repo}
		if o.peer != nil {
			rec.Target = o.peer.Name
		}
	}
	if kept && rec.Session {
		err = f.forgetSessionFork(ctx, rec)
	}
	if err != nil {
		return cli.JobView{}, err
	}
	if rec.Target == "" {
		err = f.local.forkAbortHere(ctx, id, rec.Repo)
	} else {
		var target discovery.Peer
		if target, err = f.local.reachable(ctx, rec.Target, nil); err == nil {
			_, _, err = remote.Call(ctx, f.transport, target, wire.Request{Op: wire.OpForkAbort, Job: id, Repo: rec.Repo}, nil)
		}
	}
	if err != nil {
		return cli.JobView{}, err
	}
	if kept {
		p.dropFork(ctx, rec)
	}
	return cli.JobView{ID: id, Repo: rec.Repo, Peer: cmpOr(rec.Target, p.name), State: "aborted"}, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// forkAbortHere is the side of the peer a fork went to, or of the one that was
// sending it: a Job that is a fork is stopped and cleaned; with no Job, a
// transfer of it that was prepared is given up, and what the fork pushed to the
// mirror and kept here goes.
func (l *localJobs) forkAbortHere(ctx context.Context, id, repo string) error {
	p, err := l.open()
	if err != nil {
		return err
	}
	if !job.ValidID(id) {
		return invalid("%q is not a Job id", id)
	}
	// A run of the fork that is starting finishes first; stop and clean take
	// the lock themselves, so it is held only where there is no Job.
	release, err := p.store.LockStart(id)
	if err != nil {
		return err
	}
	j, err := p.store.Get(id)
	if err == nil {
		release()
	} else {
		defer release()
	}
	switch {
	case err == nil && j.ForkedFrom == "":
		return invalid("%s is not a fork: it is not undone that way", id)
	case err == nil:
		if j.Repo != repo {
			return domain.NewError(domain.CodeIdempotencyMismatch, fmt.Sprintf("job %s is of another repository", id), nil)
		}
		if _, err := l.Stop(ctx, id); err != nil {
			return err
		}
		if _, err := l.Clean(ctx, id, true); err != nil {
			return err
		}
	case codeOf(mapErr(err)) != domain.CodeNotFound:
		return mapErr(err)
	default:
		p.abandonTransfers(ctx, id)
	}
	_ = os.Remove(p.forkSessionFile(id)) // what this peer kept of a fork it was sending
	_ = os.Remove(p.forkFile(id))
	mirror := p.mirrorDir(repo)
	if _, err := os.Stat(mirror); err != nil {
		return nil //nolint:nilerr // no mirror: the fork left nothing here
	}
	g1, err := wire.MirrorRef(id, 1)
	if err != nil {
		return err
	}
	for _, ref := range []string{g1, forkRef(id)} { // what a fork pushes, and what it keeps on the peer that asked
		if _, err := git(ctx, mirror, "update-ref", "-d", ref); err != nil {
			return err
		}
	}
	return nil
}

// abandonTransfers gives up the transfers of a Job that never came to be here:
// those of a fork prepared and not activated.
func (p *peer) abandonTransfers(ctx context.Context, id string) {
	entries, _ := os.ReadDir(filepath.Join(p.store.Dir(id), "transfers"))
	for _, e := range entries {
		dir := p.store.TransferDir(id, e.Name())
		if rec, found, err := readPrepared(dir); err == nil && found && markAborted(dir) == nil {
			mirror := p.mirrorDir(rec.Repo)
			p.dropTransfer(ctx, server.TransferInput{Job: id, Gen: rec.Gen, Transfer: e.Name()}, mirror)
			_, _ = git(context.WithoutCancel(ctx), mirror, "branch", "-D", "--", "cflk/"+id)
		}
	}
	if len(entries) > 0 {
		_ = os.RemoveAll(p.store.Dir(id)) // the Job never came to be: nothing of it stays
	}
}
