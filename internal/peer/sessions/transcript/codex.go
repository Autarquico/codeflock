package transcript

import (
	"encoding/json"
	"time"
)

type codexLine struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Payload   struct {
		Type      string          `json:"type"`
		Role      string          `json:"role"`
		Content   []codexBlock    `json:"content"`
		CallID    string          `json:"call_id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		Arguments json.RawMessage `json:"arguments"`
		Output    json.RawMessage `json:"output"`
	} `json:"payload"`
}

type codexBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Codex normalizes a Codex rollout. Only response_item lines are conversation;
// the rest (turn context, events) give no entry. Codex writes no marker of a
// failed call, so every outcome is unknown: the exit codes of its events do not
// carry the id of the call and are not paired.
func Codex(raw []byte) ([]Entry, error) { return parse(raw, readCodex) }

func readCodex(line []byte) []Entry {
	var l codexLine
	if json.Unmarshal(line, &l) != nil || l.Type != "response_item" {
		return nil
	}
	at, p := instant(l.Timestamp), l.Payload
	switch p.Type {
	case "message":
		return codexMessage(at, p.Role, p.Content)
	case "custom_tool_call", "function_call":
		args := p.Input
		if len(args) == 0 {
			args = p.Arguments
		}
		return []Entry{{At: at, Role: RoleToolCall, CallID: p.CallID, Tool: p.Name, Text: textOrJSON(args), Outcome: OutcomeUnknown}}
	case "custom_tool_call_output", "function_call_output":
		return []Entry{{At: at, Role: RoleToolResult, CallID: p.CallID, Text: textOf(p.Output), Outcome: OutcomeUnknown}}
	}
	return []Entry{{At: at, Role: RoleOther, Kind: p.Type}}
}

func codexMessage(at time.Time, role string, blocks []codexBlock) []Entry {
	if role != RoleUser && role != RoleAssistant {
		return []Entry{{At: at, Role: RoleOther, Kind: role}}
	}
	out := make([]Entry, 0, len(blocks))
	for _, b := range blocks {
		if b.Type == "input_text" || b.Type == "output_text" {
			out = append(out, Entry{At: at, Role: role, Text: b.Text})
		} else {
			out = append(out, Entry{At: at, Role: RoleOther, Kind: b.Type})
		}
	}
	return out
}

// textOrJSON is the arguments of a call as written: the string itself, or the
// JSON of what is not one.
func textOrJSON(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}
