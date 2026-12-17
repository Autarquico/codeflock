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
	"github.com/Autarquico/codeflock/internal/mcp"
	"github.com/Autarquico/codeflock/internal/support/atomicfile"
)

// toolTimeoutKey is the setting of a server in the configuration of Codex that
// says how long a tool call may take; without it Codex cuts the call at a minute.
const toolTimeoutKey = "tool_timeout_sec"

// approvalKey is the setting of a tool of the server that says whether Codex
// asks before calling it; without "approve" it refuses to call the tool where
// nobody can answer, as in a Job. Only the tools that look get it: the ones that
// change something stay asked, because nobody in a Job could answer for them.
const (
	approvalKey     = "approval_mode"
	approvalDefault = "approve"
)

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

const (
	serverPath = `\[\s*mcp_servers\s*\.\s*` // then the name of the server
	anyName    = `(?:[A-Za-z0-9_-]+|"[^"]*"|'[^']*')`
)

var (
	serverTable = regexp.MustCompile(`^` + serverPath + tomlName(mcpServerName) + `\s*\]\s*(#.*)?$`)
	toolsTable  = regexp.MustCompile(`^` + serverPath + tomlName(mcpServerName) + `\s*\.\s*tools\s*[.\]]`)
	toolTable   = regexp.MustCompile(`^` + serverPath + tomlName(mcpServerName) + `\s*\.\s*tools\s*\.\s*(` + anyName + `)\s*\]\s*(#.*)?$`)
	toolsKey    = regexp.MustCompile(`^` + tomlName("tools") + `\s*[.=]`)
	timeoutKey  = regexp.MustCompile(`^` + tomlName(toolTimeoutKey) + `\s*=\s*(.*)$`)
	anyTable    = regexp.MustCompile(`^\[`)
	integer     = regexp.MustCompile(`^([0-9][0-9_]*)\s*(#.*)?$`)
	utf8BOM     = []byte("\xef\xbb\xbf")
)

// codexSetting is a key of the table of the server and its value as TOML.
type codexSetting struct{ key, value string }

// toolBlock is a table under [mcp_servers.cflk.tools] as lines, from its header.
type toolBlock struct {
	name  string // of the tool, unquoted; "" for a table that is not [mcp_servers.cflk.tools.<name>]
	lines []string
}

// codexTOML is the configuration of Codex as lines, with what install needs
// to know of the table of the server called cflk.
type codexTOML struct {
	lines   []string
	bom     bool
	eol     string      // "\r" when the file has CRLF line endings
	table   int         // the line of [mcp_servers.cflk], -1 if there is none
	timeout *string     // what follows the "=" of tool_timeout_sec in the table, if it has one
	tools   []toolBlock // the tables under the tools of the server, as the file has them
	inline  bool        // the table sets "tools" as a key, so a table of a tool would repeat it
}

func unquote(name string) string {
	if n := len(name); n >= 2 && (name[0] == '"' || name[0] == '\'') {
		return name[1 : n-1]
	}
	return name
}

func readCodexTOML(path string) (codexTOML, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the configuration of Codex, where codex mcp add writes
	if err != nil {
		return codexTOML{}, err
	}
	c := codexTOML{bom: bytes.HasPrefix(data, utf8BOM), table: -1}
	body := string(bytes.TrimPrefix(data, utf8BOM))
	if strings.Contains(body, "\r\n") {
		c.eol = "\r"
	}
	c.lines = strings.Split(body, "\n")
	inServer, inTool := false, false
	for i, raw := range c.lines {
		line := strings.TrimSpace(raw)
		if anyTable.MatchString(line) {
			inServer, inTool = false, false
			switch {
			case c.table < 0 && serverTable.MatchString(line):
				c.table, inServer = i, true
			case toolsTable.MatchString(line):
				b := toolBlock{lines: []string{raw}}
				if m := toolTable.FindStringSubmatch(line); m != nil {
					b.name = unquote(m[2])
				}
				c.tools, inTool = append(c.tools, b), true
			}
			continue
		}
		switch {
		case inServer:
			if m := timeoutKey.FindStringSubmatch(line); m != nil && c.timeout == nil {
				c.timeout = &m[2]
			}
			c.inline = c.inline || toolsKey.MatchString(line)
		case inTool:
			last := &c.tools[len(c.tools)-1]
			last.lines = append(last.lines, raw)
		}
	}
	return c, nil
}

// hasTool says whether the file has the table of a tool, however its name is quoted.
func (c codexTOML) hasTool(name string) bool {
	for _, b := range c.tools {
		if b.name == name {
			return true
		}
	}
	return false
}

// codexPlan is what install leaves in the configuration of Codex.
type codexPlan struct {
	settings []codexSetting // keys of the table of the server
	tools    []toolBlock    // tables of its tools: those someone wrote, which the add drops, and the approvals
	approved []string       // the tools that get approval_mode = "approve" now
	kept     []string       // settings left as they are because their value cannot be read
}

// planCodex works out what install writes, from the configuration as it is
// before the remove and add of a reinstall, which drop what is under the table
// of the server. The timeout covers the longest call (a longer one someone set
// survives; a shorter one, maybe from an older cflk, is raised); a value that
// cannot be read is not replaced, it stays. Every table of a tool that someone
// wrote is carried over untouched, and a tool that looks and has none gets
// approval_mode = "approve".
func planCodex(path string) codexPlan {
	c, err := readCodexTOML(path)
	if err != nil {
		c = codexTOML{}
	}
	var p codexPlan
	timeout := strconv.Itoa(toolTimeoutSeconds)
	if c.timeout != nil {
		if m := integer.FindStringSubmatch(strings.TrimSpace(*c.timeout)); m != nil {
			kept, _ := strconv.Atoi(strings.ReplaceAll(m[1], "_", ""))
			timeout = strconv.Itoa(max(kept, toolTimeoutSeconds))
		} else if v := strings.TrimSpace(*c.timeout); v != "" {
			timeout = v
			p.kept = append(p.kept, toolTimeoutKey)
		}
	}
	p.settings = []codexSetting{{toolTimeoutKey, timeout}}
	p.tools = c.tools
	if c.inline {
		return p
	}
	for _, name := range mcp.ReadToolNames() {
		if !c.hasTool(name) {
			p.approved = append(p.approved, name)
			p.tools = append(p.tools, toolBlock{name, []string{
				fmt.Sprintf("[mcp_servers.%s.tools.%s]", mcpServerName, name),
				fmt.Sprintf("%s = %s", approvalKey, strconv.Quote(approvalDefault)),
			}})
		}
	}
	return p
}

// setCodexConfig writes the plan into the configuration of Codex, where
// `codex mcp add` has just written the table of the server called cflk. A key
// or a table that is already there stays. The rest of the file is kept as it
// was, line endings and a leading BOM included, and a symlinked file is
// written where it points.
func setCodexConfig(path string, p codexPlan) error {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	c, err := readCodexTOML(path)
	if err != nil {
		return err
	}
	if c.table < 0 {
		return fmt.Errorf("%s has no [mcp_servers.%s]", path, mcpServerName)
	}
	var entries []string
	for _, s := range p.settings {
		if s.key != toolTimeoutKey || c.timeout == nil {
			entries = append(entries, fmt.Sprintf("%s = %s%s", s.key, s.value, c.eol))
		}
	}
	lines := append(c.lines[:c.table+1:c.table+1], append(entries, c.lines[c.table+1:]...)...)
	var blocks []toolBlock
	for _, b := range p.tools {
		if !c.inline && (b.name == "" || !c.hasTool(b.name)) {
			blocks = append(blocks, b)
		}
	}
	if len(blocks) > 0 {
		lines = trimTrailingBlank(lines)
		for _, b := range blocks {
			lines = append(lines, c.eol)
			for _, l := range trimTrailingBlank(b.lines) {
				lines = append(lines, strings.TrimRight(l, "\r")+c.eol)
			}
		}
		lines = append(lines, "")
	}
	if len(entries) == 0 && len(blocks) == 0 {
		return nil
	}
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

func trimTrailingBlank(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
