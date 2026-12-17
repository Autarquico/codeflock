package transcript_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/peer/sessions/transcript"
	"github.com/Autarquico/codeflock/internal/peer/sessions/usage"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // fixture names are literals of this file
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func count(entries []transcript.Entry, keep func(transcript.Entry) bool) int {
	n := 0
	for _, e := range entries {
		if keep(e) {
			n++
		}
	}
	return n
}

func role(r string) func(transcript.Entry) bool {
	return func(e transcript.Entry) bool { return e.Role == r }
}

func assertEveryCallHasItsResult(t *testing.T, entries []transcript.Entry) {
	t.Helper()
	results := map[string]transcript.Entry{}
	for _, e := range entries {
		if e.Role == transcript.RoleToolResult {
			results[e.CallID] = e
		}
	}
	for _, e := range entries {
		if e.Role != transcript.RoleToolCall {
			continue
		}
		r, ok := results[e.CallID]
		if !ok || r.Tool != e.Tool || e.Tool == "" || r.Outcome != e.Outcome {
			t.Errorf("call %s (%s) is not paired with its result: %+v", e.CallID, e.Tool, r)
		}
	}
}

func TestClaudeFixtureHasOneEntryPerBlockAndPairsEveryCall(t *testing.T) {
	entries, err := transcript.Claude(fixture(t, "claude-tools.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for r, want := range map[string]int{
		transcript.RoleUser: 6, transcript.RoleAssistant: 15,
		transcript.RoleToolCall: 36, transcript.RoleToolResult: 36, transcript.RoleOther: 27,
	} {
		if got := count(entries, role(r)); got != want {
			t.Errorf("%s: got %d, want %d", r, got, want)
		}
	}
	assertEveryCallHasItsResult(t, entries)
	errors := count(entries, func(e transcript.Entry) bool { return e.Outcome == transcript.OutcomeError })
	if errors != 10 { // 5 calls and their 5 results
		t.Errorf("entries with error: got %d, want 10", errors)
	}
	for i := 1; i < len(entries); i++ {
		if entries[i].At.Before(entries[i-1].At) {
			t.Fatalf("entry %d is out of order", i)
		}
	}
	if entries[0].Role != transcript.RoleUser || entries[0].At.IsZero() {
		t.Errorf("first entry: %+v", entries[0])
	}
}

func TestCodexFixtureHasEveryOutcomeUnknown(t *testing.T) {
	entries, err := transcript.Codex(fixture(t, "codex-tools.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for r, want := range map[string]int{
		transcript.RoleUser: 3, transcript.RoleAssistant: 2,
		transcript.RoleToolCall: 10, transcript.RoleToolResult: 10,
	} {
		if got := count(entries, role(r)); got != want {
			t.Errorf("%s: got %d, want %d", r, got, want)
		}
	}
	assertEveryCallHasItsResult(t, entries)
	for _, e := range entries {
		if (e.Role == transcript.RoleToolCall || e.Role == transcript.RoleToolResult) && e.Outcome != transcript.OutcomeUnknown {
			t.Errorf("outcome deduced: %+v", e)
		}
		if e.Role == transcript.RoleOther && (e.Kind == "" || e.Text != "") {
			t.Errorf("other without kind or with invented text: %+v", e)
		}
	}
	for i := 1; i < len(entries); i++ {
		if entries[i].At.Before(entries[i-1].At) {
			t.Fatalf("entry %d is out of order", i)
		}
	}
}

func TestDifficultClaudeCalls(t *testing.T) {
	raw := `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","message":{"content":[{"type":"tool_use","id":"a","name":"Read","input":{"p":1}},{"type":"tool_use","id":"b","name":"Bash","input":{}},{"type":"tool_use","id":"c","name":"Grep","input":{}}]}}
{"type":"user","timestamp":"2026-01-01T00:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"b","content":[{"type":"text","text":"boom"}],"is_error":true},{"type":"tool_result","tool_use_id":"a","content":"fine","is_error":false}]}}
`
	entries, err := transcript.Claude([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ role, id, tool, outcome, text string }{
		{"tool_call", "a", "Read", "ok", `{"p":1}`},
		{"tool_call", "b", "Bash", "error", "{}"},
		{"tool_call", "c", "Grep", "unknown", "{}"},
		{"tool_result", "b", "Bash", "error", "boom"},
		{"tool_result", "a", "Read", "ok", "fine"},
	}
	if len(entries) != len(want) {
		t.Fatalf("got %d entries: %+v", len(entries), entries)
	}
	for i, w := range want {
		e := entries[i]
		if e.Role != w.role || e.CallID != w.id || e.Tool != w.tool || e.Outcome != w.outcome || e.Text != w.text {
			t.Errorf("entry %d: got %+v, want %+v", i, e, w)
		}
	}
}

func TestDifficultCodexCallsInEitherFormat(t *testing.T) {
	raw := `{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"function_call","call_id":"x","name":"shell","arguments":"{\"cmd\":\"ls\"}"}}
{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"y","name":"exec","input":"code"}}
{"timestamp":"2026-01-01T00:00:03Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"y","output":[{"type":"input_text","text":"out"}]}}
{"timestamp":"2026-01-01T00:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"x","output":"plain"}}
{"timestamp":"2026-01-01T00:00:05Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"z","name":"exec","input":"never answered"}}
`
	entries, err := transcript.Codex([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 5 {
		t.Fatalf("got %d entries", len(entries))
	}
	if entries[0].Text != `{"cmd":"ls"}` || entries[2].Tool != "exec" || entries[3].Tool != "shell" || entries[3].Text != "plain" {
		t.Errorf("not paired: %+v", entries)
	}
	for _, e := range entries {
		if e.Outcome != transcript.OutcomeUnknown {
			t.Errorf("outcome deduced: %+v", e)
		}
	}
}

func TestTruncationIsOnRunesAndMarked(t *testing.T) {
	big := strings.Repeat("é", transcript.EntryLimit) // 2 bytes each
	raw := `{"type":"user","message":{"content":"` + big + `"}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"T","input":"` + strings.Repeat("ñ", 3000) + `"}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"` + strings.Repeat("a", 5000) + `"}]}}
`
	entries, err := transcript.Claude([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for i, limit := range []int{transcript.EntryLimit, transcript.ToolLimit, transcript.ToolLimit} {
		text := entries[i].Text
		body, ok := strings.CutSuffix(text, transcript.Cut)
		if !ok || len(body) < limit-1 || len(body) > limit {
			t.Errorf("entry %d: marked=%v body=%d bytes, want %d or one less (a rune)", i, ok, len(body), limit)
		}
		if strings.ToValidUTF8(text, "?") != text {
			t.Errorf("entry %d: cut inside a rune", i)
		}
	}
	short := `{"type":"user","message":{"content":"hola"}}` + "\n"
	e, _ := transcript.Claude([]byte(short))
	if e[0].Text != "hola" {
		t.Errorf("short text changed: %q", e[0].Text)
	}
}

// A secret across the cut is redacted whole before the text is cut: no half of
// it is left for the redaction not to see.
func TestASecretAcrossTheCutIsRedactedWhole(t *testing.T) {
	for _, secret := range []string{"https://oauth2:ghp_SECRETTOKEN123456789@github.com/o/r.git", "someone@host.dev"} {
		text := strings.Repeat("a ", (transcript.EntryLimit-10)/2) + secret + " tail"
		raw, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": text}})
		entries, err := transcript.Claude(append(raw, '\n'))
		if err != nil {
			t.Fatal(err)
		}
		got := entries[0].Text
		if len(got) > transcript.EntryLimit+len(transcript.Cut) || !strings.HasSuffix(got, transcript.Cut) {
			t.Errorf("the text was not cut: %d bytes", len(got))
		}
		for _, part := range []string{"SECRETTOKEN", "ghp_", "someone"} {
			if strings.Contains(got, part) {
				t.Errorf("%q is left after the cut", part)
			}
		}
	}
	short, _ := transcript.Claude([]byte(`{"type":"user","message":{"content":"mail me@host.dev now"}}` + "\n"))
	if short[0].Text != "mail <redacted> now" {
		t.Errorf("got %q", short[0].Text)
	}
}

// The names an entry carries are bounded and redacted like its text.
func TestTheNamesOfAnEntryAreBoundedAndRedacted(t *testing.T) {
	raw := `{"type":"assistant","message":{"id":"m","content":[{"type":"tool_use","id":"` + strings.Repeat("i", 2000) + `","name":"to someone@host.dev ` + strings.Repeat("n", 2000) + `","input":{}}]}}` + "\n"
	entries, err := transcript.Claude([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	e := entries[0]
	if len(e.Tool) > transcript.NameLimit || len(e.CallID) > transcript.NameLimit || strings.Contains(e.Tool, "someone") {
		t.Errorf("tool %d bytes %q…, call id %d bytes", len(e.Tool), e.Tool[:min(40, len(e.Tool))], len(e.CallID))
	}
}

func TestUnknownBlocksAreOtherWithTheirKindAndNoText(t *testing.T) {
	raw := `{"type":"assistant","message":{"content":[{"type":"hologram","text":"secret"},{"type":"text","text":"hi"}]}}
{"type":"queue-operation","operation":"enqueue"}
`
	entries, err := transcript.Claude([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Role != "other" || entries[0].Kind != "hologram" || entries[0].Text != "" || entries[1].Text != "hi" {
		t.Errorf("got %+v", entries)
	}
	codex := `{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"web_search_call","status":"x"}}
{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"rules"}]}}
`
	entries, err = transcript.Codex([]byte(codex))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Kind != "web_search_call" || entries[1].Kind != "developer" || entries[0].Text != "" || entries[1].Text != "" {
		t.Errorf("got %+v", entries)
	}
}

func TestAHalfWrittenLastLineIsLeftOutAndABrokenOneIsNotObservable(t *testing.T) {
	whole := `{"type":"user","timestamp":"2026-01-01T00:00:01Z","message":{"content":"one"}}` + "\n"
	entries, err := transcript.Claude([]byte(whole + `{"type":"user","message":{"cont`))
	if err != nil || len(entries) != 1 {
		t.Fatalf("half-written: %v %+v", err, entries)
	}
	if !entries[0].At.Equal(time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)) {
		t.Errorf("at: %v", entries[0].At)
	}
	for _, read := range []func([]byte) ([]transcript.Entry, error){transcript.Claude, transcript.Codex} {
		_, err = read([]byte("{broken\n" + whole))
		if !usage.IsNotObservable(err) {
			t.Errorf("broken middle line: %v", err)
		}
	}
}

func TestClaudeOnlyShowsUserAndAssistantLines(t *testing.T) {
	raw := []byte(`{"type": "user", "timestamp": "2026-01-01T00:00:01.000Z", "message": {"role": "user", "content": "hola"}}
{"type": "api-request-blob", "message": {"role": "user", "content": "hola"}}
{"type": "attachment", "message": {"content": "hola"}}
{"type": "assistant", "timestamp": "2026-01-01T00:00:02.000Z", "message": {"role": "assistant", "content": "que tal"}}
`)
	entries, err := transcript.Claude(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Role != transcript.RoleUser || entries[1].Role != transcript.RoleAssistant {
		t.Errorf("entries = %+v, want the user line and the assistant line", entries)
	}
}
