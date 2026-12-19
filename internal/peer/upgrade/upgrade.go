// Package upgrade replaces the cflk of this peer with a signed release, the way
// install.sh does: it verifies the signed checksum list against the trust root
// built into the binary, then the tarball, then the new binary, and only then
// renames it over the running one.
package upgrade

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/support/flock"
)

// DefaultBaseURL is where releases are downloaded from.
const DefaultBaseURL = "https://github.com/Autarquico/codeflock/releases/download"

// The identity a release is signed with, as install.sh checks it.
const (
	namespace = "codefabric-release"
	principal = "release@codefabric"
)

//go:embed trust
var trustFS embed.FS

// Trust is what a signature is checked against: the allowed signers and the
// revoked keys, in the formats of ssh-keygen.
type Trust struct {
	AllowedSigners, RevokedKeys []byte
}

// BuiltIn is the trust root of this binary: the same as install.sh's.
func BuiltIn() Trust {
	return Trust{AllowedSigners: mustRead("trust/allowed_signers"), RevokedKeys: mustRead("trust/revoked_keys")}
}

func mustRead(name string) []byte {
	b, err := trustFS.ReadFile(name)
	if err != nil {
		panic(err) // embedded at build time
	}
	return b
}

// Installer installs a release over the binary at Exe.
type Installer struct {
	// Exe is the binary to replace, its links resolved.
	Exe string
	// BaseURL is where releases are, DefaultBaseURL when empty.
	BaseURL string
	// Client downloads; http.DefaultClient when nil.
	Client *http.Client
	// trust is what the signed list is checked against: BuiltIn when empty.
	// Only a test of this package sets another.
	trust Trust
	// keygen is ssh-keygen; "ssh-keygen" from the PATH when empty.
	keygen string
	// LockPath serializes two upgrades of this peer.
	LockPath string
	// OS and Arch are the platform, runtime's when empty.
	OS, Arch string
}

// Result is what an upgrade did.
type Result struct {
	From, To string
}

var (
	releasePattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)
	listedPattern  = regexp.MustCompile(`^[0-9a-f]{64}  cflk_[0-9A-Za-z.+-]+_(linux|darwin)_(amd64|arm64)\.tar\.gz$`)
)

// ValidRelease reports whether s names a release: vX.Y.Z with an optional pre-release.
func ValidRelease(s string) bool { return releasePattern.MatchString(s) }

// maxDownload bounds what a download may be: a tarball is a few megabytes.
const maxDownload = 256 << 20

// Install puts release over Exe. Nothing changes unless every check passed.
func (in Installer) Install(ctx context.Context, release, current string) (Result, error) {
	if !ValidRelease(release) {
		return Result{}, invalid("%q is not a release (vX.Y.Z)", release)
	}
	if strings.Contains(in.Exe, "/Cellar/") {
		return Result{}, domain.NewError(domain.CodeInvalidRequest,
			fmt.Sprintf("cflk here comes from Homebrew (%s): update it with `brew upgrade codeflock`", in.Exe), nil)
	}
	dir := filepath.Dir(in.Exe)
	if err := writable(dir); err != nil {
		return Result{}, failed("cannot write to %s, where cflk is: %v", dir, err)
	}
	if in.LockPath != "" {
		unlock, err := flock.Lock(in.LockPath)
		if err != nil {
			return Result{}, err
		}
		defer unlock()
	}
	work, err := os.MkdirTemp("", "cflk-upgrade-")
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = os.RemoveAll(work) }()

	v := verifier{keygen: cmp.Or(in.keygen, "ssh-keygen"), work: work}
	if err := v.selfTest(ctx); err != nil {
		return Result{}, err
	}
	base := strings.TrimSuffix(cmp.Or(in.BaseURL, DefaultBaseURL), "/") + "/" + release + "/"
	list, err := in.fetch(ctx, base+"checksums.txt")
	if err != nil {
		return Result{}, err
	}
	sig, err := in.fetch(ctx, base+"checksums.txt.sig")
	if err != nil {
		return Result{}, err
	}
	trust := in.trust
	if len(trust.AllowedSigners) == 0 {
		trust = BuiltIn()
	}
	if err := v.verify(ctx, trust, list, sig); err != nil {
		return Result{}, err
	}
	name := fmt.Sprintf("cflk_%s_%s_%s.tar.gz", strings.TrimPrefix(release, "v"), cmp.Or(in.OS, runtime.GOOS), cmp.Or(in.Arch, runtime.GOARCH))
	want, err := listed(list, release, name)
	if err != nil {
		return Result{}, err
	}
	tarball, err := in.fetch(ctx, base+name)
	if err != nil {
		return Result{}, err
	}
	if sum := sha256.Sum256(tarball); hex.EncodeToString(sum[:]) != want {
		return Result{}, failed("checksum mismatch for %s", name)
	}
	binary, err := extract(tarball, name)
	if err != nil {
		return Result{}, err
	}
	if err := replace(ctx, in.Exe, binary, release); err != nil {
		return Result{}, err
	}
	return Result{From: current, To: strings.TrimPrefix(release, "v")}, nil
}

func (in Installer) fetch(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	client := in.Client
	if client == nil {
		client = &http.Client{}
	}
	if in.BaseURL == "" {
		// As install.sh's --proto '=https': the default origin never falls back to http.
		c := *client
		c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return fmt.Errorf("refusing a redirect to %s", req.URL.Scheme)
			}
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			return nil
		}
		client = &c
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, failed("download failed: %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, failed("download failed: %s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDownload+1))
	if err != nil {
		return nil, failed("download failed: %s: %v", url, err)
	}
	if len(body) > maxDownload {
		return nil, failed("download failed: %s is longer than %d bytes", url, maxDownload)
	}
	return body, nil
}

// listed is the sha256 of name in the signed list of release, which must say
// that release on its first line and list only cflk tarballs, name once.
func listed(list []byte, release, name string) (string, error) {
	lines := strings.Split(strings.TrimSuffix(string(list), "\n"), "\n")
	if lines[0] != "version: "+release {
		return "", failed("checksums.txt is signed for %q, not %s", strings.TrimPrefix(lines[0], "version: "), release)
	}
	sum, found := "", 0
	for _, line := range lines[1:] {
		if !listedPattern.MatchString(line) {
			return "", failed("checksums.txt contains a malformed line")
		}
		if hash, file, _ := strings.Cut(line, "  "); file == name {
			sum, found = hash, found+1
		}
	}
	if found != 1 {
		return "", failed("%s is not listed exactly once in the signed checksums", name)
	}
	return sum, nil
}

// extract is the regular file cflk of the tarball, its only member by that name;
// a member with an absolute path or a "..", or a cflk that is a link, refuses it.
func extract(tarball []byte, name string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(tarball))
	if err != nil {
		return nil, failed("%s is not readable: %v", name, err)
	}
	tr := tar.NewReader(gz)
	var binary []byte
	count := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, failed("%s is not readable: %v", name, err)
		}
		clean := filepath.ToSlash(h.Name)
		if strings.HasPrefix(clean, "/") || slices.Contains(strings.Split(clean, "/"), "..") {
			return nil, failed("%s has an unsafe member path", name)
		}
		if clean != "cflk" {
			continue
		}
		count++
		if h.Typeflag != tar.TypeReg {
			return nil, failed("cflk in %s is not a regular file", name)
		}
		if binary, err = io.ReadAll(io.LimitReader(tr, maxDownload)); err != nil {
			return nil, failed("could not extract cflk from %s: %v", name, err)
		}
	}
	if count != 1 {
		return nil, failed("%s does not contain exactly one cflk", name)
	}
	return binary, nil
}

// replace writes binary next to exe, checks that it runs and is release, and
// renames it over exe: a process that runs exe keeps the old file, and the next
// one to start gets the new.
func replace(ctx context.Context, exe string, binary []byte, release string) error {
	tmp, err := os.CreateTemp(filepath.Dir(exe), "."+filepath.Base(exe)+".")
	if err != nil {
		return failed("cannot write next to %s: %v", exe, err)
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(binary); err != nil {
		_ = tmp.Close()
		return failed("cannot write next to %s: %v", exe, err)
	}
	if err := tmp.Close(); err != nil {
		return failed("cannot write next to %s: %v", exe, err)
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil { //nolint:gosec // a binary is executable
		return err
	}
	if runtime.GOOS == "darwin" {
		signAdHoc(ctx, tmp.Name())
	}
	out, err := exec.CommandContext(ctx, tmp.Name(), "version", "--json").Output() //nolint:gosec // the candidate, verified above
	if err != nil {
		return failed("the new cflk does not run; nothing was installed")
	}
	var info struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(out, &info) != nil || strings.TrimPrefix(info.Version, "v") != strings.TrimPrefix(release, "v") {
		return failed("the new cflk does not report %s; nothing was installed", release)
	}
	if err := os.Rename(tmp.Name(), exe); err != nil {
		return failed("cannot install over %s: %v", exe, err)
	}
	keep = true
	return nil
}

// codesign is macOS's, part of the system.
const codesign = "/usr/bin/codesign"

// signAdHoc signs an unsigned binary for this Mac only, as Go's linker does
// for arm64 and not for amd64: the macOS firewall keeps no working rule for an
// unsigned one. Best effort: an unsigned cflk still runs.
func signAdHoc(ctx context.Context, path string) {
	if exec.CommandContext(ctx, codesign, "--verify", path).Run() == nil { //nolint:gosec // a constant tool, our file
		return
	}
	_ = exec.CommandContext(ctx, codesign, "--force", "--sign", "-", path).Run() //nolint:gosec // a constant tool, our file
}

func writable(dir string) error {
	f, err := os.CreateTemp(dir, ".cflk-write-check-")
	if err != nil {
		return err
	}
	_ = f.Close()
	return os.Remove(f.Name())
}

// verifier checks signatures with ssh-keygen.
type verifier struct{ keygen, work string }

// selfTest checks that ssh-keygen can verify a signature at all, with the
// self-test signature built into the binary, as install.sh does.
func (v verifier) selfTest(ctx context.Context) error {
	files := map[string][]byte{"selftest_signers": mustRead("trust/selftest_signers"), "selftest.sig": mustRead("trust/selftest.sig")}
	if err := v.run(ctx, files, mustRead("trust/selftest.msg"), "-Y", "verify", "-f", "selftest_signers", "-I", "selftest@codefabric", "-n", namespace, "-s", "selftest.sig"); err != nil {
		return domain.NewError(domain.CodeInvalidRequest,
			"ssh-keygen cannot verify OpenSSH signatures here (OpenSSH 8.2 or newer is required): nothing was installed", nil)
	}
	return nil
}

func (v verifier) verify(ctx context.Context, t Trust, list, sig []byte) error {
	files := map[string][]byte{"allowed_signers": t.AllowedSigners, "revoked_keys": t.RevokedKeys, "checksums.txt.sig": sig}
	err := v.run(ctx, files, list, "-Y", "verify", "-f", "allowed_signers", "-r", "revoked_keys", "-I", principal, "-n", namespace, "-s", "checksums.txt.sig")
	if err != nil {
		return failed("signature verification failed: checksums.txt")
	}
	return nil
}

// run writes files into a directory of its own and runs ssh-keygen there with
// message on stdin.
func (v verifier) run(ctx context.Context, files map[string][]byte, message []byte, args ...string) error {
	dir, err := os.MkdirTemp(v.work, "verify-")
	if err != nil {
		return err
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			return err
		}
	}
	cmd := exec.CommandContext(ctx, v.keygen, args...) //nolint:gosec // ssh-keygen with fixed arguments
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(message)
	return cmd.Run()
}

func invalid(format string, args ...any) error {
	return domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf(format, args...), nil)
}

func failed(format string, args ...any) error {
	return domain.NewError(domain.CodeInternal, fmt.Sprintf(format, args...), nil)
}
