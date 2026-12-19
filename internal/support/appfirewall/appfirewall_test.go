package appfirewall

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const exe = "/Users/a/.local/bin/cflk"

func fake(state, apps string) Runner {
	return func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "--getglobalstate" {
			return []byte(state), nil
		}
		return []byte(apps), nil
	}
}

const on = "Firewall is enabled. (State = 1)\n"

func list(entries string) string { return "Total number of apps = 2\n\n" + entries }

func TestBlocks(t *testing.T) {
	other := "1 :  /Applications/Foo.app\n     ( Allow incoming connections )\n"
	allowed := list(other + "2 :  " + exe + "\n     ( Allow incoming connections )\n")
	for name, c := range map[string]struct {
		goos string
		run  Runner
		want bool
	}{
		"enabled, not listed":      {"darwin", fake(on, list(other)), true},
		"enabled, listed allowed":  {"darwin", fake(on, allowed), false},
		"enabled, listed blocked":  {"darwin", fake(on, list(other+"2 :  "+exe+"\n     ( Block incoming connections )\n")), true},
		"listed blocked, not last": {"darwin", fake(on, list("1 :  "+exe+"\n     ( Block incoming connections )\n"+"2 :  /x\n     ( Allow incoming connections )\n")), true},
		"disabled":                 {"darwin", fake("Firewall is disabled. (State = 0)\n", list(other)), false},
		"not darwin":               {"linux", fake(on, list(other)), false},
		"garbage state":            {"darwin", fake("???", list(other)), false},
		"garbage list":             {"darwin", fake(on, "unexpected"), false},
		"tool fails":               {"darwin", func(context.Context, ...string) ([]byte, error) { return nil, errors.New("x") }, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Blocks(context.Background(), c.goos, c.run, accepted, exe); got != c.want {
				t.Fatalf("Blocks = %v, want %v", got, c.want)
			}
		})
	}
}

func accepted(context.Context) bool { return false }

func TestAnAllowingRuleIsTrustedOnlyIfAConnectionGetsThrough(t *testing.T) {
	allowed := fake(on, list("1 :  "+exe+"\n     ( Allow incoming connections )\n"))
	refused := func(context.Context) bool { return true }
	if !Blocks(context.Background(), "darwin", allowed, refused, exe) {
		t.Fatal("a rule of an earlier binary, which lets nothing in, does not block")
	}
}

func TestAMissingRuleIsNotProbedSoTheFirewallDoesNotAskOnTheScreen(t *testing.T) {
	asked := false
	probe := func(context.Context) bool { asked = true; return false }
	if !Blocks(context.Background(), "darwin", fake(on, list("1 :  /x\n     ( Allow incoming connections )\n")), probe, exe) {
		t.Fatal("a missing rule does not block")
	}
	if asked {
		t.Fatal("a missing rule was probed")
	}
}

func TestSelfProbeGetsThroughWithoutAFirewall(t *testing.T) {
	if _, ok := outsideLoopback(); !ok {
		t.Skip("no address outside loopback")
	}
	if state, err := Run(context.Background(), "--getglobalstate"); err == nil && enabled(string(state)) {
		t.Skip("the firewall of this Mac is on: the test binary has no rule")
	}
	if SelfProbe(context.Background()) {
		t.Fatal("a connection to itself was turned away with no firewall")
	}
}

func TestFixQuotesAPathTheShellWouldSplit(t *testing.T) {
	if got := Fix("/Users/a b/cflk"); !strings.Contains(got, "--remove '/Users/a b/cflk';") {
		t.Fatalf("Fix = %q", got)
	}
	if got := Fix("/Users/o'b/cflk"); !strings.Contains(got, `--remove '/Users/o'\''b/cflk';`) {
		t.Fatalf("Fix = %q", got)
	}
}

func TestFix(t *testing.T) {
	want := "sudo " + Tool + " --remove " + exe + "; sudo " + Tool + " --add " + exe + " --unblockapp " + exe
	if got := Fix(exe); got != want {
		t.Fatalf("Fix = %q", got)
	}
}
