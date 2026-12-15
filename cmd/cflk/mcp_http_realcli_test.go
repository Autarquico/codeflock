//go:build realcli && (linux || darwin)

package main

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/mcp"
)

// TestRealHTTPRegistrationReadsTheTokenFromTheEnvironment registers an HTTP
// server of cflk in the real Claude Code and Codex, in a home of the test, and
// checks that they reach it with the token of CFLK_MCP_TOKEN and never write it.
//
//	go test -tags realcli -run RealHTTP ./cmd/cflk
func TestRealHTTPRegistrationReadsTheTokenFromTheEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
	tok := mcp.Token{Path: filepath.Join(home, ".config", "cflk", "mcp-token")}
	if err := tok.Ensure(); err != nil {
		t.Fatal(err)
	}
	token, err := tok.Read()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	addr, failed := make(chan net.Addr, 1), make(chan error, 1)
	go func() {
		failed <- mcp.ServeHTTP(ctx, "127.0.0.1:0", false, mcp.Handler(mcp.NewRemoteServer(mcp.Read, nil, os.Stderr), tok), func(a net.Addr) { addr <- a })
	}()
	var url string
	select {
	case a := <-addr:
		url = "http://" + a.String() + "/"
	case err := <-failed:
		t.Fatalf("the server did not start: %v", err)
	}

	tried := 0
	for _, c := range []mcpClient{claudeClient, codexClient} {
		if _, err := exec.LookPath(c.name); err != nil {
			t.Logf("%s is not installed", c.name)
			continue
		}
		tried++
		for range 2 { // the second replaces the first
			if _, err := installMCP(t.Context(), realExec, c, "user", mcp.Read, url, false); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		}
		got := func(token string) string {
			cmd := exec.CommandContext(t.Context(), c.name, "mcp", "get", mcpServerName) //nolint:gosec // the CLI under test
			cmd.Env = append(os.Environ(), mcp.TokenEnv+"="+token)
			out, _ := cmd.CombinedOutput()
			return string(out)
		}
		out := got(token)
		if strings.Contains(out, token) || !strings.Contains(out, url) {
			t.Errorf("%s mcp get: %s", c.name, out)
		}
		if c.name == "codex" {
			if !strings.Contains(out, "bearer_token_env_var: "+mcp.TokenEnv) {
				t.Errorf("codex does not read the token from %s: %s", mcp.TokenEnv, out)
			}
			if _, err := os.Stat(filepath.Join(home, ".agents", "skills")); err != nil {
				t.Errorf("codex skills: %v", err)
			}
		}
		if c.name == "claude" {
			if !strings.Contains(out, "Connected") {
				t.Errorf("claude did not reach the server with the token of %s: %s", mcp.TokenEnv, out)
			}
			if wrong := got(strings.Repeat("0", 64)); strings.Contains(wrong, "Connected") {
				t.Errorf("claude connected with another token: %s", wrong)
			}
		}
		for _, file := range []string{filepath.Join(home, ".claude.json"), filepath.Join(home, ".codex", "config.toml")} {
			if raw, err := os.ReadFile(file); err == nil && strings.Contains(string(raw), token) { //nolint:gosec // a file of the test
				t.Errorf("%s holds the token", file)
			}
		}
		if _, err := uninstallMCP(t.Context(), realExec, c, "user", url, false); err != nil {
			t.Errorf("%s uninstall: %v", c.name, err)
		}
	}
	if tried == 0 {
		t.Skip("neither claude nor codex is installed")
	}
}
