package skills_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/cli/skills"
)

func TestCodeflockCarriesTheVersionAndNamesEveryTool(t *testing.T) {
	b, err := skills.Render("codeflock", "0.5.0-beta.1")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, tool := range []string{"peers_list", "jobs_list", "jobs_get", "jobs_run", "jobs_screen", "jobs_send", "jobs_stop", "jobs_resume", "jobs_attach"} {
		if !strings.Contains(text, tool) {
			t.Errorf("the skill does not mention %s", tool)
		}
	}
}

func TestEverySkillCarriesTheVersionAndItsName(t *testing.T) {
	for _, name := range skills.Claude {
		b, err := skills.Render(name, "0.5.0-beta.1")
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		if !strings.Contains(text, skills.Marker+"0.5.0-beta.1 -->") || strings.Contains(text, "{{") {
			t.Errorf("%s: version not written into the marker", name)
		}
		if !strings.HasPrefix(text, "---\nname: "+name+"\n") {
			t.Errorf("%s: the front matter does not name it", name)
		}
	}
}

func TestCodexGetsOnlyWhatItCanRun(t *testing.T) {
	if !slices.Equal(skills.Codex, []string{"codeflock"}) {
		t.Errorf("Codex gets %v: /handto and /workers are slash commands of Claude Code", skills.Codex)
	}
	for _, name := range skills.Codex {
		if !slices.Contains(skills.Claude, name) {
			t.Errorf("%s goes to Codex but not to Claude Code", name)
		}
	}
}

func TestRenderRefusesAVersionThatBreaksTheFileAndAnUnknownSkill(t *testing.T) {
	if _, err := skills.Render("codeflock", "1 --> <!--"); err == nil {
		t.Error("accepted a version with markup")
	}
	if _, err := skills.Render("../codeflock", "1.0.0"); err == nil {
		t.Error("rendered a skill that is not embedded")
	}
}
