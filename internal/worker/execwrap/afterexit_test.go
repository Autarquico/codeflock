//go:build linux || darwin

package execwrap

import (
	"os"
	"path/filepath"
	"testing"
)

// A launch the wrapper cannot run still tells AfterExit, once, and only once
// its exit is on disk: the notice of a Job that failed reads it.
func TestAfterExitIsToldOnceTheExitOfALaunchThatCouldNotRunIsWritten(t *testing.T) {
	dir := t.TempDir() // no launch file: the wrapper fails before anything runs
	calls, written := 0, false
	err := Run(Options{RunDir: dir, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, AfterExit: func() {
		calls++
		_, statErr := os.Stat(filepath.Join(dir, ExitFile))
		written = statErr == nil
	}})
	if err == nil {
		t.Fatal("a launch without its file ran")
	}
	if calls != 1 || !written {
		t.Errorf("AfterExit told %d times, exit written before: %v", calls, written)
	}
}
