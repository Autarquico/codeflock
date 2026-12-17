package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/remote"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
)

// fakeCodexStatus answers `codex login status` with out and err, with no
// credential in the environment and a cache of its own.
func fakeCodexStatus(t *testing.T, out []byte, err error) {
	t.Helper()
	old := codexAuthStatus
	codexAuthStatus = func(context.Context) ([]byte, error) { return out, err }
	t.Cleanup(func() { codexAuthStatus = old })
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CODEX_API_KEY", "")
}

func TestACodexWithoutLoginIsAProblemAndAProbeThatFailsIsNot(t *testing.T) {
	fakeCodexStatus(t, []byte("Not logged in\n"), nil)
	if p := loginProblem("codex"); !strings.Contains(p, "codex sin login") {
		t.Fatalf("a text that says it: %q", p)
	}
	fakeCodexStatus(t, []byte("error: unrecognized subcommand\n"), errors.New("exit status 2"))
	if p := loginProblem("codex"); p != "" {
		t.Fatalf("a failure that says nothing of the login: %q", p)
	}
	fakeCodexStatus(t, []byte("Logged in using ChatGPT\n"), nil)
	if p := loginProblem("codex"); p != "" {
		t.Fatalf("an active login: %q", p)
	}
	fakeCodexStatus(t, nil, errors.New("exec: codex: not found"))
	if p := loginProblem("codex"); p != "" {
		t.Fatalf("a probe that cannot run is not a rejection: %q", p)
	}
	fakeCodexStatus(t, nil, nil)
	if p := loginProblem("codex-cli"); p != "" {
		t.Fatalf("an unknown harness: %q", p)
	}
}

func TestACodexProbeThatEndsWithItsTimeoutIsNoProblem(t *testing.T) {
	fakeCodexStatus(t, nil, nil)
	codexAuthStatus = func(ctx context.Context) ([]byte, error) {
		<-ctx.Done()
		return []byte("Not logged in\n"), ctx.Err()
	}
	if p := loginProblem("codex"); p != "" {
		t.Fatalf("a probe that never answered: %q", p)
	}
}

func TestACredentialInTheEnvironmentKeepsCodexAvailable(t *testing.T) {
	for _, name := range []string{"OPENAI_API_KEY", "CODEX_API_KEY"} {
		fakeCodexStatus(t, []byte("Not logged in\n"), nil)
		if p := loginProblem("codex"); p == "" {
			t.Fatal("no login is a problem")
		}
		t.Setenv(name, "set")
		if p := loginProblem("codex"); p != "" {
			t.Errorf("%s is set: %q", name, p)
		}
	}
}

func TestACodexVerdictIsReusedAndKeptApartFromClaudes(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "")
	fakeCodexStatus(t, nil, nil)
	calls := 0
	codexAuthStatus = func(context.Context) ([]byte, error) {
		calls++
		return []byte("Not logged in\n"), nil
	}
	fakeClaude := claudeAuthStatus
	claudeAuthStatus = func(context.Context) ([]byte, error) { return []byte(`{"loggedIn":true}`), nil }
	t.Cleanup(func() { claudeAuthStatus = fakeClaude })
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	for range 3 {
		if p := loginProblem("codex"); p == "" {
			t.Fatal("no login is a problem")
		}
	}
	if p := loginProblem("claude"); p != "" {
		t.Errorf("the verdict of codex is not claude's: %q", p)
	}
	if calls != 1 {
		t.Errorf("the probe ran %d times within the TTL", calls)
	}
}

func TestHelloOffersACodexOnlyWithALogin(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "")
	fakeCodexStatus(t, []byte("Not logged in\n"), nil)
	l := quotaPeer(t, t.TempDir(), "codex")
	l.over.login = loginProblemCtx
	hello := func() []string {
		h, err := (peerService{l}).Hello(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return h.Harnesses
	}
	if got := hello(); len(got) != 0 {
		t.Fatalf("without a login: %v", got)
	}
	t.Setenv("OPENAI_API_KEY", "set")
	if got := hello(); !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("with a key in the environment: %v", got)
	}
}

func TestARunOfCodexOnAPeerWithoutLoginIsRefusedNamingTheLoginAndLeavesNoStartLock(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "")
	tf := newTestFleet(t, []fakeharness.Step{neverEnds}, "mac-mini")
	fakeCodexStatus(t, []byte("Not logged in\n"), nil)
	mini := tf.peers["mac-mini"]
	p, err := mini.open()
	if err != nil {
		t.Fatal(err)
	}
	p.login = loginProblemCtx
	d := delegation(t, job.NewID())
	d.Harness = "codex"
	peer := discovery.Peer{ID: "nmac-mini", Name: "mac-mini", Host: "mac-mini.ts.net", Online: true}
	_, err = remote.Delegate(t.Context(), tf.transport, peer, d)
	if codeOf(err) != domain.CodeHarnessUnavailable || !strings.Contains(err.Error(), "codex sin login") {
		t.Fatalf("a run without login: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(p.store.Root(), "jobs", "*")); len(left) != 0 {
		t.Errorf("the refused run left %v", left)
	}
}

func TestACleanRemovesTheStartLockOfTheJobItDeletes(t *testing.T) {
	tf := newTestFleet(t, []fakeharness.Step{neverEnds}, "mac-mini")
	mini := tf.peers["mac-mini"]
	peer := discovery.Peer{ID: "nmac-mini", Name: "mac-mini", Host: "mac-mini.ts.net", Online: true}
	id := job.NewID()
	if _, err := remote.Delegate(t.Context(), tf.transport, peer, delegation(t, id)); err != nil {
		t.Fatal(err)
	}
	p, err := mini.open()
	if err != nil {
		t.Fatal(err)
	}
	startFile := filepath.Join(p.store.Root(), "jobs", id+".start")
	if _, err := os.Stat(startFile); err != nil {
		t.Fatalf("a started Job holds its lock file: %v", err)
	}
	if _, err := mini.Stop(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := mini.Clean(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(startFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("after a clean: %v", err)
	}
}

// A launch that fails after the Job was created discards it, and its lock file goes too.
func TestARunWhoseWorktreeFailsLeavesNothingInJobs(t *testing.T) {
	tf := newTestFleet(t, []fakeharness.Step{neverEnds}, "mac-mini")
	mini := tf.peers["mac-mini"]
	peer := discovery.Peer{ID: "nmac-mini", Name: "mac-mini", Host: "mac-mini.ts.net", Online: true}
	if _, err := remote.Delegate(t.Context(), tf.transport, peer, delegation(t, job.NewID())); err != nil {
		t.Fatal(err)
	}
	p, err := mini.open()
	if err != nil {
		t.Fatal(err)
	}
	id := job.NewID()
	d := delegation(t, id)
	runGit(t, p.mirrorDir(d.Repo), "branch", "cflk/"+id, d.Commit) // `worktree add -b` finds it taken
	if _, err := remote.Delegate(t.Context(), tf.transport, peer, d); err == nil {
		t.Fatal("the worktree should have failed")
	}
	left, _ := filepath.Glob(filepath.Join(p.store.Root(), "jobs", id+"*"))
	if len(left) != 0 {
		t.Errorf("the failed start left %v", left)
	}
}

// A Job that moved keeps its record here and may come back under the same id:
// a clean leaves its lock file.
func TestACleanOfAMovedJobKeepsItsStartLock(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	mustPull(t, n.fleet("laptop"), cli.PullRequest{ID: v.ID})
	p, err := n.peers["mini"].open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.peers["mini"].Clean(t.Context(), v.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p.store.Root(), "jobs", v.ID+".start")); err != nil {
		t.Errorf("the lock file of a Job that moved: %v", err)
	}
}

// recordingTransport notes the longest deadline any ask to the peer was given.
type recordingTransport struct {
	remote.Transport
	longest time.Duration
}

func (r *recordingTransport) Dial(ctx context.Context, peer discovery.Peer, args ...string) (remote.Conn, error) {
	if at, ok := ctx.Deadline(); ok {
		r.longest = max(r.longest, time.Until(at))
	}
	return r.Transport.Dial(ctx, peer, args...)
}

// The run order waits for the agent to start: it gets the time of a start, not
// that of a question, whenever the caller says so.
func TestTheRunOrderIsGivenTheTimeOfAStart(t *testing.T) {
	peer := discovery.Peer{ID: "nmac-mini", Name: "mac-mini", Host: "mac-mini.ts.net", Online: true}
	for name, tc := range map[string]struct {
		runTimeout time.Duration
		longer     bool
	}{"asked for": {runTimeout, true}, "not asked for": {0, false}} {
		t.Run(name, func(t *testing.T) {
			tf := newTestFleet(t, []fakeharness.Step{neverEnds}, "mac-mini")
			rec := &recordingTransport{Transport: tf.transport}
			d := delegation(t, job.NewID())
			d.RunTimeout = tc.runTimeout
			if _, err := remote.Delegate(t.Context(), rec, peer, d); err != nil {
				t.Fatal(err)
			}
			if got := rec.longest > remote.DefaultOrderTimeout; got != tc.longer {
				t.Errorf("longest deadline %v, longer than a question: %v", rec.longest, got)
			}
		})
	}
}
