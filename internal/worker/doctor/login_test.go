package doctor_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/adapters/harness"
	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/worker/doctor"
)

func TestClaudeLoginIsJudgedByClaudeAuthStatus(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	cases := []struct {
		name    string
		status  string // stdout of claude auth status
		err     error  // the command cannot run
		want    string
		message string
	}{
		{name: "active", status: `{"loggedIn":true,"loginExpiresAt":"2999-01-01T00:00:00Z"}`, want: doctor.ComponentOK, message: "validez en el servicio sin verificar"},
		{name: "expired", status: `{"loggedIn":true,"loginExpiresAt":"2020-01-01T00:00:00Z","email":"someone@example.com"}`, want: doctor.ComponentFail, message: "caducó"},
		{name: "closed", status: `{"loggedIn":false}`, want: doctor.ComponentFail, message: "sin sesión"},
		{name: "unreadable", status: "nope", want: doctor.ComponentOK, message: "validez sin verificar"},
		{name: "cannot run", err: errors.New("boom"), want: doctor.ComponentOK, message: "validez sin verificar"},
		{name: "timeout", err: context.DeadlineExceeded, want: doctor.ComponentOK, message: "validez sin verificar"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			writeFile(t, filepath.Join(h.home, ".claude", ".credentials.json"), `{}`)
			d := doctor.New(doctor.Options{
				Host: h, Adapters: []harness.Adapter{claude.Adapter{}}, Worker: "box", DataDir: t.TempDir(), Disk: plenty, GOOS: "linux",
				Runtime:    func(context.Context) error { return nil },
				AuthStatus: func(context.Context) ([]byte, error) { return []byte(tc.status), tc.err },
			})
			c := find(t, d.Check(t.Context()), "auth:claude-code")
			if c.Status != tc.want || !strings.Contains(c.Message, tc.message) || strings.Contains(c.Message+c.Action, "someone") {
				t.Errorf("auth = %+v, want %s containing %q", c, tc.want, tc.message)
			}
			if tc.want == doctor.ComponentFail && c.Action != "claude auth login en box" {
				t.Errorf("action %q", c.Action)
			}
		})
	}
}

// A delegated Job starts with the environment sshd gives, not the terminal's
// that runs the doctor: a token or key is a login only if that shell has it.
func TestATokenInTheEnvironmentIsALoginWithoutAStoredOne(t *testing.T) {
	cases := []struct {
		name     string
		process  string // ANTHROPIC_API_KEY of the doctor's own process
		sshd     bool   // the shell sshd starts has a token or key
		asked    bool   // that shell answered
		want     string
		contains string
	}{
		{name: "in the shell of ssh", sshd: true, asked: true, want: doctor.ComponentOK, contains: "entorno de ssh"},
		{name: "in both", process: "sk-CANARY-7f3a", sshd: true, asked: true, want: doctor.ComponentOK, contains: "entorno de ssh"},
		{name: "only in this terminal", process: "sk-CANARY-7f3a", asked: true, want: doctor.ComponentFail, contains: "solo en el entorno de este terminal"},
		{name: "in this terminal, ssh not asked", process: "sk-CANARY-7f3a", want: doctor.ComponentWarn, contains: "no se pudo comprobar"},
		{name: "nowhere", asked: true, want: doctor.ComponentFail, contains: "sin login"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
			t.Setenv("ANTHROPIC_API_KEY", tc.process)
			d := doctor.New(doctor.Options{
				Host: newHost(t), Adapters: []harness.Adapter{claude.Adapter{}}, Worker: "box", DataDir: t.TempDir(), Disk: plenty, GOOS: "linux",
				Runtime:         func(context.Context) error { return nil },
				AuthStatus:      func(context.Context) ([]byte, error) { return []byte(`{"loggedIn":false}`), nil },
				ShellCredential: func(context.Context) (bool, bool) { return tc.sshd, tc.asked },
			})
			c := find(t, d.Check(t.Context()), "auth:claude-code")
			if c.Status != tc.want || !strings.Contains(c.Message, tc.contains) || strings.Contains(c.Message+c.Action, "CANARY") {
				t.Errorf("auth = %+v, want %s containing %q", c, tc.want, tc.contains)
			}
			if tc.want != doctor.ComponentOK && !strings.Contains(c.Action, "box") {
				t.Errorf("action %q", c.Action)
			}
		})
	}
}

// A stored login still counts when the key is only in this terminal: the Job
// has the login even without it.
func TestAStoredLoginStandsWhenTheKeyIsOnlyInThisTerminal(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "set")
	h := newHost(t)
	writeFile(t, filepath.Join(h.home, ".claude", ".credentials.json"), `{}`)
	d := doctor.New(doctor.Options{
		Host: h, Adapters: []harness.Adapter{claude.Adapter{}}, Worker: "box", DataDir: t.TempDir(), Disk: plenty, GOOS: "linux",
		Runtime: func(context.Context) error { return nil },
		AuthStatus: func(context.Context) ([]byte, error) {
			return []byte(`{"loggedIn":true,"loginExpiresAt":"2999-01-01T00:00:00Z"}`), nil
		},
		ShellCredential: func(context.Context) (bool, bool) { return false, true },
	})
	if c := find(t, d.Check(t.Context()), "auth:claude-code"); c.Status != doctor.ComponentOK || !strings.Contains(c.Message, "vigente") {
		t.Errorf("auth = %+v", c)
	}
}

func TestIsolationAdviceDoesNotMentionAWorker(t *testing.T) {
	c := find(t, newDoctor(t, newHost(t), claude.Adapter{}).Check(t.Context()), "isolation:claude-code")
	if strings.Contains(c.Action, "Worker") || !strings.Contains(c.Action, "box") {
		t.Errorf("action = %q", c.Action)
	}
}

func TestDoctorWarnsUnlessSSHFindsThisVeryCflk(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// A Homebrew-like install: the shell finds a link to this binary.
	link := filepath.Join(t.TempDir(), "cflk")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	unasked := map[string]bool{}
	check := func() doctor.Component {
		d := doctor.New(doctor.Options{
			Host: newHost(t), Worker: "mini", DataDir: t.TempDir(), Disk: plenty, GOOS: "linux",
			Runtime: func(context.Context) error { return nil },
			ShellCommand: func(_ context.Context, args, _ string) (string, bool) {
				return found[args], !unasked[args]
			},
		})
		for _, c := range d.Check(t.Context()) {
			if c.Name == "path:cflk" {
				return c
			}
		}
		return doctor.Component{}
	}
	found["-c"], found["-lc"] = link, link
	if c := check(); c.Name != "" {
		t.Errorf("the shell finds a link to this binary: %+v", c)
	}
	unasked["-c"], unasked["-lc"] = true, true
	if c := check(); c.Name != "" {
		t.Errorf("nothing is known when the shell cannot be asked: %+v", c)
	}
	unasked["-c"], unasked["-lc"] = false, false
	found["-c"], found["-lc"] = "", link
	c := check()
	if c.Status != doctor.ComponentWarn || !strings.Contains(c.Message, "un comando de ssh") || strings.Contains(c.Message, "login") || !strings.Contains(c.Action, ".zshenv") {
		t.Errorf("missing from ssh commands: %+v", c)
	}
	other := filepath.Join(t.TempDir(), "cflk")
	writeFile(t, other, "#!/bin/sh\n")
	found["-c"], found["-lc"] = other, other
	if c := check(); !strings.Contains(c.Message, "un shell de login") {
		t.Errorf("another cflk found: %+v", c)
	}
}
