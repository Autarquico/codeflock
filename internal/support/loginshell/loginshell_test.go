package loginshell_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/support/loginshell"
)

func fakeShell(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fakesh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil { //nolint:gosec // a test script
		t.Fatal(err)
	}
	return path
}

// The shell that sshd starts does not inherit the PATH of the terminal that
// runs cflk: a probe that did would never see the directory a .zshrc adds.
func TestTheSSHDEnvironmentHidesThePathOfThisProcess(t *testing.T) {
	t.Setenv("PATH", "/terminal-only:/usr/bin")
	// The fake shell keeps what it inherited, as a real one does until its
	// startup files change it.
	shell := fakeShell(t, `printf '\n__CFLK_PATH__%s__CFLK_END__\n' "$PATH"`)
	if got := loginshell.Path(t.Context(), shell, "-c", nil); !strings.Contains(got, "/terminal-only") {
		t.Fatalf("a nil env is this process's: %q", got)
	}
	if got := loginshell.Path(t.Context(), shell, "-c", loginshell.SSHDEnv(shell)); got != loginshell.SSHDPath {
		t.Errorf("PATH = %q, want the sshd default %q", got, loginshell.SSHDPath)
	}
	env := strings.Join(loginshell.SSHDEnv(shell), "\n")
	for _, key := range []string{"HOME=", "USER=", "LOGNAME=", "SHELL=" + shell, "SSH_CLIENT="} {
		if !strings.Contains(env, key) {
			t.Errorf("sshd environment lacks %s", key)
		}
	}
}

func TestCommandIsWhatTheShellFindsAndTellsNotAskedFromNotFound(t *testing.T) {
	found := fakeShell(t, `printf '\n__CFLK_PATH__%s__CFLK_END__\n' "/opt/bin/cflk"`)
	if got, ok := loginshell.Command(t.Context(), found, "-c", nil, "cflk"); !ok || got != "/opt/bin/cflk" {
		t.Errorf("found = %q, %v", got, ok)
	}
	none := fakeShell(t, `printf '\n__CFLK_PATH__%s__CFLK_END__\n' ""`)
	if got, ok := loginshell.Command(t.Context(), none, "-c", nil, "cflk"); !ok || got != "" {
		t.Errorf("not found = %q, %v", got, ok)
	}
	if _, ok := loginshell.Command(t.Context(), fakeShell(t, "exit 3"), "-c", nil, "cflk"); ok {
		t.Error("a shell that fails was taken as an answer")
	}
}

// A command over ssh starts in the account's home, not where cflk was run.
func TestTheSSHDShellStartsInTheHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	shell := fakeShell(t, `printf '\n__CFLK_PATH__%s__CFLK_END__\n' "$(pwd -P)"`)
	want, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	if got := loginshell.Path(t.Context(), shell, "-c", loginshell.SSHDEnv(shell)); got != want {
		t.Errorf("the shell ran in %q, want %q", got, want)
	}
}

// sshd goes on in / when the account's home does not exist; so does the probe,
// instead of failing to start the shell.
func TestTheSSHDShellStartsInTheRootWithoutAHome(t *testing.T) {
	t.Setenv("HOME", filepath.Join(t.TempDir(), "gone"))
	shell := fakeShell(t, `printf '\n__CFLK_PATH__%s__CFLK_END__\n' "$(pwd -P)"`)
	got, ok := loginshell.Eval(t.Context(), shell, "-c", loginshell.SSHDEnv(shell), `"$(pwd -P)"`)
	if !ok || got != "/" {
		t.Errorf("the shell ran in %q (answered %v), want /", got, ok)
	}
}
