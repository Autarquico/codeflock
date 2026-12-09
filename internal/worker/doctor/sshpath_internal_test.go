package doctor

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/support/loginshell"
)

// The probe of the credential asks the shell sshd starts, which never inherits
// this process's environment: a key exported only in the terminal's profile is
// not there, one the shell's own startup sets is.
func TestTheSSHDCredentialIsTheShellsNotThisProcesss(t *testing.T) {
	// Real shells: a loaded machine must not turn an answer into a timeout.
	timeout := loginshell.Timeout
	loginshell.Timeout = 10 * time.Second
	t.Cleanup(func() { loginshell.Timeout = timeout })
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "from-the-terminal")
	shell := func(startup string) string {
		path := filepath.Join(t.TempDir(), "fakesh")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+startup+"exec /bin/sh \"$@\"\n"), 0o700); err != nil { //nolint:gosec // a test script
			t.Fatal(err)
		}
		return path
	}
	t.Setenv("SHELL", shell(""))
	if set, asked := askSSHDCredential(t.Context()); set || !asked {
		t.Errorf("only in this process: set=%v asked=%v, want false, true", set, asked)
	}
	t.Setenv("SHELL", shell("export CLAUDE_CODE_OAUTH_TOKEN=from-zshenv\n"))
	if set, asked := askSSHDCredential(t.Context()); !set || !asked {
		t.Errorf("set by the shell: set=%v asked=%v, want true, true", set, asked)
	}
	// The command runs in the very shell whose startup set the variable, as
	// with a .zshenv: the variable is there, but not in the environment.
	t.Setenv("SHELL", shell("CLAUDE_CODE_OAUTH_TOKEN=not-exported\neval \"$2\"\nexit\n"))
	if set, asked := askSSHDCredential(t.Context()); set || !asked {
		t.Errorf("set but not exported, so claude never gets it: set=%v asked=%v, want false, true", set, asked)
	}
	t.Setenv("SHELL", "sh")
	if _, asked := askSSHDCredential(t.Context()); asked {
		t.Error("a SHELL that is no path was asked")
	}
}
