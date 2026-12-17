//go:build linux || darwin

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
)

// fakeGH answers like gh for one repository: open lists the open PRs, and a
// create opens one whose head is what origin has of the branch.
type fakeGH struct {
	origin  string
	open    []pullRequest
	calls   [][]string
	body    string
	missing bool
}

func (g *fakeGH) install(t *testing.T) {
	t.Helper()
	old := ghRun
	ghRun = g.run
	t.Cleanup(func() { ghRun = old })
}

func (g *fakeGH) run(_ context.Context, _ string, args ...string) ([]byte, error) {
	if g.missing {
		return nil, errGHMissing
	}
	g.calls = append(g.calls, args)
	switch args[0] + " " + args[1] {
	case "repo view":
		return []byte("main\n"), nil
	case "pr list":
		return json.Marshal(g.open)
	case "pr create":
		at := slices.Index(args, "--body-file")
		body, err := os.ReadFile(args[at+1])
		if err != nil {
			return nil, err
		}
		g.body = string(body)
		head := strings.TrimSpace(gitOut(args[slices.Index(args, "--head")+1], g.origin))
		g.open = append(g.open, pullRequest{Number: 7, URL: "https://example.com/o/r/pull/7", Head: head, State: "OPEN"})
		return []byte("https://example.com/o/r/pull/7\n"), nil
	case "pr merge":
		return nil, nil
	}
	return nil, errors.New("unexpected gh " + strings.Join(args, " "))
}

func gitOut(branch, dir string) string {
	out, _ := git(context.Background(), dir, "rev-parse", "refs/heads/"+branch)
	return out
}

func (g *fakeGH) verbs() string {
	var out []string
	for _, c := range g.calls {
		out = append(out, c[0]+" "+c[1])
	}
	return strings.Join(out, ", ")
}

// finishingNet is a Job delegated to mini with work to finish, and a bare
// origin the branch is pushed to.
func finishingNet(t *testing.T) (*moveNet, cli.JobView, string) {
	t.Helper()
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.delegated(t, "mini")
	n.writeInto(t, "mini", v, "notes.txt", "to publish")
	bare := filepath.Join(t.TempDir(), "origin.git")
	runGit(t, ".", "init", "-q", "--bare", bare)
	runGit(t, ".", "remote", "set-url", "--push", "origin", bare)
	return n, v, bare
}

func TestFinishPROpensThePullRequestOfThePushedBranchWithoutThePrompt(t *testing.T) {
	n, v, bare := finishingNet(t)
	g := &fakeGH{origin: bare}
	g.install(t)

	got := mustPull(t, n.fleet("laptop"), cli.PullRequest{ID: v.ID, Finish: true, PR: &cli.PROptions{Title: "--arregla x", Strategy: "squash"}})
	branch := "cflk/" + v.ID
	if got.PR != "https://example.com/o/r/pull/7" || got.State != string(job.Done) || gitOut(branch, bare) == "" {
		t.Fatalf("view %+v, origin has %q", got, gitOut(branch, bare))
	}
	create := g.calls[2]
	for _, want := range []string{"--repo", "example.com/o/r", "--head", branch, "--base", "main", "--title=--arregla x"} {
		if !slices.Contains(create, want) {
			t.Errorf("create %v has no %q", create, want)
		}
	}
	if g.verbs() != "pr list, repo view, pr create, pr list" || !strings.Contains(g.body, v.ID) || strings.Contains(g.body, "work") {
		t.Errorf("calls %s, body %q", g.verbs(), g.body)
	}

	// Again: the open PR is found, none is created.
	g.calls = nil
	again := mustPull(t, n.fleet("laptop"), cli.PullRequest{ID: v.ID, Finish: true, PR: &cli.PROptions{Strategy: "squash"}})
	if again.PR != got.PR || g.verbs() != "pr list" {
		t.Errorf("again: %+v, calls %s", again, g.verbs())
	}
}

func TestFinishMergeIsBoundToTheSealedCommit(t *testing.T) {
	n, v, bare := finishingNet(t)
	g := &fakeGH{origin: bare}
	g.install(t)

	mustPull(t, n.fleet("laptop"), cli.PullRequest{ID: v.ID, Finish: true, PR: &cli.PROptions{Merge: true, Strategy: "rebase"}})
	merge := g.calls[len(g.calls)-1]
	sealed := gitOut("cflk/"+v.ID, bare)
	if want := []string{"pr", "merge", "7", "--repo", "example.com/o/r", "--rebase", "--match-head-commit", sealed, "--auto"}; !slices.Equal(merge, want) {
		t.Errorf("merge %v, want %v", merge, want)
	}
}

func TestFinishMergeRefusesAPullRequestWhoseHeadIsNotTheSealedCommit(t *testing.T) {
	n, v, bare := finishingNet(t)
	g := &fakeGH{origin: bare, open: []pullRequest{{Number: 3, URL: "https://example.com/o/r/pull/3", Head: strings.Repeat("d", 40), State: "OPEN"}}}
	g.install(t)

	_, err := n.fleet("laptop").Pull(t.Context(), cli.PullRequest{ID: v.ID, Finish: true, PR: &cli.PROptions{Merge: true, Strategy: "squash"}})
	requireCode(t, err, domain.CodeConfirmationStale)
	if strings.Contains(g.verbs(), "pr merge") {
		t.Errorf("merged: %s", g.verbs())
	}
}

func TestFinishPRWithoutGhLeavesTheBranchPushedAndTheJobDone(t *testing.T) {
	n, v, bare := finishingNet(t)
	(&fakeGH{missing: true}).install(t)

	_, err := n.fleet("laptop").Pull(t.Context(), cli.PullRequest{ID: v.ID, Finish: true, PR: &cli.PROptions{Strategy: "squash"}})
	requireCode(t, err, domain.CodeGHUnavailable)
	if !strings.Contains(err.Error(), "gh pr create --repo example.com/o/r --head cflk/"+v.ID) || gitOut("cflk/"+v.ID, bare) == "" || n.record(t, "mini", v.ID).State != job.Done {
		t.Errorf("err %v, origin %q, job %s", err, gitOut("cflk/"+v.ID, bare), n.record(t, "mini", v.ID).State)
	}
}

func TestFinishMergeRepeatedAfterItsMergeAnsweredNothingOpensNoSecondPR(t *testing.T) {
	n, v, bare := finishingNet(t)
	g := &fakeGH{origin: bare}
	g.install(t)
	mustPull(t, n.fleet("laptop"), cli.PullRequest{ID: v.ID, Finish: true, PR: &cli.PROptions{Merge: true, Strategy: "squash", Now: true}})
	g.open[0].State = "MERGED" // the merge went through; its answer was lost

	g.calls = nil
	again := mustPull(t, n.fleet("laptop"), cli.PullRequest{ID: v.ID, Finish: true, PR: &cli.PROptions{Merge: true, Strategy: "squash", Now: true}})
	if again.PR != "https://example.com/o/r/pull/7" || g.verbs() != "pr list" {
		t.Errorf("again: %+v, calls %s", again, g.verbs())
	}
}

// The real gh is run without a shell: whatever the title, it is one argument.
func TestGhGetsTheTitleAsOneArgumentAndIsMissedWhenNotInstalled(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if _, err := ghRun(t.Context(), t.TempDir(), "pr", "list"); !errors.Is(err, errGHMissing) {
		t.Fatalf("without gh: %v", err)
	}
	log := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\0' \"$a\"; done > " + log + "\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil { //nolint:gosec // a fake program for the test
		t.Fatal(err)
	}
	for _, title := range []string{"", "--draft", "dos\nlíneas ñ ✓", "-x; rm -rf ~"} {
		if _, err := ghRun(t.Context(), t.TempDir(), "pr", "create", "--title="+title); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(log) //nolint:gosec // a file of the test
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00"); !slices.Equal(got, []string{"pr", "create", "--title=" + title}) {
			t.Errorf("title %q reached gh as %q", title, got)
		}
	}
}

func TestAPullRequestFromAForkWithTheSameBranchIsNotThisFinishs(t *testing.T) {
	n, v, bare := finishingNet(t)
	g := &fakeGH{origin: bare, open: []pullRequest{{Number: 9, URL: "https://example.com/fork/r/pull/9", Head: strings.Repeat("e", 40), State: "OPEN", Fork: true}}}
	g.install(t)
	got := mustPull(t, n.fleet("laptop"), cli.PullRequest{ID: v.ID, Finish: true, PR: &cli.PROptions{Strategy: "squash"}})
	if got.PR != "https://example.com/o/r/pull/7" || !strings.Contains(g.verbs(), "pr create") {
		t.Errorf("view %+v, calls %s", got, g.verbs())
	}
}
