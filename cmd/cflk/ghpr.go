package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
)

// ghTimeout bounds each call to gh.
const ghTimeout = 60 * time.Second

// ghRun runs gh with args in dir and returns its stdout; a variable so that
// tests never call the real one. Its credentials are the user's, on this peer.
var ghRun = func(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, ghTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", args...) //nolint:gosec // fixed argv built by publish; title and body go as values, never through a shell
	cmd.Dir = dir
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, errGHMissing
		}
		return out, fmt.Errorf("gh %s: %w: %s", args[0]+" "+args[1], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

var errGHMissing = errors.New("gh is not installed")

// pullRequest is the PR of a branch, as gh says it.
type pullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Head   string `json:"headRefOid"`
	State  string `json:"state"` // OPEN, MERGED or CLOSED
	// Fork says the head is a fork's branch of the same name: never this finish's.
	Fork bool `json:"isCrossRepository"`
}

// finished is what a finish left: the branch with the sealed commit, in the
// repository dir whose origin is repo (host/owner/name).
type finished struct {
	dir, repo, branch, commit string
	view                      cli.JobView
}

// publish opens the PR of a finished Job, or finds the open one, and with
// Merge merges it, bound to the sealed commit. It never touches the checkout.
func publish(ctx context.Context, fin finished, o cli.PROptions) (string, error) {
	pr, err := openPR(ctx, fin, o)
	if err != nil {
		if errors.Is(err, errGHMissing) {
			return "", domain.NewError(domain.CodeGHUnavailable, fmt.Sprintf("the branch %s is on origin, but gh is not installed: open the PR with `gh pr create --repo %s --head %s`", fin.branch, fin.repo, fin.branch), nil)
		}
		return "", domain.NewError(domain.CodeGHUnavailable, fmt.Sprintf("the branch %s is on origin, but the PR could not be opened (%v): `gh pr create --repo %s --head %s`", fin.branch, err, fin.repo, fin.branch), nil)
	}
	if !o.Merge {
		return pr.URL, nil
	}
	if pr.Head != fin.commit {
		return pr.URL, domain.NewError(domain.CodeConfirmationStale, fmt.Sprintf("%s was not merged: its head is %s and the finish sealed %s", pr.URL, pr.Head, fin.commit), nil)
	}
	if pr.State == "MERGED" {
		return pr.URL, nil // a repeat of a merge whose answer was lost
	}
	args := []string{"pr", "merge", fmt.Sprint(pr.Number), "--repo", fin.repo, "--" + strategy(o.Strategy), "--match-head-commit", fin.commit}
	if !o.Now {
		args = append(args, "--auto")
	}
	if _, err := ghRun(ctx, fin.dir, args...); err != nil {
		return pr.URL, domain.NewError(domain.CodeGHUnavailable, fmt.Sprintf("%s is open, but it was not merged: %v", pr.URL, err), nil)
	}
	return pr.URL, nil
}

func strategy(s string) string {
	if s == "" {
		return "squash"
	}
	return s
}

// openPR finds the open PR of the branch, so that a repeated finish never opens
// a second one, or creates it.
func openPR(ctx context.Context, fin finished, o cli.PROptions) (pullRequest, error) {
	if pr, ok, err := findPR(ctx, fin); err != nil || ok {
		return pr, err
	}
	base, err := ghRun(ctx, fin.dir, "repo", "view", fin.repo, "--json", "defaultBranchRef", "--jq", ".defaultBranchRef.name")
	if err != nil {
		return pullRequest{}, err
	}
	body, err := os.CreateTemp("", "cflk-pr-*.md")
	if err != nil {
		return pullRequest{}, err
	}
	defer func() { _ = os.Remove(body.Name()) }()
	_, err = body.WriteString(prBody(fin))
	if cerr := body.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return pullRequest{}, err
	}
	title := o.Title
	if title == "" {
		title = fin.branch
	}
	args := []string{"pr", "create", "--repo", fin.repo, "--head", fin.branch, "--base", strings.TrimSpace(string(base)), "--title=" + title, "--body-file", body.Name()}
	if o.Draft {
		args = append(args, "--draft")
	}
	if _, err := ghRun(ctx, fin.dir, args...); err != nil {
		return pullRequest{}, err
	}
	pr, ok, err := findPR(ctx, fin)
	if err == nil && !ok {
		err = errors.New("gh created the PR but does not list it")
	}
	return pr, err
}

// findPR finds the PR of the branch: the open one, or one merged with the
// sealed commit (a finish repeated after its merge answered nothing). A closed
// one, or one merged with other work, is not this finish's.
func findPR(ctx context.Context, fin finished) (pullRequest, bool, error) {
	out, err := ghRun(ctx, fin.dir, "pr", "list", "--repo", fin.repo, "--head", fin.branch, "--state", "all", "--json", "number,url,headRefOid,state,isCrossRepository", "--limit", "20")
	if err != nil {
		return pullRequest{}, false, err
	}
	var prs []pullRequest
	if err := json.Unmarshal(out, &prs); err != nil {
		return pullRequest{}, false, fmt.Errorf("reading gh pr list: %w", err)
	}
	for _, pr := range prs {
		if !pr.Fork && (pr.State == "OPEN" || (pr.State == "MERGED" && pr.Head == fin.commit)) {
			return pr, true, nil
		}
	}
	return pullRequest{}, false, nil
}

// prBody says where the work comes from; never the prompt, which may hold what
// the user does not want in a PR.
func prBody(fin finished) string {
	v := fin.view
	return fmt.Sprintf("Sealed by cflk from Job `%s` (%s on %s) as %s.\n", v.ID, v.Harness, v.Peer, fin.commit)
}
