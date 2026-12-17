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

// What a peer keeps of a fork with the conversation it sends, apart from the
// record of the peer that asked for it (which may be the same one).
func (p *peer) forkSessionFile(id string) string {
	return filepath.Join(p.root, "forks", id+".session")
}

func (p *peer) forkSentFile(id string) string { return filepath.Join(p.root, "forks", id+".sent.json") }

// forkAbortedFile is the tombstone of a fork undone on this peer: what it
// would still receive of it is refused.
func (p *peer) forkAbortedFile(id string) string {
	return filepath.Join(p.root, "forks", id+".aborted")
}

func (p *peer) forkAborted(id string) bool {
	_, err := os.Stat(p.forkAbortedFile(id))
	return err == nil
}

func (p *peer) readSent(id string) (forkRecord, bool, error) {
	raw, err := os.ReadFile(p.forkSentFile(id)) //nolint:gosec // a record of this peer, by a valid Job id
	if errors.Is(err, os.ErrNotExist) {
		return forkRecord{}, false, nil
	}
	if err != nil {
		return forkRecord{}, false, err
	}
	var rec forkRecord
	return rec, true, json.Unmarshal(raw, &rec)
}

// forkSession is the owner's side of a fork with the conversation: it captures
// the work and exports the session once, keeps both until the fork is made (a
// repeated order with the same fork and transfer sends the same ones), and hands
// them to the peer the fork goes to as the transfer of a new Job, generation 1,
// as a move does. The Job forked goes on as it was.
func (l *localJobs) forkSession(ctx context.Context, in server.ForkInput) (cli.JobView, error) {
	p, err := l.open()
	if err != nil {
		return cli.JobView{}, err
	}
	if !job.ValidID(in.Job) || !job.ValidID(in.Fork) || !job.ValidTransferID(in.Transfer) {
		return cli.JobView{}, invalid("a fork needs the ids of its Job, of the fork and of the transfer")
	}
	var to *discovery.Peer // nil is this peer
	if in.To != "" && !strings.EqualFold(in.To, p.name) {
		t, err := l.reachable(ctx, in.To, in.ToNames)
		if err != nil {
			return cli.JobView{}, err
		}
		if !strings.EqualFold(t.Name, p.name) {
			to = &t
		}
	}
	rec, archive, err := p.forkSent(ctx, l, in)
	if err != nil {
		return cli.JobView{}, err
	}
	v, err := l.handFork(ctx, p, rec, archive, to)
	switch {
	case codeOf(err) == wire.CodeTransferAborted:
		p.forgetFork(ctx, rec)
		return cli.JobView{}, domain.NewError(wire.CodeTransferAborted, fmt.Sprintf("the fork %s of job %s was not made: %s", rec.ID, rec.From, cleanMessage(err)), nil)
	case v.ID != "": // made, if perhaps not started
		p.forgetFork(ctx, rec)
	}
	return v, err
}

// forkSent is what this peer keeps of a fork it sends: the record of an order
// it was given before with the same ids, or a new capture of the Job.
func (p *peer) forkSent(ctx context.Context, l *localJobs, in server.ForkInput) (forkRecord, []byte, error) {
	if p.forkAborted(in.Fork) {
		return forkRecord{}, nil, transferAborted(in.Fork, "the fork was undone")
	}
	if rec, kept, err := p.readSent(in.Fork); err != nil {
		return forkRecord{}, nil, err
	} else if kept {
		if rec.From != in.Job || rec.Transfer != in.Transfer {
			return forkRecord{}, nil, domain.NewError(domain.CodeIdempotencyMismatch, fmt.Sprintf("this peer sends another fork with the id %s", in.Fork), nil)
		}
		archive, err := os.ReadFile(p.forkSessionFile(in.Fork))
		return rec, archive, err
	}
	release, err := p.store.LockStart(in.Job) // as eval: a move or a finish waits
	if err != nil {
		return forkRecord{}, nil, err
	}
	defer release()
	var rec forkRecord
	var archive []byte
	var repoDir string
	err = p.store.WithLock(in.Job, func(j *job.Job) error {
		if err := j.ExpectGen(in.Gen); err != nil {
			return err
		}
		switch j.State {
		case job.Moving, job.Finishing, job.Stopping, job.Moved:
			return domain.NewError(domain.CodeInvalidTransition, fmt.Sprintf("job %s is %s: it cannot be forked now", j.ID, j.State), nil)
		}
		harness, err := wireHarness(j.Harness)
		if err != nil {
			return err
		}
		exp, err := p.sessions.ExportLive(ctx, j.SessionID, j.Harness)
		if err != nil {
			return fmt.Errorf("exporting the conversation of job %s: %w: a fork with another harness (--harness) does not need it", j.ID, err)
		}
		archive = exp.Archive
		commit, err := p.capture(ctx, *j)
		if err != nil {
			return err
		}
		if repoDir, err = git(ctx, p.store.WorktreeDir(j.ID, j.Gen), "rev-parse", "--path-format=absolute", "--git-common-dir"); err != nil {
			return err
		}
		rec = forkRecord{
			ID: in.Fork, From: j.ID, Repo: j.Repo, Commit: commit, Harness: harness,
			Transfer: in.Transfer, Session: true, CreatedAt: job.Now(),
		}
		return nil
	})
	if err != nil {
		return forkRecord{}, nil, mapErr(err)
	}
	if err := p.putSnapshot(ctx, l, repoDir, rec.Repo, rec.Commit, forkRef(rec.ID), nil); err != nil {
		return forkRecord{}, nil, err
	}
	if err := os.MkdirAll(filepath.Dir(p.forkSessionFile(rec.ID)), 0o700); err != nil {
		return forkRecord{}, nil, err
	}
	if err := atomicfile.Write(p.forkSessionFile(rec.ID), archive, 0o600); err != nil {
		return forkRecord{}, nil, err
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return forkRecord{}, nil, err
	}
	return rec, archive, atomicfile.Write(p.forkSentFile(rec.ID), raw, 0o600)
}

// handFork prepares and activates the fork on the peer it goes to, this one
// when to is nil, with what a move sends.
func (l *localJobs) handFork(ctx context.Context, p *peer, rec forkRecord, archive []byte, to *discovery.Peer) (cli.JobView, error) {
	ref, err := wire.MirrorRef(rec.ID, 1)
	if err != nil {
		return cli.JobView{}, err
	}
	prep := wire.Request{
		Op: wire.OpPrepare, Job: rec.ID, Gen: 1, Transfer: rec.Transfer, Harness: rec.Harness, Repo: rec.Repo, Commit: rec.Commit,
		CreatedBy: p.name, Base: rec.Commit, CreatedAt: rec.CreatedAt, ForkedFrom: rec.From,
	}
	act := wire.Request{Op: wire.OpActivate, Job: rec.ID, Gen: 1, Transfer: rec.Transfer}
	var w wire.JobView
	if to == nil {
		if _, err := git(ctx, p.mirrorDir(rec.Repo), "update-ref", ref, rec.Commit); err != nil {
			return cli.JobView{}, err
		}
		here := peerService{l: l}
		if _, err := here.Prepare(ctx, server.PrepareInput{
			Job: prep.Job, Gen: 1, Transfer: prep.Transfer, Harness: prep.Harness, Repo: prep.Repo, Commit: prep.Commit,
			CreatedBy: prep.CreatedBy, Base: prep.Base, CreatedAt: prep.CreatedAt, ForkedFrom: prep.ForkedFrom,
		}, archive); err != nil {
			return cli.JobView{}, err
		}
		if w, err = here.Activate(ctx, server.TransferInput{Job: rec.ID, Gen: 1, Transfer: rec.Transfer}); err != nil {
			return cli.JobView{}, err
		}
	} else {
		if err := remote.PushCode(ctx, l.net.transport, *to, remote.PushSpec{
			RepoDir: p.mirrorDir(rec.Repo), Repo: rec.Repo, Commit: rec.Commit, Ref: ref, Force: true,
		}); err != nil {
			return cli.JobView{}, err
		}
		if _, _, err := l.order(ctx, *to, prepareTimeout, prep, archive); err != nil {
			return cli.JobView{}, err
		}
		resp, _, err := l.order(ctx, *to, activateTimeout, act, nil)
		if err != nil {
			return cli.JobView{}, err
		}
		w = *resp.Job
	}
	v := cli.JobView(w)
	if v.Problem != "" {
		return v, domain.NewError(domain.CodeInternal, fmt.Sprintf(
			"the fork %s is on %s, but its agent did not start and it is stopped: `cflk resume %s` starts it (%s)", v.ID, v.Peer, v.ID, v.Problem), nil)
	}
	return v, nil
}

// forgetFork drops what this peer kept of a fork it sent.
func (p *peer) forgetFork(ctx context.Context, rec forkRecord) {
	_, _ = git(context.WithoutCancel(ctx), p.mirrorDir(rec.Repo), "update-ref", "-d", forkRef(rec.ID))
	_ = os.Remove(p.forkSessionFile(rec.ID))
	_ = os.Remove(p.forkSentFile(rec.ID))
}
