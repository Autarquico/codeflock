package transcript

import (
	"encoding/json"
	"time"
)

type claudeLine struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Message   *struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   *bool           `json:"is_error"`
}

// Claude normalizes the main transcript of a Claude Code session. Lines
// without a message, or whose type is not user or assistant (bookkeeping of
// the harness, copies of requests), are not conversation and give no entry; a
// block it does not know is other with its type.
func Claude(raw []byte) ([]Entry, error) { return parse(raw, readClaude) }

func readClaude(line []byte) []Entry {
	var l claudeLine
	if json.Unmarshal(line, &l) != nil || l.Message == nil {
		return nil
	}
	var role string
	switch l.Type {
	case "user":
		role = RoleUser
	case "assistant":
		role = RoleAssistant
	default:
		return nil
	}
	at := instant(l.Timestamp)

	var text string
	if json.Unmarshal(l.Message.Content, &text) == nil {
		return []Entry{{At: at, Role: role, Text: text}}
	}
	var blocks []claudeBlock
	if json.Unmarshal(l.Message.Content, &blocks) != nil {
		return nil
	}
	out := make([]Entry, 0, len(blocks))
	for _, b := range blocks {
		out = append(out, claudeEntry(at, role, b))
	}
	return out
}

func claudeEntry(at time.Time, role string, b claudeBlock) Entry {
	switch b.Type {
	case "text":
		return Entry{At: at, Role: role, Text: b.Text}
	case "tool_use":
		return Entry{At: at, Role: RoleToolCall, CallID: b.ID, Tool: b.Name, Text: string(b.Input), Outcome: OutcomeUnknown}
	case "tool_result":
		return Entry{At: at, Role: RoleToolResult, CallID: b.ToolUseID, Text: textOf(b.Content), Outcome: claudeOutcome(b.IsError)}
	}
	return Entry{At: at, Role: RoleOther, Kind: b.Type}
}

func claudeOutcome(isError *bool) string {
	switch {
	case isError == nil:
		return OutcomeUnknown
	case *isError:
		return OutcomeError
	}
	return OutcomeOK
}
