package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Autarquico/codeflock/internal/adapters/harness"
	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/stats"
	"github.com/Autarquico/codeflock/internal/peer/wire"
)

// Clean deletes what a Job that is over left on this peer: its worktrees, the
// trust entries that were written for them, and the refs of its generations, in
// the repositories of the worktrees and in the mirror. A Job that moved keeps its
// record, the pointer to where it went; a Job that is done, stopped, failed or lost
// is forgotten whole (a failed or lost one only once its agent is verified gone).
// Branches in the user's repository stay: they are the user's.
//
// A Job is stopped for a moment while it starts (created, not yet launched),
// arrives from a move, or leaves on one (its agent ended, the transfer not yet
// reserved). The start lock, which those hold, keeps a clean out of them; a
// stopped Job that was never launched is a start in progress or one that died,
// and goes only with force.
func (l *localJobs) Clean(ctx context.Context, id string, force bool) (cli.JobView, error) {
	p, err := l.open()
	if err != nil {
		return cli.JobView{}, err
	}
	if !job.ValidID(id) {
		return cli.JobView{}, invalid("%q is not a Job id (job-xxxxxxxxxx)", id)
	}
	release, err := p.store.LockStart(id)
	if err != nil {
		return cli.JobView{}, err
	}
	defer release()
	var out job.Job
	err = p.store.WithLock(id, func(j *job.Job) error {
		out = *j
		if err := p.refuseDuringEval(j.ID, "clean"); err != nil {
			return err
		}
		if !cleanable(j.State) {
			return domain.NewError(domain.CodeInvalidTransition, fmt.Sprintf("job %s is %s: only a Job that moved, is done, is stopped, failed or lost can be cleaned", j.ID, j.State), nil)
		}
		if err := p.refuseIfAlive(ctx, *j); err != nil {
			return err
		}
		if j.State == job.Stopped && j.Launch == nil && !force {
			return domain.NewError(domain.CodeInvalidTransition, fmt.Sprintf("job %s was never launched: it may be starting right now; --force cleans it if that start died", j.ID), nil)
		}
		if !force {
			if err := p.unretrieved(ctx, *j); err != nil {
				return err
			}
		}
		if j.State != job.Moved {
			if err := remember(p.store, *j); err != nil {
				return err
			}
		}
		if err := p.removeWork(ctx, *j); err != nil {
			return err
		}
		if err := p.removeEvals(ctx, j.ID); err != nil {
			return err
		}
		if j.State != job.Moved {
			return os.RemoveAll(p.store.Dir(j.ID))
		}
		return nil
	})
	if err == nil && out.State != job.Moved {
		p.store.RemoveStart(id) // the Job is gone; a moved Job's record stays
	}
	return view(out, ""), mapErr(err)
}

var _ cli.OrphanCleaner = (*fleet)(nil)

// CleanOrphans sweeps this peer only, as Clean does.
func (f *fleet) CleanOrphans(ctx context.Context) (int, error) { return f.local.CleanOrphans(ctx) }

// CleanOrphans deletes the start locks left without a Job.
func (l *localJobs) CleanOrphans(context.Context) (int, error) {
	p, err := l.open()
	if err != nil {
		return 0, err
	}
	n, err := p.store.RemoveOrphanStarts()
	return n, mapErr(err)
}

// cleanable says which states leave nothing running: a moved Job's agent is on
// the destination, and the rest ended or were stopped.
func cleanable(s job.State) bool {
	switch s {
	case job.Moved, job.Done, job.Stopped, job.Failed, job.Lost:
		return true
	}
	return false
}

// refuseIfAlive keeps a clean from deleting the worktree under an agent that
// runs: a failed or lost Job is recorded from what was seen once, and the
// session or group of its launch is looked at again before anything is removed.
func (p *peer) refuseIfAlive(ctx context.Context, j job.Job) error {
	if j.State != job.Failed && j.State != job.Lost {
		return nil
	}
	f, err := p.runner.Observe(ctx, j)
	if err != nil {
		return fmt.Errorf("checking that the agent of job %s is gone: %w", j.ID, err)
	}
	if f.SessionAlive || !f.GroupEmpty {
		return domain.NewError(domain.CodeInvalidTransition, fmt.Sprintf("job %s is %s but its agent still runs: `cflk stop %s` ends it, then clean it", j.ID, j.State, j.ID), nil)
	}
	return nil
}

// remember writes the summary of a Job that is about to be forgotten whole to
// history.jsonl, and it is on disk when this returns: with it failing nothing is deleted.
// A clean that fails afterwards and is repeated writes another line; readers keep the last.
func remember(store *job.Store, j job.Job) error {
	summary := stats.Summarize(store, j)
	now := time.Now().UTC()
	summary.CleanedAt = &now
	if err := stats.OpenHistory(store.Root()).Append(summary); err != nil {
		return fmt.Errorf("job %s was not cleaned: its summary cannot be written to the history: %w", j.ID, err)
	}
	return nil
}

// unretrieved refuses a clean that would delete work nothing else holds. It looks
// at every worktree this peer keeps for the Job, one per generation it held. The
// rules, without --force:
//   - a worktree has nothing (file, untracked file or staged change) beyond what
//     was sealed when the Job left it (a Job that ended by itself sealed nothing:
//     any change at all counts), and
//   - any Job but a moved one has every commit of its work in a branch, tag
//     or remote-tracking ref that the clean leaves (the mirror's own cflk/<id>
//     does not count), or in the commit the Job started from.
//
// A moved Job's work is the destination's, and a finished Job's was fetched by the
// peer that finished it, so they need only the first rule.
func (p *peer) unretrieved(ctx context.Context, j job.Job) error {
	for gen := 0; gen <= j.Gen; gen++ {
		wt := p.store.WorktreeDir(j.ID, gen)
		if _, err := os.Stat(wt); errors.Is(err, os.ErrNotExist) {
			continue
		}
		sealed := ""
		switch {
		case gen == j.Gen && j.Finish != nil:
			sealed = j.Finish.Commit
		case gen < j.Gen || j.State == job.Moved:
			if ref, err := wire.MirrorRef(j.ID, gen+1); err == nil {
				sealed, _ = git(ctx, wt, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
			}
		}
		if err := changedSince(ctx, wt, sealed); err != nil {
			return refuseClean(j, wt, err)
		}
		if gen == j.Gen && j.State != job.Moved && j.Finish == nil {
			if err := p.unpublished(ctx, j, wt); err != nil {
				return refuseClean(j, wt, err)
			}
		}
	}
	return nil
}

func refuseClean(j job.Job, wt string, err error) error {
	var lost *lostWork
	if !errors.As(err, &lost) {
		return fmt.Errorf("checking %s before cleaning job %s: %w", wt, j.ID, err)
	}
	return domain.NewError(domain.CodeInvalidTransition, fmt.Sprintf(
		"job %s: %s %s that nothing else has: copy it out, or `cflk clean --force %s` to delete it", j.ID, wt, lost.what, j.ID), nil)
}

// lostWork is what a clean would delete and nobody else holds.
type lostWork struct{ what string }

func (l *lostWork) Error() string { return l.what }

// changedSince reports a worktree whose files, or staged changes, differ from the
// commit sealed (or, with none, from HEAD), untracked files included and ignored
// ones not.
func changedSince(ctx context.Context, wt, sealed string) error {
	out, err := git(ctx, wt, "status", "--porcelain=v2", "--untracked-files=all")
	if err != nil {
		return err
	}
	if out == "" {
		return nil
	}
	if sealed == "" {
		return &lostWork{"has uncommitted changes"}
	}
	dir, err := os.MkdirTemp("", "cflk-clean-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // a scratch index
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index")}
	for _, args := range [][]string{{"read-tree", sealed}, {"add", "-A"}} {
		if _, err := gitEnv(ctx, wt, env, args...); err != nil {
			return err
		}
	}
	diff, err := gitEnv(ctx, wt, env, "diff-index", "--cached", "--name-only", sealed)
	if err != nil {
		return err
	}
	if diff != "" {
		return &lostWork{"has changes made after the work was sealed"}
	}
	return stagedAfter(ctx, wt, sealed)
}

// stagedAfter reports a path staged in the real index whose staged content is not
// the sealed one: the files may look sealed while the index holds the only copy.
func stagedAfter(ctx context.Context, wt, sealed string) error {
	staged, err := git(ctx, wt, "diff", "--cached", "--name-only", "-z", "HEAD")
	if err != nil || staged == "" {
		return err
	}
	args := append([]string{"diff", "--cached", "--name-only", sealed, "--"}, strings.Split(strings.TrimRight(staged, "\x00"), "\x00")...)
	diff, err := gitEnv(ctx, wt, []string{"GIT_LITERAL_PATHSPECS=1"}, args...)
	if err != nil {
		return err
	}
	if diff != "" {
		return &lostWork{"has staged changes made after the work was sealed"}
	}
	return nil
}

// unpublished reports commits of the Job that no surviving ref holds.
func (p *peer) unpublished(ctx context.Context, j job.Job, wt string) error {
	args := []string{"rev-list", "-n", "1", "HEAD", "--not"}
	if common, err := commonDir(ctx, wt); err == nil {
		if mirror, err := filepath.EvalSymlinks(p.mirrorDir(j.Repo)); err == nil && common == mirror {
			args = append(args, "--exclude="+"cflk/"+j.ID)
		}
	}
	args = append(args, "--branches", "--remotes", "--tags")
	if len(j.History) > 0 && j.History[0].Commit != "" {
		args = append(args, j.History[0].Commit)
	}
	out, err := git(ctx, wt, args...)
	if err != nil {
		return err
	}
	if out != "" {
		return &lostWork{"has commits that no branch, tag or remote ref keeps"}
	}
	return nil
}

// removeWork removes the worktrees of the Job and what hangs from them.
func (p *peer) removeWork(ctx context.Context, j job.Job) error {
	worktrees, err := filepath.Glob(filepath.Join(p.store.Dir(j.ID), "g*"))
	if err != nil {
		return err
	}
	repos := []string{p.mirrorDir(j.Repo)}
	for _, wt := range worktrees {
		if common, err := git(ctx, wt, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
			repos = append(repos, common)
		}
		if err := untrust(p.host, j.Harness, wt); err != nil {
			return fmt.Errorf("removing the trust entry of %s: %w", wt, err)
		}
	}
	for _, repo := range repos {
		if _, err := os.Stat(repo); err != nil {
			continue
		}
		for _, wt := range worktrees {
			p.dropWorktree(ctx, repo, wt)
		}
		if err := dropRefs(ctx, repo, j.ID); err != nil {
			return err
		}
		if repo == repos[0] {
			_, _ = git(ctx, repo, "branch", "-D", "--", "cflk/"+j.ID) // only the mirror's: the user's branches are theirs
		}
	}
	for _, wt := range worktrees {
		if err := os.RemoveAll(wt); err != nil {
			return err
		}
	}
	return nil
}

func dropRefs(ctx context.Context, repo, id string) error {
	out, err := git(ctx, repo, "for-each-ref", "--format=%(refname)", "refs/cflk/"+id+"/")
	if err != nil {
		return err
	}
	var errs []error
	for ref := range strings.SplitSeq(out, "\n") {
		if ref != "" {
			if _, err := git(ctx, repo, "update-ref", "-d", ref); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// untrust takes back the entry that launching the harness in the worktree wrote.
func untrust(host harness.Host, harnessID, wt string) error {
	switch harnessID {
	case claude.ID:
		return (claude.Adapter{}).UntrustFolder(host, wt)
	case codex.ID:
		return (codex.Adapter{}).UntrustFolder(host, wt)
	}
	return nil
}
