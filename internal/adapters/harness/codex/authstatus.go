package codex

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// LoginStatusArgv is the local check of the login: `codex login status` answers
// from what is stored in CODEX_HOME (or ~/.codex) without calling the service.
// Without a login it prints "Not logged in" and exits 1.
var LoginStatusArgv = []string{Binary, "login", "status"}

const (
	loginStatusMax   = 64 << 10
	loginStatusGrace = 200 * time.Millisecond
	notLoggedIn      = "Not logged in"
)

// LoginStatusRunner runs LoginStatusArgv and returns what it printed. It is the
// seam of the tests.
type LoginStatusRunner func(ctx context.Context) ([]byte, error)

// RunLoginStatus is the LoginStatusRunner that runs the real CLI. It ends with
// ctx: the whole process group is killed, and the output is capped. A command
// that ran and exited non-zero has said all it has in its output (the exit code
// alone proves nothing: a usage error exits non-zero too), so it has no error.
func RunLoginStatus(ctx context.Context) ([]byte, error) {
	argv := LoginStatusArgv
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // a fixed command
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = loginStatusGrace
	var out bytes.Buffer
	capped := &cappedWriter{w: &out}
	cmd.Stdout, cmd.Stderr = capped, capped
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // what was printed is whole
	}
	if _, exited := errors.AsType[*exec.ExitError](err); exited && ctx.Err() == nil {
		err = nil
	}
	return out.Bytes(), err
}

type cappedWriter struct{ w *bytes.Buffer }

func (c *cappedWriter) Write(p []byte) (int, error) {
	if room := loginStatusMax - c.w.Len(); room > 0 {
		c.w.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// LoginRejected is whether `codex login status`, run with ctx (the caller bounds
// it), says there is no login: only its text counts. A probe that cannot run,
// fails for another reason or ends with ctx proves nothing and is not a rejection.
func LoginRejected(ctx context.Context, run LoginStatusRunner) bool {
	if run == nil {
		run = RunLoginStatus
	}
	out, _ := run(ctx)
	if ctx.Err() != nil {
		return false
	}
	return bytes.Contains(out, []byte(notLoggedIn))
}

// credentialEnv are the variables that give a Job its login without the CLI's
// stored one.
var credentialEnv = []string{"OPENAI_API_KEY", "CODEX_API_KEY"}

// CredentialInEnv is whether a key that gives a Job its login is set.
func CredentialInEnv() bool {
	for _, name := range credentialEnv {
		if os.Getenv(name) != "" {
			return true
		}
	}
	return false
}
