package doctor

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/Autarquico/codeflock/internal/support/loginshell"
)

// sshdShell asks $SHELL for `command -v cflk` as sshd would start it: with the
// environment sshd gives and none of this process's, since the terminal that
// runs the doctor has a PATH its profile built. A variable so that tests never
// ask the real one.
var sshdShell = func(ctx context.Context, args, name string) (string, bool) {
	shell := os.Getenv("SHELL")
	env := loginshell.SSHDEnv(shell)
	if env == nil { // nil would be this process's environment
		return "", false
	}
	return loginshell.Command(ctx, shell, args, env, name)
}

// sshdCredential is whether CLAUDE_CODE_OAUTH_TOKEN or ANTHROPIC_API_KEY is set
// in the shell sshd starts for `ssh host cmd`, which is where a delegated Job
// gets its environment: a key exported only in the terminal's profile is not
// there. Only whether one is set is printed, never its value. A variable so
// that tests never ask the real shell.
var sshdCredential = askSSHDCredential

func askSSHDCredential(ctx context.Context) (set, asked bool) {
	shell := os.Getenv("SHELL")
	env := loginshell.SSHDEnv(shell)
	if env == nil { // nil would be this process's environment
		return false, false
	}
	// Only an exported variable reaches claude: one the startup files set
	// without export lives in the shell alone.
	value, asked := loginshell.Eval(ctx, shell, "-c", env, `"$(env | grep -q -e '^CLAUDE_CODE_OAUTH_TOKEN=.' -e '^ANTHROPIC_API_KEY=.' && echo 1)"`)
	return value != "", asked
}

// sshPath warns when `ssh host cflk` would not run this binary: a peer runs
// that, which starts $SHELL -c, not the terminal of the user. What counts is
// that the shell finds a cflk that is this very file (a Homebrew link to its
// Cellar is). If the shell cannot be asked, or finds something that is no file
// (a function, an alias), there is nothing to say.
func (d *Doctor) sshPath(ctx context.Context) (Component, bool) {
	exe, err := os.Executable()
	if err != nil {
		return Component{}, false
	}
	self, err := os.Stat(exe)
	if err != nil {
		return Component{}, false
	}
	ask := d.o.ShellCommand
	if ask == nil {
		ask = sshdShell
	}
	var missing []string
	for _, args := range []string{"-c", "-lc"} {
		found, asked := ask(ctx, args, "cflk")
		if !asked || (found != "" && !filepath.IsAbs(found)) {
			continue
		}
		if found != "" {
			if other, err := os.Stat(found); err == nil && os.SameFile(self, other) {
				continue
			}
		}
		missing = append(missing, map[string]string{"-c": "un comando de ssh", "-lc": "un shell de login"}[args])
	}
	if len(missing) == 0 {
		return Component{}, false
	}
	dir := filepath.Dir(exe)
	return Component{
		Name: "path:cflk", Status: ComponentWarn,
		Message: "este cflk (" + dir + ") no es el que encuentra " + strings.Join(missing, " ni ") + ": `ssh " + d.hostLabel() + " cflk` fallará",
		Action:  "añade " + dir + " al PATH en ~/.zshenv (zsh; $ZDOTDIR/.zshenv si ZDOTDIR está definido) o en ~/.bashrc (bash), antes de cualquier salida para shells no interactivos",
	}, true
}

func (d *Doctor) hostLabel() string {
	if d.o.Worker == "" {
		return "<máquina>"
	}
	return d.o.Worker
}
