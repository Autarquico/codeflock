// Package appfirewall asks the macOS application firewall whether it would
// turn away the connections to this binary. An ad-hoc signed cflk is not
// allowed by default, so `cflk mcp serve --http` on a Mac with the firewall on
// receives nothing until a rule is added, and a rule holds only for the binary
// it was added for: after an update it is still listed as allowing, but lets
// nothing in. Anything the probe cannot read counts as "not blocked": it only
// speaks when it is sure.
package appfirewall

import (
	"context"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Tool is the command line of the firewall.
const Tool = "/usr/libexec/ApplicationFirewall/socketfilterfw"

const (
	probeTimeout     = 5 * time.Second
	selfProbeTimeout = 2 * time.Second
)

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

// Fix is the command that lets exe receive connections: it drops the rule an
// earlier binary at exe left, which would no longer match, and adds one for
// this one.
func Fix(exe string) string {
	exe = quote(exe)
	return "sudo " + Tool + " --remove " + exe + "; sudo " + Tool + " --add " + exe + " --unblockapp " + exe
}

var plainPath = regexp.MustCompile(`^[A-Za-z0-9_./+-]+$`)

// quote makes path one word of the shell.
func quote(path string) string {
	if plainPath.MatchString(path) {
		return path
	}
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}

// Probe says whether the firewall turns away a connection to this process;
// false when it cannot tell.
type Probe func(ctx context.Context) bool

// SelfProbe listens on an address of this host outside loopback, which the
// firewall filters, connects to itself there and waits for one byte. The
// firewall answers a connection it turns away with a reset or with silence.
func SelfProbe(ctx context.Context) bool {
	ip, ok := outsideLoopback()
	if !ok {
		return false
	}
	// its own budget: the calls to Tool before it may have spent the caller's
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), selfProbeTimeout)
	defer cancel()
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", netip.AddrPortFrom(ip, 0).String())
	if err != nil {
		return false
	}
	defer func() { _ = l.Close() }()
	go func() {
		if c, err := l.Accept(); err == nil {
			_, _ = c.Write([]byte{1})
			_ = c.Close()
		}
	}()
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", l.Addr().String())
	if err != nil {
		return false // not what the firewall does (it accepts, then resets or is silent): unsure
	}
	defer func() { _ = c.Close() }()
	deadline, _ := ctx.Deadline()
	_ = c.SetReadDeadline(deadline)
	_, err = c.Read(make([]byte, 1))
	return err != nil
}

// outsideLoopback is an IPv4 address of an interface of this host that is not
// loopback nor link-local.
func outsideLoopback() (netip.Addr, bool) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return netip.Addr{}, false
	}
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(n.IP)
		if ip = ip.Unmap(); ok && ip.Is4() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			return ip, true
		}
	}
	return netip.Addr{}, false
}

var appLine = regexp.MustCompile(`^\s*\d+\s*:\s*(.+?)\s*$`)

// Blocks says whether the firewall is on and would not let exe receive
// connections. It is false off darwin, if the tool cannot be run, and for any
// output it does not recognise. A rule that allows exe is checked with probe,
// since it may be of an earlier binary; one that is missing is not, so that the
// firewall does not ask on the screen. A nil run or probe is the real one.
func Blocks(ctx context.Context, goos string, run Runner, probe Probe, exe string) bool {
	if goos != "darwin" || exe == "" {
		return false
	}
	if run == nil {
		run = Run
	}
	if probe == nil {
		probe = SelfProbe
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
	if !known {
		return false
	}
	return !allowed || probe(ctx)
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
