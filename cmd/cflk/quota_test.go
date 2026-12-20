//go:build linux || darwin

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/sessions"
	"github.com/Autarquico/codeflock/internal/peer/wire"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
)

const quotaSession = "0192a000-0000-7000-8000-000000000001"

// tokenCount is a token_count line of Codex with a primary window used% full.
func tokenCount(ts string, used int) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":%d,"window_minutes":300,"resets_at":%d}}}}`+"\n", ts, used, time.Now().Add(time.Hour).Unix())
}

// writeRollout appends content to the rollout of quotaSession under home.
func writeRollout(t *testing.T, home, content string) {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "01", "02")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "rollout-2026-01-02T00-00-00-"+quotaSession+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // a file of the test
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
}

// noPlanAPIs is a config file that turns both plan APIs off: a test that does not
// mean to ask them gives it to its peer, so that none reads a login or reaches out.
func noPlanAPIs(t *testing.T) string {
	t.Helper()
	return planConfig(t, "[quota]\nclaude_api = false\ncodex_api = false\n")
}

func planConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// quotaPeer is a peer that has the harnesses named and whose Codex lives in
// codexHome, with the plan APIs off.
func quotaPeer(t *testing.T, codexHome string, have ...string) *localJobs {
	t.Helper()
	return quotaPeerWith(t, codexHome, noPlanAPIs(t), planSeams{}, have...)
}

// quotaPeerWith is quotaPeer with the config file and the plan seams given. Its
// environment holds no login (token, Claude and Codex homes) and its keychain is
// empty, whatever the machine running the test has; a test that asks the plan APIs
// must give a client (and the URLs) that stay on the machine.
func quotaPeerWith(t *testing.T, codexHome, config string, plan planSeams, have ...string) *localJobs {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("CODEX_HOME", codexHome)
	if plan.getenv == nil {
		plan.getenv = func(string) string { return "" }
	}
	if plan.keychain == nil {
		plan.keychain = func(context.Context) ([]byte, error) { return nil, os.ErrNotExist }
	}
	ss := sessions.New()
	ss.ConfigDirs = map[string]string{codex.ID: codexHome}
	return newLocalJobs("/cflk", overrides{
		name: "laptop", root: shortDir(t), share: t.TempDir(), sessions: ss, config: config, plan: plan,
		installed: func(name string) bool { return slices.Contains(have, name) }, login: loggedIn,
	})
}

func quotaOf(t *testing.T, l *localJobs) map[string]wire.HarnessQuota {
	t.Helper()
	q, err := l.quota(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := (wire.Response{Quota: &q}).Validate(); err != nil {
		t.Fatalf("the peer answers what the wire refuses: %v", err)
	}
	out := map[string]wire.HarnessQuota{}
	for _, h := range q.Harnesses {
		out[h.Harness] = h
	}
	return out
}

// Scenario: Claude.
func TestAPeerWithOnlyClaudeHasAnUnsupportedQuota(t *testing.T) {
	got := quotaOf(t, quotaPeer(t, t.TempDir(), "claude"))
	if len(got) != 1 || got["claude"].Status != wire.QuotaUnsupported || got["claude"].Reason == "" || len(got["claude"].Windows) != 0 || got["claude"].Source != "api" {
		t.Errorf("quota = %+v", got)
	}
}

// Scenario: Sin rollouts.
func TestACodexThatNeverRanHasAnUnknownQuotaWithTheReason(t *testing.T) {
	got := quotaOf(t, quotaPeer(t, t.TempDir(), "codex"))
	if len(got) != 1 || got["codex"].Status != wire.QuotaUnknown || got["codex"].Reason == "" || len(got["codex"].Windows) != 0 {
		t.Errorf("quota = %+v", got)
	}
}

// Scenario: Cuota importada de otra cuenta.
func TestTheQuotaOfAJobThatMovedInIsNotAskedOfTheRolloutItBrought(t *testing.T) {
	home := t.TempDir()
	l := quotaPeer(t, home, "codex")
	imported := tokenCount("2026-01-02T10:00:00Z", 90)
	writeRollout(t, home, imported)
	p, err := l.open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.store.Create(job.Job{
		Repo: "example.com/o/r", Harness: codex.ID, SessionID: quotaSession, Gen: 2, Peer: "laptop", State: job.Stopped, CreatedBy: "mini",
		Imported: &job.Imported{SessionID: quotaSession, Bytes: int64(len(imported))},
	}); err != nil {
		t.Fatal(err)
	}
	if got := quotaOf(t, l)["codex"]; got.Status != wire.QuotaUnknown {
		t.Fatalf("the other account's quota shows: %+v", got)
	}
	writeRollout(t, home, tokenCount("2026-01-02T11:00:00Z", 12))
	got := quotaOf(t, l)["codex"]
	if got.Status != wire.QuotaOK || got.Windows[0].UsedPercent != 12 || got.ObservedAt != "2026-01-02T11:00:00Z" {
		t.Errorf("the quota after its own turn: %+v", got)
	}
}

// Scenario: Cuota de Codex.
func TestPeersShowsTheQuotaOfEachPeerAndUnknownForOneWhoseAnswerIsOutOfBounds(t *testing.T) {
	tf := newTestFleet(t, []fakeharness.Step{neverEnds}, "mac-mini", "liar", "hung", "off")
	writeRollout(t, tf.codexHome, tokenCount("2026-01-02T10:00:00Z", 42))
	// liar answers every op as its peer would, but its quota is 140 %.
	honest := tf.dialer.Peers["liar"]
	tf.dialer.Peers["liar"] = func(ctx context.Context, in io.Reader, out io.Writer) error {
		req, body, err := wire.ReadRequest(in)
		if err != nil {
			return err
		}
		if req.Op != wire.OpQuota {
			var replay strings.Builder
			if err := wire.WriteRequest(&replay, req, body); err != nil {
				return err
			}
			return honest(ctx, strings.NewReader(replay.String()), out)
		}
		return wire.WriteFrame(out, map[string]any{"quota": map[string]any{"harnesses": []map[string]any{{
			"harness": "codex", "status": "ok", "source": "harness", "observed_at": "2026-01-02T10:00:00Z",
			"windows": []map[string]any{{"used_percent": 140, "window_minutes": 300}},
		}}}}, nil)
	}
	peers, err := tf.Peers(t.Context())
	if err != nil || len(peers) != 5 {
		t.Fatalf("peers = %+v, %v", peers, err)
	}
	for _, p := range peers[:2] {
		q := p.Quota
		if q == nil || len(q.Harnesses) != 2 || q.Harnesses[0].Harness != "claude" || q.Harnesses[0].Status != wire.QuotaUnsupported {
			t.Fatalf("%s quota = %+v", p.Name, q)
		}
		if c := q.Harnesses[1]; c.Harness != "codex" || c.Status != wire.QuotaOK || c.Source != "harness" || c.Windows[0].UsedPercent != 42 || c.ObservedAt != "2026-01-02T10:00:00Z" {
			t.Errorf("%s codex = %+v", p.Name, c)
		}
	}
	liar := peers[2].Quota
	if !peers[2].Reachable || liar == nil || len(liar.Harnesses) != 2 {
		t.Fatalf("liar = %+v", peers[2])
	}
	for _, h := range liar.Harnesses {
		if h.Status != wire.QuotaUnknown || h.Reason == "" || len(h.Windows) != 0 {
			t.Errorf("liar %s = %+v", h.Harness, h)
		}
	}
	for _, p := range peers[3:] {
		if p.Reachable || p.Quota != nil {
			t.Errorf("%s did not answer and has a quota: %+v", p.Name, p)
		}
	}
}

// A Job that moves leaves in the destination where its conversation begins as another account's.
func TestAMovedJobRecordsTheConversationItArrivedWith(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "laptop")
	if n.record(t, "laptop", v.ID).Imported != nil {
		t.Fatal("a Job that was never imported says it was")
	}
	mustMove(t, n.fleet("laptop"), cli.MoveRequest{ID: v.ID, To: "mini"})
	there := n.record(t, "mini", v.ID)
	paths, err := filepath.Glob(filepath.Join(n.peers["mini"].home, "projects", "*", there.SessionID+".jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("transcript: %v %v", paths, err)
	}
	info, err := os.Stat(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if there.Imported == nil || there.Imported.SessionID != there.SessionID || there.Imported.Bytes <= 0 || there.Imported.Bytes > info.Size() || there.Harness != claude.ID {
		t.Errorf("imported = %+v, transcript of %d bytes", there.Imported, info.Size())
	}
}
