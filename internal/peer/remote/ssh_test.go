package remote_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/remote"
)

var (
	mini     = discovery.Peer{ID: "nMINI", Name: "mac-mini", Host: "mac-mini.tail1234.ts.net", Online: true}
	ssh      = remote.SSH{ConnectTimeout: 3_000_000_000}
	sshFixed = []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=3", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3"}
)

func argv(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func TestTheCommandOfARequestIsSSHToTheHostRunningCflkPeerAndNothingElse(t *testing.T) {
	got, err := ssh.ServeArgv(mini)
	want := argv([]string{"ssh"}, sshFixed, []string{"--", "mac-mini.tail1234.ts.net", ".local/bin/cflk", "peer"})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("argv = %q, %v\nwant   %q", got, err, want)
	}
}

func TestAttachIsSSHWithATerminalAndTheJobIdAsTheOnlyOperand(t *testing.T) {
	const id = "job-abcdefghij"
	got, err := ssh.AttachArgv(mini, id, false)
	want := argv([]string{"ssh", "-t"}, sshFixed, []string{"--", mini.Host, ".local/bin/cflk", "peer", "attach", "--caller-version", remote.Version, id})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("argv = %q, %v\nwant   %q", got, err, want)
	}
	got, err = ssh.AttachArgv(mini, id, true)
	want = argv([]string{"ssh", "-t"}, sshFixed, []string{"--", mini.Host, ".local/bin/cflk", "peer", "attach", "--caller-version", remote.Version, "--read-only", id})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("read-only argv = %q, %v\nwant   %q", got, err, want)
	}
}

func TestNeitherAHostNorAJobIdThatCouldBeAnOptionOrACommandIsAccepted(t *testing.T) {
	for _, host := range []string{"-oProxyCommand=touch /tmp/x", "a b", "host;id", "$(id)", "", "h\nx"} {
		bad := discovery.Peer{Name: "x", Host: host}
		if _, err := ssh.ServeArgv(bad); err == nil {
			t.Errorf("host %q accepted", host)
		}
		if _, err := ssh.PushTarget(bad, "/a/b.git"); err == nil {
			t.Errorf("push to host %q accepted", host)
		}
	}
	for _, id := range []string{"job-$(id)", "--read-only", "job-abcdefghij; id", "../x", ""} {
		if _, err := ssh.AttachArgv(mini, id, false); err == nil {
			t.Errorf("id %q accepted", id)
		}
	}
	if _, err := ssh.Dial(context.Background(), mini, "show"); err == nil {
		t.Error("Dial took operands: the request goes in stdin")
	}
}

func TestTheCodeIsPushedWithGitToTheMirrorOfThePeerUnderTheRefOfTheJob(t *testing.T) {
	const repo = "example.com/o/r"
	mirror := "/home/me/.local/share/cflk/repos/" + job.RepoHash(repo) + ".git"
	target, err := ssh.PushTarget(mini, mirror)
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.Repeat("a", 40)
	got := remote.PushArgv(target, commit, "refs/cflk/job-abcdefghij/g1")
	url := "ssh://" + mini.Host + mirror
	want := []string{
		"git", "-c", "core.sshCommand=ssh " + strings.Join(sshFixed, " "),
		"-c", "url." + url + ".insteadOf=" + url, "-c", "url." + url + ".pushInsteadOf=" + url,
		"push", "--quiet", "--", "ssh://" + mini.Host + mirror, commit + ":refs/cflk/job-abcdefghij/g1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("argv = %q\nwant   %q", got, want)
	}
}

func TestAMirrorPathThatIsNotAPlainAbsolutePathIsRefused(t *testing.T) {
	for _, m := range []string{"relative/x.git", "/a/../b.git", "/a b.git", "/a;id.git", "/a/$(id).git", "-x", "/a//b.git", "~/x.git"} {
		if _, err := ssh.PushTarget(mini, m); err == nil {
			t.Errorf("mirror %q accepted", m)
		}
	}
}

func TestACflkPathOfThePeerReplacesTheDefaultAndMustBePlain(t *testing.T) {
	custom := mini
	custom.Cflk = "bin/cflk"
	got, err := ssh.ServeArgv(custom)
	want := argv([]string{"ssh"}, sshFixed, []string{"--", mini.Host, "bin/cflk", "peer"})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("argv = %q, %v\nwant   %q", got, err, want)
	}
	for _, bad := range []string{"-oProxyCommand=x", "~/bin/cflk", "a b", "../cflk", "x;id", "$(id)"} {
		custom.Cflk = bad
		if _, err := ssh.ServeArgv(custom); err == nil {
			t.Errorf("cflk path %q accepted", bad)
		}
	}
}

// A peer dialled by its MagicDNS name keeps its alias for ssh's config and
// known_hosts, in the requests, the attach and the push alike.
func TestAPeerWithAnAddrIsDialledThereUnderItsAlias(t *testing.T) {
	short := discovery.Peer{ID: "config:omarch01", Name: "omarch01", Host: "omarch01", Addr: "omarch01.tail1234.ts.net", Online: true}
	dial := []string{"-o", "HostName=omarch01.tail1234.ts.net", "-o", "HostKeyAlias=omarch01"}
	got, err := ssh.ServeArgv(short)
	want := argv([]string{"ssh"}, sshFixed, dial, []string{"--", "omarch01", ".local/bin/cflk", "peer"})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("argv = %q, %v\nwant   %q", got, err, want)
	}
	if got, err := ssh.AttachArgv(short, "job-abcdefghij", false); err != nil || !strings.Contains(strings.Join(got, " "), strings.Join(dial, " ")) {
		t.Errorf("attach argv = %q, %v", got, err)
	}
	pt, err := ssh.PushTarget(short, "/home/u/.local/share/codeflock/repos/x.git")
	if err != nil || pt.URL != "ssh://omarch01/home/u/.local/share/codeflock/repos/x.git" || !strings.Contains(strings.Join(pt.Config, " "), strings.Join(dial, " ")) {
		t.Errorf("push target = %+v, %v", pt, err)
	}
	short.Addr = "-oProxyCommand=x"
	if _, err := ssh.ServeArgv(short); err == nil {
		t.Error("an Addr that could be an option is accepted")
	}
}
