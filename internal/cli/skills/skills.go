// Package skills holds the skills that `cflk mcp install` writes where Claude
// Code or Codex read skills.
package skills

import (
	"bytes"
	"embed"
	"fmt"
	"regexp"
)

//go:embed */SKILL.md
var files embed.FS

const (
	versionVar = "{{cflk-version}}"
	// Marker starts the line that tells a SKILL.md was written by cflk.
	Marker = "<!-- cflk-version: "
)

// Every tool gets the codeflock skill. Claude Code also gets /handto and
// /workers: they are its slash commands and use its `!` preprocessing.
var (
	Claude = []string{"codeflock", "handto", "workers"}
	Codex  = []string{"codeflock"}
)

var versionRE = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)

// Render is the SKILL.md called name that the cflk of this version writes.
func Render(name, version string) ([]byte, error) {
	if !versionRE.MatchString(version) {
		return nil, fmt.Errorf("version %q cannot be written into the skill", version)
	}
	b, err := files.ReadFile(name + "/SKILL.md")
	if err != nil {
		return nil, fmt.Errorf("no skill called %q", name)
	}
	return bytes.ReplaceAll(b, []byte(versionVar), []byte(version)), nil
}
