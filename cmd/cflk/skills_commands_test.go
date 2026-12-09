package main

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/Autarquico/codeflock/internal/buildinfo"
	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/cli/skills"
)

var allowedCflk = regexp.MustCompile(`Bash\(cflk ([^)]*)\)`)

// The skills are written against this CLI: every `cflk` command that one lets
// the model run must exist here with its flags, or the skill breaks the day it
// is installed, as /handto did when 0.5 dropped `worker list`.
func TestEveryCflkCommandThatASkillAllowsExists(t *testing.T) {
	for _, name := range skills.Claude {
		b, err := skills.Render(name, buildinfo.Get().Version)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range allowedCflk.FindAllStringSubmatch(string(b), -1) {
			pattern, _, _ := strings.Cut(m[1], " -- ") // the prompt after -- is not a flag
			args := append(strings.Fields(strings.ReplaceAll(pattern, "*", "x")), "--help")
			var out, errOut bytes.Buffer
			code := cli.RunContextWith(t.Context(), cli.Options{Commands: []*cobra.Command{newMCPCommand(nil)}}, args, strings.NewReader(""), &out, &errOut)
			if code != 0 {
				t.Errorf("%s allows `cflk %s`, which this cflk rejects: %s", name, m[1], strings.TrimSpace(errOut.String()+out.String()))
			}
		}
	}
}
