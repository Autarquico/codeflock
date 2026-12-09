// Package skills holds the skills that `cflk mcp install` writes where Claude
// Code or Codex read skills.
package skills

import (
	"bufio"
	"bytes"
	"embed"
	"fmt"
	"regexp"
	"strings"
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

// legacyMarker is how cflk 0.4.0-beta.5 and beta.6 marked their skills.
const legacyMarker = "<!-- cf-version: "

// markerLines is how far into a SKILL.md the marker may be: right after the
// front matter, where cflk writes it.
const markerLines = 20

// WrittenByCflk says whether a SKILL.md is one cflk wrote, of this version or
// an older one: a line near the top starts with the marker. A skill of the user
// that only mentions the marker further down is not.
func WrittenByCflk(b []byte) bool {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for n := 0; n < markerLines && sc.Scan(); n++ {
		if line := sc.Text(); strings.HasPrefix(line, Marker) || strings.HasPrefix(line, legacyMarker) {
			return true
		}
	}
	return false
}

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
