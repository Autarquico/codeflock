// Package transcript normalizes the native session files of a harness (the
// transcript of Claude Code, the rollout of Codex) into one flat list of
// entries, one per content block. Calls and their results are paired by id; an
// outcome the harness did not write is unknown, never deduced. Text is redacted
// whole and then cut, so that no cut can leave half of a secret the redaction
// would no longer see; what leaves this package is bounded and scrubbed.
package transcript

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
	"github.com/Autarquico/codeflock/internal/peer/sessions/usage"
	"github.com/Autarquico/codeflock/internal/support/redact"
)

// The roles of an entry and the outcomes of a call.
const (
	RoleUser       = "user"
	RoleAssistant  = "assistant"
	RoleToolCall   = "tool_call"
	RoleToolResult = "tool_result"
	RoleOther      = "other"

	OutcomeOK      = "ok"
	OutcomeError   = "error"
	OutcomeUnknown = "unknown"
)

const (
	// ToolLimit is the most bytes of the arguments or of the result of a tool.
	ToolLimit = 2 << 10
	// EntryLimit is the most bytes of the text of any entry.
	EntryLimit = 16 << 10
	// Cut is what a text that was cut ends with.
	Cut = "…[recortado]"
)

// Entry is one content block of a session. Outcome is set only on tool_call and
// tool_result; Kind only on other, with the raw type the reader did not
// interpret. Tool and CallID are set on both sides of a call.
type Entry struct {
	At      time.Time `json:"at"`
	Role    string    `json:"role"`
	Text    string    `json:"text,omitempty"`
	CallID  string    `json:"call_id,omitempty"`
	Tool    string    `json:"tool,omitempty"`
	Outcome string    `json:"outcome,omitempty"`
	Kind    string    `json:"kind,omitempty"`
}

// parse is the common shape of both readers: the lines of raw become entries,
// then calls and results are paired.
func parse(raw []byte, read func(line []byte) []Entry) ([]Entry, error) {
	ls, err := usage.Lines(raw)
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for _, g := range group(ls, read) {
		for _, e := range g {
			entries = append(entries, scrub(e))
		}
	}
	return entries, nil
}

// readLines normalizes consecutive whole lines of a session, the entries of each
// line apart, with the calls and results paired among the lines given: a call
// whose result is in another window keeps its outcome unknown, and a result
// whose call is in another has no tool. The entries are not scrubbed: Page
// does it. A line that is not JSON gives no entries.
func readLines(adapter string, lines [][]byte) ([][]Entry, error) {
	switch adapter {
	case claude.ID:
		return group(lines, readClaude), nil
	case codex.ID:
		return group(lines, readCodex), nil
	}
	return nil, fmt.Errorf("transcript: %s keeps no transcript this peer reads", adapter)
}

// group reads every line and pairs the calls and results of all of them.
func group(lines [][]byte, read func(line []byte) []Entry) [][]Entry {
	groups := make([][]Entry, len(lines))
	var flat []Entry
	for i, l := range lines {
		groups[i] = read(l)
		flat = append(flat, groups[i]...)
	}
	pair(flat)
	for i, at := 0, 0; i < len(groups); i++ {
		groups[i] = flat[at : at+len(groups[i]) : at+len(groups[i])]
		at += len(groups[i])
	}
	return groups
}

// pair gives every call the outcome of its result and every result the tool of
// its call, whatever the order or the line they came in. A call with no result
// keeps the outcome unknown.
func pair(entries []Entry) {
	results := map[string]int{}
	tools := map[string]string{}
	for i, e := range entries {
		switch {
		case e.Role == RoleToolResult && e.CallID != "":
			results[e.CallID] = i
		case e.Role == RoleToolCall && e.CallID != "":
			tools[e.CallID] = e.Tool
		}
	}
	for i, e := range entries {
		switch e.Role {
		case RoleToolCall:
			if r, ok := results[e.CallID]; ok {
				entries[i].Outcome = entries[r].Outcome
			}
		case RoleToolResult:
			entries[i].Tool = tools[e.CallID]
		}
	}
}

// NameLimit bounds the names an entry carries: its tool, call id and kind.
const NameLimit = 256

// scrub redacts the text of an entry whole and then cuts it to the limit of its
// role; its names are redacted and cut too.
func scrub(e Entry) Entry {
	limit := EntryLimit
	if e.Role == RoleToolCall || e.Role == RoleToolResult {
		limit = ToolLimit
	}
	if text, cut := clip(redact.Text(e.Text), limit); cut {
		e.Text = text + Cut
	} else {
		e.Text = text
	}
	e.Tool, _ = clip(redact.Text(e.Tool), NameLimit)
	e.CallID, _ = clip(redact.Text(e.CallID), NameLimit)
	e.Kind, _ = clip(redact.Text(e.Kind), NameLimit)
	return e
}

// clip keeps at most limit bytes of s, never splitting a rune, and says whether
// it cut.
func clip(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	end := limit
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end], true
}

func instant(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// textOf is the text of a field that is a string or a list of blocks with a
// text; anything else has none.
func textOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}
