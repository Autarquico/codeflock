package mcp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/support/atomicfile"
)

// DefaultAddr is the address the help of `cflk mcp serve --http` suggests.
const DefaultAddr = "127.0.0.1:7391"

// TokenEnv is the variable a client reads the token from: never the token in a
// command line or in a configuration file.
const TokenEnv = "CFLK_MCP_TOKEN" //nolint:gosec // the name of a variable, not a credential

// Token is the bearer token of the HTTP server, in a file of its own.
type Token struct{ Path string }

// Ensure creates the token if there is none, and checks the file that there is.
func (t Token) Ensure() error {
	_, err := t.Read()
	if errors.Is(err, fs.ErrNotExist) {
		return t.Rotate()
	}
	return err
}

// Rotate writes a new token, atomically: a server reads it on every request,
// so the old one stops working at once.
func (t Token) Rotate() error {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(t.Path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(t.Path, []byte(hex.EncodeToString(raw)+"\n"), 0o600)
}

// Read is the token. A file of another user, or one others may read or
// write, is refused: it would not be a secret.
func (t Token) Read() (string, error) {
	f, err := os.Open(t.Path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if info.Mode().Perm()&0o077 != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s must be a file only its owner can read (chmod 600)", t.Path)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return "", fmt.Errorf("%s is not yours", t.Path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, 1024))
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(raw))
	if len(token) < 32 {
		return "", fmt.Errorf("%s holds no token: rotate it with `cflk mcp token --rotate`", t.Path)
	}
	return token, nil
}

// tailnet are the addresses of Tailscale.
var tailnet = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}

// CheckAddr refuses an address that is neither of loopback nor of the tailnet,
// unless anyAddress: a token is all that stands between it and whoever reaches it.
func CheckAddr(addr net.Addr, anyAddress bool) error {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return fmt.Errorf("%s is not a TCP address", addr)
	}
	ip, _ := netip.AddrFromSlice(tcp.IP)
	ip = ip.Unmap()
	if anyAddress || ip.IsLoopback() {
		return nil
	}
	for _, p := range tailnet {
		if p.Contains(ip) {
			return nil
		}
	}
	return domain.NewError(domain.CodeInvalidRequest,
		fmt.Sprintf("%s is reachable from outside loopback and the tailnet, where only the token protects it: listen on 127.0.0.1 or the address of this peer in the tailnet, or pass --any-address", ip), nil)
}

// Handler serves s over Streamable HTTP to requests that bear the token. A
// request with an Origin (a browser) is refused before anything else.
func Handler(s *sdk.Server, token Token) http.Handler {
	mcp := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, nil)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" {
			http.Error(w, "requests from a browser are not served", http.StatusForbidden)
			return
		}
		if !bears(r, token) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mcp.ServeHTTP(w, r)
	})
}

func bears(r *http.Request, token Token) bool {
	want, err := token.Read()
	if err != nil {
		return false
	}
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// ServeHTTP listens on addr and serves h until ctx is done.
func ServeHTTP(ctx context.Context, addr string, anyAddress bool, h http.Handler, listening func(net.Addr)) error {
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	if err := CheckAddr(l.Addr(), anyAddress); err != nil {
		_ = l.Close()
		return err
	}
	if listening != nil {
		listening(l.Addr())
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	err = srv.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		<-stopped
		return nil
	}
	return err
}

var codePattern = regexp.MustCompile(`^CF_[A-Z_]{1,40}$`)

// logCall is the line of a call of a remote server: the tool, its code and how
// long it took; never its arguments or the text of its error.
func logCall(w io.Writer, tool string, start time.Time, result **sdk.CallToolResult) {
	code := "ok"
	if r := *result; r != nil && r.IsError {
		code = "error"
		if m, ok := r.StructuredContent.(map[string]any); ok {
			if c, ok := m["code"].(string); ok && codePattern.MatchString(c) {
				code = c // a code, which may come from a peer: only if it is one
			}
		}
	}
	fmt.Fprintf(w, "cflk mcp: %s %s %s\n", tool, code, time.Since(start).Round(time.Millisecond))
}
