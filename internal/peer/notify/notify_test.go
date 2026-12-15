//go:build linux || darwin

package notify

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func configFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWithoutNotifyNothingIsConfigured(t *testing.T) {
	for _, path := range []string{filepath.Join(t.TempDir(), "none.toml"), configFile(t, `peers = ["mini"]`)} {
		c, err := ReadConfig(path)
		if err != nil || c.Configured() || c.Wants(Waiting) {
			t.Errorf("%s: %+v, %v", path, c, err)
		}
	}
}

func TestTheConfigSaysWhatNotifies(t *testing.T) {
	c, err := ReadConfig(configFile(t, "[notify]\nntfy = \"https://ntfy.sh/t\"\non = [\"failed\"]\n"))
	if err != nil || !c.Wants(Failed) || c.Wants(Waiting) || c.Wants(Done) {
		t.Errorf("%+v, %v", c, err)
	}
	all, _ := ReadConfig(configFile(t, "[notify]\nhook = [\"/bin/true\"]\n"))
	if !all.Wants(Waiting) || !all.Wants(Done) || !all.Wants(Failed) {
		t.Errorf("without on: %+v", all)
	}
	for _, bad := range []string{
		"[notify]\nntfy = \"ntfy.sh/t\"\n",
		"[notify]\nhook = [\"aviso\"]\n",
		"[notify]\nhook = [\"/bin/true\"]\non = [\"lost\"]\n",
	} {
		if _, err := ReadConfig(configFile(t, bad)); err == nil {
			t.Errorf("taken: %q", bad)
		}
	}
}

func notice() Notice {
	code := 3
	return Notice{Event: Failed, Job: "job-abcdefghij", Peer: "mini", Repo: "example.com/o/r", Branch: "cflk/job-abcdefghij", Harness: "codex", State: "failed", Exit: &code}
}

func TestNtfyGetsATitleAndABody(t *testing.T) {
	var title, tags, body string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		title, tags = r.Header.Get("Title"), r.Header.Get("Tags")
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}))
	t.Cleanup(srv.Close)
	if err := (Sender{}).Send(t.Context(), Config{Ntfy: srv.URL}, notice()); err != nil {
		t.Fatal(err)
	}
	if title != "job-abcdefghij failed on mini (exit 3)" || tags != Failed || !strings.Contains(body, "example.com/o/r") {
		t.Errorf("title %q, tags %q, body %q", title, tags, body)
	}
}

func TestTheHookGetsTheNoticeAndNoCredential(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "sk-ant-oat-secret-value")
	out := filepath.Join(t.TempDir(), "out")
	hook := []string{"/bin/sh", "-c", `{ cat; echo; env; } > "$1"`, "hook", out}
	if err := (Sender{}).Send(t.Context(), Config{Hook: hook}, notice()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out) //nolint:gosec // a file of the test
	if err != nil {
		t.Fatal(err)
	}
	first, env, _ := strings.Cut(string(raw), "\n")
	var got Notice
	if err := json.Unmarshal([]byte(first), &got); err != nil || got.Job != "job-abcdefghij" || got.State != "failed" || got.Exit == nil || *got.Exit != 3 {
		t.Errorf("the hook read %q: %v", first, err)
	}
	if strings.Contains(env, "secret-value") {
		t.Error("the hook inherited a credential")
	}
}

func TestEachChannelFailsOnItsOwnAndAHungHookIsCut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	t.Cleanup(srv.Close)
	ok := filepath.Join(t.TempDir(), "ok")
	start := time.Now()
	results := (Sender{Timeout: 300 * time.Millisecond}).Each(t.Context(), Config{
		Ntfy: srv.URL,
		Hook: []string{"/bin/sh", "-c", `touch "$1"; sleep 60 & wait`, "hook", ok},
	}, notice())
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the channels took %s", took)
	}
	if len(results) != 2 || results[0].Err == nil || results[1].Err == nil || !strings.Contains(results[1].Err.Error(), "longer than") {
		t.Errorf("results = %+v", results)
	}
	if _, err := os.Stat(ok); err != nil {
		t.Error("the hook did not run")
	}
}

func TestANoticeIsClaimedOnce(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for range 8 {
		wg.Go(func() {
			first, err := Claim(dir, "waiting-a")
			if err != nil {
				t.Error(err)
			}
			if first {
				mu.Lock()
				won++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if won != 1 {
		t.Errorf("%d claims won", won)
	}
	if first, _ := Claim(dir, "waiting-b"); !first {
		t.Error("another turn was not its own notice")
	}
}
