//go:build linux || darwin

package main

import (
	"context"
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

	"github.com/Autarquico/codeflock/internal/adapters/harness"
	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/notify"
	"github.com/Autarquico/codeflock/internal/peer/server"
	"github.com/Autarquico/codeflock/internal/peer/wire"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
	"github.com/Autarquico/codeflock/internal/worker/execwrap"
)

// ntfyServer records the notices it is sent.
type ntfyServer struct {
	mu     sync.Mutex
	titles []string
	url    string
}

func newNtfy(t *testing.T, handler func(http.ResponseWriter)) *ntfyServer {
	t.Helper()
	n := &ntfyServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n.mu.Lock()
		n.titles = append(n.titles, r.Header.Get("Title"))
		n.mu.Unlock()
		if handler != nil {
			handler(w)
		}
	}))
	t.Cleanup(srv.Close)
	n.url = srv.URL
	return n
}

func (n *ntfyServer) got() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.titles...)
}

// notifyConfig writes the config file of this peer with a [notify] table; the
// processes this test starts read it too.
func notifyConfig(t *testing.T, table string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv(shareDirVar, t.TempDir())
	if err := os.MkdirAll(filepath.Join(dir, "cflk"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cflk", "config.toml"), []byte("[notify]\n"+table), 0o600); err != nil {
		t.Fatal(err)
	}
}

// launchDirOf is the directory of the current launch of a Job.
func launchDirOf(t *testing.T, l *localJobs, id string) string {
	t.Helper()
	p, _ := l.open()
	return p.store.LaunchDir(id, mustGet(t, p, id).Launch.ID)
}

// quietFor checks that nothing more arrives for a while.
func quietFor(t *testing.T, n *ntfyServer, want int) {
	t.Helper()
	time.Sleep(time.Second)
	if got := n.got(); len(got) != want {
		t.Errorf("notices = %q, want %d", got, want)
	}
}

func TestClaudeWaitingIsToldOncePerTurn(t *testing.T) {
	ntfy := newNtfy(t, nil)
	notifyConfig(t, `ntfy = "`+ntfy.url+`"`)
	repoWithOrigin(t)
	l := peerWith(t, fake, askAndKeepWaiting(filepath.Join(t.TempDir(), "received"))...)
	v, err := l.Run(t.Context(), cli.RunRequest{Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	dir := launchDirOf(t, l, v.ID)

	var wg sync.WaitGroup
	for range 2 { // Claude's Stop hook, twice at once
		wg.Go(func() {
			if err := hookWaiting(notify.Waiting, dir); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	eventually(t, "the first notice", func() bool { return len(ntfy.got()) == 1 })

	// The person answers (UserPromptSubmit removes the marker), and it asks again.
	if err := os.Remove(filepath.Join(dir, job.WaitingFile)); err != nil {
		t.Fatal(err)
	}
	if err := hookWaiting(notify.Waiting, dir); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the second notice", func() bool { return len(ntfy.got()) == 2 })
	quietFor(t, ntfy, 2)
	if got := ntfy.got()[0]; got != v.ID+" waits on "+mustPeerName(t, l) {
		t.Errorf("title = %q", got)
	}
}

func mustPeerName(t *testing.T, l *localJobs) string {
	t.Helper()
	p, err := l.open()
	if err != nil {
		t.Fatal(err)
	}
	return p.name
}

func TestCodexTellsTheTurnsOfItsSessionOnly(t *testing.T) {
	ntfy := newNtfy(t, nil)
	notifyConfig(t, `ntfy = "`+ntfy.url+`"`)
	repoWithOrigin(t)
	l := peerWith(t, fake, askAndKeepWaiting(filepath.Join(t.TempDir(), "received"))...)
	v, err := l.Run(t.Context(), cli.RunRequest{Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	dir := launchDirOf(t, l, v.ID)
	marker, session := filepath.Join(dir, job.WaitingFile), filepath.Join(dir, "codex-session")
	if err := os.WriteFile(session, []byte("thread-job\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, payload := range []string{
		`{"type":"agent-turn-complete","thread-id":"thread-title","turn-id":"t0"}`,
		`{"type":"agent-turn-complete","thread-id":"thread-job","turn-id":"t1"}`,
		`{"type":"agent-turn-complete","thread-id":"thread-job","turn-id":"t1"}`,
	} {
		if err := codexNotify(marker, session, payload); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "the notice", func() bool { return len(ntfy.got()) == 1 })
	quietFor(t, ntfy, 1)
}

func TestTheEndOfAnAgentIsDoneOrFailed(t *testing.T) {
	for _, tt := range []struct {
		code int
		want string
	}{{0, "is done on"}, {3, "failed on"}} {
		ntfy := newNtfy(t, nil)
		notifyConfig(t, `ntfy = "`+ntfy.url+`"`)
		repoWithOrigin(t)
		code := tt.code
		l := peerWith(t, fake, fakeharness.Step{Exit: &code})
		if _, err := l.Run(t.Context(), cli.RunRequest{Prompt: "work"}); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the notice of the end", func() bool { return len(ntfy.got()) == 1 })
		quietFor(t, ntfy, 1)
		if got := ntfy.got()[0]; !strings.Contains(got, tt.want) || (code != 0 && !strings.Contains(got, "(exit 3)")) {
			t.Errorf("exit %d: title %q", code, got)
		}
	}
}

func TestStoppingIsNotEnding(t *testing.T) {
	ntfy := newNtfy(t, nil)
	notifyConfig(t, `ntfy = "`+ntfy.url+`"`)
	repoWithOrigin(t)
	l := peerWith(t, fake, askAndKeepWaiting(filepath.Join(t.TempDir(), "received"))...)
	v, err := l.Run(t.Context(), cli.RunRequest{Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the agent to start", func() bool {
		s, err := l.Screen(t.Context(), v.ID)
		return err == nil && strings.Contains(s, "Which branch?")
	})
	if stopped, err := l.Stop(t.Context(), v.ID); err != nil || stopped.State != "stopped" {
		t.Fatalf("stop = %+v, %v", stopped, err)
	}
	quietFor(t, ntfy, 0)
}

func TestAFailingChannelDoesNotHoldTheHook(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the channels to be cut")
	}
	release := make(chan struct{})
	ntfy := newNtfy(t, func(http.ResponseWriter) { <-release })
	t.Cleanup(func() { close(release) }) // before the server closes: cleanups run last first
	slow := filepath.Join(t.TempDir(), "slow.sh")
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nsleep 60\n"), 0o755); err != nil { //nolint:gosec // a hook of the test
		t.Fatal(err)
	}
	notifyConfig(t, `ntfy = "`+ntfy.url+`"`+"\nhook = [\""+slow+"\"]\n")
	repoWithOrigin(t)
	l := peerWith(t, fake, askAndKeepWaiting(filepath.Join(t.TempDir(), "received"))...)
	v, err := l.Run(t.Context(), cli.RunRequest{Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	dir := launchDirOf(t, l, v.ID)
	start := time.Now()
	if err := hookWaiting(notify.Waiting, dir); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("the hook took %s", took)
	}
	if got := stateOf(t, l, v.ID); got != "waiting" {
		t.Errorf("the Job is %s", got)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		raw, _ := os.ReadFile(filepath.Join(dir, "events.jsonl")) //nolint:gosec // a file of the test
		if strings.Count(string(raw), "notify_failed") == 2 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Error("the two failures were not recorded")
}

func TestWithoutNotifyNoNoticeIsTried(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repoWithOrigin(t)
	l := peerWith(t, fake, askAndKeepWaiting(filepath.Join(t.TempDir(), "received"))...)
	v, err := l.Run(t.Context(), cli.RunRequest{Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	dir := launchDirOf(t, l, v.ID)
	if err := hookWaiting(notify.Waiting, dir); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "notified")); err == nil {
		t.Error("a notice was claimed without [notify]")
	}
	if _, err := os.Stat(filepath.Join(dir, job.WaitingFile)); err != nil {
		t.Error("the hook did not write the marker")
	}
}

func TestAFinishedPullIsOneDoneHoweverOftenItIsAcknowledged(t *testing.T) {
	ntfy := newNtfy(t, nil)
	notifyConfig(t, `ntfy = "`+ntfy.url+`"`)
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	n.cutNext("mini", wire.OpFinishDone, false)
	_, _ = n.fleet("laptop").Pull(t.Context(), cli.PullRequest{ID: v.ID, Finish: true})
	own := server.FinishNotice{Job: v.ID, Gen: 1, Finish: n.record(t, "mini", v.ID).Finish.ID}
	for range 2 {
		if _, err := n.peers["mini"].finishDone(t.Context(), own); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "the notice", func() bool { return len(ntfy.got()) == 1 })
	quietFor(t, ntfy, 1)
	if got := ntfy.got()[0]; !strings.Contains(got, "is done on") {
		t.Errorf("title = %q", got)
	}
}

func TestThePreviewNeverCarriesACredentialOfTheJob(t *testing.T) {
	const token = "sk-ant-oat01-notice-test-secret" //nolint:gosec // a fake value the notice must not carry
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", token)
	for _, tt := range []struct{ question, want string }{
		{"use the token " + token + " ?", ""},
		{"Which branch, main or dev?", "Which branch, main or dev?"},
	} {
		raw := previewOf(t, tt.question)
		var got notify.Notice
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), token) || !strings.Contains(got.Preview, tt.want) || (tt.want == "" && got.Preview != "") {
			t.Errorf("%q: the notice is %s", tt.question, raw)
		}
	}
}

// A TUI cuts a long value with line ends, borders and ellipses; none of them
// hides a credential of the Job from the check that drops the preview.
func TestACredentialCutByTheTUIIsStillSeen(t *testing.T) {
	const token = "zq7Lr0Kx9TfWm2Np4Vb8Hc6Jd1Sg3Ye5Ua" //nolint:gosec // a fake value of no known format
	t.Setenv("OPENAI_API_KEY", token)
	for _, tt := range []struct {
		name, screen string
		shown        bool
	}{
		{"whole", "key: " + token, true},
		{"inside vertical borders", "│ key: " + token + " │", true},
		{"cut on the right", "│ key: " + token[:20] + "… │", true},
		{"cut on the left", "│ key: …" + token[10:] + " │", true},
		{"cut on the left and split by a border", "│ …" + token[14:24] + " │\n│ " + token[24:] + " │", true},
		{"cut on the left and split by box drawing", "╭─ …" + token[14:26] + "\n╰─ " + token[26:], true},
		{"not there", "│ Which branch, main or dev? │", false},
	} {
		if got := credentialShown(tt.screen); got != tt.shown {
			t.Errorf("%s: credentialShown = %v", tt.name, got)
		}
	}
}

// previewOf is the notice a hook gets, with preview on, of a Job whose agent asks question.
func previewOf(t *testing.T, question string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "notice.json")
	hook := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ncat > \"$1\"\n"), 0o755); err != nil { //nolint:gosec // a hook of the test
		t.Fatal(err)
	}
	notifyConfig(t, "hook = [\""+hook+"\", \""+out+"\"]\npreview = true\n")
	repoWithOrigin(t)
	l := peerWith(t, fake,
		fakeharness.Step{Emit: &fakeharness.Line{Type: harness.EventInputRequired, Message: question}},
		fakeharness.Step{WaitFile: &fakeharness.WaitFile{Path: filepath.Join(t.TempDir(), "never"), TimeoutMS: 120000}},
	)
	v, err := l.Run(t.Context(), cli.RunRequest{Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the question on the screen", func() bool {
		s, err := l.Screen(t.Context(), v.ID)
		return err == nil && strings.Contains(s, question[:10])
	})
	if err := hookWaiting(notify.Waiting, launchDirOf(t, l, v.ID)); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	eventually(t, "the hook to get the notice", func() bool {
		raw, _ = os.ReadFile(out) //nolint:gosec // a file of the test
		return len(raw) > 0
	})
	return raw
}

func TestNotifyTestSaysWhichChannelWorked(t *testing.T) {
	ntfy := newNtfy(t, func(w http.ResponseWriter) { w.WriteHeader(http.StatusForbidden) })
	ok := filepath.Join(t.TempDir(), "ok")
	if err := os.WriteFile(ok, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // an executable stub of a test
		t.Fatal(err)
	}
	notifyConfig(t, `ntfy = "`+ntfy.url+`"`+"\nhook = [\""+ok+"\"]\n")
	cmd := newNotifyCommand()
	var buf strings.Builder
	cmd.SetOut(&buf)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"test"})
	if err := cmd.ExecuteContext(t.Context()); err == nil {
		t.Error("a failed channel did not fail the command")
	}
	got := buf.String()
	if !strings.Contains(got, "hook  ok") || !strings.Contains(got, "ntfy  failed: 403") || len(ntfy.got()) != 1 {
		t.Errorf("out = %q", got)
	}
}

func TestTheEndIsToldByWhatEndedTheLaunch(t *testing.T) {
	code := func(c int) *int { return &c }
	p := &peer{name: "mini"}
	for name, tt := range map[string]struct {
		j         job.Job
		exit      *execwrap.Exit
		key, want string
		exitCode  *int
	}{
		"exit 0":                       {job.Job{State: job.Running}, &execwrap.Exit{ExitCode: code(0)}, endKey, notify.Done, nil},
		"exit 3":                       {job.Job{State: job.Running}, &execwrap.Exit{ExitCode: code(3)}, endKey, notify.Failed, code(3)},
		"a signal":                     {job.Job{State: job.Running}, &execwrap.Exit{Signal: "SIGKILL"}, endKey, notify.Failed, nil},
		"the wrapper could not run it": {job.Job{State: job.Running}, &execwrap.Exit{Error: "the gate timed out"}, endKey, notify.Failed, nil},
		"no exit record":               {job.Job{State: job.Running}, nil, endKey, "", nil},
		"stopped on purpose":           {job.Job{State: job.Stopping, StoppingFrom: job.Running}, &execwrap.Exit{Signal: "SIGTERM"}, endKey, "", nil},
		"moving":                       {job.Job{State: job.Moving}, &execwrap.Exit{Signal: "SIGTERM"}, endKey, "", nil},
		"the exit of a finished pull":  {job.Job{State: job.Done, Finish: &job.Finish{ID: "f"}}, &execwrap.Exit{ExitCode: code(0)}, endKey, "", nil},
		"the finish of a pull":         {job.Job{State: job.Done, Finish: &job.Finish{ID: "f"}}, nil, finishKey, notify.Done, nil},
		"a finish not yet done":        {job.Job{State: job.Finishing, Finish: &job.Finish{ID: "f"}}, nil, finishKey, "", nil},
	} {
		dir := t.TempDir()
		if tt.exit != nil {
			if err := execwrap.Write(dir, execwrap.ExitFile, *tt.exit); err != nil {
				t.Fatal(err)
			}
		}
		n, ok := noticeOf(p, tt.j, dir, endKey, tt.key)
		if got := map[bool]string{true: n.Event}[ok]; got != tt.want {
			t.Errorf("%s: told %q, want %q", name, got, tt.want)
		}
		if ok && (n.Exit == nil) != (tt.exitCode == nil) || (n.Exit != nil && tt.exitCode != nil && *n.Exit != *tt.exitCode) {
			t.Errorf("%s: exit %v", name, n.Exit)
		}
	}
}

func TestANoticeOfAnUnknownKindIsRefused(t *testing.T) {
	notifyConfig(t, `ntfy = "http://127.0.0.1:1/"`)
	dir := filepath.Join(t.TempDir(), "jobs", "job-aaaaaaaaaa", "launches", "l1")
	for _, args := range [][2]string{{"bogus", endKey}, {endKey, "waiting-x"}, {notify.Waiting, "../../x"}, {notify.Waiting, ""}} {
		if err := runNotice(dir, args[0], args[1]); err == nil {
			t.Errorf("%v was taken", args)
		}
	}
}
