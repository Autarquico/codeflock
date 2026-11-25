package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/domain"
)

// loginProblem says why a harness (by name or id) cannot authenticate in this
// process, or "".
//
// On macOS Claude Code keeps its login in the keychain, which a process started
// from an ssh session cannot read: a Job a peer starts here would open "Not
// logged in". CLAUDE_CODE_OAUTH_TOKEN (from `claude setup-token`) in an
// environment ssh sessions read works, as do ANTHROPIC_API_KEY and a
// .credentials.json in ~/.claude or CLAUDE_CONFIG_DIR. `claude auth login` run
// over ssh is not enough: it still writes to the keychain when it can.
//
// Past that, `claude auth status` has the last word, but only a login it reports
// closed or expired is a problem: a probe that fails or times out proves nothing
// (see claudeLoginProblem), so it never takes away a harness that may well work.
func loginProblem(harness string) string {
	if harnessIDs[harness] != claude.ID {
		return ""
	}
	if p := keychainProblem(); p != "" {
		return p
	}
	return claudeLoginProblem()
}

// claudeLoginProblem is the reason `claude auth status` gives for a login that
// is closed or expired, or "" if it is active or cannot be told.
func claudeLoginProblem() string {
	ctx, cancel := context.WithTimeout(context.Background(), claudeStatusTimeout)
	defer cancel()
	// A non-zero exit still prints its verdict: what counts is whether the
	// answer arrived in time and can be read.
	out, _ := claudeAuthStatus(ctx)
	if ctx.Err() != nil {
		return ""
	}
	if state, reason := claude.ParseAuthStatus(out, time.Now()); state == claude.LoginRejected {
		return reason + "; ejecuta `claude auth login` en esta máquina"
	}
	return ""
}

// claudeStatusTimeout bounds the probe: Hello asks it once per peer.
const claudeStatusTimeout = 3 * time.Second

// claudeAuthStatus runs `claude auth status`; a seam of the tests.
var claudeAuthStatus = func(ctx context.Context) ([]byte, error) {
	argv := claude.AuthStatusArgv
	return exec.CommandContext(ctx, argv[0], argv[1:]...).Output() //nolint:gosec // a fixed command
}

func keychainProblem() string {
	if !overSSH() || runtime.GOOS != "darwin" ||
		os.Getenv("CLAUDE_CODE_OAUTH_TOKEN") != "" || os.Getenv("ANTHROPIC_API_KEY") != "" {
		return ""
	}
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir != "" && !filepath.IsAbs(dir) {
		return "claude: CLAUDE_CONFIG_DIR is relative, and a Job starts in its worktree, not where cflk runs: make it absolute"
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".claude")
	}
	if _, err := os.Stat(filepath.Join(dir, ".credentials.json")); err == nil { //nolint:gosec // the user's own Claude config directory
		return ""
	}
	return "claude: its login is in the macOS keychain, which ssh sessions cannot read; on this Mac, export CLAUDE_CODE_OAUTH_TOKEN (from `claude setup-token`) or ANTHROPIC_API_KEY in ~/.zshenv ($ZDOTDIR/.zshenv if ZDOTDIR is set)"
}

func overSSH() bool { return os.Getenv("SSH_CONNECTION") != "" }

// refuseWithoutLogin is the error for starting a harness here that cannot log in.
func refuseWithoutLogin(harness string) error {
	if problem := loginProblem(harness); problem != "" {
		return domain.NewError(domain.CodeHarnessUnavailable, fmt.Sprintf("peer %s: %s", hostname(), problem), nil)
	}
	return nil
}

func hostname() string {
	name, _ := os.Hostname()
	return name
}
