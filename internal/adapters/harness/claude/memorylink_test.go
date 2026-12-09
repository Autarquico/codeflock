package claude_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/adapters/harness"
	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
)

// linkedMemory is a home whose CLAUDE.md is a link to target, made by link.
func linkedMemory(t *testing.T, link func(home string) string) (harness.Host, string) {
	t.Helper()
	h, home := newHost(t, map[string]string{".claude/settings.json": `{}`})
	target := link(home)
	if err := os.Symlink(target, filepath.Join(home, ".claude", "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	return h, home
}

func TestAClaudeMDThatIsALinkToARegularFileIsValidAndItsContentTravels(t *testing.T) {
	h, _ := linkedMemory(t, func(home string) string {
		dotfiles := filepath.Join(home, "dotfiles", "CLAUDE.md")
		if err := os.MkdirAll(filepath.Dir(dotfiles), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dotfiles, []byte("Always answer in French.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return dotfiles
	})
	if v, err := (claude.Adapter{}).ValidateConfig(t.Context(), h); err != nil || len(v.Issues) != 0 {
		t.Fatalf("validation: %+v, %v", v, err)
	}
	snap := snapshot(t, h)
	for _, c := range snap.Components {
		if c.Name != claude.MemoryComponent {
			continue
		}
		if len(c.Files) != 1 || c.Files[0].Path != "CLAUDE.md" || string(c.Files[0].Content) != "Always answer in French.\n" {
			t.Fatalf("CLAUDE.md = %+v", c.Files)
		}
		return
	}
	t.Fatalf("no CLAUDE.md in %+v", snap.Components)
}

func TestAClaudeMDThatIsABrokenLinkOrNotAFileIsStillAnError(t *testing.T) {
	for name, link := range map[string]func(home string) string{
		"broken":    func(home string) string { return filepath.Join(home, "nowhere") },
		"directory": func(home string) string { return home },
		// The user's own file, so trusted, but not memory: it must not travel.
		"credentials": func(home string) string {
			creds := filepath.Join(home, ".claude", claude.AuthFile)
			if err := os.WriteFile(creds, []byte(`{"claudeAiOauth":{"accessToken":"secret"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			return creds
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := linkedMemory(t, link)
			v, err := (claude.Adapter{}).ValidateConfig(t.Context(), h)
			if err != nil || len(v.Issues) != 1 || v.Issues[0].Component != claude.MemoryComponent {
				t.Errorf("validation: %+v, %v", v, err)
			}
			if _, err := (claude.Adapter{}).SnapshotConfig(t.Context(), h, harness.SnapshotOptions{}); err == nil {
				t.Error("snapshot of a CLAUDE.md that cannot be read succeeded")
			}
		})
	}
}

func TestALinkedClaudeMDThatIsTooBigSaysSoAndNotThatItIsNotAFile(t *testing.T) {
	h, _ := linkedMemory(t, func(home string) string {
		big := filepath.Join(home, "dotfiles", "CLAUDE.md")
		if err := os.MkdirAll(filepath.Dir(big), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(big, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(big, 17<<20); err != nil {
			t.Fatal(err)
		}
		return big
	})
	v, err := (claude.Adapter{}).ValidateConfig(t.Context(), h)
	if err != nil || len(v.Issues) != 1 || !strings.Contains(v.Issues[0].Message, "too big") || strings.Contains(v.Issues[0].Message, "not a regular file") {
		t.Errorf("validation: %+v, %v", v, err)
	}
}

func TestAClaudeMDLinkIsFollowedOnlyThroughWhatOnlyTheUserCanWrite(t *testing.T) {
	for name, link := range map[string]func(home string) string{
		"a target others can write": func(home string) string {
			target := filepath.Join(home, "dotfiles", "CLAUDE.md")
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(target, 0o666); err != nil { //nolint:gosec // the point of the test
				t.Fatal(err)
			}
			return target
		},
		"a directory others can write": func(home string) string {
			dir := filepath.Join(home, "shared")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o777); err != nil { //nolint:gosec // the point of the test
				t.Fatal(err)
			}
			target := filepath.Join(dir, "CLAUDE.md")
			if err := os.WriteFile(target, []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return target
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := linkedMemory(t, link)
			v, err := (claude.Adapter{}).ValidateConfig(t.Context(), h)
			if err != nil || len(v.Issues) != 1 || v.Issues[0].Component != claude.MemoryComponent {
				t.Errorf("validation: %+v, %v", v, err)
			}
			if _, err := (claude.Adapter{}).SnapshotConfig(t.Context(), h, harness.SnapshotOptions{}); err == nil {
				t.Error("snapshot followed an untrusted link")
			}
		})
	}
}
