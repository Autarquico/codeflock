package discovery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func fixture(t *testing.T) Runner {
	t.Helper()
	raw, err := os.ReadFile("testdata/status.json")
	if err != nil {
		t.Fatal(err)
	}
	return func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "tailscale" || !reflect.DeepEqual(args, []string{"status", "--json"}) {
			t.Errorf("ran %s %v", name, args)
		}
		return raw, nil
	}
}

func names(ps []Peer) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Name)
	}
	return out
}

func TestOnlyTaggedNodesAreDiscoveredAndTheirIdentityIsTheNodeID(t *testing.T) {
	res, err := Discover(t.Context(), Options{Run: fixture(t)})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(res.Peers); !reflect.DeepEqual(got, []string{"mac-mini", "omarch01"}) {
		t.Fatalf("peers = %v (untagged, self and a name that is an option must not appear)", got)
	}
	mac := res.Peers[0]
	if mac.ID != "nMAC00000CNTRL" || mac.Host != "mac-mini.tail1234.ts.net" || !mac.Online || mac.Source != Tailscale {
		t.Errorf("mac-mini = %+v", mac)
	}
	if res.Peers[1].Online {
		t.Errorf("omarch01 is offline in the fixture: %+v", res.Peers[1])
	}
	if res.Self.ID != "nSELF0000CNTRL" || res.Self.Name != "laptop" {
		t.Errorf("self = %+v", res.Self)
	}
	if len(res.Warnings) != 3 || !strings.Contains(res.Warnings[0], "no usable name") {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

func TestATaggedNodeThatIsNotOfThisTailnetIsNotAPeer(t *testing.T) {
	res, err := Discover(t.Context(), Options{Run: fixture(t)})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range res.Peers {
		if p.Name == "friend-box" || p.Name == "stranger" {
			t.Errorf("%s is somebody else's node and was admitted: %+v", p.Name, p)
		}
	}
	warned := strings.Join(res.Warnings, "\n")
	for _, name := range []string{"friend-box", "stranger"} {
		if !strings.Contains(warned, name+`" is not a node of this tailnet`) {
			t.Errorf("no warning for %s: %v", name, res.Warnings)
		}
	}
}

func TestPeersOfTheConfigFileJoinAndDuplicatesAreDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg := `peers = ["builder.example.com", "mac-mini", "laptop", "-oProxyCommand=x", "a b"]`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Discover(t.Context(), Options{Run: fixture(t), ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(res.Peers); !reflect.DeepEqual(got, []string{"mac-mini", "omarch01", "builder"}) {
		t.Fatalf("peers = %v", got)
	}
	b := res.Peers[2]
	if b.ID != "config:builder.example.com" || b.Host != "builder.example.com" || b.Source != Config {
		t.Errorf("builder = %+v", b)
	}
	if invalid := strings.Count(strings.Join(res.Warnings, "\n"), "not a valid host name"); invalid != 2 {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

func TestWithoutTailscaleTheConfigFileStillWorks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(`peers = ["mac-mini"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	down := func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("executable file not found")
	}
	res, err := Discover(t.Context(), Options{Run: down, ConfigPath: path})
	if err != nil || len(res.Peers) != 1 || len(res.Warnings) != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestAMissingConfigFileIsNotAnErrorButABrokenOneIs(t *testing.T) {
	if _, err := ReadConfig(filepath.Join(t.TempDir(), "none.toml")); err != nil {
		t.Errorf("missing file: %v", err)
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("peers = [unterminated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadConfig(path); err == nil {
		t.Error("a broken file was read")
	}
}

func TestFindNamesAPeerOnlyAmongTheDiscovered(t *testing.T) {
	res, _ := Discover(t.Context(), Options{Run: fixture(t)})
	if p, ok := res.Find("mac-mini"); !ok || p.Host != "mac-mini.tail1234.ts.net" {
		t.Errorf("find mac-mini = %+v, %v", p, ok)
	}
	if _, ok := res.Find("evil.example.com; rm -rf /"); ok {
		t.Error("found a host nobody discovered")
	}
}

func TestTheCflkPathOfAPeerComesFromTheConfigAndMustBePlain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg := `peers = ["mac-mini.local", "omarch01", "builder"]
[cflk_path]
"mac-mini.local" = "bin/cflk"
omarch01 = "~/x"
builder = "/opt/cflk/bin/cflk"
`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Discover(t.Context(), Options{Run: func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("no tailscale")
	}, ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, p := range res.Peers {
		got[p.Host] = p.Cflk
	}
	want := map[string]string{"mac-mini.local": "bin/cflk", "omarch01": "", "builder": "/opt/cflk/bin/cflk"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("cflk paths = %v, want %v", got, want)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), `cflk_path of "omarch01"`) {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

func TestAMachineNamedWithSpacesAndACaseDifferingConfigHostAreTheSamePeer(t *testing.T) {
	raw := `{"Self": {"ID": "nSELF", "HostName": "Alejandros-MacBook-Pro", "DNSName": "alejandros-macbook-pro.tail1.ts.net."},
	  "Peer": {"k": {"ID": "nMINI", "HostName": "Mac mini", "DNSName": "mac-mini.tail1.ts.net.", "Online": true, "Tags": ["tag:cflk"]}}}`
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(`peers = ["Mac-Mini.local", "alejandros-macbook-pro.local"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(context.Context, string, ...string) ([]byte, error) { return []byte(raw), nil }
	res, err := Discover(t.Context(), Options{Run: run, ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(res.Peers); !reflect.DeepEqual(got, []string{"mac-mini"}) || res.Peers[0].ID != "nMINI" || res.Peers[0].Host != "mac-mini.tail1.ts.net" {
		t.Fatalf("peers = %+v", res.Peers)
	}
	if res.Self.ID != "nSELF" {
		t.Fatalf("self = %+v", res.Self)
	}
	for _, name := range []string{"nMINI", "mac-mini", "MAC-MINI", "Mac-mini"} {
		if p, ok := res.Find(name); !ok || p.ID != "nMINI" {
			t.Errorf("Find(%q) = %+v, %v", name, p, ok)
		}
	}
}

// A peer the config names by a short name that this tailnet knows is dialled by
// its MagicDNS name, found by the DNS label (unique in the tailnet), not by the
// hostname a node reports: a node that calls itself omarch01 is not omarch01.
// Its Host stays the short name ssh's own config is read with, and what that
// config already says about the alias wins.
func TestAShortConfigNameOfThisTailnetIsDialledByItsMagicDNSName(t *testing.T) {
	raw := `{"Self": {"ID": "nSELF", "UserID": 7, "HostName": "laptop", "DNSName": "laptop.tail1.ts.net."},
	  "Peer": {
	    "a": {"ID": "nOM1", "UserID": 7, "HostName": "omarch01", "DNSName": "omarch01.tail1.ts.net."},
	    "z": {"ID": "nFAKE", "UserID": 7, "HostName": "omarch01", "DNSName": "omarch01-1.tail1.ts.net."},
	    "b": {"ID": "nBOX", "UserID": 7, "HostName": "box", "DNSName": "box.tail1.ts.net."},
	    "c": {"ID": "nKEY", "UserID": 7, "HostName": "keyed", "DNSName": "keyed.tail1.ts.net."},
	    "d": {"ID": "nBAD", "UserID": 7, "HostName": "broken", "DNSName": "broken.tail1.ts.net."},
	    "g": {"ID": "nJUMP", "UserID": 7, "HostName": "jumped", "DNSName": "jumped.tail1.ts.net."},
	    "h": {"ID": "nMATE", "UserID": 9, "HostName": "mate", "DNSName": "mate.tail1.ts.net."},
	    "e": {"ID": "nFRIEND", "UserID": 7, "HostName": "friend", "DNSName": "friend.tail1.ts.net.", "ShareeNode": true},
	    "f": {"ID": "nOTHER", "UserID": 7, "HostName": "other", "DNSName": "other.tail9.ts.net."}}}`
	sshG := map[string]string{
		"OMARCH01": "user alex\nhostname omarch01\nport 22\n",
		"box":      "hostname 100.64.0.5\n",                // the user's config names it
		"keyed":    "hostname keyed\nhostkeyalias kk\n",    // and here its key
		"jumped":   "hostname jumped\nproxyjump bastion\n", // the proxy would be asked for it
		"mate":     "hostname mate\n",
		"friend":   "hostname friend\n",
		"other":    "hostname other\n",
	}
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch {
		case name == "tailscale":
			return []byte(raw), nil
		case name == "ssh" && len(args) == 3 && args[0] == "-G" && args[1] == "--":
			if out, ok := sshG[args[2]]; ok {
				return []byte(out), nil
			}
			return nil, errors.New("ssh -G failed")
		}
		t.Errorf("ran %s %v", name, args)
		return nil, errors.New("unexpected")
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg := `peers = ["OMARCH01", "box", "keyed", "broken", "jumped", "mate", "friend", "other", "printer.lan", "nowhere"]`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Discover(t.Context(), Options{Run: run, ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"omarch01": "omarch01.tail1.ts.net", // the label, not the impostor that sorts last
		"box":      "",                      // HostName in the ssh config wins
		"keyed":    "",                      // so does HostKeyAlias
		"broken":   "",                      // ssh -G could not tell: dialled as written
		"jumped":   "",                      // reached through a proxy
		"mate":     "",                      // another member's node
		"friend":   "",                      // shared in from another tailnet
		"other":    "",                      // of another tailnet
		"printer":  "",                      // a name with a domain is dialled as written
		"nowhere":  "",                      // unknown to Tailscale
	}
	seen := map[string]bool{}
	for _, p := range res.Peers {
		seen[p.Name] = true
		addr, ok := want[p.Name]
		if !ok {
			t.Errorf("unexpected peer %+v", p)
			continue
		}
		if p.Addr != addr {
			t.Errorf("%s: Addr = %q, want %q (%+v)", p.Name, p.Addr, addr, p)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("peer %s is missing: %v", name, names(res.Peers))
		}
	}
	if om, ok := res.Find("omarch01"); !ok || om.Host != "OMARCH01" {
		t.Errorf("omarch01 = %+v, %v: Host must stay what the config says", om, ok)
	}
}
