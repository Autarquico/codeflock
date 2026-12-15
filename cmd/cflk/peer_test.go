//go:build linux || darwin

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/remote"
	"github.com/Autarquico/codeflock/internal/peer/remote/remotetest"
	"github.com/Autarquico/codeflock/internal/peer/server"
	"github.com/Autarquico/codeflock/internal/peer/wire"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
)

// twoPeers is this machine's repo and a peer named mac-mini, reached through a
// Dialer that answers in this process with a state directory of its own.
type twoPeers struct {
	remote *localJobs
	dialer *remotetest.Dialer
	peer   discovery.Peer
}

func newTwoPeers(t *testing.T, steps ...fakeharness.Step) twoPeers {
	t.Helper()
	l := peerNamed(t, "mac-mini", fake, steps...)
	d := &remotetest.Dialer{Peers: map[string]remotetest.ServeFunc{"mac-mini": l.servePeer}}
	return twoPeers{remote: l, dialer: d, peer: discovery.Peer{ID: "nMAC", Name: "mac-mini", Host: "mac-mini.ts.net", Online: true}}
}

func (tp twoPeers) call(t *testing.T, req wire.Request, body string) (wire.Response, string, error) {
	t.Helper()
	resp, out, err := remote.Call(t.Context(), tp.dialer, tp.peer, req, []byte(body))
	return resp, string(out), err
}

// delegate does what the client of `cflk run --on` does: ask for the mirror, push
// HEAD under refs/cflk/<id>/g1 and ask for the run.
func (tp twoPeers) delegate(t *testing.T, repo, prompt string) (wire.JobView, error) {
	t.Helper()
	repoID, err := job.NormalizeRepo(runGit(t, repo, "remote", "get-url", "origin"))
	if err != nil {
		t.Fatal(err)
	}
	mirror, _, err := tp.call(t, wire.Request{Op: wire.OpMirror, Repo: repoID}, "")
	if err != nil {
		t.Fatal(err)
	}
	id := job.NewID()
	runGit(t, repo, "push", "-q", mirror.Mirror, "HEAD:refs/cflk/"+id+"/g1")
	resp, _, err := tp.call(t, wire.Request{
		Op: wire.OpRun, Job: id, Harness: "claude", Repo: repoID, Commit: runGit(t, repo, "rev-parse", "HEAD"), CreatedBy: "laptop",
	}, prompt)
	if err != nil {
		return wire.JobView{}, err
	}
	return *resp.Job, nil
}

func TestADelegatedJobRunsOnTheOtherPeerFromTheCommitThatWasPushed(t *testing.T) {
	repo := repoWithOrigin(t)
	runGit(t, repo, "commit", "-q", "--allow-empty", "-m", "unpushed to origin")
	head := runGit(t, repo, "rev-parse", "HEAD")
	received := filepath.Join(t.TempDir(), "received")
	tp := newTwoPeers(t, askAndKeepWaiting(received)...)

	v, err := tp.delegate(t, repo, "fix \"the\" tests; $(touch /tmp/pwned)\nand `more`")
	if err != nil {
		t.Fatal(err)
	}
	if v.State != "running" || v.Peer != "mac-mini" || v.Repo != "example.com/o/r" || v.Branch != "cflk/"+v.ID || v.Gen != 1 {
		t.Fatalf("run = %+v", v)
	}
	p, _ := tp.remote.open()
	if got := runGit(t, p.store.WorktreeDir(v.ID, 1), "rev-parse", "HEAD"); got != head {
		t.Errorf("the worktree is at %s, want the pushed commit %s", got, head)
	}
	if j := mustGet(t, p, v.ID); j.CreatedBy != "laptop" {
		t.Errorf("created_by = %q", j.CreatedBy)
	}

	ps, _, err := tp.call(t, wire.Request{Op: wire.OpPS}, "")
	if err != nil || len(ps.Jobs) != 1 || ps.Jobs[0].ID != v.ID || ps.Jobs[0].State != "running" {
		t.Fatalf("ps = %+v, %v", ps, err)
	}

	eventually(t, "the screen to show the question", func() bool {
		_, screen, err := tp.call(t, wire.Request{Op: wire.OpScreen, Job: v.ID}, "")
		return err == nil && strings.Contains(screen, "Which branch?")
	})
	text := "use main; $(touch /tmp/pwned2) \"quoted\""
	if _, _, err := tp.call(t, wire.Request{Op: wire.OpSend, Job: v.ID, Gen: 1}, text); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the agent to receive the answer verbatim", func() bool {
		b, _ := os.ReadFile(received) //nolint:gosec // a file of the test
		return strings.TrimSpace(string(b)) == text
	})
	for _, path := range []string{"/tmp/pwned", "/tmp/pwned2"} {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s exists: something was interpreted", path)
		}
	}

	if stopped, _, err := tp.call(t, wire.Request{Op: wire.OpStop, Job: v.ID, Gen: 1}, ""); err != nil || stopped.Job.State != "stopped" {
		t.Fatalf("stop = %+v, %v", stopped, err)
	}
	if resumed, _, err := tp.call(t, wire.Request{Op: wire.OpResume, Job: v.ID}, ""); err != nil || resumed.Job.State != "running" {
		t.Fatalf("resume = %+v, %v", resumed, err)
	}
	if shown, _, err := tp.call(t, wire.Request{Op: wire.OpShow, Job: v.ID}, ""); err != nil || shown.Job.State != "running" {
		t.Fatalf("show = %+v, %v", shown, err)
	}
	if _, _, err := tp.call(t, wire.Request{Op: wire.OpStop, Job: v.ID, Gen: 7}, ""); codeOf(err) != domain.CodeStaleLease {
		t.Errorf("an order for another generation: %v", err)
	}
}

func TestARunNeedsTheCodeToBeInTheMirrorAtTheDeclaredCommit(t *testing.T) {
	repo := repoWithOrigin(t)
	tp := newTwoPeers(t, fakeharness.Step{WaitFile: &fakeharness.WaitFile{Path: filepath.Join(t.TempDir(), "never"), TimeoutMS: 120000}})
	head := runGit(t, repo, "rev-parse", "HEAD")
	run := func(id, commit string) error {
		_, _, err := tp.call(t, wire.Request{Op: wire.OpRun, Job: id, Harness: "claude", Repo: "example.com/o/r", Commit: commit, CreatedBy: "laptop"}, "work")
		return err
	}

	if err := run(job.NewID(), head); codeOf(err) != domain.CodeInvalidRequest {
		t.Errorf("a run with nothing pushed: %v", err)
	}
	mirror, _, err := tp.call(t, wire.Request{Op: wire.OpMirror, Repo: "example.com/o/r"}, "")
	if err != nil {
		t.Fatal(err)
	}
	id := job.NewID()
	runGit(t, repo, "push", "-q", mirror.Mirror, "HEAD:refs/cflk/"+id+"/g1")
	if err := run(id, strings.Repeat("a", 40)); codeOf(err) != domain.CodeInvalidRequest {
		t.Errorf("a run that declares another commit: %v", err)
	}
	if jobs, _ := tp.remote.List(t.Context()); len(jobs) != 0 {
		t.Errorf("refused runs left Jobs: %v", jobs)
	}
	if err := run(id, head); err != nil {
		t.Fatalf("the run that matches: %v", err)
	}
	if err := run(id, head); err != nil {
		t.Errorf("the same id twice is the same Job, not an error: %v", err)
	}
	jobs, _ := tp.remote.List(t.Context())
	if len(jobs) != 1 || jobs[0].ID != id {
		t.Errorf("jobs = %v", jobs)
	}
}

func TestARunForAnIdThatIsAlreadyThereAnswersThatJobAndOnlyForTheSameRepo(t *testing.T) {
	repo := repoWithOrigin(t)
	tp := newTwoPeers(t, fakeharness.Step{WaitFile: &fakeharness.WaitFile{Path: filepath.Join(t.TempDir(), "never"), TimeoutMS: 120000}})
	head := runGit(t, repo, "rev-parse", "HEAD")
	mirror, _, err := tp.call(t, wire.Request{Op: wire.OpMirror, Repo: "example.com/o/r"}, "")
	if err != nil {
		t.Fatal(err)
	}
	id := job.NewID()
	runGit(t, repo, "push", "-q", mirror.Mirror, "HEAD:refs/cflk/"+id+"/g1")
	run := wire.Request{Op: wire.OpRun, Job: id, Harness: "claude", Repo: "example.com/o/r", Commit: head, CreatedBy: "laptop"}
	first, _, err := tp.call(t, run, "work")
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := tp.call(t, run, "work")
	if err != nil || again.Job.ID != first.Job.ID || again.Job.Branch != first.Job.Branch {
		t.Fatalf("the second ask answered %+v, %v; the first %+v", again.Job, err, first.Job)
	}
	if jobs, _ := tp.remote.List(t.Context()); len(jobs) != 1 {
		t.Errorf("an agent per ask: %v", jobs)
	}
	// The id of a Job of another repo is not this ask's Job.
	other, _, err := tp.call(t, wire.Request{Op: wire.OpMirror, Repo: "example.com/o/other"}, "")
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "push", "-q", other.Mirror, "HEAD:refs/cflk/"+id+"/g1")
	run.Repo = "example.com/o/other"
	if _, _, err := tp.call(t, run, "work"); codeOf(err) != domain.CodeIdempotencyMismatch {
		t.Errorf("the id of a Job of another repo: %v", err)
	}
}

func TestARunForAnIdThatIsThereWithAnotherHarnessOrCommitIsAMismatch(t *testing.T) {
	repo := repoWithOrigin(t)
	tp := newTwoPeers(t, fakeharness.Step{WaitFile: &fakeharness.WaitFile{Path: filepath.Join(t.TempDir(), "never"), TimeoutMS: 120000}})
	head := runGit(t, repo, "rev-parse", "HEAD")
	mirror, _, err := tp.call(t, wire.Request{Op: wire.OpMirror, Repo: "example.com/o/r"}, "")
	if err != nil {
		t.Fatal(err)
	}
	id := job.NewID()
	runGit(t, repo, "push", "-q", mirror.Mirror, "HEAD:refs/cflk/"+id+"/g1")
	run := wire.Request{Op: wire.OpRun, Job: id, Harness: "claude", Repo: "example.com/o/r", Commit: head, CreatedBy: "laptop"}
	if _, _, err := tp.call(t, run, "work"); err != nil {
		t.Fatal(err)
	}
	other := run
	other.Harness = "codex"
	if _, _, err := tp.call(t, other, "work"); codeOf(err) != domain.CodeIdempotencyMismatch {
		t.Errorf("another harness: %v", err)
	}
	runGit(t, repo, "commit", "-q", "--allow-empty", "-m", "next")
	next := runGit(t, repo, "rev-parse", "HEAD")
	runGit(t, repo, "push", "-q", mirror.Mirror, "HEAD:refs/cflk/"+id+"/g1")
	other = run
	other.Commit = next
	if _, _, err := tp.call(t, other, "work"); codeOf(err) != domain.CodeIdempotencyMismatch {
		t.Errorf("a descendant commit: %v", err)
	}
}

func TestARunThatFailsLeavesTheRefItWasPushedUnder(t *testing.T) {
	repo := repoWithOrigin(t)
	l := peerNamed(t, "mac-mini", func(string) fakeAgent { return fakeAgent{missing: true} })
	tp := twoPeers{
		remote: l, peer: discovery.Peer{ID: "nMAC", Name: "mac-mini", Host: "mac-mini.ts.net", Online: true},
		dialer: &remotetest.Dialer{Peers: map[string]remotetest.ServeFunc{"mac-mini": l.servePeer}},
	}
	if _, err := tp.delegate(t, repo, "work"); err == nil {
		t.Fatal("a launch whose agent does not start succeeded")
	}
	p, _ := l.open()
	if refs := runGit(t, p.mirrorDir("example.com/o/r"), "for-each-ref", "refs/cflk/"); refs == "" {
		t.Error("the failed start took back a ref an overlapping retry may have pushed")
	}
}

func TestMirrorIsTheSamePlaceEveryTimeAndKeyedByTheRepo(t *testing.T) {
	tp := newTwoPeers(t)
	a, _, err := tp.call(t, wire.Request{Op: wire.OpMirror, Repo: "example.com/o/r"}, "")
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := tp.call(t, wire.Request{Op: wire.OpMirror, Repo: "example.com/o/r"}, "")
	other, _, err2 := tp.call(t, wire.Request{Op: wire.OpMirror, Repo: "example.com/o/other"}, "")
	if err != nil || err2 != nil || a.Mirror != b.Mirror || a.Mirror == other.Mirror {
		t.Fatalf("mirrors %q %q %q (%v, %v)", a.Mirror, b.Mirror, other.Mirror, err, err2)
	}
	p, _ := tp.remote.open()
	if want := filepath.Join(p.mirrors, job.RepoHash("example.com/o/r")+".git"); a.Mirror != want {
		t.Errorf("mirror = %s, want %s", a.Mirror, want)
	}
}

func TestHelloSaysWhoAnswers(t *testing.T) {
	tp := newTwoPeers(t)
	resp, _, err := tp.call(t, wire.Request{Op: wire.OpHello}, "")
	if err != nil || resp.Hello == nil || resp.Hello.Name != "mac-mini" || resp.Hello.Jobs != 0 {
		t.Fatalf("hello = %+v, %v", resp.Hello, err)
	}
}

func TestAnErrorOfThePeerArrivesWithItsCode(t *testing.T) {
	tp := newTwoPeers(t)
	_, _, err := tp.call(t, wire.Request{Op: wire.OpShow, Job: "job-aaaaaaaaaa"}, "")
	if codeOf(err) != domain.CodeNotFound {
		t.Errorf("show of an unknown Job: %v", err)
	}
}

// serveCommand runs `cflk peer` as the binary does: the arguments are the argv,
// the stream is stdin and stdout.
func serveCommand(t *testing.T, l *localJobs, stdin string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = cli.RunContextWith(t.Context(), cli.Options{PeerServe: l.servePeer, PeerAttach: l.attachPeer}, args, strings.NewReader(stdin), &out, &errOut)
	return out.String(), errOut.String(), code
}

func TestCflkPeerAnswersOnStdoutAndRefusesWhatIsNotTheProtocol(t *testing.T) {
	l := isolated(t)
	out, _, code := serveCommand(t, l, `{"op":"ps","version":"0.6.0"}`+"\n", "peer")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if resp, _, err := wire.ReadResponse(strings.NewReader(out)); err != nil || resp.Error != nil {
		t.Errorf("ps over stdin: %q, %v", out, err)
	}

	for name, stdin := range map[string]string{
		"unknown op":      `{"op":"exec","version":"0.6.0"}` + "\n",
		"unknown field":   `{"op":"ps","version":"0.6.0","argv":["sh"]}` + "\n",
		"a shell in a id": `{"op":"show","version":"0.6.0","job":"job-$(id)"}` + "\n",
		"truncated body":  `{"op":"send","version":"0.6.0","job":"job-abcdefghij","size":9}` + "\nabc",
		"not JSON":        "ps\n",
	} {
		out, _, code := serveCommand(t, l, stdin, "peer")
		resp, _, err := wire.ReadResponse(strings.NewReader(out))
		if code == 0 || err != nil || resp.Error == nil || resp.Error.Code != string(domain.CodeInvalidRequest) {
			t.Errorf("%s: exit %d, %q, %v", name, code, out, err)
		}
	}
}

func TestCflkPeerAttachValidatesTheJobAndNeedsATerminal(t *testing.T) {
	l := isolated(t)
	if _, _, code := serveCommand(t, l, "", "peer", "attach", "--caller-version", "0.6.0", "job-$(id)"); code != domain.ExitCode(domain.CodeInvalidRequest) {
		t.Errorf("a bad id: exit %d", code)
	}
	if _, _, code := serveCommand(t, l, "", "peer", "attach", "--read-only", "--caller-version", "0.6.0", "job-aaaaaaaaaa"); code != domain.ExitCode(domain.CodeNotFound) {
		t.Errorf("an unknown Job: exit %d", code)
	}
}

func TestCflkPeerAnswersOnlyItsOwnMinorVersion(t *testing.T) {
	l := isolated(t)
	if _, _, code := serveCommand(t, l, `{"op":"hello"}`+"\n", "peer"); code != 0 {
		t.Errorf("hello without a version: exit %d", code)
	}
	for name, stdin := range map[string]string{
		"no version (0.5)": `{"op":"ps"}` + "\n",
		"an op of a later version with a field this one does not know": `{"op":"eval","version":"0.7.0","argv":["make"],"size":3}` + "\nabc",
	} {
		remoteVersion(t, "0.6.0")
		out, _, code := serveCommand(t, l, stdin, "peer")
		resp, _, err := wire.ReadResponse(strings.NewReader(out))
		if code == 0 || err != nil || resp.Error == nil || resp.Error.Code != string(domain.CodeVersionIncompatible) {
			t.Errorf("%s: exit %d, %q, %v", name, code, out, err)
		}
	}
	if _, _, code := serveCommand(t, l, "", "peer", "attach", "job-aaaaaaaaaa"); code != domain.ExitCode(domain.CodeVersionIncompatible) {
		t.Errorf("attach without a version: exit %d", code)
	}
}

func TestAttachHereWithoutATerminalDoesNotOpenAWindow(t *testing.T) {
	repoWithOrigin(t)
	l := peerWith(t, fake, fakeharness.Step{WaitFile: &fakeharness.WaitFile{Path: filepath.Join(t.TempDir(), "never"), TimeoutMS: 120000}})
	v, err := l.Run(t.Context(), cli.RunRequest{Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TERM_PROGRAM", "iTerm.app")
	t.Setenv("TMUX", "/tmp/tmux-1/default,1,0")
	err = l.AttachHere(t.Context(), v.ID, false)
	if codeOf(err) != domain.CodeRunNotAttachable {
		t.Errorf("attach here without a terminal: %v", err)
	}
}

var _ server.Local = peerService{}

// remoteVersion makes this binary run version v for the test.
func remoteVersion(t *testing.T, v string) {
	t.Helper()
	was := remote.Version
	remote.Version = v
	t.Cleanup(func() { remote.Version = was })
}
