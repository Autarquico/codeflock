package doctor_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/worker/doctor"
)

func TestClaudeLoginIsJudgedByClaudeAuthStatus(t *testing.T) {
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
			h.commands["claude"] = 0
			h.outputs = map[string]string{"claude": tc.status}
			h.errs = map[string]error{"claude": tc.err}
			c := find(t, newDoctor(t, h, claude.Adapter{}).Check(t.Context()), "auth:claude-code")
			if c.Status != tc.want || !strings.Contains(c.Message, tc.message) || strings.Contains(c.Message+c.Action, "someone") {
				t.Errorf("auth = %+v, want %s containing %q", c, tc.want, tc.message)
			}
			if tc.want == doctor.ComponentFail && c.Action != "claude login en box" {
				t.Errorf("action %q", c.Action)
			}
		})
	}
}

func TestIsolationAdviceDoesNotMentionAWorker(t *testing.T) {
	c := find(t, newDoctor(t, newHost(t), claude.Adapter{}).Check(t.Context()), "isolation:claude-code")
	if strings.Contains(c.Action, "Worker") || !strings.Contains(c.Action, "box") {
		t.Errorf("action = %q", c.Action)
	}
}

func TestDoctorWarnsWhenSSHDoesNotSeeTheDirectoryOfCflk(t *testing.T) {
	paths := map[string]string{}
	check := func() doctor.Component {
		d := doctor.New(doctor.Options{
			Host: newHost(t), Worker: "mini", DataDir: t.TempDir(), Disk: plenty, GOOS: "linux", ToolDir: "/home/u/.local/bin",
			Runtime:   func(context.Context) error { return nil },
			ShellPath: func(_ context.Context, args string) string { return paths[args] },
		})
		for _, c := range d.Check(t.Context()) {
			if c.Name == "path:cflk" {
				return c
			}
		}
		return doctor.Component{}
	}
	paths["-c"], paths["-lc"] = "/usr/bin:/home/u/.local/bin", "/usr/bin:/home/u/.local/bin"
	if c := check(); c.Name != "" {
		t.Errorf("cflk is in both PATHs: %+v", c)
	}
	paths["-c"], paths["-lc"] = "", ""
	if c := check(); c.Name != "" {
		t.Errorf("nothing is known when the shell cannot be asked: %+v", c)
	}
	paths["-c"], paths["-lc"] = "/usr/bin:/bin", "/usr/bin:/home/u/.local/bin"
	c := check()
	if c.Status != doctor.ComponentWarn || !strings.Contains(c.Message, "un comando de ssh") || strings.Contains(c.Message, "login") ||
		!strings.Contains(c.Action, ".zshenv") || !strings.Contains(c.Action, "/home/u/.local/bin") {
		t.Errorf("missing from ssh commands: %+v", c)
	}
	paths["-c"], paths["-lc"] = "/usr/bin", "/usr/bin"
	if c := check(); !strings.Contains(c.Message, "un shell de login") {
		t.Errorf("missing from both: %+v", c)
	}
}
