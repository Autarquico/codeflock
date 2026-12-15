package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/eval"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/runner"
	"github.com/Autarquico/codeflock/internal/peer/server"
	"github.com/Autarquico/codeflock/internal/peer/wire"
	"github.com/Autarquico/codeflock/internal/support/atomicfile"
	"github.com/Autarquico/codeflock/internal/worker/procident"
)

// Files of the evals of a Job, in jobs/<id>/evals.
const (
	evalsDirName = "evals"
	evalRunning  = "running" // the id of the eval under way
	evalPIDFile  = "pid"
	evalLogTail  = 16 << 10 // what eval-show sends of the log
)

// evaluator is the argv that runs the eval in a directory: this binary.
func (l *localJobs) evaluator() func(string) []string {
	if l.over.evaluator != nil {
		return l.over.evaluator
	}
	return func(dir string) []string { return []string{l.exe, "internal", "eval", dir} }
}

func (p *peer) evalsDir(id string) string { return filepath.Join(p.store.Dir(id), evalsDirName) }

// runningEval is the eval of the Job under way, if there is one. A marker
// whose eval has a result, or whose process is gone, is stale.
func (p *peer) runningEval(id string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(p.evalsDir(id), evalRunning)) //nolint:gosec // a record of this peer
	if err != nil {
		return "", false
	}
	eid := strings.TrimSpace(string(raw))
	if !eval.ValidID(eid) {
		return "", false
	}
	dir := filepath.Join(p.evalsDir(id), eid)
	res, err := eval.Read(dir, func() bool { return evalAlive(dir) })
	return eid, err == nil && res.Status == eval.Running
}

// refuseDuringEval is the refusal of an order that would take the worktree of
// a Job away from an eval under way: move, finish, clean.
func (p *peer) refuseDuringEval(id, what string) error {
	if eid, ok := p.runningEval(id); ok {
		return domain.NewError(domain.CodeInProgress, fmt.Sprintf("job %s has the eval %s under way: %s it once the eval ends (`cflk eval %s --show`)", id, eid, what, id), nil)
	}
	return nil
}

// evalStarting is how long an eval without a pid file is taken to be starting.
const evalStarting = 30 * time.Second

// evalAlive says whether the process of the eval in dir runs: the process with
// its pid that started when it was recorded, not another that got the pid later.
func evalAlive(dir string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, evalPIDFile)) //nolint:gosec // a record of this peer
	if errors.Is(err, os.ErrNotExist) {
		st, serr := os.Stat(filepath.Join(dir, eval.SpecFile)) //nolint:gosec // the directory of an eval of this peer
		return serr == nil && time.Since(st.ModTime()) < evalStarting
	}
	if err != nil {
		return false
	}
	pidText, token, _ := strings.Cut(strings.TrimSpace(string(raw)), " ")
	pid, err := strconv.Atoi(pidText)
	if err != nil || pid <= 0 {
		return false
	}
	switch procident.Verify(pid, token) {
	case procident.Same:
		return true
	case procident.Unknown:
		return syscall.Kill(pid, 0) == nil
	}
	return false
}

// evalStart is the owner's side of `cflk eval`: under the Job's lock it checks
// that the Job has its worktree and no other eval, captures its work, puts the
// commit in a worktree of the eval and starts the eval process, detached.
func (l *localJobs) evalStart(ctx context.Context, in server.EvalInput) (wire.Eval, error) {
	p, err := l.open()
	if err != nil {
		return wire.Eval{}, err
	}
	timeout, err := eval.CheckTimeout(time.Duration(in.Order.Timeout) * time.Second)
	if err != nil {
		return wire.Eval{}, invalid("%v", err)
	}
	if len(in.Order.Argv) == 0 || in.Order.Argv[0] == "" {
		return wire.Eval{}, invalid("say what to run: cflk eval JOB -- COMMAND [ARGS]")
	}
	if !job.ValidID(in.Job) {
		return wire.Eval{}, invalid("%q is not a Job id (job-xxxxxxxxxx)", in.Job)
	}
	release, err := p.store.LockStart(in.Job) // as move and clean: neither starts while an eval does
	if err != nil {
		return wire.Eval{}, err
	}
	defer release()
	var out wire.Eval
	err = p.store.WithLock(in.Job, func(j *job.Job) error {
		if err := j.ExpectGen(in.Gen); err != nil {
			return err
		}
		sealed := in.Order.Finish != ""
		if sealed && !job.ValidTransferID(in.Order.Finish) {
			return invalid("%q is not a finish id", in.Order.Finish)
		}
		switch {
		case sealed && (j.State != job.Finishing || j.Finish == nil || j.Finish.ID != in.Order.Finish):
			return domain.NewError(domain.CodeConfirmationStale, fmt.Sprintf("job %s has no finish %s under way to evaluate", j.ID, in.Order.Finish), nil)
		case !sealed && (j.State == job.Moving || j.State == job.Finishing || j.State == job.Stopping || j.State == job.Moved):
			return domain.NewError(domain.CodeInvalidTransition, fmt.Sprintf("job %s is %s: its work cannot be evaluated now", j.ID, j.State), nil)
		}
		if eid, ok := p.runningEval(j.ID); ok {
			return domain.NewError(domain.CodeInProgress, fmt.Sprintf("job %s has the eval %s under way: one at a time", j.ID, eid), nil)
		}
		p.sweepEvals(ctx, j.ID)
		var commit string
		if sealed {
			commit = j.Finish.Commit // what the finish brings, exactly
		} else if commit, err = p.capture(ctx, *j); err != nil {
			return err
		}
		spec := eval.Spec{ID: eval.NewID(time.Now()), Argv: in.Order.Argv, Timeout: timeout, Commit: commit}
		if err := p.startEval(ctx, l.evaluator(), *j, spec); err != nil {
			return err
		}
		out = wire.Eval{ID: spec.ID, Status: eval.Running, Commit: commit, Argv: spec.Argv}
		return nil
	})
	return out, mapErr(err)
}

func (p *peer) startEval(ctx context.Context, evaluator func(string) []string, j job.Job, spec eval.Spec) error {
	dir := filepath.Join(p.evalsDir(j.ID), spec.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fail := func(err error) error {
		removeEval(context.WithoutCancel(ctx), dir)
		return err
	}
	if _, err := git(ctx, p.store.WorktreeDir(j.ID, j.Gen), "worktree", "add", "--quiet", "--detach", "--", filepath.Join(dir, eval.WorktreeIn), spec.Commit); err != nil {
		return fail(err)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return fail(err)
	}
	if err := atomicfile.Write(filepath.Join(dir, eval.SpecFile), raw, 0o600); err != nil {
		return fail(err)
	}
	argv := evaluator(dir)
	// It outlives the request that started it: nothing cancels it but its own timeout.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), argv[0], argv[1:]...) //nolint:gosec // this binary, with a directory of this peer
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	go func() { _ = cmd.Wait() }()                 // reaped when it ends, if this process lives that long
	token, _ := procident.StartOf(cmd.Process.Pid) // none: Verify is Unknown and the pid alone is looked at
	err = atomicfile.Write(filepath.Join(dir, evalPIDFile), []byte(fmt.Sprintf("%d %s", cmd.Process.Pid, token)), 0o600)
	if err == nil {
		err = atomicfile.Write(filepath.Join(p.evalsDir(j.ID), evalRunning), []byte(spec.ID), 0o600)
	}
	if err != nil {
		// Not recorded, it would run unseen: its runner is killed (it leads its own group). A command
		// it already started leads a group of its own and is not reached: a window of a few milliseconds.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		return fail(err)
	}
	pruneEvals(ctx, p.evalsDir(j.ID), spec.ID)
	return nil
}

// sweepEvals removes the worktrees that evals whose process died left behind.
func (p *peer) sweepEvals(ctx context.Context, id string) {
	ids, _ := eval.IDs(p.evalsDir(id))
	for _, eid := range ids {
		dir := filepath.Join(p.evalsDir(id), eid)
		if !evalAlive(dir) {
			removeEvalWorktree(ctx, dir)
		}
	}
}

// removeEvals deletes every eval of a Job: its worktrees, from git too, and its logs.
func (p *peer) removeEvals(ctx context.Context, id string) error {
	p.sweepEvals(ctx, id)
	return os.RemoveAll(p.evalsDir(id))
}

// pruneEvals deletes the oldest evals past eval.Kept, never keep.
func pruneEvals(ctx context.Context, dir, keep string) {
	ids, err := eval.IDs(dir)
	if err != nil {
		return
	}
	for len(ids) > eval.Kept {
		if ids[0] != keep {
			removeEval(ctx, filepath.Join(dir, ids[0]))
		}
		ids = ids[1:]
	}
}

// removeEval deletes an eval: its worktree, from the repository it is a
// worktree of, and its directory.
func removeEval(ctx context.Context, dir string) {
	removeEvalWorktree(ctx, dir)
	_ = os.RemoveAll(dir)
}

func removeEvalWorktree(ctx context.Context, dir string) {
	wt := filepath.Join(dir, eval.WorktreeIn)
	if _, err := os.Stat(wt); err != nil { //nolint:gosec // the directory of an eval of this peer
		return
	}
	if common, err := git(ctx, wt, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
		_, _ = git(ctx, "", "--git-dir="+common, "worktree", "remove", "--force", "--", wt)
	}
	_ = os.RemoveAll(wt) //nolint:gosec // idem
}

// runEval is `cflk internal eval DIR`: the eval process. It runs the command
// with the environment of the user, without the variables of an agent's
// session, removes the eval's worktree and says that no eval is under way.
func runEval(dir string) error {
	runner.ScrubAgentSession()
	res := eval.Run(dir, os.Environ())
	removeEvalWorktree(context.Background(), dir) // before the result: once it is there, the Job is free
	noteEval(dir, res)                            // and so is the note: whoever sees the result sees it in the Job
	err := eval.Finish(dir, res)
	marker := filepath.Join(filepath.Dir(dir), evalRunning)
	if raw, rerr := os.ReadFile(marker); rerr == nil && strings.TrimSpace(string(raw)) == filepath.Base(dir) { //nolint:gosec // a record of this peer
		_ = os.Remove(marker) //nolint:gosec // idem
	}
	return err
}

// noteEval keeps the result in the record of the Job the eval is of, which
// lives four directories up: <root>/jobs/<id>/evals/<eid>.
func noteEval(dir string, res eval.Result) {
	jobDir := filepath.Dir(filepath.Dir(dir))
	store := job.NewStore(filepath.Dir(filepath.Dir(jobDir)))
	_ = store.WithLockSave(filepath.Base(jobDir), func(j *job.Job, save func() error) error {
		j.LastEval = &job.EvalNote{ID: res.ID, Status: res.Status, Commit: res.Commit, At: res.EndedAt}
		return save()
	})
}

// evalShow is the owner's side of eval-show: the eval (the last one when eid
// is empty) and the end of its log.
func (l *localJobs) evalShow(_ context.Context, id, eid string) (wire.Eval, []byte, error) {
	p, err := l.open()
	if err != nil {
		return wire.Eval{}, nil, err
	}
	if _, err := p.store.Get(id); err != nil {
		return wire.Eval{}, nil, mapErr(err)
	}
	if eid == "" {
		ids, err := eval.IDs(p.evalsDir(id))
		if err != nil {
			return wire.Eval{}, nil, err
		}
		if len(ids) == 0 {
			return wire.Eval{}, nil, domain.NewError(domain.CodeNotFound, fmt.Sprintf("job %s has no evals here", id), nil)
		}
		eid = ids[len(ids)-1]
	}
	dir := filepath.Join(p.evalsDir(id), eid)
	res, err := eval.Read(dir, func() bool { return evalAlive(dir) })
	if errors.Is(err, os.ErrNotExist) {
		return wire.Eval{}, nil, domain.NewError(domain.CodeNotFound, fmt.Sprintf("job %s has no eval %s here", id, eid), nil)
	}
	if err != nil {
		return wire.Eval{}, nil, err
	}
	tail, err := eval.Tail(dir, evalLogTail)
	return wireEval(res), tail, err
}

func wireEval(r eval.Result) wire.Eval {
	return wire.Eval{
		ID: r.ID, Status: r.Status, Commit: r.Commit, Argv: r.Argv, ExitCode: r.ExitCode,
		StartedAt: timeText(r.StartedAt), EndedAt: timeText(r.EndedAt), Survivors: r.Survivors, Problem: r.Problem,
	}
}

// Eval asks the owner of a Job to evaluate its work.
func (f *fleet) Eval(ctx context.Context, req cli.EvalRequest) (cli.EvalView, error) {
	o, err := f.locate(ctx, req.ID)
	if err != nil {
		return cli.EvalView{}, err
	}
	return f.evalOrder(ctx, o, wire.EvalOrder{Argv: req.Argv, Timeout: int(req.Timeout / time.Second)})
}

func (f *fleet) evalOrder(ctx context.Context, o owner, order wire.EvalOrder) (cli.EvalView, error) {
	if o.peer == nil {
		e, err := f.local.evalStart(ctx, server.EvalInput{Job: o.view.ID, Gen: o.view.Gen, Order: order})
		return evalView(o, e, nil), err
	}
	body, err := json.Marshal(order)
	if err != nil {
		return cli.EvalView{}, err
	}
	resp, _, err := f.callWith(ctx, o, wire.Request{Op: wire.OpEval, Size: int64(len(body))}, body)
	if err != nil {
		return cli.EvalView{}, err
	}
	return evalView(o, *resp.Eval, nil), nil
}

// EvalShow is an eval of a Job (the last one when eid is empty) and the end of its log.
func (f *fleet) EvalShow(ctx context.Context, id, eid string) (cli.EvalView, error) {
	o, err := f.locate(ctx, id)
	if err != nil {
		return cli.EvalView{}, err
	}
	if o.peer == nil {
		e, tail, err := f.local.evalShow(ctx, o.view.ID, eid)
		return evalView(o, e, tail), err
	}
	resp, tail, err := f.callWith(ctx, o, wire.Request{Op: wire.OpEvalShow, Eval: eid}, nil)
	if err != nil {
		return cli.EvalView{}, err
	}
	return evalView(o, *resp.Eval, tail), nil
}

func evalView(o owner, e wire.Eval, tail []byte) cli.EvalView {
	return cli.EvalView{
		Job: o.view.ID, Peer: o.view.Peer, ID: e.ID, Status: e.Status, Commit: e.Commit, Argv: e.Argv, ExitCode: e.ExitCode,
		StartedAt: e.StartedAt, EndedAt: e.EndedAt, Survivors: e.Survivors, Problem: e.Problem, Log: string(tail),
	}
}
