package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
	Owner     string   `json:"owner,omitempty"` // the peer that captures it; empty is this one
	Gen       int      `json:"gen,omitempty"`   // the generation of From it was asked of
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
		rec.Transfer, rec.Gen = job.NewTransferID(), o.view.Gen
		if o.peer != nil {
			rec.Owner = o.peer.Name
		}
		if rec.Target == "" {
			rec.ToNames = names
		}
		if err := p.writeFork(ctx, rec); err != nil {
			return cli.JobView{}, err
		}
		return f.sendSessionFork(ctx, p, rec, self)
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

// sendSessionFork asks the peer that owned the Job forked when the fork was
// asked for to make it with its conversation; asked again, it sends what it
// captured then. The record goes once the fork is made.
func (f *fleet) sendSessionFork(ctx context.Context, p *peer, rec forkRecord, self string) (cli.JobView, error) {
	retry := fmt.Sprintf("the fork is kept: `cflk fork --retry %s` asks again, `cflk fork --abort %s` undoes it", rec.ID, rec.ID)
	in := server.ForkInput{Job: rec.From, Gen: rec.Gen, Fork: rec.ID, Transfer: rec.Transfer, To: rec.Target}
	var v cli.JobView
	var err error
	if rec.Owner == "" {
		v, err = f.local.forkSession(ctx, in)
	} else {
		if rec.Target == "" {
			in.To, in.ToNames = self, rec.ToNames
		}
		var owner discovery.Peer
		if owner, err = f.local.reachable(ctx, rec.Owner, nil); err == nil {
			ctx, cancel := context.WithTimeout(ctx, f.timeoutOf(wire.OpForkSession))
			defer cancel()
			var resp wire.Response
			resp, _, err = remote.Call(ctx, f.transport, owner, wire.Request{
				Op: wire.OpForkSession, Job: in.Job, Gen: in.Gen, ForkID: in.Fork, Transfer: in.Transfer, To: in.To, ToNames: in.ToNames,
			}, nil)
			if err == nil {
				v = cli.JobView(*resp.Job)
			}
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

// forgetSessionFork tells the peer that captures a fork with the conversation
// to forget it, so that it does not send it after the abort.
func (f *fleet) forgetSessionFork(ctx context.Context, rec forkRecord) error {
	if rec.Owner == "" {
		return f.local.forkAbortHere(ctx, rec.ID, rec.Repo)
	}
	owner, err := f.local.reachable(ctx, rec.Owner, nil)
	if err != nil {
		return err
	}
	_, _, err = remote.Call(ctx, f.transport, owner, wire.Request{Op: wire.OpForkAbort, Job: rec.ID, Repo: rec.Repo}, nil)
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
				Prompt: rec.Prompt, OrderTimeout: f.orderTimeout, RunTimeout: runTimeout, ID: rec.ID, ForkedFrom: rec.From, Retry: "`cflk fork --retry " + rec.ID + "`",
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
		// The fork may be made already, its answer lost: then it is the answer.
		switch o, err := f.locate(ctx, id); {
		case err == nil && o.view.ForkedFrom == rec.From:
			p.dropFork(ctx, rec)
			return o.view, nil
		case err != nil && codeOf(err) != domain.CodeNotFound:
			return cli.JobView{}, err
		}
		self, _, err := f.identity(ctx)
		if err != nil {
			return cli.JobView{}, err
		}
		return f.sendSessionFork(ctx, p, rec, self)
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

// forkAbortHere is the side of a peer a fork went to, or of the one that was
// sending it: the fork is marked undone here, so that what still comes of it is
// refused; a Job that is a fork is stopped and cleaned, with its conversation;
// with no Job, what a transfer of it left goes (worktree, branch, conversation),
// and what the fork pushed to the mirror and kept here.
func (l *localJobs) forkAbortHere(ctx context.Context, id, repo string) error {
	p, err := l.open()
	if err != nil {
		return err
	}
	if !job.ValidID(id) {
		return invalid("%q is not a Job id", id)
	}
	// A run or a transfer of the fork that is starting finishes first; stop and
	// clean take the lock themselves, so it is held only where there is no Job.
	release, err := p.store.LockStart(id)
	if err != nil {
		return err
	}
	j, err := p.store.Get(id)
	switch {
	case err == nil && j.ForkedFrom == "":
		release()
		return invalid("%s is not a fork: it is not undone that way", id)
	case err == nil && j.Repo != repo:
		release()
		return domain.NewError(domain.CodeIdempotencyMismatch, fmt.Sprintf("job %s is of another repository", id), nil)
	case err != nil && codeOf(mapErr(err)) != domain.CodeNotFound:
		release()
		return mapErr(err)
	}
	if err := os.MkdirAll(filepath.Dir(p.forkAbortedFile(id)), 0o700); err != nil {
		release()
		return err
	}
	if err := atomicfile.Write(p.forkAbortedFile(id), nil, 0o600); err != nil {
		release()
		return err
	}
	if j.ID != "" {
		release()
		if _, err := l.Stop(ctx, id); err != nil {
			return err
		}
		p.dropConversation(ctx, j)
		if _, err := l.Clean(ctx, id, true); err != nil {
			return err
		}
	} else {
		defer release()
		p.abandonFork(ctx, id, repo)
	}
	_ = os.Remove(p.forkSessionFile(id)) // what this peer kept of a fork it was sending, or asked for
	_ = os.Remove(p.forkSentFile(id))    // the record of who asked is theirs to drop, once every side is done
	mirror := p.mirrorDir(repo)
	if _, err := os.Stat(mirror); err != nil {
		return nil //nolint:nilerr // no mirror: the fork left nothing here
	}
	g1, err := wire.MirrorRef(id, 1)
	if err != nil {
		return err
	}
	for _, ref := range []string{g1, forkRef(id)} { // what a fork pushes, and what it keeps on the peer that sends it
		if _, err := git(ctx, mirror, "update-ref", "-d", ref); err != nil {
			return err
		}
	}
	return nil
}

// abandonFork undoes what transfers of a fork that never came to be a Job here
// left: their conversation, its worktree and branch, and its directory. A
// transfer that is not of a fork (a move under way) is left alone, and then so
// is the directory.
func (p *peer) abandonFork(ctx context.Context, id, repo string) {
	bg := context.WithoutCancel(ctx)
	entries, _ := os.ReadDir(filepath.Join(p.store.Dir(id), "transfers"))
	for _, e := range entries {
		dir := p.store.TransferDir(id, e.Name())
		if !isForkTransfer(dir) {
			return // a move under way, even of a Job that is a fork: not this abort's
		}
		_ = markAborted(dir)
		if raw, err := os.ReadFile(filepath.Join(dir, importedFile)); err == nil { //nolint:gosec // a record of this peer
			dropTranscript(string(raw))
		}
	}
	mirror := p.mirrorDir(repo)
	if _, err := os.Stat(mirror); err == nil {
		p.dropWorktree(bg, mirror, p.store.WorktreeDir(id, 1))
		_, _ = git(bg, mirror, "branch", "-D", "--", "cflk/"+id)
	}
	_ = os.RemoveAll(p.store.Dir(id)) // the tombstone of the fork outlives it
}

// isForkTransfer says whether the transfer in dir makes a fork: marked so from
// its start, or recorded as the first generation of a Job forked from another.
func isForkTransfer(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, forkMark)); err == nil {
		return true
	}
	rec, found, err := readPrepared(dir)
	return err == nil && found && rec.Gen == 1 && rec.ForkedFrom != ""
}

// dropConversation removes the session of a Job from the home of its harness.
func (p *peer) dropConversation(ctx context.Context, j job.Job) {
	if j.SessionID == "" {
		return
	}
	if ref, err := p.sessions.Find(ctx, j.SessionID, j.Harness); err == nil {
		dropTranscript(ref.Transcript)
	}
}

// dropTranscript removes a transcript and the directory of the files that
// belong to it (Claude Code keeps its subagents in <id>/ next to <id>.jsonl).
func dropTranscript(path string) {
	if path == "" || filepath.Ext(path) != ".jsonl" {
		return
	}
	_ = os.RemoveAll(strings.TrimSuffix(path, ".jsonl")) //nolint:gosec // a transcript the harness located, or this peer imported
	_ = os.Remove(path)                                  //nolint:gosec // idem
}
