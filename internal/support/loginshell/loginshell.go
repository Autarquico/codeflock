// Package loginshell asks the shell of the user a question and reads the answer
// from between two markers, so that what the profile prints around it is
// ignored.
package loginshell

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// DefaultTimeout bounds the shell: a profile that hangs must not hold the request that
// triggered it.
const DefaultTimeout = time.Second

// Timeout is DefaultTimeout; only this package's tests lengthen it.
var Timeout = DefaultTimeout

// pipeGrace is how long after the shell is killed its output is still waited
// for: a descendant that kept the pipe must not hold the probe past its deadline.
const pipeGrace = 200 * time.Millisecond

// SSHDPath is the PATH sshd gives the command it runs.
var SSHDPath = sshdPath(runtime.GOOS)

// sshdPath is the PATH sshd gives a command: OpenSSH's default on macOS, and
// with /usr/local/bin first as the Linux distributions build it.
func sshdPath(goos string) string {
	if goos == "linux" {
		return "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	}
	return "/usr/bin:/bin:/usr/sbin:/sbin"
}

const (
	begin = "__CFLK_PATH__"
	end   = "__CFLK_END__"
)

// SSHDEnv is the environment sshd starts a command with: what it sets from the
// account and its default PATH, and nothing of the process that asks. It is nil
// if the account cannot be known.
func SSHDEnv(shell string) []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	name := os.Getenv("USER")
	if name == "" {
		u, err := user.Current()
		if err != nil {
			return nil
		}
		name = u.Username
	}
	// SSH_CLIENT is what makes bash read ~/.bashrc for a command over ssh.
	return []string{
		"HOME=" + home, "USER=" + name, "LOGNAME=" + name, "SHELL=" + shell, "PATH=" + SSHDPath,
		"SSH_CLIENT=127.0.0.1 0 22",
	}
}

// Path is the PATH that `shell <args>` ("-c", "-lc") has, or empty if it cannot
// be had in time. env is the environment of the shell; nil is this process's.
func Path(ctx context.Context, shell, args string, env []string) string {
	value, _ := Eval(ctx, shell, args, env, `"$PATH"`)
	return value
}

// Command is what `command -v name` prints in `shell <args>`: empty if the shell
// does not find it. ok is false if the shell could not be asked. name is ours,
// never the user's.
func Command(ctx context.Context, shell, args string, env []string, name string) (found string, ok bool) {
	return Eval(ctx, shell, args, env, `"$(command -v `+name+`)"`)
}

// Eval is the value of expr (a shell word) in `shell <args>`; ok says the shell
// answered in time.
func Eval(ctx context.Context, shell, args string, env []string, expr string) (value string, ok bool) {
	if !filepath.IsAbs(shell) {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, args, `printf '\n`+begin+`%s`+end+`\n' `+expr) //nolint:gosec // the user's own shell, a script of ours
	cmd.Env = env
	cmd.Dir = startDir(env)
	// The shell leads its own group so that the deadline kills what the profile
	// started too, and WaitDelay ends the wait for a pipe some descendant holds.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = pipeGrace
	// A descendant that holds the pipe after the shell is done ends in
	// ErrWaitDelay: what was printed is whole, and is judged by its markers.
	out, err := cmd.Output()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return "", false
	}
	_, rest, found := strings.Cut(string(out), "\n"+begin)
	if !found {
		return "", false
	}
	value, _, found = strings.Cut(rest, end)
	return value, found
}

// startDir is where sshd would start the command: the account's home, or / if
// that is not a directory (sshd goes on there), never whatever directory asked.
// A nil env is this process's, and so is its HOME.
func startDir(env []string) string {
	home := ""
	if env == nil {
		home = os.Getenv("HOME")
	}
	for _, kv := range env {
		if v, found := strings.CutPrefix(kv, "HOME="); found {
			home = v
		}
	}
	if info, err := os.Stat(home); home != "" && err == nil && info.IsDir() { //nolint:gosec // the account's own home
		return home
	}
	return "/"
}
