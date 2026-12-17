package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/config"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/remote"
	"github.com/Autarquico/codeflock/internal/peer/server"
	"github.com/Autarquico/codeflock/internal/peer/wire"
	"github.com/Autarquico/codeflock/internal/worker/gitops"
)

// snapshot is the owner's side: capture the worktree of a Job, without stopping
// it or moving its branch, and put the commit in the mirror of the peer that
// asked (this one's when To is empty or this peer). The state and the
// generation are checked, and the capture made, under the Job's lock, so that
// no movement or finish takes the worktree away meanwhile; the commit is then
// kept under its ref in the Job's repository and pushed after the lock is
// released, so that a slow peer holds no stop, move or finish of the Job.
func (l *localJobs) snapshot(ctx context.Context, in server.SnapshotInput) (wire.Snapshot, error) {
	p, err := l.open()
	if err != nil {
		return wire.Snapshot{}, err
	}
	var to *discovery.Peer // resolved before anything is captured
	if in.To != "" && !strings.EqualFold(in.To, p.name) {
		t, err := l.reachable(ctx, in.To, in.ToNames)
		if err != nil {
			return wire.Snapshot{}, err
		}
		to = &t
	}
	var out wire.Snapshot
	var repoDir, repo string
	err = p.store.WithLock(in.Job, func(j *job.Job) error {
		if err := j.ExpectGen(in.Gen); err != nil {
			return err
		}
		switch j.State {
		case job.Moving, job.Finishing, job.Stopping, job.Moved:
			return domain.NewError(domain.CodeInvalidTransition, fmt.Sprintf("job %s is %s: its work cannot be captured now", j.ID, j.State), nil)
		}
		commit, err := p.capture(ctx, *j)
		if err != nil {
			return err
		}
		ref, err := wire.SnapshotRef(j.ID, job.NewTransferID())
		if err != nil {
			return err
		}
		wt := p.store.WorktreeDir(j.ID, j.Gen)
		if repoDir, err = git(ctx, wt, "rev-parse", "--path-format=absolute", "--git-common-dir"); err != nil {
			return err
		}
		if _, err := git(ctx, wt, "update-ref", ref, commit); err != nil {
			return err
		}
		repo = j.Repo
		out = wire.Snapshot{Commit: commit, Ref: ref, Base: baseOf(*j), ApproxBase: j.BaseCommit == ""}
		return nil
	})
	if err != nil {
		return wire.Snapshot{}, mapErr(err)
	}
	// The temporary ref goes once the commit is delivered, unless the Job's
	// repository is the mirror it is delivered to: then it is that ref.
	delivered := to == nil && samePath(repoDir, p.mirrorDir(repo))
	if err := p.putSnapshot(ctx, l, repoDir, repo, out.Commit, out.Ref, to); err != nil {
		_, _ = git(context.WithoutCancel(ctx), repoDir, "update-ref", "-d", out.Ref)
		return wire.Snapshot{}, err
	}
	if !delivered {
		_, _ = git(context.WithoutCancel(ctx), repoDir, "update-ref", "-d", out.Ref)
	}
	return out, nil
}

// capture commits what the worktree has, as move seals it, and nothing points
// at the commit: the caller puts it under a ref. A worktree whose HEAD moved
// while it was read (the agent committed) is read again once.
func (p *peer) capture(ctx context.Context, j job.Job) (string, error) {
	wt := p.store.WorktreeDir(j.ID, j.Gen)
	if err := cleanSubmodules(ctx, wt); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(p.root, "worker"), 0o700); err != nil {
		return "", err
	}
	g, err := gitops.New(ctx, gitops.Options{Paths: config.Paths{DataDir: p.root}, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		return "", err
	}
	for range 2 {
		head, err := g.Head(ctx, wt)
		if err != nil {
			return "", err
		}
		sealed, err := g.Snapshot(ctx, wt, gitops.SnapshotIntent{Project: j.ID, ParentOID: head, At: time.Now(), Exclude: config.DefaultCheckpointExclude()}, gitops.Forbidden{})
		if err != nil {
			return "", err
		}
		capturing(wt)
		after, err := g.Head(ctx, wt)
		if err != nil {
			return "", err
		}
		if after == head {
			return sealed.Commit, nil
		}
	}
	return "", domain.NewError(domain.CodeInProgress, fmt.Sprintf("job %s committed while its work was captured: try again", j.ID), nil)
}

// capturing runs between the capture of a worktree and the second look at its
// HEAD: where a test commits as the agent would.
var capturing = func(string) {}

// putSnapshot puts the commit under ref in the mirror of the peer that asked.
func (p *peer) putSnapshot(ctx context.Context, l *localJobs, repoDir, repo, commit, ref string, to *discovery.Peer) error {
	if to != nil {
		return remote.PushCode(ctx, l.net.transport, *to, remote.PushSpec{RepoDir: repoDir, Repo: repo, Commit: commit, Ref: ref})
	}
	mirror, err := p.ensureMirror(ctx, repo)
	if err != nil {
		return err
	}
	_, err = git(ctx, repoDir, "-c", "core.hooksPath=/dev/null", "push", "--quiet", "--no-verify", "--", mirror, commit+":"+ref)
	return err
}

// snapshotOf asks the owner of a Job for a snapshot into the mirror of this peer.
func (f *fleet) snapshotOf(ctx context.Context, o owner, self string, names []string) (wire.Snapshot, error) {
	if o.peer == nil {
		return f.local.snapshot(ctx, server.SnapshotInput{Job: o.view.ID, Gen: o.view.Gen})
	}
	resp, _, err := f.callWith(ctx, o, wire.Request{Op: wire.OpSnapshot, To: self, ToNames: names}, nil)
	if err != nil {
		return wire.Snapshot{}, err
	}
	return *resp.Snapshot, nil
}

// Diff compares the work of a Job with where it started, or of two Jobs of the
// same repository with each other, in the mirror of this peer: the user's
// checkout is not touched, and the snapshot refs go once it is done.
func (f *fleet) Diff(ctx context.Context, req cli.DiffRequest) (cli.DiffResult, error) {
	ids := []string{req.A}
	if req.B != "" {
		ids = append(ids, req.B)
	}
	self, names, err := f.identity(ctx)
	if err != nil {
		return cli.DiffResult{}, err
	}
	p, err := f.local.open()
	if err != nil {
		return cli.DiffResult{}, err
	}
	var out cli.DiffResult
	var snaps []wire.Snapshot
	var mirror string
	defer func() {
		for _, s := range snaps {
			_, _ = git(context.WithoutCancel(ctx), mirror, "update-ref", "-d", s.Ref)
		}
	}()
	for _, id := range ids {
		o, err := f.locate(ctx, id)
		if err != nil {
			return cli.DiffResult{}, err
		}
		if len(out.Jobs) > 0 && o.view.Repo != out.Jobs[0].Repo {
			return cli.DiffResult{}, invalid("job %s is of %s and job %s of %s: a diff is between Jobs of one repository", out.Jobs[0].ID, out.Jobs[0].Repo, o.view.ID, o.view.Repo)
		}
		s, err := f.snapshotOf(ctx, o, self, names)
		if err != nil {
			return cli.DiffResult{}, err
		}
		snaps, mirror = append(snaps, s), p.mirrorDir(o.view.Repo)
		out.Jobs = append(out.Jobs, o.view)
	}
	from, to := snaps[0].Base, snaps[0].Commit
	if len(snaps) == 2 {
		from, to = snaps[0].Commit, snaps[1].Commit
	}
	format := "--stat"
	if req.Patch {
		format = "--patch"
	}
	if out.Diff, err = git(ctx, mirror, "diff", format, "--end-of-options", from, to); err != nil {
		return cli.DiffResult{}, err
	}
	out.From, out.To = from, to
	out.ApproxBase = len(snaps) == 1 && snaps[0].ApproxBase
	return out, nil
}

func samePath(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}
