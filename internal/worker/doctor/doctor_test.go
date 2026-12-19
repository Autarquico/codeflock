package doctor_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Autarquico/codeflock/internal/adapters/harness"
	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
	"github.com/Autarquico/codeflock/internal/adapters/harness/command"
	"github.com/Autarquico/codeflock/internal/support/appfirewall"
	"github.com/Autarquico/codeflock/internal/support/clock"
	"github.com/Autarquico/codeflock/internal/worker/doctor"
	"github.com/Autarquico/codeflock/internal/worker/sysinfo"
)

const secretValue = "sk-ant-oat01-TOP-SECRET-VALUE" //nolint:gosec // a fake token the tests must never see leaked

// host is a machine in a temporary home, with the binaries it is told it has.
type host struct {
	home     string
	binaries map[string]bool
	// commands maps the argv[0] of a command to its exit code; one that is not
	// there cannot run.
	commands map[string]int
	// outputs replaces the stdout of a command; errs makes it fail to run.
	outputs map[string]string
	errs    map[string]error
	ran     [][]string
}

func (h *host) Home() string           { return h.home }
func (h *host) Environ() []string      { return []string{"HOME=" + h.home} }
func (h *host) Getenv(k string) string { return map[string]string{"HOME": h.home}[k] }
func (h *host) Clock() clock.Clock     { return clock.Real{} }
func (h *host) LookPath(f string) (string, error) {
	if h.binaries[f] {
		return "/usr/bin/" + f, nil
	}
	return "", exec.ErrNotFound
}

func (h *host) Run(_ context.Context, c harness.Cmd) (harness.CmdResult, error) {
	h.ran = append(h.ran, c.Argv)
	if err := h.errs[c.Argv[0]]; err != nil {
		return harness.CmdResult{}, err
	}
	code, ok := h.commands[c.Argv[0]]
	if out, set := h.outputs[c.Argv[0]]; set && ok {
		return harness.CmdResult{ExitCode: code, Stdout: []byte(out)}, nil
	}
	if !ok {
		return harness.CmdResult{}, exec.ErrNotFound
	}
	return harness.CmdResult{ExitCode: code, Stdout: []byte("git version 2.50.0\n" + secretValue)}, nil
}

func newHost(t *testing.T) *host {
	t.Helper()
	return &host{home: t.TempDir(), binaries: map[string]bool{"claude": true, "codex": true}, commands: map[string]int{"git": 0}}
}

func plenty(string) (sysinfo.Disk, error) {
	return sysinfo.Disk{FreeBytes: 60, TotalBytes: 100}, nil
}

func newDoctor(t *testing.T, h *host, adapters ...harness.Adapter) *doctor.Doctor {
	t.Helper()
	return doctor.New(doctor.Options{
		Host: h, Adapters: adapters, Worker: "box", DataDir: t.TempDir(),
		Runtime: func(context.Context) error { return nil }, Disk: plenty, GOOS: "linux",
	})
}

func find(t *testing.T, cs []doctor.Component, name string) doctor.Component {
	t.Helper()
	for _, c := range cs {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no component %q in %+v", name, cs)
	return doctor.Component{}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGlobalChecks(t *testing.T) {
	h := newHost(t)
	d := newDoctor(t, h)
	cs := d.Check(t.Context())
	for _, name := range []string{"runtime", "git", "disk"} {
		if c := find(t, cs, name); c.Status != doctor.ComponentOK {
			t.Errorf("%s = %+v, want ok", name, c)
		}
	}
	if got := find(t, cs, "git").Message; got != "git version 2.50.0" {
		t.Errorf("git message %q: only the first line of the output is kept", got)
	}
}

func TestRuntimeAndGitFail(t *testing.T) {
	h := newHost(t)
	delete(h.commands, "git")
	d := doctor.New(doctor.Options{
		Host: h, Worker: "box", DataDir: t.TempDir(), Disk: plenty,
		Runtime: func(context.Context) error { return errors.New("tmux: not available") },
	})
	cs := d.Check(t.Context())
	rt, git := find(t, cs, "runtime"), find(t, cs, "git")
	if rt.Status != doctor.ComponentFail || !strings.Contains(rt.Action, "tmux") || !strings.Contains(rt.Action, "box") {
		t.Errorf("runtime = %+v", rt)
	}
	if git.Status != doctor.ComponentFail || !strings.Contains(git.Action, "git") {
		t.Errorf("git = %+v", git)
	}
	if doctor.Failing(cs) != 2 {
		t.Errorf("failing %d", doctor.Failing(cs))
	}
}

func TestDiskFailsBelowTheThresholdAndRecoversWithHysteresis(t *testing.T) {
	free := uint64(25)
	h := newHost(t)
	d := doctor.New(doctor.Options{
		Host: h, Worker: "box", DataDir: t.TempDir(),
		Runtime: func(context.Context) error { return nil },
		Disk:    func(string) (sysinfo.Disk, error) { return sysinfo.Disk{FreeBytes: free, TotalBytes: 100}, nil },
	})
	status := func() string { return find(t, d.Check(t.Context()), "disk").Status }
	for _, step := range []struct {
		free uint64
		want string
	}{
		{25, doctor.ComponentOK},
		{19, doctor.ComponentFail},
		{20, doctor.ComponentFail},
		{21, doctor.ComponentFail},
		{22, doctor.ComponentOK},
		{21, doctor.ComponentOK},
		{19, doctor.ComponentFail},
	} {
		free = step.free
		if got := status(); got != step.want {
			t.Fatalf("free %d%%: %s, want %s", step.free, got, step.want)
		}
	}
	free = 19
	if c := find(t, d.Check(t.Context()), "disk"); !strings.Contains(c.Action, "libera espacio") {
		t.Errorf("action %q", c.Action)
	}
}

func TestDiskThresholdInBytes(t *testing.T) {
	threshold, err := doctor.ParseThreshold("50GiB")
	if err != nil {
		t.Fatal(err)
	}
	const gib = 1 << 30
	d := doctor.New(doctor.Options{
		Host: newHost(t), DataDir: t.TempDir(), MinFree: threshold, Runtime: func(context.Context) error { return nil },
		Disk: func(string) (sysinfo.Disk, error) {
			return sysinfo.Disk{FreeBytes: 40 * gib, TotalBytes: 1000 * gib}, nil
		},
	})
	if c := find(t, d.Check(t.Context()), "disk"); c.Status != doctor.ComponentFail {
		t.Errorf("40GiB free of a 50GiB minimum = %+v", c)
	}
}

func TestDiskThatCannotBeMeasuredWarns(t *testing.T) {
	d := doctor.New(doctor.Options{
		Host: newHost(t), DataDir: t.TempDir(), Runtime: func(context.Context) error { return nil },
		Disk: func(string) (sysinfo.Disk, error) { return sysinfo.Disk{}, errors.New("statfs") },
	})
	if c := find(t, d.Check(t.Context()), "disk"); c.Status != doctor.ComponentWarn {
		t.Errorf("disk = %+v", c)
	}
}

func TestHarnessNotInstalledIsNotOffered(t *testing.T) {
	h := newHost(t)
	h.binaries = nil
	d := newDoctor(t, h, claude.Adapter{}, codex.Adapter{})
	for _, c := range d.Check(t.Context()) {
		if strings.Contains(c.Name, ":") {
			t.Errorf("%+v for a harness that is not installed", c)
		}
	}
}

func TestClaudeAuth(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	login := func(t *testing.T, h *host) {
		writeFile(t, filepath.Join(h.home, ".claude", ".credentials.json"), `{"token":"`+secretValue+`"}`)
	}
	cases := []struct {
		name   string
		goos   string
		setup  func(t *testing.T, h *host)
		want   string
		action string
	}{
		{name: "nothing", want: doctor.ComponentFail, action: "claude auth login en box"},
		{name: "credentials file", want: doctor.ComponentOK, setup: func(t *testing.T, h *host) { login(t, h) }},
		{name: "only in the keychain on macOS, which ssh cannot read", goos: "darwin", want: doctor.ComponentWarn, setup: func(_ *testing.T, h *host) { h.commands["security"] = 0 }, action: "exporta CLAUDE_CODE_OAUTH_TOKEN (de `claude setup-token`) o ANTHROPIC_API_KEY en ~/.zshenv (zsh; $ZDOTDIR/.zshenv si ZDOTDIR está definido) o en ~/.bashrc (bash) en box"},
		{name: "keychain and credentials file on macOS", goos: "darwin", want: doctor.ComponentOK, setup: func(t *testing.T, h *host) { h.commands["security"] = 0; login(t, h) }},
		{name: "no keychain item on macOS", goos: "darwin", want: doctor.ComponentFail, setup: func(_ *testing.T, h *host) { h.commands["security"] = 44 }, action: "claude auth login en box"},
		{name: "keychain is not asked on linux", goos: "linux", want: doctor.ComponentFail, setup: func(_ *testing.T, h *host) { h.commands["security"] = 0 }, action: "claude auth login en box"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			if tc.setup != nil {
				tc.setup(t, h)
			}
			goos := tc.goos
			if goos == "" {
				goos = "linux"
			}
			d := doctor.New(doctor.Options{
				Host: h, Adapters: []harness.Adapter{claude.Adapter{}}, Worker: "box", DataDir: t.TempDir(), GOOS: goos,
				Runtime: func(context.Context) error { return nil }, Disk: plenty,
			})
			c := find(t, d.Check(t.Context()), "auth:claude-code")
			if c.Status != tc.want || c.Action != tc.action {
				t.Errorf("auth = %+v, want %s / %q", c, tc.want, tc.action)
			}
			if strings.Contains(c.Message+c.Action, secretValue) {
				t.Errorf("the check revealed a secret: %+v", c)
			}
			if tc.goos == "darwin" {
				i := slices.IndexFunc(h.ran, func(argv []string) bool { return argv[0] == "security" })
				if i < 0 || slices.Contains(h.ran[i], "-w") || slices.Contains(h.ran[i], "-g") {
					t.Errorf("keychain commands = %v: must ask for existence only", h.ran)
				}
			}
		})
	}
}

func TestCodexAuth(t *testing.T) {
	h := newHost(t)
	d := newDoctor(t, h, codex.Adapter{})
	c := find(t, d.Check(t.Context()), "auth:codex")
	if c.Status != doctor.ComponentFail || c.Action != "codex login en box" {
		t.Errorf("without auth.json: %+v", c)
	}
	writeFile(t, filepath.Join(h.home, ".codex", "auth.json"), `{"OPENAI_API_KEY":"`+secretValue+`"}`)
	c = find(t, d.Check(t.Context()), "auth:codex")
	if c.Status != doctor.ComponentOK || strings.Contains(c.Message+c.Action, secretValue) {
		t.Errorf("with auth.json: %+v", c)
	}
}

func TestCodexHooksComponentAppearsOnlyWithAHooksFile(t *testing.T) {
	h := newHost(t)
	d := newDoctor(t, h, codex.Adapter{})
	if c, found := findOpt(d.Check(t.Context()), "hooks:codex"); found {
		t.Errorf("without hooks.json: %+v", c)
	}
	writeFile(t, filepath.Join(h.home, ".codex", "hooks.json"), `{}`)
	c := find(t, d.Check(t.Context()), "hooks:codex")
	if c.Status != doctor.ComponentOK || !strings.Contains(c.Message, "sin hooks") {
		t.Errorf("with hooks.json: %+v", c)
	}
}

// sharedClaude is claude-code without ConfigIsolation: it runs on the
// configuration of the host.
type sharedClaude struct{ claude.Adapter }

func (a sharedClaude) Capabilities() harness.Capabilities {
	c := a.Adapter.Capabilities()
	c.ConfigIsolation = false
	return c
}

func TestHarnessConfigIssuesFailOnlyWithoutIsolation(t *testing.T) {
	h := newHost(t)
	writeFile(t, filepath.Join(h.home, ".claude", "settings.json"), "{not json")
	d := newDoctor(t, h, sharedClaude{})
	cs := d.Check(t.Context())
	if c := find(t, cs, "harness:claude-code"); c.Status != doctor.ComponentFail || c.Action == "" {
		t.Errorf("harness = %+v", c)
	}
	if doctor.Failing(cs) == 0 {
		t.Error("an invalid configuration must fail the check")
	}
	// With ConfigIsolation each Run gets its own configuration: the host's is
	// only worth a warning.
	isolated := newDoctor(t, h, claude.Adapter{})
	if c := find(t, isolated.Check(t.Context()), "harness:claude-code"); c.Status != doctor.ComponentWarn {
		t.Errorf("isolated harness = %+v, want warn", c)
	}
	h2 := newHost(t)
	d2 := newDoctor(t, h2, claude.Adapter{})
	if c := find(t, d2.Check(t.Context()), "harness:claude-code"); c.Status != doctor.ComponentOK {
		t.Errorf("clean config = %+v", c)
	}
}

func TestCheckTextsFitATerminal(t *testing.T) {
	d := doctor.New(doctor.Options{
		Host: newHost(t), Worker: "box", DataDir: t.TempDir(),
		Runtime: func(context.Context) error { return errors.New("tmux\x1b[2J broke\n" + strings.Repeat("x", 1000)) }, Disk: plenty,
	})
	rt := find(t, d.Check(t.Context()), "runtime")
	for _, s := range []string{rt.Name, rt.Message, rt.Action} {
		if len(s) > doctor.MaxText || !utf8.ValidString(s) || strings.ContainsAny(s, "\n\x1b") {
			t.Errorf("%q", s)
		}
	}
	if !strings.HasSuffix(rt.Message, "…") {
		t.Errorf("a long text ends in an ellipsis: %q", rt.Message)
	}
}

func TestClean(t *testing.T) {
	if got := doctor.Clean("a\nb\u202ec"); got != "a?b?c" {
		t.Errorf("got %q", got)
	}
	long := strings.Repeat("é", 200)
	if got := doctor.Clean(long); len(got) > doctor.MaxText || !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
		t.Errorf("got %d bytes %q", len(got), got)
	}
}

// unisolated is Claude Code as a harness that runs under the configuration of the host.
type unisolated struct{ claude.Adapter }

func (unisolated) Capabilities() harness.Capabilities { return harness.Capabilities{} }

func TestBypassWithoutIsolationWarns(t *testing.T) {
	h := newHost(t)
	d := newDoctor(t, h, unisolated{})
	if _, ok := findOpt(d.Check(t.Context()), "isolation:claude-code"); ok {
		t.Error("warned without a bypass")
	}
	writeFile(t, filepath.Join(h.home, ".claude", "settings.json"), `{"permissions":{"defaultMode":"bypassPermissions"}}`)
	cs := d.Check(t.Context())
	c, ok := findOpt(cs, "isolation:claude-code")
	if !ok || c.Status != doctor.ComponentWarn || c.Action == "" {
		t.Fatalf("component = %+v, %v", c, ok)
	}
	writeFile(t, filepath.Join(h.home, ".claude", ".credentials.json"), "{}")
	if n := doctor.Failing(d.Check(t.Context())); n != 0 {
		t.Errorf("%d component(s) fail: the bypass is a warning", n)
	}
}

func TestBypassIsOnlyAWarningForAHarnessThatIsolatesItsConfig(t *testing.T) {
	h := newHost(t)
	writeFile(t, filepath.Join(h.home, ".claude", "settings.json"), `{"permissions":{"defaultMode":"bypassPermissions"}}`)
	d := newDoctor(t, h, claude.Adapter{})
	c, ok := findOpt(d.Check(t.Context()), "isolation:claude-code")
	if !ok || strings.Contains(c.Message, "bypass)") {
		t.Errorf("the host configuration is not read by its Runs: %+v, %v", c, ok)
	}
}

func TestPreapprovedPermissionsOnTheHostWarn(t *testing.T) {
	for _, a := range []harness.Adapter{claude.Adapter{}, codex.Adapter{}} {
		h := newHost(t)
		d := newDoctor(t, h, a)
		c, ok := findOpt(d.Check(t.Context()), "isolation:"+a.ID())
		if !ok || c.Status != doctor.ComponentWarn || c.Action == "" || !strings.Contains(c.Message, "preaprobados") {
			t.Errorf("%s: component = %+v, %v", a.ID(), c, ok)
		}
	}
}

func TestCommandHarnessDoesNotWarnOfIsolation(t *testing.T) {
	d := newDoctor(t, newHost(t), command.Adapter{})
	if c, ok := findOpt(d.Check(t.Context()), "isolation:command"); ok {
		t.Errorf("warned: %+v", c)
	}
}

func TestIsolatedRuntimeDoesNotWarn(t *testing.T) {
	h := newHost(t)
	for _, a := range []harness.Adapter{claude.Adapter{}, codex.Adapter{}} {
		d := doctor.New(doctor.Options{
			Host: h, Adapters: []harness.Adapter{a}, Worker: "box", DataDir: t.TempDir(),
			Runtime: func(context.Context) error { return nil }, Disk: plenty, GOOS: "linux", RuntimeIsolated: true,
		})
		if c, ok := findOpt(d.Check(t.Context()), "isolation:"+a.ID()); ok {
			t.Errorf("%s warned on an isolated runtime: %+v", a.ID(), c)
		}
	}
}

func TestHostBypassAndPreapprovedShareOneComponent(t *testing.T) {
	h := newHost(t)
	writeFile(t, filepath.Join(h.home, ".claude", "settings.json"), `{"permissions":{"defaultMode":"bypassPermissions"}}`)
	d := newDoctor(t, h, preapproved{})
	n := 0
	var msg string
	for _, c := range d.Check(t.Context()) {
		if c.Name == "isolation:claude-code" {
			n, msg = n+1, c.Message
		}
	}
	if n != 1 || !strings.Contains(msg, "preaprobados") || !strings.Contains(msg, "bypass)") {
		t.Errorf("%d component(s), message %q", n, msg)
	}
}

// preapproved is a harness that skips prompts and reads the host configuration.
type preapproved struct{ claude.Adapter }

func (preapproved) Capabilities() harness.Capabilities {
	return harness.Capabilities{PreapprovedPermissions: true}
}

func TestCodexBypassIsDetected(t *testing.T) {
	for config, want := range map[string]bool{
		"approval_policy = \"never\"\n":           true,
		"sandbox_mode = \"danger-full-access\"\n": true,
		"approval_policy = \"on-request\"\n":      false,
	} {
		h := newHost(t)
		writeFile(t, filepath.Join(h.home, ".codex", "config.toml"), config)
		if got, err := (codex.Adapter{}).BypassesPermissions(h); err != nil || got != want {
			t.Errorf("%q: %v, %v; want %v", config, got, err, want)
		}
	}
}

func findOpt(cs []doctor.Component, name string) (doctor.Component, bool) {
	for _, c := range cs {
		if c.Name == name {
			return c, true
		}
	}
	return doctor.Component{}, false
}

func TestFirewall(t *testing.T) {
	exe, err := appfirewall.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const on = "Firewall is enabled. (State = 1)\n"
	listing := func(entries string) string { return "Total number of apps = 1\n\n" + entries }
	fake := func(state, apps string) appfirewall.Runner {
		return func(_ context.Context, args ...string) ([]byte, error) {
			if args[0] == "--getglobalstate" {
				return []byte(state), nil
			}
			return []byte(apps), nil
		}
	}
	allowed := listing("1 :  " + exe + "\n     ( Allow incoming connections )\n")
	for name, c := range map[string]struct {
		goos    string
		run     appfirewall.Runner
		refused bool
		warn    bool
	}{
		"enabled, not listed":               {"darwin", fake(on, listing("1 :  /Applications/Foo.app\n     ( Allow incoming connections )\n")), false, true},
		"enabled, listed allowed":           {"darwin", fake(on, allowed), false, false},
		"listed allowed, of another binary": {"darwin", fake(on, allowed), true, true},
		"disabled":                          {"darwin", fake("Firewall is disabled. (State = 0)\n", listing("")), true, false},
		"not darwin":                        {"linux", fake(on, listing("")), true, false},
		"garbage":                           {"darwin", fake("???", "???"), true, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := &host{home: t.TempDir()}
			d := doctor.New(doctor.Options{
				Host: h, Worker: "box", DataDir: t.TempDir(), GOOS: c.goos, Firewall: c.run,
				FirewallProbe: func(context.Context) bool { return c.refused },
				Runtime:       func(context.Context) error { return nil }, Disk: plenty,
			})
			var got *doctor.Component
			for _, comp := range d.Check(context.Background()) {
				if comp.Name == "firewall" {
					got = &comp
				}
			}
			if (got != nil) != c.warn {
				t.Fatalf("firewall component = %+v, want warn=%v", got, c.warn)
			}
			if got != nil && (got.Status != doctor.ComponentWarn || !strings.HasPrefix(got.Action, "sudo "+appfirewall.Tool+" --remove ") || !strings.Contains(got.Message, "mcp serve --http")) {
				t.Fatalf("component = %+v", got)
			}
		})
	}
}
