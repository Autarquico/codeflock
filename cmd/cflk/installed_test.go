package main

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// A caller with a thin PATH (no ~/.local/bin, no Homebrew) still finds the
// harnesses where `cflk peer` finds them.
func TestAHarnessOutsideTheCallersPathIsFoundWhereThePeerLooks(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // a fake harness
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("SHELL", "") // no login shell to ask: the usual directories still count
	t.Setenv("PATH", t.TempDir())
	loginPathOnce = sync.Once{}
	t.Cleanup(func() { loginPathOnce = sync.Once{} })
	if !installedHere("codex") {
		t.Fatal("codex in ~/.local/bin is not found with a PATH that lacks it")
	}
	if installedHere("no-such-harness") {
		t.Fatal("a binary that is nowhere is found")
	}
}
