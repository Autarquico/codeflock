package transcript

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
)

const testWindow, testBudget = 1 << 10, 4 << 10

func claudeUser(blocks ...string) string {
	content := make([]map[string]any, len(blocks))
	for i, b := range blocks {
		content[i] = map[string]any{"type": "text", "text": b}
	}
	raw, _ := json.Marshal(map[string]any{"type": "user", "timestamp": "2026-01-01T00:00:00Z", "message": map[string]any{"role": "user", "content": content}})
	return string(raw) + "\n"
}

func session(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func pageOf(t *testing.T, path string, at Position) Result {
	t.Helper()
	res, err := Page(context.Background(), path, claude.ID, at, testWindow, testBudget)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func texts(es []Entry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Text)
	}
	return out
}

func TestPageSkipsWindowsWithNoEntries(t *testing.T) {
	noise := `{"type":"summary"}` + "\n"
	path := session(t, strings.Repeat(noise, 2*testWindow/len(noise))+claudeUser("after"))
	res := pageOf(t, path, Position{})
	if got := texts(res.Entries); len(got) != 1 || got[0] != "after" || !res.EOF {
		t.Errorf("page = %q eof %v", got, res.EOF)
	}
}

func TestPageOfAFileThatGrowsAfterTheSizeWasReadLeavesTheNewBytesForTheNextPage(t *testing.T) {
	whole := claudeUser("first")
	src := &growing{data: []byte(whole), after: []byte(claudeUser("second"))}
	res, err := page(context.Background(), src, claude.ID, Position{}, testWindow, testBudget)
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(res.Entries); len(got) != 1 || got[0] != "first" || res.EOF {
		t.Fatalf("page = %q eof %v", got, res.EOF)
	}
	next, err := page(context.Background(), src, claude.ID, res.Next, testWindow, testBudget)
	if err != nil {
		t.Fatalf("the position it gave is refused: %v", err)
	}
	if got := texts(next.Entries); len(got) != 1 || got[0] != "second" || !next.EOF {
		t.Errorf("next = %q eof %v", got, next.EOF)
	}
}

// growing is a file that gets more bytes between its size and its read.
type growing struct{ data, after []byte }

func (g *growing) size() (int64, error) { return int64(len(g.data)), nil }

func (g *growing) ReadAt(p []byte, off int64) (int, error) {
	g.data = append(g.data, g.after...)
	g.after = nil
	if off >= int64(len(g.data)) {
		return 0, errEOF
	}
	n := copy(p, g.data[off:])
	if n < len(p) {
		return n, errEOF
	}
	return n, nil
}

var errEOF = io.EOF

func TestPageLeavesAHalfWrittenLastLineWhereItIs(t *testing.T) {
	later := claudeUser("later")
	path := session(t, claudeUser("whole")+later[:len(later)/2])
	first := pageOf(t, path, Position{})
	if got := texts(first.Entries); len(got) != 1 || got[0] != "whole" || !first.EOF {
		t.Fatalf("first = %q eof %v", got, first.EOF)
	}
	again := pageOf(t, path, first.Next)
	if len(again.Entries) != 0 || !again.EOF || again.Next != first.Next {
		t.Errorf("again = %+v", again)
	}
}

func TestPageServesALineBiggerThanTheWindowWithoutTextAndGoesOn(t *testing.T) {
	path := session(t, claudeUser("before")+claudeUser(strings.Repeat("z", 3*testWindow))+claudeUser("after"))
	var kinds, got []string
	for at, eof := (Position{}), false; !eof; {
		res := pageOf(t, path, at)
		for _, e := range res.Entries {
			kinds, got = append(kinds, e.Kind), append(got, e.Text)
		}
		at, eof = res.Next, res.EOF
	}
	if len(got) != 3 || got[0] != "before" || kinds[1] != KindLineTooLarge || got[1] != "" || got[2] != "after" {
		t.Errorf("texts %q kinds %q", got, kinds)
	}
}

func TestPageOfALineWithMoreEntriesThanTheBudgetSaysItLeftOutTheRest(t *testing.T) {
	blocks := make([]string, 20)
	for i := range blocks {
		blocks[i] = strings.Repeat("w", 1<<10)
	}
	path := session(t, claudeUser(blocks...))
	res, err := Page(context.Background(), path, claude.ID, Position{}, 64<<10, testBudget)
	if err != nil {
		t.Fatal(err)
	}
	last := res.Entries[len(res.Entries)-1]
	if len(res.Entries) < 2 || len(res.Entries) >= len(blocks) || last.Kind != KindEntriesOmitted || !res.EOF {
		t.Fatalf("%d entries, last %+v, eof %v", len(res.Entries), last, res.EOF)
	}
	if body, _ := json.Marshal(res.Entries); len(body) > testBudget {
		t.Errorf("the page is %d bytes, budget %d", len(body), testBudget)
	}
}

func TestPageRefusesAPositionThatDoesNotFitTheFile(t *testing.T) {
	path := session(t, claudeUser("aaaa")+claudeUser("bbbb"))
	good := pageOf(t, path, Position{})
	cases := map[string]struct {
		at   Position
		want error
	}{
		"not after a newline": {Position{Offset: good.Next.Offset - 3, Tail: good.Next.Tail}, ErrNotLineEnd},
		"a tail of another":   {Position{Offset: good.Next.Offset, Tail: "bad"}, ErrTailMismatch},
		"past the end":        {Position{Offset: good.Next.Offset + 1000, Tail: good.Next.Tail}, ErrNotLineEnd},
	}
	for name, c := range cases {
		if _, err := Page(context.Background(), path, claude.ID, c.at, testWindow, testBudget); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}
