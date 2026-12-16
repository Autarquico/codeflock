package usage_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
	"github.com/Autarquico/codeflock/internal/peer/sessions"
	"github.com/Autarquico/codeflock/internal/peer/sessions/usage"
)

const cacheSession = "0b6b2f0e-2222-4222-8333-444455556666"

type cacheSetup struct {
	t          *testing.T
	s          *sessions.Local
	dir        string
	transcript string
	cache      string
}

func newCacheSetup(t *testing.T) *cacheSetup {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, "projects", "-work-repo")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	s := sessions.New()
	s.ConfigDirs = map[string]string{claude.ID: home, codex.ID: t.TempDir()}
	c := &cacheSetup{t: t, s: s, dir: dir, transcript: filepath.Join(dir, cacheSession+".jsonl"), cache: filepath.Join(t.TempDir(), "usage.json")}
	line := fmt.Sprintf(`{"type":"user","sessionId":%q,"cwd":"/work/repo","message":{"role":"user","content":"hi"}}`+"\n", cacheSession)
	if err := os.WriteFile(c.transcript, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	c.reply(c.transcript, "msg-1", 10)
	return c
}

// reply appends a response of out output tokens to a session file.
func (c *cacheSetup) reply(path, id string, out int) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		c.t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // a file of the test
	if err != nil {
		c.t.Fatal(err)
	}
	defer f.Close()
	if _, err := fmt.Fprintf(f, `{"type":"assistant","message":{"id":%q,"model":"claude-x","usage":{"output_tokens":%d}}}`+"\n", id, out); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cacheSetup) read() (usage.Usage, bool) {
	c.t.Helper()
	u, hit, err := usage.ReadCached(c.t.Context(), c.s, c.cache, cacheSession, claude.ID)
	if err != nil {
		c.t.Fatal(err)
	}
	return u, hit
}

func outputOf(t *testing.T, u usage.Usage) int64 {
	t.Helper()
	if len(u.Models) != 1 || u.Models[0].Output == nil {
		t.Fatalf("usage = %+v", u.Models)
	}
	return *u.Models[0].Output
}

func TestACachedUsageIsAnsweredWithoutReadingTheSessionUntilTheSessionChanges(t *testing.T) {
	c := newCacheSetup(t)

	if u, hit := c.read(); hit || outputOf(t, u) != 10 {
		t.Fatalf("first read: hit=%v usage=%+v", hit, u.Models)
	}
	info, err := os.Stat(c.cache)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("cache file: %v %v", info, err)
	}
	if u, hit := c.read(); !hit || outputOf(t, u) != 10 {
		t.Fatalf("unchanged: hit=%v usage=%+v", hit, u.Models)
	}

	c.reply(c.transcript, "msg-2", 5)
	if u, hit := c.read(); hit || outputOf(t, u) != 15 {
		t.Fatalf("after a response: hit=%v usage=%+v", hit, u.Models)
	}
	if _, hit := c.read(); !hit {
		t.Fatal("the new total was not cached")
	}

	c.reply(filepath.Join(c.dir, cacheSession, "subagents", "agent-1.jsonl"), "msg-3", 100)
	if u, hit := c.read(); hit || outputOf(t, u) != 115 {
		t.Fatalf("after a subagent: hit=%v usage=%+v", hit, u.Models)
	}
}

func TestACachedUsageDoesNotOutliveANewerCopyOfTheSession(t *testing.T) {
	c := newCacheSetup(t)
	c.read()
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(c.transcript, later, later); err != nil {
		t.Fatal(err)
	}
	if _, hit := c.read(); hit {
		t.Fatal("a file with another mtime answered from the cache")
	}
}

func TestACacheThatIsNotValidIsReadAgainAndRewritten(t *testing.T) {
	c := newCacheSetup(t)
	if err := os.WriteFile(c.cache, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if u, hit := c.read(); hit || outputOf(t, u) != 10 {
		t.Fatalf("hit=%v usage=%+v", hit, u.Models)
	}
	if _, hit := c.read(); !hit {
		t.Fatal("the cache was not rewritten")
	}
}

func TestASessionThatIsNotObservableIsNeverCached(t *testing.T) {
	c := newCacheSetup(t)
	_, hit, err := usage.ReadCached(t.Context(), c.s, c.cache, "0b6b2f0e-9999-4222-8333-444455556666", claude.ID)
	if !usage.IsNotObservable(err) || hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	if _, err := os.Stat(c.cache); err == nil {
		t.Error("a cache was written for nothing")
	}
}
