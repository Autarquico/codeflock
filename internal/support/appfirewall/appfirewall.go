// Package appfirewall asks the macOS application firewall whether it would
// turn away the connections to this binary. An unsigned cflk is not allowed by
// default, so `cflk mcp serve --http` on a Mac with the firewall on receives
// nothing until a rule is added. Anything the probe cannot read counts as
// "not blocked": it only speaks when it is sure.
package appfirewall

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Tool is the command line of the firewall.
const Tool = "/usr/libexec/ApplicationFirewall/socketfilterfw"

const probeTimeout = 5 * time.Second

// Runner runs Tool with args and returns what it prints.
type Runner func(ctx context.Context, args ...string) ([]byte, error)

// Run is the real Runner.
func Run(ctx context.Context, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, Tool, args...).Output() //nolint:gosec // Tool is a constant; args are ours
}

// Executable is this binary with its symlinks resolved, which is the path the
// firewall keeps rules by.
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// Fix is the command that lets exe receive connections.
func Fix(exe string) string {
	return "sudo " + Tool + " --add " + exe + " --unblockapp " + exe
}

var appLine = regexp.MustCompile(`^\s*\d+\s*:\s*(.+?)\s*$`)

// Blocks says whether the firewall is on and would not let exe receive
// connections. It is false off darwin, if the tool cannot be run, and for any
// output it does not recognise. A nil run is the real one.
func Blocks(ctx context.Context, goos string, run Runner, exe string) bool {
	if goos != "darwin" || exe == "" {
		return false
	}
	if run == nil {
		run = Run
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	state, err := run(ctx, "--getglobalstate")
	if err != nil || !enabled(string(state)) {
		return false
	}
	apps, err := run(ctx, "--listapps")
	if err != nil {
		return false
	}
	allowed, known := allowedIn(string(apps), exe)
	return known && !allowed
}

func enabled(out string) bool {
	out = strings.ToLower(out)
	return strings.Contains(out, "firewall is enabled") || strings.Contains(out, "state = 1") || strings.Contains(out, "state = 2")
}

// allowedIn reads the output of --listapps: "Total number of apps = N", then
// per app "<n> : <path>" followed by "( Allow incoming connections )" or
// "( Block incoming connections )". known is false if it is not that.
func allowedIn(out, exe string) (allowed, known bool) {
	if !strings.Contains(out, "Total number of apps") {
		return false, false
	}
	lines := strings.Split(out, "\n")
	for i, line := range lines {
		m := appLine.FindStringSubmatch(line)
		if m == nil || m[1] != exe {
			continue
		}
		for _, next := range lines[i+1:] {
			next = strings.ToLower(next)
			if strings.Contains(next, "allow incoming") {
				return true, true
			}
			if strings.Contains(next, "block incoming") || appLine.MatchString(next) {
				return false, true
			}
		}
		return false, false // listed, but with no verdict we can read
	}
	return false, true // the list was read and exe is not in it
}
