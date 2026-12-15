package main

import (
	"context"
	"fmt"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/remote"
)

// forkPrompt is what the agent of a fork is told when no prompt is given.
const forkPrompt = "Continue the work in this worktree: it is a copy of another agent's work in progress."

// Fork starts a new Job from a snapshot of the work of another, on the peer
// asked (this one by default), with another harness. The Job forked goes on
// as it was. The new Job's id is drawn here, before anything is created, so
// that a fork whose answer was lost is found by it (`--retry`) and not made twice.
func (f *fleet) Fork(ctx context.Context, req cli.ForkRequest) (cli.JobView, error) {
	switch {
	case req.Retry != "":
		return f.forkRetry(ctx, req.Retry)
	case req.Abort != "":
		return f.forkAbort(ctx, req.Abort)
	}
	o, err := f.locate(ctx, req.Job)
	if err != nil {
		return cli.JobView{}, err
	}
	harness, err := wireHarness(req.Harness)
	if err != nil {
		return cli.JobView{}, err
	}
	if from, _ := wireHarness(o.view.Harness); req.Harness == "" || harness == from {
		return cli.JobView{}, invalid("a fork with the harness of %s would carry its conversation, which this version does not do yet: name another one with --harness", o.view.ID)
	}
	prompt := req.Prompt
	if prompt == "" {
		prompt = forkPrompt
	}
	self, names, err := f.identity(ctx)
	if err != nil {
		return cli.JobView{}, err
	}
	p, err := f.local.open()
	if err != nil {
		return cli.JobView{}, err
	}
	snap, err := f.snapshotOf(ctx, o, self, names)
	if err != nil {
		return cli.JobView{}, err
	}
	mirror := p.mirrorDir(o.view.Repo)
	defer func() { _, _ = git(context.WithoutCancel(ctx), mirror, "update-ref", "-d", snap.Ref) }()

	id := job.NewID()
	this, err := f.isThis(req.On)
	if err != nil {
		return cli.JobView{}, err
	}
	if req.On == "" || this {
		return f.forkHere(ctx, p, mirror, o.view.Repo, harness, snap.Commit, prompt, id, o.view.ID)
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
		return f.forkHere(ctx, p, mirror, o.view.Repo, harness, snap.Commit, prompt, id, o.view.ID)
	}
	createdBy, err := f.selfName()
	if err != nil {
		return cli.JobView{}, err
	}
	v, err := remote.Delegate(ctx, f.transport, *target, remote.Delegation{
		RepoDir: mirror, Repo: o.view.Repo, Commit: snap.Commit, Harness: harness, CreatedBy: createdBy, Prompt: prompt,
		OrderTimeout: f.orderTimeout, ID: id, ForkedFrom: o.view.ID,
		Retry: fmt.Sprintf("cflk fork --retry %s (it finds the fork if it was made; if not, fork again)", id),
	})
	return cli.JobView(v), err
}

// forkHere starts the fork on this peer, from the snapshot in its mirror.
func (f *fleet) forkHere(ctx context.Context, p *peer, mirror, repo, harness, commit, prompt, id, from string) (cli.JobView, error) {
	if err := p.tmux.Check(ctx); err != nil {
		return cli.JobView{}, err
	}
	if err := refuseWithoutLogin(harness); err != nil {
		return cli.JobView{}, err
	}
	return p.start(ctx, startSpec{
		repoDir: mirror, repo: repo, harness: harnessIDs[harness], commit: commit, prompt: prompt,
		createdBy: p.name, id: id, forkedFrom: from,
	})
}

// forkRetry is the fork with this id, wherever it is: a fork whose answer was
// lost is found, not made again.
func (f *fleet) forkRetry(ctx context.Context, id string) (cli.JobView, error) {
	o, err := f.locate(ctx, id)
	if codeOf(err) == domain.CodeNotFound {
		return cli.JobView{}, domain.NewError(domain.CodeNotFound, fmt.Sprintf("no peer has the fork %s: it was not made, fork again", id), nil)
	}
	if err != nil {
		return cli.JobView{}, err
	}
	if o.view.ForkedFrom == "" {
		return cli.JobView{}, invalid("%s is not a fork", id)
	}
	return o.view, nil
}

// forkAbort undoes a fork: its agent is stopped and the Job cleaned, on its peer.
func (f *fleet) forkAbort(ctx context.Context, id string) (cli.JobView, error) {
	v, err := f.forkRetry(ctx, id)
	if err != nil {
		return cli.JobView{}, err
	}
	if v.State != string(job.Stopped) && v.State != string(job.Done) {
		if v, err = f.Stop(ctx, id); err != nil {
			return cli.JobView{}, err
		}
	}
	return f.Clean(ctx, v.ID, true)
}
