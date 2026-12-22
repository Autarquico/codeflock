//go:build linux || darwin

package main

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Autarquico/codeflock/internal/peer/job"
)

// holdStartOf makes TestHelperHoldsAStartLock hold the start lock of that Job.
const holdStartOf = "CF_TEST_HOLD_START_OF"

// TestHelperHoldsAStartLock is not a test: it is the process of a start in
// progress, which holds the lock until its stdin ends.
func TestHelperHoldsAStartLock(t *testing.T) {
	id := os.Getenv(holdStartOf)
	if id == "" {
		t.Skip("a helper process")
	}
	release, err := job.NewStore(os.Getenv(stateDirVar)).LockStart(id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	_, _ = os.Stdout.WriteString("held\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// holdStartElsewhere returns once another process holds the start lock of id.
func holdStartElsewhere(t *testing.T, id string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHelperHoldsAStartLock$") //nolint:gosec // the test binary itself
	cmd.Env = append(os.Environ(), holdStartOf+"="+id)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	if line, err := bufio.NewReader(stdout).ReadString('\n'); line != "held\n" {
		t.Fatalf("the holder said %q, %v", line, err)
	}
}

// runBinary is run() with that command line, and what it wrote to stdout.
func runBinary(t *testing.T, args ...string) (int, string) {
	t.Helper()
	out, err := os.Create(filepath.Join(t.TempDir(), "stdout")) //nolint:gosec // a file of the test
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	oldArgs, oldStdout := os.Args, os.Stdout
	defer func() { os.Args, os.Stdout = oldArgs, oldStdout }()
	os.Args, os.Stdout = append([]string{"cflk"}, args...), out
	code := run()
	written, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return code, string(written)
}

func TestCleanOrphansOfTheBinaryRemovesOnlyTheOrphan(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(stateDirVar, root)
	store := job.NewStore(root)
	created, err := store.Create(job.Job{})
	if err != nil {
		t.Fatal(err)
	}
	orphan, held := job.NewID(), job.NewID()
	for _, id := range []string{orphan, held, created.ID} {
		release, err := store.LockStart(id)
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	holdStartElsewhere(t, held)

	code, stdout := runBinary(t, "clean", "--orphans")

	if code != 0 || stdout != "removed 1 orphan start lock(s)\n" {
		t.Errorf("exit %d, stdout %q", code, stdout)
	}
	for id, kept := range map[string]bool{orphan: false, held: true, created.ID: true} {
		_, err := os.Stat(filepath.Join(root, "jobs", id+".start"))
		if (err == nil) != kept {
			t.Errorf("start lock of %s kept = %v, want %v", id, err == nil, kept)
		}
	}
	if _, err := store.Get(created.ID); err != nil {
		t.Errorf("the Job is gone: %v", err)
	}
}
