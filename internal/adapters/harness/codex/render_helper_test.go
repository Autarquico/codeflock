package codex_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Autarquico/codeflock/internal/adapters/harness"
	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
	"github.com/Autarquico/codeflock/internal/support/redact"
)

// applyToRun applies snap as the configuration of a Run into a new directory
// and returns it.
func applyToRun(t *testing.T, h harness.Host, snap harness.NativeSnapshot) (string, error) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "config")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := codex.Adapter{}.ApplyConfig(t.Context(), h, snap, harness.ApplyOptions{Target: harness.TargetRun{Dir: dir}})
	return dir, err
}

// renderedConfigToml is the config.toml a Run gets: snap applied, and each
// marker replaced by its value (by ref, unescaped) as a TOML basic string.
func renderedConfigToml(t *testing.T, h harness.Host, snap harness.NativeSnapshot, values map[string][]byte) []byte {
	t.Helper()
	dir, err := applyToRun(t, h, snap)
	if err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(dir, codex.ConfigComponent)) //nolint:gosec // temporary dir
	if err != nil {
		t.Fatal(err)
	}
	out, err := harness.RenderSecrets(content, func(ref string) ([]byte, error) {
		return redact.TOMLBasicString(values[ref])
	})
	if err != nil {
		t.Fatalf("RenderSecrets: %v", err)
	}
	return out
}
