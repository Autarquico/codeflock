//go:build linux || darwin

package runner_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/peer/runner"
	"github.com/Autarquico/codeflock/internal/providers/usage"
)

// Scenario: La key no llega al agente. The keys are in the environment of the
// test, so in that of the shell that launches and of the tmux server it starts.
// There is no eval runner in this base: the evals will go through the same
// wrapper (ScrubAgentSession) when it exists.
func TestHarnessStartsWithoutTheAdminKeys(t *testing.T) {
	t.Setenv(usage.AnthropicKeyEnv, "sk-ant-admin-secret")
	t.Setenv(usage.OpenAIKeyEnv, "sk-admin-secret")
	t.Setenv("CLAUDE_CONFIG_DIR", "/keep/me")
	dump := filepath.Join(t.TempDir(), "env")
	e := newEnvWith(t, func(string) runner.Agent { return envDumpAgent{dump: dump} })
	if _, err := e.r.Launch(t.Context(), e.id, "x"); err != nil {
		t.Fatal(err)
	}
	var got string
	eventually(t, "the harness to dump its environment", func() bool {
		b, err := os.ReadFile(dump) //nolint:gosec // a file of the test
		got = string(b)
		return err == nil && strings.Contains(got, "PATH=")
	})
	for _, leak := range []string{usage.AnthropicKeyEnv, usage.OpenAIKeyEnv, "secret"} {
		if strings.Contains(got, leak) {
			t.Errorf("harness environment has %s", leak)
		}
	}
	if !strings.Contains(got, "CLAUDE_CONFIG_DIR=/keep/me") {
		t.Error("harness environment lost CLAUDE_CONFIG_DIR")
	}
}
