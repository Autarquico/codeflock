//go:build realcli && (linux || darwin)

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/mcp"
)

// These tests run install and uninstall against the real `claude mcp` and
// `codex mcp`, in a home of their own: no model is called and nothing of the
// machine's configuration is touched.
//
//	go test -tags realcli -run RealMCP ./cmd/cflk
func TestRealMCPInstallAndUninstall(t *testing.T) {
	for _, c := range []mcpClient{claudeClient, codexClient} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := exec.LookPath(c.name); err != nil {
				t.Skipf("%s is not installed", c.name)
			}
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
			t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
			if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil { // Codex wants it to exist
				t.Fatal(err)
			}

			res, err := installMCP(t.Context(), realExec, c, "user", mcp.Read, "", false)
			if err != nil {
				t.Fatal(err)
			}
			if again, err := installMCP(t.Context(), realExec, c, "user", mcp.Write, "", false); err != nil {
				t.Fatalf("install again with another profile: %v (first: %+v)", err, res)
			} else if strings.Contains(states(again), "written") {
				t.Errorf("the skills were written twice: %s", states(again))
			}
			out, err := exec.CommandContext(t.Context(), c.name, c.getArgs()[1:]...).CombinedOutput() //nolint:gosec // the real CLI
			if err != nil || !replaceable(out) || !strings.Contains(string(out), "--profile write") {
				t.Fatalf("%s mcp get: %v\n%s", c.name, err, out)
			}
			if c.timeoutKey && !strings.Contains(string(out), toolTimeoutKey+": "+strconv.Itoa(toolTimeoutSeconds)) {
				t.Errorf("%s does not see the tool timeout:\n%s", c.name, out)
			}

			if _, err := uninstallMCP(t.Context(), realExec, c, "user", "", false); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.CommandContext(t.Context(), c.name, c.getArgs()[1:]...).CombinedOutput(); err == nil || !notFound(out) { //nolint:gosec // the real CLI
				t.Errorf("still registered after uninstall: %v\n%s", err, out)
			}
		})
	}
}
