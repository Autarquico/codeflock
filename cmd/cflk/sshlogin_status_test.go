package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/peer/wire"
)

// No test asks the real `claude`: the answer of the probe is always a fake.
func init() {
	claudeAuthStatus = func(context.Context) ([]byte, error) { return nil, errors.New("not asked") }
}

func fakeStatus(t *testing.T, out []byte, err error) {
	t.Helper()
	old := claudeAuthStatus
	claudeAuthStatus = func(context.Context) ([]byte, error) { return out, err }
	t.Cleanup(func() { claudeAuthStatus = old })
	t.Setenv("HOME", t.TempDir()) // a verdict is remembered under it on macOS
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
}

func TestAnExpiredClaudeLoginIsAProblemAndAProbeThatFailsIsNot(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "")
	fakeStatus(t, []byte(`{"loggedIn":true,"loginExpiresAt":"2026-12-23T03:39:25Z"}`), nil)
	if p := loginProblem("claude"); p != "" {
		t.Fatalf("an active login: %q", p)
	}
	fakeStatus(t, []byte(`{"loggedIn":true,"loginExpiresAt":"2020-01-01T00:00:00Z","email":"someone@example.com"}`), nil)
	p := loginProblem("claude")
	if !strings.Contains(p, "caducó") || strings.Contains(p, "someone") {
		t.Fatalf("an expired login: %q", p)
	}
	fakeStatus(t, []byte(`{"loggedIn":false}`), errors.New("exit status 1")) // a non-zero exit still carries the verdict
	if p := loginProblem("claude-code"); p == "" {
		t.Fatal("a closed login, by id, is offered")
	}
	if p := loginProblem("codex"); p != "" {
		t.Fatalf("codex: %q", p)
	}
	fakeStatus(t, nil, context.DeadlineExceeded)
	if p := loginProblem("claude"); p != "" {
		t.Fatalf("a probe that fails is not a rejection: %q", p)
	}
	fakeStatus(t, []byte("garbage"), nil)
	if p := loginProblem("claude"); p != "" {
		t.Fatalf("an answer that cannot be read is not a rejection: %q", p)
	}
}

func TestHelloDoesNotOfferAClaudeWhoseLoginIsClosed(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"claude", "codex"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // a fake binary must be executable
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("SSH_CONNECTION", "")
	tp := newTwoPeers(t)
	hello := func() []string {
		resp, _, err := tp.call(t, wire.Request{Op: wire.OpHello}, "")
		if err != nil || resp.Hello == nil {
			t.Fatalf("hello = %+v, %v", resp.Hello, err)
		}
		return resp.Hello.Harnesses
	}
	fakeStatus(t, []byte(`{"loggedIn":true}`), nil)
	if got := hello(); !slices.Equal(got, []string{"claude", "codex"}) {
		t.Fatalf("with a login: %v", got)
	}
	fakeStatus(t, []byte(`{"loggedIn":false}`), nil)
	if got := hello(); !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("with a closed login: %v", got)
	}
}

func TestAVerdictIsReusedForAMinuteAndTheProbeEndsWithTheRequest(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "")
	fakeStatus(t, nil, nil)
	calls := 0
	claudeAuthStatus = func(context.Context) ([]byte, error) {
		calls++
		return []byte(`{"loggedIn":false}`), nil
	}
	for range 3 {
		if p := loginProblem("claude"); p == "" {
			t.Fatal("a closed login is a problem")
		}
	}
	if calls != 1 {
		t.Errorf("the probe ran %d times within the TTL", calls)
	}
	fakeStatus(t, nil, nil) // a new cache
	ctx, cancel := context.WithCancel(t.Context())
	claudeAuthStatus = func(ctx context.Context) ([]byte, error) {
		cancel()
		<-ctx.Done()
		return []byte(`{"loggedIn":false}`), ctx.Err()
	}
	if p := loginProblemCtx(ctx, "claude"); p != "" {
		t.Errorf("a probe cut short is not a rejection: %q", p)
	}
}

func TestACredentialInTheEnvironmentKeepsClaudeAvailable(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "")
	fakeStatus(t, []byte(`{"loggedIn":false}`), nil)
	t.Setenv("ANTHROPIC_API_KEY", "set")
	if p := loginProblem("claude"); p != "" {
		t.Errorf("a key is set: %q", p)
	}
}
