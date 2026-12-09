package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

// AuthStatusArgv is the official, local check of the login: `claude auth status`
// answers from what is stored (and the token in the environment) without calling
// the service, so it proves that a login is there and not expired by its own
// date, never that the service still accepts it.
var AuthStatusArgv = []string{"claude", "auth", "status", "--json"}

// LoginState is what `claude auth status` says about the login.
type LoginState int

const (
	// LoginUnverified is no answer worth believing: the command is missing, timed
	// out, failed or printed something else. Nothing is claimed about the login.
	LoginUnverified LoginState = iota
	// LoginPresent is a login the CLI reports as active and not expired.
	LoginPresent
	// LoginRejected is a login the CLI itself reports as closed or expired.
	LoginRejected
)

// ParseAuthStatus judges the stdout of AuthStatusArgv at now. The reason of a
// rejection is fit to show; no field of the output but its verdict and expiry
// is ever returned, so nothing about the account leaks.
func ParseAuthStatus(stdout []byte, now time.Time) (LoginState, string) {
	var s struct {
		LoggedIn  *bool   `json:"loggedIn"`
		ExpiresAt *string `json:"loginExpiresAt"`
	}
	if json.Unmarshal(stdout, &s) != nil || s.LoggedIn == nil {
		return LoginUnverified, ""
	}
	if !*s.LoggedIn {
		return LoginRejected, "claude auth status: sin sesión iniciada"
	}
	if s.ExpiresAt != nil {
		if at, err := time.Parse(time.RFC3339, *s.ExpiresAt); err == nil && !at.After(now) {
			return LoginRejected, fmt.Sprintf("claude: el login caducó el %s", at.UTC().Format("2006-01-02"))
		}
	}
	return LoginPresent, ""
}

// authStatusMax caps what `claude auth status` may print: its verdict is a few
// hundred bytes.
const authStatusMax = 64 << 10

// authStatusGrace is how long after the CLI is killed its output is still
// waited for: a descendant that kept the pipe must not hold the probe.
const authStatusGrace = 200 * time.Millisecond

// AuthStatusRunner runs AuthStatusArgv and returns its stdout; a non-zero exit
// still carries the verdict. It is the seam of the tests.
type AuthStatusRunner func(ctx context.Context) ([]byte, error)

// RunAuthStatus is the AuthStatusRunner that runs the real CLI. It ends with
// ctx: the whole process group is killed, and the output is capped. The CLI
// never sees a token or key of this environment: it judges the stored login,
// which is what a caller asks about once it knows the Job has none of those.
func RunAuthStatus(ctx context.Context) ([]byte, error) {
	argv := AuthStatusArgv
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // a fixed command
	cmd.Env = withoutCredentials(os.Environ())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = authStatusGrace
	var out cappedBuffer
	cmd.Stdout = &out
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // what was printed is whole
	}
	return out.b, err
}

// cappedBuffer keeps the first authStatusMax bytes and drops the rest, so that
// the child is never blocked on a full pipe.
type cappedBuffer struct{ b []byte }

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := authStatusMax - len(c.b); room > 0 {
		c.b = append(c.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// credentialEnv are the variables that give a Job its login without the CLI's
// stored one. Only whether they are set is ever looked at.
var credentialEnv = []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"}

// CheckLogin is the one probe of the stored login: `claude auth status`, run
// with ctx (the caller bounds it) and judged at now. Only a login the CLI itself
// reports closed or expired is LoginRejected. A probe that cannot run or ends
// with ctx is LoginUnverified. Whether the Job has a token or key instead is
// the callers' rule, not the probe's.
func CheckLogin(ctx context.Context, run AuthStatusRunner, now time.Time) (LoginState, string) {
	if run == nil {
		run = RunAuthStatus
	}
	// A non-zero exit still prints its verdict: what counts is whether the
	// answer arrived in time and can be read.
	out, _ := run(ctx)
	if ctx.Err() != nil {
		return LoginUnverified, ""
	}
	return ParseAuthStatus(out, now)
}

// withoutCredentials is environ with no variable of credentialEnv.
func withoutCredentials(environ []string) []string {
	kept := environ[:0:0]
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(credentialEnv, name) {
			kept = append(kept, kv)
		}
	}
	return kept
}

// CredentialInEnv is whether a token or key that gives a Job its login is set.
func CredentialInEnv() bool {
	for _, name := range credentialEnv {
		if os.Getenv(name) != "" {
			return true
		}
	}
	return false
}
