package doctor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// ShellPathTimeout bounds the shell asked for its PATH: a profile that hangs
// must not hold the request that triggered it.
const ShellPathTimeout = time.Second

// pipeGrace is how long after the shell is killed its output is still waited
// for: a descendant that kept the pipe must not hold the probe past its deadline.
const pipeGrace = 200 * time.Millisecond

const (
	pathBegin = "__CFLK_PATH__"
	pathEnd   = "__CFLK_END__"
)

// ShellPath is the PATH that `shell <args>` ("-c", "-lc") has, or empty if it
// cannot be had in time. What the profile prints around it is ignored: the value
// is the text between two markers.
func ShellPath(ctx context.Context, shell, args string) string {
	if !filepath.IsAbs(shell) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, ShellPathTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, args, `printf '\n`+pathBegin+`%s`+pathEnd+`\n' "$PATH"`) //nolint:gosec // the user's own shell, a fixed script
	// The shell leads its own group so that the deadline kills what the profile
	// started too, and WaitDelay ends the wait for a pipe some descendant holds.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = pipeGrace
	// A descendant that holds the pipe after the shell is done ends in
	// ErrWaitDelay: what was printed is whole, and is judged by its markers.
	out, err := cmd.Output()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return ""
	}
	_, rest, ok := strings.Cut(string(out), "\n"+pathBegin)
	if !ok {
		return ""
	}
	value, _, ok := strings.Cut(rest, pathEnd)
	if !ok {
		return ""
	}
	return value
}

// defaultShellPath asks $SHELL; a variable so that tests never do.
var defaultShellPath = func(ctx context.Context, args string) string {
	return ShellPath(ctx, os.Getenv("SHELL"), args)
}

// sshPath warns when the directory of cflk is not in the PATH that ssh gives a
// command: a peer runs `ssh host cflk peer`, which starts $SHELL -c, not the
// terminal of the user. The PATH of this process is no evidence: cflk completes
// it with the usual directories (see peerPath in cmd/cflk). If the shell cannot
// be asked there is nothing to say.
func (d *Doctor) sshPath(ctx context.Context) (Component, bool) {
	dir := d.o.ToolDir
	if dir == "" {
		exe, err := os.Executable()
		if err != nil {
			return Component{}, false
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		dir = filepath.Dir(exe)
	}
	probe := d.o.ShellPath
	if probe == nil {
		probe = defaultShellPath
	}
	var missing []string
	for _, args := range []string{"-c", "-lc"} {
		path := probe(ctx, args)
		if path == "" || containsDir(path, dir) {
			continue
		}
		missing = append(missing, map[string]string{"-c": "un comando de ssh", "-lc": "un shell de login"}[args])
	}
	if len(missing) == 0 {
		return Component{}, false
	}
	return Component{
		Name: "path:cflk", Status: ComponentWarn,
		Message: dir + " (donde está cflk) no está en el PATH de " + strings.Join(missing, " ni de ") + ": `ssh " + d.hostLabel() + " cflk` fallará",
		Action:  "añade " + dir + " al PATH en ~/.zshenv (zsh; $ZDOTDIR/.zshenv si ZDOTDIR está definido) o en ~/.bashrc (bash), antes de cualquier salida para shells no interactivos",
	}, true
}

func (d *Doctor) hostLabel() string {
	if d.o.Worker == "" {
		return "<máquina>"
	}
	return d.o.Worker
}

func containsDir(path, dir string) bool {
	for _, p := range filepath.SplitList(path) {
		if filepath.Clean(p) == filepath.Clean(dir) {
			return true
		}
	}
	return false
}
