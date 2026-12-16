package usage_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
	"github.com/Autarquico/codeflock/internal/peer/sessions"
	"github.com/Autarquico/codeflock/internal/peer/sessions/usage"
)

func read(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // a fixture of this test
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func i64(v int64) *int64 { return &v }

func same(a, b *int64) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func requireModels(t *testing.T, got usage.Usage, want ...usage.Model) {
	t.Helper()
	if len(got.Models) != len(want) {
		t.Fatalf("models = %+v, want %+v", got.Models, want)
	}
	for i, w := range want {
		g := got.Models[i]
		if g.Model != w.Model || !same(g.Input, w.Input) || !same(g.Output, w.Output) || !same(g.CacheRead, w.CacheRead) || !same(g.CacheWrite, w.CacheWrite) {
			t.Errorf("%s = in %v out %v read %v write %v, want %+v", g.Model, deref(g.Input), deref(g.Output), deref(g.CacheRead), deref(g.CacheWrite), w)
		}
	}
}

func deref(p *int64) any {
	if p == nil {
		return "absent"
	}
	return *p
}

// The fixture is a real session of Claude Code, its text left out: 15 of the
// responses of the session and 4 of its subagent take more than one line. The totals were summed apart, by hand.
func TestTheTokensOfAClaudeSessionCountEachResponseOnceWithItsSubagents(t *testing.T) {
	got, err := usage.Claude(read(t, "testdata/claude-session.jsonl"), read(t, "testdata/claude-subagent/agent-0001.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	requireModels(t, got, usage.Model{Model: "claude-opus-5-5", Tokens: usage.Tokens{Input: i64(68), Output: i64(19909), CacheRead: i64(2141362), CacheWrite: i64(254169)}})
	alone, err := usage.Claude(read(t, "testdata/claude-session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if *alone.Models[0].Output >= *got.Models[0].Output {
		t.Error("the subagent adds nothing")
	}
}

// A real rollout of Codex, which records every response with its model.
func TestTheTokensOfACodexRolloutAreItsResponses(t *testing.T) {
	got, err := usage.Codex(read(t, "testdata/codex-rollout.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	requireModels(t, got, usage.Model{Model: "gpt-6.3-astra", Tokens: usage.Tokens{Input: i64(54481), Output: i64(3696), CacheRead: i64(308440), CacheWrite: i64(0)}})
}

// An older rollout has only running totals: they are split by turn, and a
// total that goes down starts again from 0.
func TestAnOlderCodexRolloutIsSplitByTheModelOfEachTurn(t *testing.T) {
	count := func(in, cached, out int) string {
		return `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":` +
			strconv.Itoa(in) + `,"cached_input_tokens":` + strconv.Itoa(cached) + `,"output_tokens":` + strconv.Itoa(out) + `}}}}`
	}
	turn := func(model string) string { return `{"type":"turn_context","payload":{"model":"` + model + `"}}` }
	rollout := strings.Join([]string{
		count(10, 0, 1), // before any turn
		turn("gpt-a"), count(110, 40, 11), count(210, 80, 21),
		turn("gpt-b"), count(260, 100, 26),
		count(50, 10, 5), // started again
	}, "\n") + "\n"
	got, err := usage.Codex([]byte(rollout))
	if err != nil {
		t.Fatal(err)
	}
	requireModels(t, got,
		usage.Model{Model: "desconocido", Tokens: usage.Tokens{Input: i64(10), Output: i64(1), CacheRead: i64(0)}},
		usage.Model{Model: "gpt-a", Tokens: usage.Tokens{Input: i64(120), Output: i64(20), CacheRead: i64(80)}},
		usage.Model{Model: "gpt-b", Tokens: usage.Tokens{Input: i64(70), Output: i64(10), CacheRead: i64(30)}},
	)
}

func TestASessionBeingWrittenLeavesItsLastLineOut(t *testing.T) {
	whole := read(t, "testdata/claude-session.jsonl")
	cut := append(append([]byte{}, whole...), []byte(`{"type":"assistant","message":{"id":"msg_9999","model":"x","usage":{"output_tokens":`)...)
	a, errA := usage.Claude(whole)
	b, errB := usage.Claude(cut)
	if errA != nil || errB != nil || len(b.Models) != 1 || *a.Models[0].Output != *b.Models[0].Output {
		t.Errorf("a half-written last line changed the usage: %+v %v %v", b, errA, errB)
	}
	broken := append([]byte("not json\n"), whole...)
	if _, err := usage.Claude(broken); !usage.IsNotObservable(err) {
		t.Errorf("a broken line in the middle: %v", err)
	}
}

func TestAFigureTheHarnessDidNotWriteIsAbsentNotZero(t *testing.T) {
	got, err := usage.Claude([]byte(`{"type":"assistant","message":{"id":"m1","model":"claude-x","usage":{"output_tokens":3}}}` + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	requireModels(t, got, usage.Model{Model: "claude-x", Tokens: usage.Tokens{Output: i64(3)}})
}

func TestReadFindsTheSessionAndItsSubagentsOnThisMachine(t *testing.T) {
	home := t.TempDir()
	id := "0b6b2f0e-1111-4222-8333-444455556666"
	dir := filepath.Join(home, "projects", "-work-repo")
	if err := os.MkdirAll(filepath.Join(dir, id, "subagents"), 0o750); err != nil {
		t.Fatal(err)
	}
	session := strings.ReplaceAll(string(read(t, "testdata/claude-session.jsonl")), `"type": "assistant"`, `"sessionId": "`+id+`", "cwd": "/work/repo", "type": "assistant"`)
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(session), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id, "subagents", "agent-0001.jsonl"), read(t, "testdata/claude-subagent/agent-0001.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := sessions.New()
	s.ConfigDirs = map[string]string{claude.ID: home, codex.ID: t.TempDir()}
	got, err := usage.Read(t.Context(), s, id, claude.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Models) != 1 || *got.Models[0].Output != 19909 {
		t.Errorf("usage %+v", got)
	}
	for _, missing := range []string{"", "0b6b2f0e-9999-4222-8333-444455556666"} {
		if _, err := usage.Read(t.Context(), s, missing, claude.ID); !usage.IsNotObservable(err) {
			t.Errorf("session %q: %v", missing, err)
		}
	}
}

// A rollout that records its responses is summed by response, once each, per
// the model each names; its running totals are then not counted again.
func TestACodexRolloutSumsEachResponseOnceByItsModel(t *testing.T) {
	record := func(id, model string, in, cached, out int) string {
		return `{"type":"token_usage_record","payload":{"response_id":"` + id + `","model":"` + model + `","usage":{"input_tokens":` +
			strconv.Itoa(in) + `,"cached_input_tokens":` + strconv.Itoa(cached) + `,"output_tokens":` + strconv.Itoa(out) + `}}}`
	}
	rollout := strings.Join([]string{
		`{"type":"turn_context","payload":{"model":"gpt-a"}}`,
		record("r1", "gpt-a", 100, 40, 10),
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"output_tokens":10}}}}`,
		record("r1", "gpt-a", 100, 40, 10), // the same response, written again
		`{"type":"turn_context","payload":{"model":"gpt-b"}}`,
		record("r2", "gpt-b", 50, 0, 5),
		record("r3", "gpt-a", 30, 10, 3),
	}, "\n") + "\n"
	got, err := usage.Codex([]byte(rollout))
	if err != nil {
		t.Fatal(err)
	}
	requireModels(t, got,
		usage.Model{Model: "gpt-a", Tokens: usage.Tokens{Input: i64(80), Output: i64(13), CacheRead: i64(50)}},
		usage.Model{Model: "gpt-b", Tokens: usage.Tokens{Input: i64(50), Output: i64(5), CacheRead: i64(0)}},
	)
}

// A running total one of whose figures goes down started again, even if the
// sum grew: no model is left with a negative figure.
func TestARunningTotalWithAFigureThatWentDownStartsAgain(t *testing.T) {
	rollout := `{"type":"turn_context","payload":{"model":"gpt-a"}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":50,"output_tokens":10}}}}
{"type":"turn_context","payload":{"model":"gpt-b"}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":20,"cached_input_tokens":0,"output_tokens":500}}}}
`
	got, err := usage.Codex([]byte(rollout))
	if err != nil {
		t.Fatal(err)
	}
	requireModels(t, got,
		usage.Model{Model: "gpt-a", Tokens: usage.Tokens{Input: i64(50), Output: i64(10), CacheRead: i64(50)}},
		usage.Model{Model: "gpt-b", Tokens: usage.Tokens{Input: i64(20), Output: i64(500), CacheRead: i64(0)}},
	)
}

// A session whose answers carry no usage this reader knows is not observable,
// never an empty usage; a session with no answer yet has none.
func TestASessionInAFormatThisPeerDoesNotKnowIsNotObservable(t *testing.T) {
	for name, run := range map[string]func() (usage.Usage, error){
		"claude with tokens, not usage": func() (usage.Usage, error) {
			return usage.Claude([]byte(`{"type":"assistant","message":{"id":"m1","model":"x","tokens":{"output":3}}}` + "\n"))
		},
		"claude with a figure that is not a number": func() (usage.Usage, error) {
			return usage.Claude([]byte(`{"type":"assistant","message":{"id":"m1","model":"x","usage":{"output_tokens":"3"}}}` + "\n"))
		},
		"codex with a turn ended and no usage": func() (usage.Usage, error) {
			turn := `{"type":"turn_context","payload":{"model":"gpt-a"}}` + "\n"
			return usage.Codex([]byte(turn + `{"type":"event_msg","payload":{"type":"agent_message"}}` + "\n" + turn))
		},
		"codex with a record it cannot read": func() (usage.Usage, error) {
			return usage.Codex([]byte(`{"type":"token_usage_record","payload":{"response_id":"r1","usage":{"output_tokens":"3"}}}` + "\n"))
		},
	} {
		if got, err := run(); !usage.IsNotObservable(err) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	beforeAnswers := []func() (usage.Usage, error){
		func() (usage.Usage, error) {
			return usage.Claude([]byte(`{"type":"user","message":{"content":"..."}}` + "\n"))
		},
		func() (usage.Usage, error) { return usage.Codex([]byte(`{"type":"session_meta","payload":{}}` + "\n")) },
		func() (usage.Usage, error) { // the first turn, still under way
			return usage.Codex([]byte(`{"type":"session_meta","payload":{}}` + "\n" + `{"type":"turn_context","payload":{"model":"gpt-a"}}` + "\n"))
		},
	}
	for i, run := range beforeAnswers {
		if got, err := run(); err != nil || len(got.Models) != 0 {
			t.Errorf("session %d, before any answer: %+v, %v", i, got, err)
		}
	}
}

// Claude Code writes some messages itself, under the model <synthetic>: they
// spent nothing, and are not a model of the session.
func TestTheMessagesClaudeWritesItselfAreNotAModel(t *testing.T) {
	got, err := usage.Claude([]byte(`{"type":"assistant","message":{"id":"m1","model":"<synthetic>","usage":{"input_tokens":0,"output_tokens":0}}}
{"type":"assistant","message":{"id":"m2","model":"claude-x","usage":{"output_tokens":3}}}
`))
	if err != nil {
		t.Fatal(err)
	}
	requireModels(t, got, usage.Model{Model: "claude-x", Tokens: usage.Tokens{Output: i64(3)}})
	if _, err := usage.Claude([]byte(`{"type":"assistant","message":{"id":"m1","model":"<synthetic>","usage":{"output_tokens":0}}}` + "\n")); err != nil {
		t.Errorf("a session with only messages of its own: %v", err)
	}
}
