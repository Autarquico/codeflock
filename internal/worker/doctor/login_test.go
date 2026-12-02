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

func TestATokenInTheEnvironmentIsALoginWithoutAStoredOne(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "set")
	d := doctor.New(doctor.Options{
		Host: newHost(t), Adapters: []harness.Adapter{claude.Adapter{}}, Worker: "box", DataDir: t.TempDir(), Disk: plenty, GOOS: "linux",
		Runtime:    func(context.Context) error { return nil },
		AuthStatus: func(context.Context) ([]byte, error) { return []byte(`{"loggedIn":false}`), nil },
	})
	if c := find(t, d.Check(t.Context()), "auth:claude-code"); c.Status != doctor.ComponentOK {
		t.Errorf("a key in the environment is a login: %+v", c)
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
