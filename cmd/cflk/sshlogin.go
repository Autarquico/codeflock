package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
	"github.com/Autarquico/codeflock/internal/domain"
)

// loginProblemCtx says why a harness (by name or id) cannot authenticate in this
// process, or "". The probe ends with ctx.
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
//
// Codex keeps its login in CODEX_HOME, which an ssh session reads like any other
// process: `codex login status` has the word (see codexLoginProblem).
func loginProblemCtx(ctx context.Context, harness string) string {
	switch harnessIDs[harness] {
	case claude.ID:
		if p := keychainProblem(); p != "" {
			return p
		}
		return claudeLoginProblem(ctx)
	case codex.ID:
		return codexLoginProblem(ctx)
	}
	return ""
}

// loginStatusTimeout bounds the probe inside a request: Hello answers within
// the budget a peer is given.
const loginStatusTimeout = 2 * time.Second

// loginVerdictTTL is how long a verdict of the probe is reused. Hello is asked
// by every `cflk peers` and every placement, each in a process of its own, so
// the verdict is remembered in a file, not in memory: the probe runs once a
// minute and the rest of the Hellos pay nothing.
const loginVerdictTTL = time.Minute

// claudeAuthStatus runs `claude auth status`; a seam of the tests.
var claudeAuthStatus claude.AuthStatusRunner = claude.RunAuthStatus

// claudeLoginProblem is the reason `claude auth status` gives for a login that
// is closed or expired, or "" if it is active or cannot be told.
func claudeLoginProblem(ctx context.Context) string {
	if claude.CredentialInEnv() {
		return ""
	}
	return rememberedVerdict(ctx, verdictFile("claude", "CLAUDE_CONFIG_DIR"), func(probe context.Context) (string, bool) {
		state, reason := claude.CheckLogin(probe, claudeAuthStatus, time.Now())
		if state == claude.LoginRejected {
			return reason + "; ejecuta `claude auth login` en esta máquina", true
		}
		return "", state != claude.LoginUnverified
	})
}

// codexAuthStatus runs `codex login status`; a seam of the tests.
var codexAuthStatus codex.LoginStatusRunner = codex.RunLoginStatus

// codexLoginProblem says that Codex has no login here, or "" if it has one or
// that cannot be told. A key in the environment is a login.
func codexLoginProblem(ctx context.Context) string {
	if codex.CredentialInEnv() {
		return ""
	}
	return rememberedVerdict(ctx, verdictFile("codex", "CODEX_HOME"), func(probe context.Context) (string, bool) {
		if codex.LoginRejected(probe, codexAuthStatus) {
			return "codex sin login; ejecuta `codex login` en esta máquina", true
		}
		return "", probe.Err() == nil
	})
}

// rememberedVerdict is the problem a harness's probe finds, reused for
// loginVerdictTTL. The probe says whether its answer is settled. One that
// failed or ran out of its own time is remembered too, as "": otherwise a CLI
// that never answers would cost every Hello the whole timeout. One cut short
// because the request ended proves nothing about the CLI and is not remembered.
func rememberedVerdict(ctx context.Context, file string, probe func(context.Context) (problem string, settled bool)) string {
	if problem, ok := readVerdict(file); ok {
		return problem
	}
	bounded, cancel := context.WithTimeout(ctx, loginStatusTimeout)
	defer cancel()
	problem, settled := probe(bounded)
	if file != "" && (settled || ctx.Err() == nil) {
		writeAtomically(file, []byte(problem))
	}
	return problem
}

// verdictFile is where the verdict of a harness is remembered, one per value of
// the variable that changes what its CLI reads (CLAUDE_CONFIG_DIR, CODEX_HOME).
// Empty if there is no cache directory.
func verdictFile(harness, configEnv string) string {
	cache, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(os.Getenv(configEnv)))
	return filepath.Join(cache, cacheDirName, harness+"-login-"+hex.EncodeToString(sum[:6]))
}

// readVerdict is the problem remembered in file, if it is recent enough.
func readVerdict(file string) (problem string, ok bool) {
	if file == "" {
		return "", false
	}
	info, err := os.Stat(file)
	if err != nil {
		return "", false
	}
	// A file from the future (a clock set back) is as unknown as an old one.
	if age := time.Since(info.ModTime()); age < 0 || age >= loginVerdictTTL {
		return "", false
	}
	data, err := os.ReadFile(file) //nolint:gosec // our own cache file
	return string(data), err == nil
}

func keychainProblem() string {
	if !overSSH() || runtime.GOOS != "darwin" || claude.CredentialInEnv() {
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
func (p *peer) refuseWithoutLogin(ctx context.Context, harness string) error {
	// Without the cancel of the request: a caller that hangs up does not turn the
	// probe into an unverified login, which would let the launch through.
	if problem := p.login(context.WithoutCancel(ctx), harness); problem != "" {
		return domain.NewError(domain.CodeHarnessUnavailable, fmt.Sprintf("peer %s: %s", hostname(), problem), nil)
	}
	return nil
}

func hostname() string {
	name, _ := os.Hostname()
	return name
}
