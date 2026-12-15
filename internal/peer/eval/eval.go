// Package eval runs a command over a snapshot of a Job's work, in a worktree
// of its own, and keeps what came of it: `cflk eval`. The command runs without
// a shell, with the privileges and the environment of the user on the peer
// that owns the Job: a worktree apart is not a sandbox.
package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"time"

	"github.com/Autarquico/codeflock/internal/support/atomicfile"
)

// Bounds of an eval.
const (
	DefaultTimeout = 10 * time.Minute
	MaxTimeout     = 2 * time.Hour
	// MaxLog is what the log keeps: its first and its last half.
	MaxLog = 1 << 20
	// Kept is how many evals a Job keeps; older ones are deleted.
	Kept = 10
)

// Status of an eval.
const (
	Running = "running"
	Passed  = "passed"  // exit 0
	Failed  = "failed"  // another code, or a signal
	Timeout = "timeout" // killed when its time ran out
	Error   = "error"   // it could not start, or it died without a result
)

// Files of an eval directory, jobs/<id>/evals/<eid>.
const (
	SpecFile   = "spec.json"
	ResultFile = "result.json"
	LogFile    = "log"
	WorktreeIn = "wt"
)

// Spec is what to run, and over which commit.
type Spec struct {
	ID      string        `json:"id"`
	Argv    []string      `json:"argv"`
	Timeout time.Duration `json:"timeout"`
	Commit  string        `json:"commit"`
}

// Result is what came of an eval. ExitCode is nil when it did not exit by
// itself (a signal, its time, or it never started).
type Result struct {
	ID        string    `json:"id"`
	Argv      []string  `json:"argv"`
	Commit    string    `json:"commit"`
	Status    string    `json:"status"`
	ExitCode  *int      `json:"exit_code,omitempty"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	// Survivors says processes of its group outlived the kill at its timeout.
	Survivors bool   `json:"survivors,omitempty"`
	Problem   string `json:"problem,omitempty"`
}

var idPattern = regexp.MustCompile(`^ev-[0-9a-z]{6,32}$`)

// ValidID says whether s can name an eval (and a directory).
func ValidID(s string) bool { return idPattern.MatchString(s) }

// NewID draws the id of an eval: ordered by time, so the last is the newest.
func NewID(now time.Time) string {
	return fmt.Sprintf("ev-%s", fmt.Sprintf("%013x", now.UnixMilli()))
}

// CheckTimeout bounds the time an eval may take; zero is the default.
func CheckTimeout(d time.Duration) (time.Duration, error) {
	switch {
	case d == 0:
		return DefaultTimeout, nil
	case d < time.Second || d > MaxTimeout:
		return 0, fmt.Errorf("the timeout of an eval is between 1s and %s", MaxTimeout)
	}
	return d, nil
}

// Run is the eval process: it runs the spec of dir in its worktree, in a
// process group of its own, and writes the log and then the result. It is
// what `cflk internal eval DIR` runs, detached from whoever asked.
func Run(dir string, env []string) error {
	var spec Spec
	raw, err := os.ReadFile(filepath.Join(dir, SpecFile)) //nolint:gosec // the directory of an eval of this peer
	if err == nil {
		err = json.Unmarshal(raw, &spec)
	}
	res := Result{ID: spec.ID, Argv: spec.Argv, Commit: spec.Commit, StartedAt: time.Now().UTC()}
	if err != nil || len(spec.Argv) == 0 {
		res.Status, res.Problem = Error, fmt.Sprintf("the spec of the eval cannot be read: %v", err)
		return finish(dir, res)
	}
	log, err := os.OpenFile(filepath.Join(dir, LogFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // the directory of an eval of this peer
	if err != nil {
		res.Status, res.Problem = Error, err.Error()
		return finish(dir, res)
	}
	out := &capped{f: log}
	ctx, cancel := context.WithTimeout(context.Background(), spec.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, spec.Argv[0], spec.Argv[1:]...) //nolint:gosec // the argv the user gave, without a shell: that is what an eval is
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = filepath.Join(dir, WorktreeIn), env, out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	runErr := cmd.Run()
	res.EndedAt = time.Now().UTC()
	if cerr := out.close(); cerr != nil && runErr == nil {
		runErr = cerr
	}
	switch {
	case ctx.Err() != nil:
		res.Status = Timeout
		res.Survivors = groupAlive(cmd)
	case cmd.ProcessState == nil:
		res.Status, res.Problem = Error, runErr.Error()
	case cmd.ProcessState.ExitCode() == 0:
		code := 0
		res.Status, res.ExitCode = Passed, &code
	default:
		res.Status = Failed
		if code := cmd.ProcessState.ExitCode(); code > 0 {
			res.ExitCode = &code
		}
	}
	return finish(dir, res)
}

// groupAlive says whether the group of the command still has a process a
// second after it was killed: the time the system takes to reap them.
func groupAlive(cmd *exec.Cmd) bool {
	if cmd.Process == nil {
		return false
	}
	for range 20 {
		if syscall.Kill(-cmd.Process.Pid, 0) != nil {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
	return true
}

func finish(dir string, res Result) error {
	raw, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(dir, ResultFile), raw, 0o600)
}

// Read is the result of the eval in dir: Running while it has none, and Error
// when its process is gone without one (alive says whether it is).
func Read(dir string, alive func() bool) (Result, error) {
	raw, err := os.ReadFile(filepath.Join(dir, ResultFile)) //nolint:gosec // the directory of an eval of this peer
	if errors.Is(err, os.ErrNotExist) {
		var spec Spec
		specRaw, serr := os.ReadFile(filepath.Join(dir, SpecFile)) //nolint:gosec // idem
		if serr != nil {
			return Result{}, serr
		}
		if err := json.Unmarshal(specRaw, &spec); err != nil {
			return Result{}, err
		}
		res := Result{ID: spec.ID, Argv: spec.Argv, Commit: spec.Commit, Status: Running}
		if alive != nil && !alive() {
			res.Status, res.Problem = Error, "its process ended without a result"
		}
		return res, nil
	}
	if err != nil {
		return Result{}, err
	}
	var res Result
	return res, json.Unmarshal(raw, &res)
}

// IDs are the evals of a Job kept in evalsDir, oldest first.
func IDs(evalsDir string) ([]string, error) {
	entries, err := os.ReadDir(evalsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && ValidID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// Tail is the end of the log of the eval in dir, at most n bytes.
func Tail(dir string, n int64) ([]byte, error) {
	f, err := os.Open(filepath.Join(dir, LogFile)) //nolint:gosec // the directory of an eval of this peer
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if _, err := f.Seek(max(0, st.Size()-n), io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(f, n))
}

// capped keeps the first half of MaxLog as it comes and, past it, only the
// last half, which it writes when it is closed.
type capped struct {
	f       *os.File
	written int64
	tail    []byte
	dropped bool
}

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	if room := MaxLog/2 - c.written; room > 0 {
		head := p[:min(int64(len(p)), room)]
		w, err := c.f.Write(head)
		c.written += int64(w)
		if err != nil {
			return w, err
		}
		p = p[len(head):]
	}
	if len(p) > 0 {
		c.tail = append(c.tail, p...)
		if over := len(c.tail) - MaxLog/2; over > 0 {
			c.tail, c.dropped = c.tail[over:], true
		}
	}
	return n, nil
}

func (c *capped) close() error {
	if c.dropped {
		if _, err := c.f.WriteString("\n[... cut: the log keeps its first and last 512 KiB ...]\n"); err != nil {
			return err
		}
	}
	if len(c.tail) > 0 {
		if _, err := c.f.Write(c.tail); err != nil {
			return err
		}
	}
	return c.f.Close()
}
