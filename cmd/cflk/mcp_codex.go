package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
	"github.com/Autarquico/codeflock/internal/support/atomicfile"
)

// toolTimeoutKey is the setting of a server in the configuration of Codex that
// says how long a tool call may take; without it Codex cuts the call at a minute.
const toolTimeoutKey = "tool_timeout_sec"

// toolTimeoutSeconds covers the longest call of the server: a move or a finish
// that has to find the Job first.
var toolTimeoutSeconds = int((findTimeout + moveTimeout).Seconds()) + 60

// codexConfig is the configuration file of Codex; tests replace it.
var codexConfig = func() string {
	dir := os.Getenv(codex.ConfigHomeEnv)
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".codex")
	}
	return filepath.Join(dir, "config.toml")
}

// A TOML name may be bare, "quoted" or 'literal'.
func tomlName(name string) string { return `(` + name + `|"` + name + `"|'` + name + `')` }

var (
	serverTable  = regexp.MustCompile(`^\[\s*mcp_servers\s*\.\s*` + tomlName(mcpServerName) + `\s*\]\s*(#.*)?$`)
	anyTable     = regexp.MustCompile(`^\[`)
	timeoutEntry = regexp.MustCompile(`^` + tomlName(toolTimeoutKey) + `\s*=\s*([0-9_]+)?`)
	utf8BOM      = []byte("\xef\xbb\xbf")
)

// codexTOML is the configuration of Codex as lines, with what install needs
// to know of the table of the server called cflk.
type codexTOML struct {
	lines   []string
	bom     bool
	eol     string // "\r" when the file has CRLF line endings
	table   int    // the line of [mcp_servers.cflk], -1 if there is none
	timeout int    // the line of its tool_timeout_sec, -1 if there is none
	seconds int    // the value of that line, 0 if it is not a plain integer
}

func readCodexTOML(path string) (codexTOML, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the configuration of Codex, where codex mcp add writes
	if err != nil {
		return codexTOML{}, err
	}
	c := codexTOML{bom: bytes.HasPrefix(data, utf8BOM), table: -1, timeout: -1}
	text := string(bytes.TrimPrefix(data, utf8BOM))
	if strings.Contains(text, "\r\n") {
		c.eol = "\r"
	}
	c.lines = strings.Split(text, "\n")
	for i, line := range c.lines {
		line = strings.TrimSpace(line)
		switch {
		case c.table < 0 && serverTable.MatchString(line):
			c.table = i
		case c.table >= 0 && anyTable.MatchString(line):
			return c, nil
		case c.table >= 0 && c.timeout < 0 && timeoutEntry.MatchString(line):
			c.timeout = i
			c.seconds, _ = strconv.Atoi(strings.ReplaceAll(timeoutEntry.FindStringSubmatch(line)[2], "_", ""))
		}
	}
	return c, nil
}

// readToolTimeout is the tool_timeout_sec of the server called cflk, if
// someone set one; install carries it over the remove and add of a reinstall.
func readToolTimeout(path string) (int, bool) {
	c, err := readCodexTOML(path)
	if err != nil || c.seconds <= 0 {
		return 0, false
	}
	return c.seconds, true
}

// setToolTimeout writes `tool_timeout_sec = seconds` into the table of the
// server called cflk, which `codex mcp add` has just written. A value that is
// already there stays. The rest of the file is kept as it was, line endings
// and a leading BOM included, and a symlinked file is written where it points.
func setToolTimeout(path string, seconds int) error {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	c, err := readCodexTOML(path)
	switch {
	case err != nil:
		return err
	case c.table < 0:
		return fmt.Errorf("%s has no [mcp_servers.%s]", path, mcpServerName)
	case c.timeout >= 0:
		return nil
	}
	entry := fmt.Sprintf("%s = %d%s", toolTimeoutKey, seconds, c.eol)
	lines := append(c.lines[:c.table+1:c.table+1], append([]string{entry}, c.lines[c.table+1:]...)...)
	out := strings.Join(lines, "\n")
	if c.bom {
		out = string(utf8BOM) + out
	}
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	return atomicfile.Write(path, []byte(out), mode)
}
