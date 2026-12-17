package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/cli/skills"
	"github.com/Autarquico/codeflock/internal/mcp"
)

// withFakeClaude puts a `claude` on the PATH and a home to write skills into.
func withFakeClaude(t *testing.T) (home string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // a fake program for the test
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	home = t.TempDir()
	t.Setenv("HOME", home)
	return home
}

type recorded struct{ calls [][]string }

// run answers like a client with nothing registered: `get` finds no server.
func (r *recorded) run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	if args[1] == "get" {
		return []byte("No MCP server named \"cflk\""), errors.New("exit 1")
	}
	return nil, nil
}

func TestInstallRegistersTheServerAndWritesTheSkillOnce(t *testing.T) {
	home := withFakeClaude(t)
	var r recorded

	res, err := installMCP(t.Context(), r.run, claudeClient, "user", mcp.Read, "", false)
	if err != nil {
		t.Fatal(err)
	}
	add := r.calls[1]
	if got := strings.Join(add[:6], " "); got != "claude mcp add --scope user cflk" {
		t.Errorf("add = %v", add)
	}
	if tail := strings.Join(add[len(add)-4:], " "); tail != "mcp serve --profile read" {
		t.Errorf("add = %v", add)
	}
	if verbs(r.calls) != "get add" {
		t.Errorf("the registration is read, then added: %v", r.calls)
	}
	if got := states(res); got != "codeflock:written handto:written workers:written" {
		t.Errorf("skills = %s", got)
	}
	for _, s := range res.Skills {
		if want := filepath.Join(home, ".claude", "skills", s.Name, "SKILL.md"); s.Path != want {
			t.Errorf("%s at %s, not %s", s.Name, s.Path, want)
		}
		if b, err := os.ReadFile(s.Path); err != nil || !strings.Contains(string(b), "cflk-version: ") || strings.Contains(string(b), "{{") {
			t.Errorf("%s not rendered: %v %q", s.Name, err, b)
		}
	}

	if res, err = installMCP(t.Context(), r.run, claudeClient, "user", mcp.Read, "", false); err != nil || states(res) != "codeflock:current handto:current workers:current" {
		t.Errorf("second install: %v %s", err, states(res))
	}
}

func TestInstallDryRunChangesNothing(t *testing.T) {
	home := withFakeClaude(t)
	var r recorded
	res, err := installMCP(t.Context(), r.run, claudeClient, "user", mcp.Write, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 0 || len(res.Commands) != 2 || len(res.Fallback) != 1 {
		t.Errorf("ran %v, would run %v", r.calls, res.Commands)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); err == nil {
		t.Error("a dry run wrote the skill")
	}
}

func TestInstallWithoutTheToolWritesNothing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	var r recorded
	if _, err := installMCP(t.Context(), r.run, claudeClient, "user", mcp.Write, "", false); err == nil || !strings.Contains(err.Error(), "not in PATH") || !strings.Contains(err.Error(), "alias") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); err == nil || len(r.calls) != 0 {
		t.Error("something was written or run")
	}
}

func TestInstallKeepsASkillThatIsNotCflks(t *testing.T) {
	home := withFakeClaude(t)
	path := filepath.Join(home, ".claude", "skills", "codeflock", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // test dir
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("mine"), 0o644); err != nil { //nolint:gosec // test file
		t.Fatal(err)
	}
	var r recorded
	if _, err := installMCP(t.Context(), r.run, claudeClient, "user", mcp.Write, "", false); err == nil {
		t.Error("overwrote a foreign skill")
	}
	if b, _ := os.ReadFile(path); string(b) != "mine" || len(r.calls) != 0 { //nolint:gosec // test file
		t.Errorf("skill %q, calls %v", b, r.calls)
	}
}

func TestUninstallRemovesWhatInstallWrote(t *testing.T) {
	home := withFakeClaude(t)
	r := &fakeTool{}
	if _, err := installMCP(t.Context(), r.run, claudeClient, "user", mcp.Write, "", false); err != nil {
		t.Fatal(err)
	}
	res, err := uninstallMCP(t.Context(), r.run, claudeClient, "user", "", false)
	if err != nil || states(res) != "codeflock:removed handto:removed workers:removed" {
		t.Fatalf("%v %s", err, states(res))
	}
	for _, name := range []string{"codeflock", "handto", "workers"} {
		if _, err := os.Stat(filepath.Join(home, ".claude", "skills", name)); err == nil {
			t.Errorf("the directory of %s stayed", name)
		}
	}
	if last := r.calls[len(r.calls)-1]; last[2] != "remove" {
		t.Errorf("last call = %v", last)
	}
}

func TestServeRejectsJSONAndUnknownProfiles(t *testing.T) {
	for _, args := range [][]string{{"mcp", "serve", "--json"}, {"mcp", "serve", "--profile", "execute"}} {
		var out, errOut bytes.Buffer
		code := cli.RunContextWith(t.Context(), cli.Options{Commands: []*cobra.Command{newMCPCommand(nil)}}, args, strings.NewReader(""), &out, &errOut)
		if code == 0 {
			t.Errorf("%v succeeded", args)
		}
	}
}

// fakeTool is the `mcp` of a client: one server called cflk that is either
// registered (registered is what `mcp get` prints) or not.
type fakeTool struct {
	recorded
	registered  string
	addFails    func(n int) bool // the n-th add (from 1) fails whatever the state
	removeFails bool
	adds        int
	getFails    bool // `get` fails for a reason other than there being no server
}

func ourRegistration(command, profile string) string {
	return "cflk:\n  Type: stdio\n  Command: " + command + "\n  Args: mcp serve --profile " + profile + "\n  Environment:\n"
}

func (f *fakeTool) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	_, _ = f.recorded.run(ctx, name, args...)
	switch args[1] {
	case "add":
		f.adds++
		if f.registered != "" || (f.addFails != nil && f.addFails(f.adds)) {
			return []byte("boom"), errors.New("exit 1")
		}
		if at := slices.Index(args, "--"); at >= 0 {
			f.registered = "cflk:\n  Type: stdio\n  Command: " + args[at+1] + "\n  Args: " + strings.Join(args[at+2:], " ") + "\n"
			break
		}
		f.registered = httpRegistration(name, args)
	case "get":
		if f.getFails {
			return []byte("cannot read config"), errors.New("exit 1")
		}
		if f.registered == "" {
			return []byte("No MCP server named \"cflk\""), errors.New("exit 1")
		}
		return []byte(f.registered), nil
	case "remove":
		if f.removeFails {
			return []byte("read-only config"), errors.New("exit 1")
		}
		f.registered = ""
	}
	return nil, nil
}

// httpRegistration is what `mcp get` prints of the HTTP server that args added,
// as Claude Code 2.1 and Codex 0.175 print it.
func httpRegistration(tool string, args []string) string {
	if tool == "codex" {
		return "cflk\n  enabled: true\n  transport: streamable_http\n  url: " + args[slices.Index(args, "--url")+1] +
			"\n  bearer_token_env_var: " + args[slices.Index(args, "--bearer-token-env-var")+1] +
			"\n  tool_timeout_sec: 1860\n  http_headers: -\n  env_http_headers: -\n  http_headers_helper: -\n  remove: codex mcp remove cflk\n"
	}
	at := slices.Index(args, "http")
	return "cflk:\n  Scope: User config (available in all your projects)\n  Status: ✘ Failed to connect\n  Type: http\n  URL: " + args[at+2] +
		"\n  Headers:\n    " + args[slices.Index(args, "--header")+1] + "\n\nTo remove this server, run: claude mcp remove cflk -s user\n"
}

func verbs(calls [][]string) string {
	var out []string
	for _, c := range calls {
		out = append(out, c[2])
	}
	return strings.Join(out, " ")
}

func TestInstallReplacesARegistrationThatItCanWriteAgain(t *testing.T) {
	withFakeClaude(t)
	f := &fakeTool{registered: ourRegistration("/old/bin/cflk", "read")}
	if _, err := installMCP(t.Context(), f.run, claudeClient, "user", mcp.Write, "", false); err != nil {
		t.Fatal(err)
	}
	if verbs(f.calls) != "get remove add" || !strings.Contains(f.registered, "--profile write") {
		t.Errorf("calls %v, now %q", verbs(f.calls), f.registered)
	}
}

// claudeGet is what `claude mcp get cflk` prints for a registration of cflk 0.4.
func claudeGet(scope, profile string) string {
	return "cflk:\n  Scope: " + scope + " config\n  Status: ✓ Connected\n  Type: stdio\n  Command: /opt/homebrew/bin/cflk\n" +
		"  Args: mcp serve --profile " + profile + "\n  Environment:\n\nTo remove this server, run: claude mcp remove \"cflk\" -s user\n"
}

func TestInstallReplacesTheRegistrationOfCflk04(t *testing.T) {
	for _, profile := range []string{"read", "execute", "modify"} {
		withFakeClaude(t)
		f := &fakeTool{registered: claudeGet("User", profile)}
		if _, err := installMCP(t.Context(), f.run, claudeClient, "user", mcp.Write, "", false); err != nil {
			t.Fatalf("%s: %v", profile, err)
		}
		if verbs(f.calls) != "get remove add" || !strings.Contains(f.registered, "--profile write") {
			t.Errorf("%s: calls %v, now %q", profile, verbs(f.calls), f.registered)
		}
	}
}

func TestInstallPutsBackAProfileOf04WhenTheReplacementFails(t *testing.T) {
	withFakeClaude(t)
	f := &fakeTool{registered: claudeGet("User", "execute"), addFails: func(n int) bool { return n == 1 }}
	if _, err := installMCP(t.Context(), f.run, claudeClient, "user", mcp.Write, "", false); err == nil || !strings.Contains(err.Error(), "put back") {
		t.Fatalf("err %v", err)
	}
	if !strings.Contains(f.registered, "--profile execute") {
		t.Errorf("now %q", f.registered)
	}
}

func TestInstallDoesNotRemoveAServerThatComesFromAnotherScope(t *testing.T) {
	for _, scope := range []string{"Local", "Project"} {
		withFakeClaude(t)
		f := &fakeTool{registered: claudeGet(scope, "execute")}
		_, err := installMCP(t.Context(), f.run, claudeClient, "user", mcp.Write, "", false)
		if err == nil || verbs(f.calls) != "get" || !strings.Contains(err.Error(), "claude mcp remove --scope "+strings.ToLower(scope)+" cflk") || strings.Contains(err.Error(), "or use --scope") {
			t.Errorf("%s: err %v calls %v", scope, err, verbs(f.calls))
		}
	}
}

// A server called cflk in another scope that is not cflk's is named, but the
// error does not tell how to remove it: following it would delete the user's.
func TestInstallDoesNotOfferToRemoveAForeignServerOfAnotherScope(t *testing.T) {
	withFakeClaude(t)
	foreign := "cflk:\n  Scope: Project config\n  Status: ✓ Connected\n  Type: stdio\n  Command: /usr/local/bin/my-flock\n  Args: serve\n  Environment:\n"
	f := &fakeTool{registered: foreign}
	_, err := installMCP(t.Context(), f.run, claudeClient, "user", mcp.Write, "", false)
	if err == nil || verbs(f.calls) != "get" || strings.Contains(err.Error(), "mcp remove") || !strings.Contains(err.Error(), "my-flock serve") {
		t.Errorf("err %v calls %v", err, verbs(f.calls))
	}
}

func TestNotFoundRecognisesBothWordings(t *testing.T) {
	for _, out := range []string{`No MCP server named "cflk"`, "No MCP server found with name: cflk"} {
		if !notFound([]byte(out)) {
			t.Errorf("%q", out)
		}
	}
	if notFound([]byte("cannot read config")) {
		t.Error("an unreadable config is not a missing server")
	}
}

func TestProjectScopeRefusesARepositoryThatIsNotTheUsers(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root owns everything it can reach")
	}
	if ownedByUser("/") || !ownedByUser(t.TempDir()) {
		t.Error("ownership of / and of a temp dir is the other way round")
	}
}

func TestInstallNeverTouchesARegistrationItCannotWriteAgain(t *testing.T) {
	withFakeClaude(t)
	for _, other := range []string{
		"cflk:\n  Command: /usr/bin/other\n  Args: serve\n",
		"cflk:\n  Command: /usr/local/bin/cflk\n  Args: something else\n",
		"cflk:\n  Command: /usr/local/bin/cflk\n  Args: mcp serve --profile read --extra\n",
		"cflk:\n  Command: /usr/local/bin/cflk\n  Args: mcp serve --profile read\n  Environment:\n        TOKEN=x\n",
		"cflk:\n  Command: /usr/local/bin/cflk\n  Args: mcp serve --profile read\n  env: TOKEN=*****\n",
		"unreadable",
	} {
		for _, c := range []mcpClient{claudeClient, codexClient} {
			withCodex(t)
			f := &fakeTool{registered: other}
			_, err := installMCP(t.Context(), f.run, c, "user", mcp.Write, "", false)
			if err == nil || !strings.Contains(err.Error(), "mcp remove") || verbs(f.calls) != "get" || f.registered != other {
				t.Errorf("%s %q: err %v calls %v", c.name, other, err, verbs(f.calls))
			}
		}
	}
}

func TestInstallLeavesARegistrationAloneWhenItCannotTellWhetherThereIsOne(t *testing.T) {
	withFakeClaude(t)
	f := &fakeTool{registered: ourRegistration("/old/bin/cflk", "read"), getFails: true}
	_, err := installMCP(t.Context(), f.run, claudeClient, "user", mcp.Write, "", false)
	if err == nil || verbs(f.calls) != "get" {
		t.Errorf("err %v calls %v", err, verbs(f.calls))
	}
}

func TestInstallDoesNotRetryAnAddThatFailsOnNothingRegistered(t *testing.T) {
	withFakeClaude(t)
	f := &fakeTool{addFails: func(int) bool { return true }}
	_, err := installMCP(t.Context(), f.run, claudeClient, "user", mcp.Write, "", false)
	if err == nil || verbs(f.calls) != "get add" {
		t.Errorf("err %v calls %v", err, verbs(f.calls))
	}
}

func TestInstallPutsBackTheRegistrationWhenTheReplacementFails(t *testing.T) {
	withFakeClaude(t)
	before := ourRegistration("/old/bin/cflk", "read")
	f := &fakeTool{registered: before, addFails: func(n int) bool { return n == 1 }}
	ctx, cancel := context.WithCancel(t.Context())
	run := func(c context.Context, name string, args ...string) ([]byte, error) {
		out, err := f.run(c, name, args...)
		if args[1] == "add" && err != nil {
			cancel() // cancelled after the removal: the restore still goes through
		}
		if c.Err() != nil {
			return nil, c.Err()
		}
		return out, err
	}
	_, err := installMCP(ctx, run, claudeClient, "user", mcp.Write, "", false)
	if err == nil || !strings.Contains(err.Error(), "put back") || verbs(f.calls) != "get remove add add" {
		t.Fatalf("err %v calls %v", err, verbs(f.calls))
	}
	if !strings.Contains(f.registered, "/old/bin/cflk") || !strings.Contains(f.registered, "--profile read") {
		t.Errorf("now %q", f.registered)
	}
}

func TestInstallReportsWhatItRan(t *testing.T) {
	withFakeClaude(t)
	f := &fakeTool{}
	res, err := installMCP(t.Context(), f.run, claudeClient, "user", mcp.Write, "", false)
	if err != nil || verbs(res.Commands) != "get add" {
		t.Errorf("%v %v", err, res.Commands)
	}
}

func TestUninstallFailsWhenTheServerCannotBeRemovedAndKeepsTheSkill(t *testing.T) {
	home := withFakeClaude(t)
	f := &fakeTool{}
	if _, err := installMCP(t.Context(), f.run, claudeClient, "user", mcp.Write, "", false); err != nil {
		t.Fatal(err)
	}
	f.removeFails = true
	_, err := uninstallMCP(t.Context(), f.run, claudeClient, "user", "", false)
	if err == nil || !strings.Contains(err.Error(), "read-only config") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "codeflock", "SKILL.md")); err != nil {
		t.Errorf("the skill went with a server that stayed: %v", err)
	}
}

func TestUninstallWithoutTheToolFails(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	var r recorded
	if _, err := uninstallMCP(t.Context(), r.run, claudeClient, "user", "", false); err == nil || !strings.Contains(err.Error(), "not in PATH") {
		t.Errorf("err = %v", err)
	}
}

func TestUninstallLeavesAServerThatIsNotOurs(t *testing.T) {
	withFakeClaude(t)
	f := &fakeTool{registered: "cflk:\n  Command: /usr/bin/other\n  Args: serve\n"}
	if _, err := uninstallMCP(t.Context(), f.run, claudeClient, "user", "", false); err == nil || verbs(f.calls) != "get" {
		t.Errorf("err %v calls %v", err, verbs(f.calls))
	}
}

func TestUninstallKeepsEverythingWhenItCannotTellWhetherTheServerIsRegistered(t *testing.T) {
	home := withFakeClaude(t)
	f := &fakeTool{}
	if _, err := installMCP(t.Context(), f.run, claudeClient, "user", mcp.Write, "", false); err != nil {
		t.Fatal(err)
	}
	f.getFails = true
	_, err := uninstallMCP(t.Context(), f.run, claudeClient, "user", "", false)
	if err == nil || !strings.Contains(err.Error(), "cannot read config") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "codeflock", "SKILL.md")); err != nil {
		t.Errorf("the skill went: %v", err)
	}
}

func TestUninstallOfNothingRegisteredSucceeds(t *testing.T) {
	withFakeClaude(t)
	f := &fakeTool{}
	if _, err := uninstallMCP(t.Context(), f.run, claudeClient, "user", "", false); err != nil || verbs(f.calls) != "get" {
		t.Errorf("err %v calls %v", err, verbs(f.calls))
	}
}

// withCodex adds a `codex` to the PATH and the configuration that its
// `mcp add` would have written.
func withCodex(t *testing.T) (home string) {
	t.Helper()
	home = withFakeClaude(t)
	bin := filepath.Dir(mustLook(t, "claude"))
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // a fake program for the test
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	writeFile(t, codexConfig(), "[mcp_servers.cflk]\ncommand = \"cflk\"\n")
	return home
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // test dir
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInstallSetsTheToolTimeoutOfCodex(t *testing.T) {
	withCodex(t)
	var r recorded
	res, err := installMCP(t.Context(), r.run, codexClient, "user", mcp.Write, "", false)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(codexConfig())
	if want := fmt.Sprintf("[mcp_servers.cflk]\ntool_timeout_sec = %d\ncommand = \"cflk\"\n", toolTimeoutSeconds); !strings.HasPrefix(string(got), want) || len(res.Settings) != 2 {
		t.Errorf("config = %q, settings %v", got, res.Settings)
	}
	if toolTimeoutSeconds <= 60 {
		t.Errorf("toolTimeoutSeconds = %d, no more than what Codex allows by default", toolTimeoutSeconds)
	}

	r = recorded{}
	if res, err = installMCP(t.Context(), r.run, claudeClient, "user", mcp.Write, "", false); err != nil || res.Settings != nil {
		t.Errorf("Claude Code gets no setting: %v %v", err, res.Settings)
	}
}

// Codex approves by tool: the tools that look are approved, none that changes
// something, and the default of the server is not touched.
func TestInstallApprovesTheReadToolsAndNoOther(t *testing.T) {
	withCodex(t)
	var r recorded
	if _, err := installMCP(t.Context(), codexAdd(&r), codexClient, "user", mcp.Write, "", false); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(codexConfig())
	names := mcp.ReadToolNames()
	if len(names) == 0 || slices.Contains(names, "jobs_attach") {
		t.Fatalf("read tools = %v", names)
	}
	for _, name := range names {
		if want := "[mcp_servers.cflk.tools." + name + "]\napproval_mode = \"approve\"\n"; !strings.Contains(string(got), want) {
			t.Errorf("no approval of %s in %q", name, got)
		}
	}
	if n := strings.Count(string(got), "approval_mode"); n != len(names) || strings.Contains(string(got), "default_tools_approval_mode") {
		t.Errorf("%d approvals for %d read tools, or a default: %q", n, len(names), got)
	}
	for _, write := range []string{"jobs_eval", "jobs_run", "jobs_send", "jobs_attach"} {
		if strings.Contains(string(got), "tools."+write+"]") {
			t.Errorf("%s is approved", write)
		}
	}
}

func TestSetToolTimeout(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"another table after": {
			in:   "model = \"x\"\n\n[mcp_servers.cflk]\ncommand = \"cflk\"\n\n[mcp_servers.other]\ncommand = \"o\"\n",
			want: "model = \"x\"\n\n[mcp_servers.cflk]\ntool_timeout_sec = 9\ncommand = \"cflk\"\n\n[mcp_servers.other]\ncommand = \"o\"\n",
		},
		"CRLF without a final newline": {
			in:   "[mcp_servers.cflk]\r\ncommand = \"cflk\"",
			want: "[mcp_servers.cflk]\r\ntool_timeout_sec = 9\r\ncommand = \"cflk\"",
		},
		"a BOM and a quoted table name": {
			in:   "\xef\xbb\xbf[mcp_servers.\"cflk\"]\ncommand = \"cflk\"\n",
			want: "\xef\xbb\xbf[mcp_servers.\"cflk\"]\ntool_timeout_sec = 9\ncommand = \"cflk\"\n",
		},
		"a literal key someone set stays": {
			in:   "[mcp_servers.'cflk']\n'tool_timeout_sec' = 30\n",
			want: "[mcp_servers.'cflk']\n'tool_timeout_sec' = 30\n",
		},
		"a value someone set stays": {
			in:   "[mcp_servers.cflk]\ncommand = \"cflk\"\n\"tool_timeout_sec\" = 30\n",
			want: "[mcp_servers.cflk]\ncommand = \"cflk\"\n\"tool_timeout_sec\" = 30\n",
		},
		"the key of another table does not count": {
			in:   "[mcp_servers.other]\ntool_timeout_sec = 30\n[mcp_servers.cflk]\n",
			want: "[mcp_servers.other]\ntool_timeout_sec = 30\n[mcp_servers.cflk]\ntool_timeout_sec = 9\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			writeFile(t, path, tc.in)
			if err := setCodexConfig(path, codexPlan{settings: []codexSetting{{toolTimeoutKey, "9"}}}); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(path); string(got) != tc.want { //nolint:gosec // test file
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, path, "[mcp_servers.other]\n")
	if err := setCodexConfig(path, codexPlan{settings: []codexSetting{{toolTimeoutKey, "9"}}}); err == nil {
		t.Error("a file without the table of cflk was accepted")
	}
}

// codexAdd is `codex mcp add` as it touches the configuration: the table of
// the server is written anew, without what was in it before.
func codexAdd(r *recorded) execCommand {
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		out, err := r.run(ctx, name, args...)
		if args[1] == "add" {
			if err := os.WriteFile(codexConfig(), []byte("[mcp_servers.cflk]\ncommand = \"cflk\"\n"), 0o600); err != nil {
				return nil, err
			}
		}
		return out, err
	}
}

func TestReinstallKeepsAToolTimeoutSomeoneSet(t *testing.T) {
	withCodex(t)
	writeFile(t, codexConfig(), "[mcp_servers.cflk]\ncommand = \"cflk\"\ntool_timeout_sec = 12_340\n")
	var r recorded
	res, err := installMCP(t.Context(), codexAdd(&r), codexClient, "user", mcp.Write, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(codexConfig()); !strings.Contains(string(got), "tool_timeout_sec = 12340\n") || !strings.Contains(res.Settings[0], "= 12340 ") {
		t.Errorf("config = %q, settings %v", got, res.Settings)
	}
}

func TestInstallWritesTheSkillsEvenIfTheTimeoutCannotBeSet(t *testing.T) {
	home := withCodex(t)
	writeFile(t, codexConfig(), "[mcp_servers.other]\n") // as if codex mcp add wrote elsewhere
	var r recorded
	_, err := installMCP(t.Context(), r.run, codexClient, "user", mcp.Write, "", false)
	if err == nil || !strings.Contains(err.Error(), "skills written") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "codeflock", "SKILL.md")); err != nil {
		t.Errorf("the skill was not written: %v", err)
	}
}

func TestSetToolTimeoutWritesThroughALinkedConfig(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "config.toml")
	writeFile(t, target, "[mcp_servers.cflk]\n")
	link := filepath.Join(dir, "config.toml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := setCodexConfig(link, codexPlan{settings: []codexSetting{{toolTimeoutKey, "9"}}}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "[mcp_servers.cflk]\ntool_timeout_sec = 9\n" { //nolint:gosec // test file
		t.Errorf("target = %q", got)
	}
}

// With --scope user, ~/.claude is often a link the user made (dotfiles): it is
// followed; only the skill directory and its SKILL.md must not be links.
func TestUserScopeGoesThroughALinkedClaudeDirectory(t *testing.T) {
	home := withFakeClaude(t)
	dotfiles := t.TempDir()
	if err := os.Symlink(dotfiles, filepath.Join(home, ".claude")); err != nil {
		t.Fatal(err)
	}
	if _, err := installMCP(t.Context(), (&fakeTool{}).run, claudeClient, "user", mcp.Write, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dotfiles, "skills", "codeflock", "SKILL.md")); err != nil {
		t.Fatalf("not written through ~/.claude: %v", err)
	}
	if _, err := uninstallMCP(t.Context(), (&fakeTool{}).run, claudeClient, "user", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dotfiles, "skills", "codeflock")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the skill is still there: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".claude")); err != nil {
		t.Errorf("~/.claude was removed: %v", err)
	}
}

// With --scope project .claude and .claude/skills belong to the repository: a
// link there would send the skills, or their removal, somewhere else.
func TestProjectScopeDoesNotGoThroughALinkedClaudeDirectory(t *testing.T) {
	withFakeClaude(t)
	repo, elsewhere := t.TempDir(), t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(repo, ".claude")); err != nil {
		t.Fatal(err)
	}
	inRepo(t, repo)
	var r recorded
	if _, err := installMCP(t.Context(), r.run, claudeClient, "project", mcp.Write, "", false); err == nil || len(r.calls) != 0 {
		t.Fatalf("install went through the link: %v, ran %v", err, r.calls)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Errorf("written through the link: %v", entries)
	}
}

func TestProjectUninstallLeavesNoEmptyDirectories(t *testing.T) {
	withFakeClaude(t)
	repo := t.TempDir()
	inRepo(t, repo)
	if _, err := installMCP(t.Context(), (&fakeTool{}).run, claudeClient, "project", mcp.Write, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := uninstallMCP(t.Context(), (&fakeTool{}).run, claudeClient, "project", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".claude")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf(".claude is still there: %v", err)
	}

	// Anything else in .claude keeps it.
	writeFile(t, filepath.Join(repo, ".claude", "settings.json"), "{}")
	if _, err := installMCP(t.Context(), (&fakeTool{}).run, claudeClient, "project", mcp.Write, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := uninstallMCP(t.Context(), (&fakeTool{}).run, claudeClient, "project", "", false); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Join(repo, ".claude")); len(entries) != 1 {
		t.Errorf(".claude = %v, want only settings.json", entries)
	}
}

func inRepo(t *testing.T, repo string) {
	t.Helper()
	repoRootWas := repoRoot
	repoRoot = func(context.Context) (string, error) { return repo, nil }
	t.Cleanup(func() { repoRoot = repoRootWas })
}

func mustLook(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCodexUserScopeAddsWithoutScopeAndProjectScopeOnlyWritesTheSkill(t *testing.T) {
	withCodex(t)
	var r recorded
	if _, err := installMCP(t.Context(), r.run, codexClient, "user", mcp.Read, "", false); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.calls[1][1:3], " ") + " " + strings.Join(r.calls[1][3:], " "); !strings.HasPrefix(got, "mcp add cflk -- ") || !strings.HasSuffix(got, "mcp serve --profile read") {
		t.Errorf("add = %v", r.calls[1])
	}

	repo := t.TempDir()
	repoRootWas := repoRoot
	repoRoot = func(context.Context) (string, error) { return repo, nil }
	t.Cleanup(func() { repoRoot = repoRootWas })
	r = recorded{}
	res, err := installMCP(t.Context(), r.run, codexClient, "project", mcp.Read, "", false)
	if err != nil || len(r.calls) != 0 || res.Note == "" {
		t.Fatalf("install project: %v calls %v note %q", err, r.calls, res.Note)
	}
	if want := filepath.Join(repo, ".agents", "skills", "codeflock", "SKILL.md"); len(res.Skills) != 1 || res.Skills[0].Path != want || res.Skills[0].State != "written" {
		t.Errorf("Codex gets only codeflock: %+v", res.Skills)
	}
	if res, err = uninstallMCP(t.Context(), r.run, codexClient, "project", "", false); err != nil || len(r.calls) != 0 || states(res) != "codeflock:removed" {
		t.Errorf("uninstall project: %v calls %v %+v", err, r.calls, res)
	}
}

func TestProjectScopeNeedsARepository(t *testing.T) {
	withFakeClaude(t)
	repoRootWas := repoRoot
	repoRoot = func(context.Context) (string, error) { return "", errors.New("not a repo") }
	t.Cleanup(func() { repoRoot = repoRootWas })
	var r recorded
	if _, err := installMCP(t.Context(), r.run, claudeClient, "project", mcp.Read, "", false); err == nil || len(r.calls) != 0 {
		t.Errorf("err %v calls %v", err, r.calls)
	}
}

// states is name:state of every skill, in order.
func states(res mcpInstall) string {
	var out []string
	for _, s := range res.Skills {
		out = append(out, s.Name+":"+s.State)
	}
	return strings.Join(out, " ")
}

func writeSkill(t *testing.T, home, name, body string) string {
	t.Helper()
	path := filepath.Join(home, ".claude", "skills", name, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // test dir
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil { //nolint:gosec // test file
		t.Fatal(err)
	}
	return path
}

// The /handto and /workers that cflk 0.4 wrote call commands that are gone;
// they carry the marker, so install replaces them.
func TestInstallReplacesTheSlashCommandsThatCflk04Wrote(t *testing.T) {
	// beta.5 and beta.6 marked them cf-version, later betas cflk-version.
	for _, marker := range []string{"<!-- cf-version: 0.4.0-beta.6 -->", "<!-- cflk-version: 0.4.0-beta.7 -->"} {
		home := withFakeClaude(t)
		old := writeSkill(t, home, "handto", "---\nname: handto\n---\n"+marker+"\n!`cflk worker list --state online,degraded`\n")
		var r recorded
		res, err := installMCP(t.Context(), r.run, claudeClient, "user", mcp.Write, "", false)
		if err != nil || states(res) != "codeflock:written handto:written workers:written" {
			t.Fatalf("%s: %v %s", marker, err, states(res))
		}
		if b, _ := os.ReadFile(old); strings.Contains(string(b), "worker list") { //nolint:gosec // test file
			t.Errorf("%s: the skill of 0.4 stayed: %q", marker, b)
		}
	}
}

// cflk writes no symlink: one in place of a skill or of its directory is
// someone else's, and writing or removing through it would land elsewhere.
func TestInstallAndUninstallDoNotGoThroughALinkedSkill(t *testing.T) {
	for name, link := range map[string]func(t *testing.T, home string) string{
		"a dangling SKILL.md": func(t *testing.T, home string) string {
			path := filepath.Join(home, ".claude", "skills", "handto", "SKILL.md")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // test dir
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(home, "elsewhere.md"), path); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(home, "elsewhere.md")
		},
		"a linked directory": func(t *testing.T, home string) string {
			other := filepath.Join(home, "project", ".claude", "skills", "handto")
			if err := os.MkdirAll(other, 0o755); err != nil { //nolint:gosec // test dir
				t.Fatal(err)
			}
			target := filepath.Join(other, "SKILL.md")
			if err := os.WriteFile(target, []byte("---\nname: handto\n---\n"+skills.Marker+"0.5.0 -->\n"), 0o644); err != nil { //nolint:gosec // test file
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(home, ".claude", "skills"), 0o755); err != nil { //nolint:gosec // test dir
				t.Fatal(err)
			}
			if err := os.Symlink(other, filepath.Join(home, ".claude", "skills", "handto")); err != nil {
				t.Fatal(err)
			}
			return target
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := withFakeClaude(t)
			target := link(t, home)
			before, _ := os.ReadFile(target) //nolint:gosec // test file
			var r recorded
			if _, err := installMCP(t.Context(), r.run, claudeClient, "user", mcp.Write, "", false); err == nil || len(r.calls) != 0 {
				t.Fatalf("install went through the link: %v, ran %v", err, r.calls)
			}
			res, err := uninstallMCP(t.Context(), (&fakeTool{}).run, claudeClient, "user", "", false)
			if err != nil || !strings.Contains(states(res), "handto:kept") {
				t.Fatalf("uninstall: %v %s", err, states(res))
			}
			if after, _ := os.ReadFile(target); string(after) != string(before) { //nolint:gosec // test file
				t.Errorf("the target changed: %q", after)
			}
		})
	}
}

// One skill that cannot be removed does not keep the others installed.
func TestUninstallRemovesEverySkillItCanAndNamesTheOneItCannot(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root removes from a read-only directory")
	}
	home := withFakeClaude(t)
	r := &fakeTool{}
	if _, err := installMCP(t.Context(), r.run, claudeClient, "user", mcp.Write, "", false); err != nil {
		t.Fatal(err)
	}
	stuck := filepath.Join(home, ".claude", "skills", "handto")
	if err := os.Chmod(stuck, 0o500); err != nil { //nolint:gosec // the point of the test
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0o755) }) //nolint:gosec // let TempDir clean it
	res, err := uninstallMCP(t.Context(), r.run, claudeClient, "user", "", false)
	if err == nil || states(res) != "codeflock:removed handto:kept workers:removed" {
		t.Fatalf("%v %s", err, states(res))
	}
}

// One foreign skill stops the install before anything is registered or
// written, so no skill of cflk lands without the others.
func TestInstallWritesNoSkillWhenOneOfThemIsNotCflks(t *testing.T) {
	home := withFakeClaude(t)
	mine := writeSkill(t, home, "workers", "my own /workers")
	var r recorded
	if _, err := installMCP(t.Context(), r.run, claudeClient, "user", mcp.Write, "", false); err == nil || !strings.Contains(err.Error(), mine) {
		t.Fatalf("err = %v", err)
	}
	if len(r.calls) != 0 {
		t.Errorf("ran %v", r.calls)
	}
	for _, name := range []string{"codeflock", "handto"} {
		if _, err := os.Stat(filepath.Join(home, ".claude", "skills", name)); err == nil {
			t.Errorf("%s was written", name)
		}
	}
	if b, _ := os.ReadFile(mine); string(b) != "my own /workers" { //nolint:gosec // test file
		t.Errorf("the foreign skill changed: %q", b)
	}
}

func TestUninstallKeepsAForeignSkillAndRemovesTheRest(t *testing.T) {
	home := withFakeClaude(t)
	r := &fakeTool{}
	if _, err := installMCP(t.Context(), r.run, claudeClient, "user", mcp.Write, "", false); err != nil {
		t.Fatal(err)
	}
	mine := writeSkill(t, home, "workers", "my own /workers")
	res, err := uninstallMCP(t.Context(), r.run, claudeClient, "user", "", false)
	if err != nil || states(res) != "codeflock:removed handto:removed workers:kept" {
		t.Fatalf("%v %s", err, states(res))
	}
	if b, _ := os.ReadFile(mine); string(b) != "my own /workers" { //nolint:gosec // test file
		t.Errorf("the foreign skill changed: %q", b)
	}
}

func TestReinstallRaisesAToolTimeoutShorterThanItsOwn(t *testing.T) {
	withCodex(t)
	writeFile(t, codexConfig(), "[mcp_servers.cflk]\ncommand = \"cflk\"\ntool_timeout_sec = 120\n")
	var r recorded
	if _, err := installMCP(t.Context(), codexAdd(&r), codexClient, "user", mcp.Write, "", false); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(codexConfig()); !strings.Contains(string(got), fmt.Sprintf("tool_timeout_sec = %d\n", toolTimeoutSeconds)) {
		t.Errorf("config = %q", got)
	}
}

func TestReinstallOverHTTPReplacesTheRegistrationItWroteForCodex(t *testing.T) {
	withCodex(t)
	const url = "http://box:7777/mcp"
	f := &fakeTool{registered: httpRegistration("codex", codexClient.addArgs("user", served{url: url}))}
	if _, err := installMCP(t.Context(), f.run, codexClient, "user", mcp.Write, url, false); err != nil {
		t.Fatal(err)
	}
	if verbs(f.calls) != "get remove add" {
		t.Errorf("calls %v: the registration with the settings of install was not replaced", verbs(f.calls))
	}
}

// codex mcp add drops the tables of the tools: what someone wrote there, for
// any tool, comes back as it was, and a tool that has a table is not given another.
func TestReinstallKeepsTheToolTablesSomeoneWrote(t *testing.T) {
	withCodex(t)
	writeFile(t, codexConfig(), "[mcp_servers.cflk]\ncommand = \"cflk\"\n\n[mcp_servers.cflk.tools.jobs_list]\napproval_mode = \"prompt\" # ask me\n\n[mcp_servers.cflk.tools.\"jobs_run\"]\napproval_mode = \"approve\"\n\n[other]\nx = 1\n")
	var r recorded
	res, err := installMCP(t.Context(), codexAdd(&r), codexClient, "user", mcp.Write, "", false)
	if err != nil {
		t.Fatal(err)
	}
	got := readConfig(t)
	for _, want := range []string{"[mcp_servers.cflk.tools.jobs_list]\napproval_mode = \"prompt\" # ask me\n", "[mcp_servers.cflk.tools.\"jobs_run\"]\napproval_mode = \"approve\"\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("lost %q in %q", want, got)
		}
	}
	if strings.Count(got, "tools.jobs_list]") != 1 || strings.Count(got, "jobs_run") != 1 || !strings.Contains(got, "[mcp_servers.cflk.tools.jobs_get]") {
		t.Errorf("config = %q", got)
	}
	if strings.Contains(res.Settings[1], "jobs_list") || !strings.Contains(res.Settings[1], "jobs_get") {
		t.Errorf("settings %v", res.Settings)
	}
}

// With "tools" set as a key a table of a tool would repeat it, which TOML forbids.
func TestInstallWritesNoToolTableOverAToolsKey(t *testing.T) {
	withCodex(t)
	path := codexConfig()
	if err := setCodexConfig(path, planCodex(path)); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, "[mcp_servers.cflk]\ncommand = \"cflk\"\ntools.jobs_list.approval_mode = \"prompt\"\n")
	if err := setCodexConfig(path, planCodex(path)); err != nil {
		t.Fatal(err)
	}
	if got := readConfig(t); strings.Contains(got, "[mcp_servers.cflk.tools") {
		t.Errorf("config = %q", got)
	}
}

// A timeout that cannot be read is not replaced and not reported as replaced.
func TestReinstallKeepsATimeoutThatCannotBeRead(t *testing.T) {
	for _, value := range []string{`"long"`, `12.5`, `1e3`} {
		t.Run(value, func(t *testing.T) {
			withCodex(t)
			writeFile(t, codexConfig(), "[mcp_servers.cflk]\ncommand = \"cflk\"\ntool_timeout_sec = "+value+"\n")
			var r recorded
			res, err := installMCP(t.Context(), codexAdd(&r), codexClient, "user", mcp.Write, "", false)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(codexConfig())
			if !strings.Contains(string(got), "tool_timeout_sec = "+value+"\n") || !strings.Contains(res.Settings[0], "= "+value+" in ") || !strings.Contains(res.Settings[0], "kept") {
				t.Errorf("config = %q, settings %v", got, res.Settings)
			}
		})
	}
}

func readConfig(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(codexConfig())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
