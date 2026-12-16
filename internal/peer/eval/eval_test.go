//go:build linux || darwin

package eval

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runSpec(t *testing.T, argv []string, timeout time.Duration) (Result, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, WorktreeIn), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(Spec{ID: "ev-0000000000001", Argv: argv, Timeout: timeout, Commit: strings.Repeat("a", 40)})
	if err := os.WriteFile(filepath.Join(dir, SpecFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Finish(dir, Run(dir, os.Environ())); err != nil {
		t.Fatal(err)
	}
	res, err := Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(filepath.Join(dir, LogFile)) //nolint:gosec // a file of the test
	return res, string(log)
}

func TestAnEvalSaysWhetherItsCommandPassed(t *testing.T) {
	if res, _ := runSpec(t, []string{"true"}, time.Minute); res.Status != Passed || *res.ExitCode != 0 {
		t.Errorf("true: %+v", res)
	}
	if res, _ := runSpec(t, []string{"sh", "-c", "exit 3"}, time.Minute); res.Status != Failed || *res.ExitCode != 3 {
		t.Errorf("exit 3: %+v", res)
	}
	if res, _ := runSpec(t, []string{"/no/such/program"}, time.Minute); res.Status != Error || res.Problem == "" {
		t.Errorf("no program: %+v", res)
	}
}

func TestAnEvalRunsItsArgvWithoutAShell(t *testing.T) {
	if _, log := runSpec(t, []string{"echo", "$HOME; rm -rf x"}, time.Minute); log != "$HOME; rm -rf x\n" {
		t.Errorf("log = %q", log)
	}
}

func TestAnEvalOutOfTimeIsKilledWithItsGroup(t *testing.T) {
	start := time.Now()
	res, _ := runSpec(t, []string{"sh", "-c", "sleep 30 & sleep 30"}, time.Second)
	if res.Status != Timeout || res.ExitCode != nil || res.Survivors || time.Since(start) > 10*time.Second {
		t.Errorf("%+v after %s", res, time.Since(start))
	}
}

func TestAnEvalThatLeavesAProcessBehindIsSweptWithItsGroup(t *testing.T) {
	start := time.Now()
	res, _ := runSpec(t, []string{"sh", "-c", "sleep 30 & echo done"}, time.Minute)
	if res.Status != Passed || res.Survivors || time.Since(start) > 10*time.Second {
		t.Errorf("%+v after %s", res, time.Since(start))
	}
}

func TestTheLogKeepsItsStartAndItsEnd(t *testing.T) {
	_, log := runSpec(t, []string{"sh", "-c", "echo FIRST; head -c 3000000 /dev/zero | tr '\\0' x; echo; echo LAST"}, time.Minute)
	if len(log) > MaxLog+200 || !strings.HasPrefix(log, "FIRST") || !strings.HasSuffix(log, "LAST\n") || !strings.Contains(log, "[... cut") {
		t.Errorf("log of %d bytes: %.20q...%q", len(log), log, log[max(0, len(log)-20):])
	}
}

func TestTheTimeoutOfAnEvalIsBounded(t *testing.T) {
	if d, err := CheckTimeout(0); err != nil || d != DefaultTimeout {
		t.Errorf("default: %s %v", d, err)
	}
	for _, d := range []time.Duration{time.Millisecond, 3 * time.Hour} {
		if _, err := CheckTimeout(d); err == nil {
			t.Errorf("%s was taken", d)
		}
	}
}

func TestAnEvalWhoseLogCannotBeWrittenIsAnError(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("no /dev/full here")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, WorktreeIn), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/full", filepath.Join(dir, LogFile)); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(Spec{ID: "ev-0000000000001", Argv: []string{"echo", "out"}, Timeout: time.Minute, Commit: strings.Repeat("a", 40)})
	if err := os.WriteFile(filepath.Join(dir, SpecFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if res := Run(dir, os.Environ()); res.Status != Error || !strings.Contains(res.Problem, "log") {
		t.Errorf("%+v", res)
	}
}
