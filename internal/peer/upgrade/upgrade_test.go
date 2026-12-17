package upgrade

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// release is a signed release served by a local server.
type release struct {
	t       *testing.T
	trust   Trust
	key     string
	files   map[string][]byte
	version string
}

func newRelease(t *testing.T, version string) *release {
	t.Helper()
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if out, err := exec.CommandContext(t.Context(), "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", principal, "-f", key).CombinedOutput(); err != nil { //nolint:gosec // files and keys of the test's own temp dir
		t.Fatalf("ssh-keygen: %v: %s", err, out)
	}
	pub, err := os.ReadFile(key + ".pub") //nolint:gosec // files and keys of the test's own temp dir
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(pub))
	r := &release{
		t:       t,
		key:     key,
		version: version,
		trust:   Trust{AllowedSigners: fmt.Appendf(nil, "%s namespaces=%q %s %s\n", principal, namespace, fields[0], fields[1])},
		files:   map[string][]byte{},
	}
	r.build(version, version)
	return r
}

// build lays out the release of version whose cflk reports reports.
func (r *release) build(version, reports string) {
	name := fmt.Sprintf("cflk_%s_%s_%s.tar.gz", strings.TrimPrefix(version, "v"), runtime.GOOS, runtime.GOARCH)
	script := fmt.Sprintf("#!/bin/sh\nprintf '{\"version\":\"%s\",\"commit\":\"x\",\"date\":\"y\"}\\n'\n", strings.TrimPrefix(reports, "v"))
	r.files[name] = tarball(r.t, map[string]string{"cflk": script, "LICENSE": "MIT"})
	sum := sha256.Sum256(r.files[name])
	r.sign(fmt.Sprintf("version: %s\n%s  %s\n", version, hex.EncodeToString(sum[:]), name))
}

func (r *release) sign(list string) {
	r.t.Helper()
	dir := r.t.TempDir()
	path := filepath.Join(dir, "checksums.txt")
	if err := os.WriteFile(path, []byte(list), 0o600); err != nil {
		r.t.Fatal(err)
	}
	if out, err := exec.CommandContext(r.t.Context(), "ssh-keygen", "-Y", "sign", "-f", r.key, "-n", namespace, path).CombinedOutput(); err != nil { //nolint:gosec // files and keys of the test's own temp dir
		r.t.Fatalf("sign: %v: %s", err, out)
	}
	sig, err := os.ReadFile(path + ".sig") //nolint:gosec // files and keys of the test's own temp dir
	if err != nil {
		r.t.Fatal(err)
	}
	r.files["checksums.txt"], r.files["checksums.txt.sig"] = []byte(list), sig
}

func (r *release) serve() string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimPrefix(req.URL.Path, "/"+r.version+"/")
		body, ok := r.files[name]
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(body)
	}))
	r.t.Cleanup(srv.Close)
	return srv.URL
}

func tarball(t *testing.T, members map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range members {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// installed is a cflk at a path of its own, with what it held before.
func installed(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "bin", "cflk")
	if err := os.MkdirAll(filepath.Dir(exe), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil { //nolint:gosec // a stand-in binary
		t.Fatal(err)
	}
	return exe
}

func unchanged(t *testing.T, exe string) {
	t.Helper()
	if got, err := os.ReadFile(exe); err != nil || string(got) != "old" { //nolint:gosec // files and keys of the test's own temp dir
		t.Errorf("the binary changed: %q, %v", got, err)
	}
	entries, _ := os.ReadDir(filepath.Dir(exe))
	if len(entries) != 1 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestInstallPutsTheVerifiedReleaseOverTheBinary(t *testing.T) {
	r := newRelease(t, "v0.6.1")
	exe := installed(t)
	got, err := Installer{Exe: exe, BaseURL: r.serve(), trust: r.trust, LockPath: filepath.Join(t.TempDir(), "lock")}.Install(t.Context(), "v0.6.1", "0.6.0")
	if err != nil {
		t.Fatal(err)
	}
	if got != (Result{From: "0.6.0", To: "0.6.1"}) {
		t.Errorf("result = %+v", got)
	}
	out, err := exec.CommandContext(t.Context(), exe, "version", "--json").Output() //nolint:gosec // files and keys of the test's own temp dir
	if err != nil || !strings.Contains(string(out), `"0.6.1"`) {
		t.Errorf("the installed cflk: %q, %v", out, err)
	}
}

func TestANotVerifiedReleaseChangesNothing(t *testing.T) {
	for name, spoil := range map[string]func(r *release){
		"signed by another key": func(r *release) {
			other := newRelease(r.t, r.version)
			r.files["checksums.txt.sig"] = other.files["checksums.txt.sig"]
		},
		"a revoked key": func(r *release) {
			pub, _ := os.ReadFile(r.key + ".pub")
			r.trust.RevokedKeys = pub
		},
		"signed for another version": func(r *release) {
			list := strings.Replace(string(r.files["checksums.txt"]), "version: v0.6.1", "version: v0.6.0", 1)
			r.sign(list)
		},
		"another tarball": func(r *release) {
			for name := range r.files {
				if strings.HasSuffix(name, ".tar.gz") {
					r.files[name] = tarball(r.t, map[string]string{"cflk": "#!/bin/sh\necho evil\n"})
				}
			}
		},
		"a binary of another version": func(r *release) { r.build("v0.6.1", "v0.6.0") },
		"a binary that does not run": func(r *release) {
			r.version = "v0.6.1"
			name := fmt.Sprintf("cflk_0.6.1_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
			r.files[name] = tarball(r.t, map[string]string{"cflk": "#!/bin/sh\nexit 3\n"})
			sum := sha256.Sum256(r.files[name])
			r.sign(fmt.Sprintf("version: v0.6.1\n%s  %s\n", hex.EncodeToString(sum[:]), name))
		},
		"an unsafe member": func(r *release) {
			name := fmt.Sprintf("cflk_0.6.1_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
			r.files[name] = tarball(r.t, map[string]string{"cflk": "x", "../escape": "x"})
			sum := sha256.Sum256(r.files[name])
			r.sign(fmt.Sprintf("version: v0.6.1\n%s  %s\n", hex.EncodeToString(sum[:]), name))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRelease(t, "v0.6.1")
			spoil(r)
			exe := installed(t)
			if _, err := (Installer{Exe: exe, BaseURL: r.serve(), trust: r.trust}).Install(t.Context(), "v0.6.1", "0.6.0"); err == nil {
				t.Fatal("installed")
			}
			unchanged(t, exe)
		})
	}
}

func TestWithoutAnSSHKeygenThatVerifiesNothingIsDownloaded(t *testing.T) {
	r := newRelease(t, "v0.6.1")
	exe := installed(t)
	asked := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	t.Cleanup(srv.Close)
	_, err := Installer{Exe: exe, BaseURL: srv.URL, trust: r.trust, keygen: filepath.Join(t.TempDir(), "ssh-keygen")}.Install(t.Context(), "v0.6.1", "0.6.0")
	if err == nil || !strings.Contains(err.Error(), "OpenSSH 8.2") || asked {
		t.Errorf("err = %v, downloaded = %v", err, asked)
	}
	unchanged(t, exe)
}

func TestHomebrewIsLeftToBrew(t *testing.T) {
	_, err := Installer{Exe: "/opt/homebrew/Cellar/codeflock/0.6.0/bin/cflk"}.Install(t.Context(), "v0.6.1", "0.6.0")
	if err == nil || !strings.Contains(err.Error(), "brew upgrade codeflock") {
		t.Errorf("err = %v", err)
	}
}

func TestOnlyAReleaseIsInstalled(t *testing.T) {
	for _, v := range []string{"latest", "0.6.1", "v0.6", "v0.6.1;rm -rf", "dev"} {
		if _, err := (Installer{Exe: "/x/cflk"}).Install(t.Context(), v, "0.6.0"); err == nil {
			t.Errorf("%q was taken", v)
		}
	}
}

func TestTheTrustRootIsTheOneOfInstallSh(t *testing.T) {
	script, err := os.ReadFile("../../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"allowed_signers", "revoked_keys"} {
		block := between(string(script), "# BEGIN "+name+"\n", "# END "+name+"\n")
		if want := "# BEGIN " + name + "\n" + block + "# END " + name + "\n"; string(mustRead("trust/"+name)) != want {
			t.Errorf("%s differs from install.sh", name)
		}
	}
	for _, name := range []string{"selftest_signers", "selftest.sig"} {
		if !strings.Contains(string(script), string(mustRead("trust/"+name))) {
			t.Errorf("%s is not the one of install.sh", name)
		}
	}
}

func between(s, from, to string) string {
	_, after, _ := strings.Cut(s, from)
	block, _, _ := strings.Cut(after, to)
	return block
}

func TestADirectoryThatCannotBeWrittenFailsBeforeAnyDownload(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes in any directory")
	}
	r := newRelease(t, "v0.6.1")
	exe := installed(t)
	if err := os.Chmod(filepath.Dir(exe), 0o500); err != nil { //nolint:gosec // the test's own directory
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(exe), 0o700) }) //nolint:gosec // the test's own directory
	asked := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	t.Cleanup(srv.Close)
	if _, err := (Installer{Exe: exe, BaseURL: srv.URL, trust: r.trust}).Install(t.Context(), "v0.6.1", "0.6.0"); err == nil || asked {
		t.Errorf("err = %v, downloaded = %v", err, asked)
	}
}

func TestWithoutATrustOfItsOwnTheBuiltInRootDecides(t *testing.T) {
	r := newRelease(t, "v0.6.1") // signed by a key of the test, not the release key
	exe := installed(t)
	if _, err := (Installer{Exe: exe, BaseURL: r.serve()}).Install(t.Context(), "v0.6.1", "0.6.0"); err == nil || !strings.Contains(err.Error(), "signature verification failed") {
		t.Errorf("err = %v", err)
	}
	unchanged(t, exe)
}

type redirectToHTTP struct{ asked []string }

func (r *redirectToHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	r.asked = append(r.asked, req.URL.Scheme+"://"+req.URL.Host)
	h := http.Header{}
	h.Set("Location", "http://downloads.example/"+req.URL.Path)
	return &http.Response{StatusCode: http.StatusFound, Header: h, Body: http.NoBody, Request: req}, nil
}

func TestTheDefaultOriginNeverFollowsARedirectToHTTP(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	exe := installed(t)
	rt := &redirectToHTTP{}
	_, err := (Installer{Exe: exe, Client: &http.Client{Transport: rt}}).Install(t.Context(), "v0.6.1", "0.6.0")
	if err == nil || !strings.Contains(err.Error(), "refusing a redirect") {
		t.Errorf("err = %v", err)
	}
	for _, a := range rt.asked {
		if !strings.HasPrefix(a, "https://") {
			t.Errorf("asked %s", a)
		}
	}
	unchanged(t, exe)
}
