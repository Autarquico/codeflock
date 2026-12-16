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
	"sync"
	"time"

	"github.com/Autarquico/codeflock/internal/support/atomicfile"
	"github.com/Autarquico/codeflock/internal/support/procgroup"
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

// Run is the eval process: it runs the spec of dir in its worktree, as the
// leader of a process group of its own that is killed whole when its time runs
// out, and returns what came of it with the log written. Finish writes it:
// the caller removes the worktree first.
func Run(dir string, env []string) Result {
	var spec Spec
	raw, err := os.ReadFile(filepath.Join(dir, SpecFile)) //nolint:gosec // the directory of an eval of this peer
	if err == nil {
		err = json.Unmarshal(raw, &spec)
	}
	res := Result{ID: spec.ID, Argv: spec.Argv, Commit: spec.Commit, StartedAt: time.Now().UTC()}
	if err != nil || len(spec.Argv) == 0 {
		res.Status, res.Problem = Error, fmt.Sprintf("the spec of the eval cannot be read: %v", err)
		return res
	}
	log, err := os.OpenFile(filepath.Join(dir, LogFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // the directory of an eval of this peer
	if err != nil {
		res.Status, res.Problem = Error, err.Error()
		return res
	}
	out := &capped{f: log}
	ctx, cancel := context.WithTimeout(context.Background(), spec.Timeout)
	defer cancel()
	cmd := exec.Command(spec.Argv[0], spec.Argv[1:]...) //nolint:gosec,noctx // the argv the user gave, without a shell; procgroup ends it with ctx
	cmd.Dir, cmd.Env = filepath.Join(dir, WorktreeIn), env
	g, err := procgroup.Start(ctx, cmd, procgroup.Options{Stdout: out, Stderr: out})
	if err != nil {
		res.EndedAt = time.Now().UTC()
		res.Status, res.Problem = Error, err.Error()
		_ = out.close()
		return res
	}
	waitErr := g.Wait()
	res.EndedAt = time.Now().UTC()
	res.Survivors = errors.Is(waitErr, procgroup.ErrSurvivors)
	logErr := out.close()
	switch {
	case ctx.Err() != nil:
		res.Status = Timeout
	case logErr != nil:
		res.Status, res.Problem = Error, "its log could not be written: "+logErr.Error()
	case cmd.ProcessState == nil:
		res.Status, res.Problem = Error, fmt.Sprint(waitErr)
	case cmd.ProcessState.ExitCode() == 0:
		code := 0
		res.Status, res.ExitCode = Passed, &code
	default:
		res.Status = Failed
		if code := cmd.ProcessState.ExitCode(); code > 0 {
			res.ExitCode = &code
		}
	}
	return res
}

// Finish writes the result of an eval, atomically: once it is there the eval has ended.
func Finish(dir string, res Result) error { return finish(dir, res) }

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
			// The process may have written its result and ended since the first look.
			if _, err := os.Stat(filepath.Join(dir, ResultFile)); err == nil {
				return Read(dir, nil)
			}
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
	mu      sync.Mutex // stdout and stderr are copied apart
	err     error      // the first write that failed
	f       *os.File
	written int64
	tail    []byte
	dropped bool
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	if c.err != nil {
		return n, nil // the command goes on; its result will say the log failed
	}
	if room := MaxLog/2 - c.written; room > 0 {
		head := p[:min(int64(len(p)), room)]
		w, err := c.f.Write(head)
		c.written += int64(w)
		if err != nil {
			c.err = err
			return n, nil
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
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		_ = c.f.Close()
		return c.err
	}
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
