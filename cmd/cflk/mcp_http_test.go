package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/mcp"
)

const peerURL = "http://mini.tail:7391/"

func TestInstallHTTPRegistersTheURLAndTheVariableOfTheToken(t *testing.T) {
	for _, tt := range []struct {
		c    mcpClient
		want string
	}{
		{claudeClient, "claude mcp add --scope user --transport http cflk " + peerURL + " --header Authorization: Bearer ${CFLK_MCP_TOKEN}"},
		{codexClient, "codex mcp add cflk --url " + peerURL + " --bearer-token-env-var CFLK_MCP_TOKEN"},
	} {
		withFakeTools(t)
		f := &fakeTool{}
		res, err := installMCP(t.Context(), f.run, tt.c, "user", mcp.Read, peerURL, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(f.calls[len(f.calls)-1], " "); got != tt.want {
			t.Errorf("%s ran %q", tt.c.name, got)
		}
		if res.URL != peerURL || res.Profile != "" || !strings.Contains(res.Note, mcp.TokenEnv) {
			t.Errorf("%s: %+v", tt.c.name, res)
		}
		// Again: the registration is ours, and is written again.
		if _, err := installMCP(t.Context(), f.run, tt.c, "user", mcp.Read, peerURL, false); err != nil {
			t.Errorf("%s again: %v", tt.c.name, err)
		}
		// Uninstall of another URL leaves it; of its own URL, or of any of ours, removes it.
		if _, err := uninstallMCP(t.Context(), f.run, tt.c, "user", "http://other:7391/", false); err == nil || f.registered == "" {
			t.Errorf("%s: uninstall of another URL: %v", tt.c.name, err)
		}
		if _, err := uninstallMCP(t.Context(), f.run, tt.c, "user", peerURL, false); err != nil || f.registered != "" {
			t.Errorf("%s: uninstall: %v, left %q", tt.c.name, err, f.registered)
		}
	}
}

func TestInstallHTTPReplacesTheStdioServerOfCflk(t *testing.T) {
	withFakeClaude(t)
	f := &fakeTool{registered: ourRegistration("/usr/local/bin/cflk", "write")}
	if _, err := installMCP(t.Context(), f.run, claudeClient, "user", mcp.Read, peerURL, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.registered, "URL: "+peerURL) {
		t.Errorf("registered %q", f.registered)
	}
}

// Codex 0.175 warns on stderr, which the CLI's output carries, when CODEX_HOME
// is under /tmp: the warning is not a setting of the registration.
func TestInstallHTTPReplacesItsOwnRegistrationThroughAWarningOfCodex(t *testing.T) {
	withFakeTools(t)
	f := &fakeTool{}
	if _, err := installMCP(t.Context(), f.run, codexClient, "user", mcp.Read, peerURL, false); err != nil {
		t.Fatal(err)
	}
	f.registered = "WARNING: proceeding, even though we could not update PATH: x\n" + f.registered
	if _, err := installMCP(t.Context(), f.run, codexClient, "user", mcp.Read, peerURL, false); err != nil {
		t.Errorf("a second install: %v", err)
	}
}

func TestAnHTTPServerOfSomeoneElseIsNeitherReplacedNorRemoved(t *testing.T) {
	foreign := map[string]string{
		"another variable":    "cflk:\n  Type: http\n  URL: " + peerURL + "\n  Headers:\n    Authorization: Bearer ${MY_TOKEN}\n",
		"an extra header":     "cflk:\n  Type: http\n  URL: " + peerURL + "\n  Headers:\n    Authorization: Bearer ${CFLK_MCP_TOKEN}\n    X-Team: a\n",
		"a literal token":     "cflk:\n  Type: http\n  URL: " + peerURL + "\n  Headers:\n    Authorization: Bearer abc\n",
		"codex with a helper": "cflk\n  transport: streamable_http\n  url: " + peerURL + "\n  bearer_token_env_var: CFLK_MCP_TOKEN\n  http_headers_helper: /bin/x\n",
		"codex, other var":    "cflk\n  transport: streamable_http\n  url: " + peerURL + "\n  bearer_token_env_var: OTHER\n",
		// What codex 0.175 prints of a registration whose tools the user limited.
		"codex with limited tools": "cflk\n  enabled: true\n  transport: streamable_http\n  url: " + peerURL + "\n  bearer_token_env_var: CFLK_MCP_TOKEN\n" +
			"  http_headers: -\n  env_http_headers: -\n  http_headers_helper: -\n  enabled_tools: jobs_list\n  disabled_tools: -\n  tool_timeout_sec: 300\n  remove: codex mcp remove cflk\n",
		"codex turned off": "cflk\n  enabled: false\n  transport: streamable_http\n  url: " + peerURL + "\n  bearer_token_env_var: CFLK_MCP_TOKEN\n",
	}
	for name, registered := range foreign {
		withFakeTools(t)
		client := claudeClient
		if strings.HasPrefix(name, "codex") {
			client = codexClient
		}
		f := &fakeTool{registered: registered}
		if _, err := installMCP(t.Context(), f.run, client, "user", mcp.Read, peerURL, false); err == nil || f.registered != registered {
			t.Errorf("%s was replaced: %v", name, err)
		}
		if name == "an extra header" || name == "codex with a helper" || name == "codex with limited tools" || name == "codex turned off" {
			continue // ours, with more: uninstall may remove it
		}
		if _, err := uninstallMCP(t.Context(), f.run, client, "user", "", false); err == nil || f.registered != registered {
			t.Errorf("%s was removed: %v", name, err)
		}
	}
}

func TestInstallHTTPRefusesAURLThatIsNotAServer(t *testing.T) {
	withFakeClaude(t)
	for _, bad := range []string{"ftp://mini/", "mini:7391", "http://user:pw@mini:7391/", "http://mini:7391/?token=x"} {
		cmd := newMCPInstallCommand()
		cmd.SetArgs([]string{"--claude", "--http", bad, "--dry-run"})
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		if err := cmd.ExecuteContext(t.Context()); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	cmd := newMCPInstallCommand()
	cmd.SetArgs([]string{"--claude", "--http", peerURL, "--profile", "write", "--dry-run"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.ExecuteContext(t.Context()); err == nil {
		t.Error("a profile was taken with --http")
	}
}

func TestInstallHTTPNeverShowsTheToken(t *testing.T) {
	const sentinel = "sentinel-token-5b1c0f9e7d2a4c3b8e6f1a0d9c8b7a6e"
	t.Setenv(mcp.TokenEnv, sentinel)
	withFakeTools(t)
	for _, args := range [][]string{
		{"--claude", "--http", peerURL, "--dry-run"},
		{"--claude", "--http", peerURL, "--dry-run", "--json"},
		{"--codex", "--http", peerURL, "--dry-run"},
	} {
		cmd := &cobra.Command{Use: "mcp"}
		cmd.PersistentFlags().Bool("json", false, "")
		cmd.AddCommand(newMCPInstallCommand())
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"install"}, args...))
		_ = cmd.ExecuteContext(t.Context())
		if strings.Contains(out.String(), sentinel) || !strings.Contains(out.String(), mcp.TokenEnv) {
			t.Errorf("%v said %q", args, out.String())
		}
	}
	for _, c := range []mcpClient{claudeClient, codexClient} {
		f := &fakeTool{}
		res, err := installMCP(t.Context(), f.run, c, "user", mcp.Read, peerURL, false)
		said, _ := json.Marshal(res)
		if err != nil || strings.Contains(string(said)+f.registered+strings.Join(slicesFlat(f.calls), " "), sentinel) {
			t.Errorf("%s install: %v, said %s", c.name, err, said)
		}
	}
	// A failed add rolls the old registration back, without the token either.
	f := &fakeTool{registered: ourRegistration("/old/bin/cflk", "read"), addFails: func(n int) bool { return n == 1 }}
	_, err := installMCP(t.Context(), f.run, claudeClient, "user", mcp.Read, peerURL, false)
	if err == nil || strings.Contains(err.Error(), sentinel) || strings.Contains(strings.Join(slicesFlat(f.calls), " "), sentinel) || !strings.Contains(f.registered, "/old/bin/cflk") {
		t.Errorf("a failed add: %v, calls %v, now %q", err, verbs(f.calls), f.registered)
	}
}

func slicesFlat(calls [][]string) []string {
	var out []string
	for _, c := range calls {
		out = append(out, c...)
	}
	return out
}

// withFakeTools is withFakeClaude with a codex too.
func withFakeTools(t *testing.T) {
	t.Helper()
	withFakeClaude(t)
	bin := os.Getenv("PATH")
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // a fake program for the test
		t.Fatal(err)
	}
}

// runMCP runs `cflk mcp ...` with ctx and returns its exit code and stderr.
func runMCP(ctx context.Context, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := cli.RunContextWith(ctx, cli.Options{Commands: []*cobra.Command{newMCPCommand(nil)}}, append([]string{"mcp"}, args...), strings.NewReader(""), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestServeHTTPRefusesAPublicAddressAndSaysWhy(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	code, _, errOut := runMCP(t.Context(), "serve", "--http", "0.0.0.0:0")
	if code == 0 || !strings.Contains(errOut, "--any-address") {
		t.Errorf("exit %d: %q", code, errOut)
	}
	if code, _, _ := runMCP(t.Context(), "serve", "--any-address"); code == 0 {
		t.Error("--any-address without --http was taken")
	}
}

func TestServeHTTPIsReadUnlessToldAndMakesItsToken(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	code, _, errOut := runMCP(ctx, "serve", "--http", "127.0.0.1:0")
	if code != 0 || !strings.Contains(errOut, "serving profile read on http://127.0.0.1:") {
		t.Errorf("exit %d: %q", code, errOut)
	}
	info, err := os.Stat(filepath.Join(config, "cflk", "mcp-token"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(config, "cflk", "mcp-token")) //nolint:gosec // a file of the test
	if strings.Contains(errOut, strings.TrimSpace(string(raw))) {
		t.Error("serve printed the token")
	}
}

func TestMCPTokenSaysWhereAndRotates(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	path := filepath.Join(config, "cflk", "mcp-token")
	code, out, _ := runMCP(t.Context(), "token")
	before, _ := os.ReadFile(path) //nolint:gosec // a file of the test
	if code != 0 || !strings.Contains(out, path) || len(before) == 0 || strings.Contains(out, strings.TrimSpace(string(before))) {
		t.Fatalf("exit %d: %q", code, out)
	}
	code, out, _ = runMCP(t.Context(), "token", "--rotate")
	after, _ := os.ReadFile(path) //nolint:gosec // a file of the test
	if code != 0 || bytes.Equal(before, after) || strings.Contains(out, strings.TrimSpace(string(after))) {
		t.Errorf("rotate: exit %d, %q", code, out)
	}
}
