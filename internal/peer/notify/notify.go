// Package notify tells a person that a Job waits for them or has ended: by a
// POST to ntfy, by running a program of theirs with the notice in its stdin, or
// both. It never holds the Job: every channel is bounded in time, fails on its
// own, and a failure is only recorded.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// The events a notice is about.
const (
	Waiting = "waiting"
	Done    = "done"
	Failed  = "failed"
)

// Config is the [notify] table of ~/.config/cflk/config.toml.
type Config struct {
	// Ntfy is the URL of the topic a notice is POSTed to.
	Ntfy string `toml:"ntfy"`
	// Hook is a program and its arguments; it gets the notice as JSON in stdin.
	Hook []string `toml:"hook"`
	// On are the events that notify; all of them when empty.
	On []string `toml:"on"`
	// Preview adds the last line of the Job's screen to the notice.
	Preview bool `toml:"preview"`
}

// ReadConfig reads the [notify] table of the config file at path; a file or a
// table that is not there is a Config that notifies nothing.
func ReadConfig(path string) (Config, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the user's own config file
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, err
	}
	var file struct {
		Notify Config `toml:"notify"`
	}
	if err := toml.Unmarshal(raw, &file); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return file.Notify, file.Notify.validate()
}

func (c Config) validate() error {
	if c.Ntfy != "" && !strings.HasPrefix(c.Ntfy, "https://") && !strings.HasPrefix(c.Ntfy, "http://") {
		return fmt.Errorf("[notify] ntfy must be an http(s) URL, not %q", c.Ntfy)
	}
	if len(c.Hook) > 0 && !filepath.IsAbs(c.Hook[0]) {
		return fmt.Errorf("[notify] hook must start with an absolute path, not %q", c.Hook[0])
	}
	for _, e := range c.On {
		if e != Waiting && e != Done && e != Failed {
			return fmt.Errorf("[notify] on: %q is not waiting, done or failed", e)
		}
	}
	return nil
}

// Configured says whether any channel is set.
func (c Config) Configured() bool { return c.Ntfy != "" || len(c.Hook) > 0 }

// Wants says whether event notifies.
func (c Config) Wants(event string) bool {
	return c.Configured() && (len(c.On) == 0 || slices.Contains(c.On, event))
}

// Notice is what a person is told.
type Notice struct {
	Event   string `json:"event"`
	Job     string `json:"job"`
	Peer    string `json:"peer"`
	Repo    string `json:"repo"`
	Branch  string `json:"branch"`
	Harness string `json:"harness"`
	State   string `json:"state"`
	// Exit is the exit code of an agent that failed.
	Exit *int `json:"exit,omitempty"`
	// Preview is the last line of the screen, with preview on.
	Preview string `json:"preview,omitempty"`
}

func (n Notice) title() string {
	switch n.Event {
	case Waiting:
		return fmt.Sprintf("%s waits on %s", n.Job, n.Peer)
	case Failed:
		if n.Exit != nil {
			return fmt.Sprintf("%s failed on %s (exit %d)", n.Job, n.Peer, *n.Exit)
		}
		return fmt.Sprintf("%s failed on %s", n.Job, n.Peer)
	default:
		return fmt.Sprintf("%s is done on %s", n.Job, n.Peer)
	}
}

func (n Notice) body() string {
	b := fmt.Sprintf("%s · %s · %s", n.Repo, n.Branch, n.Harness)
	if n.Preview != "" {
		b += "\n" + n.Preview
	}
	return b
}

// Timeout bounds each channel.
const Timeout = 10 * time.Second

// Sender sends notices.
type Sender struct {
	Client *http.Client
	// Timeout bounds each channel; Timeout when zero.
	Timeout time.Duration
}

// Result is how one channel went.
type Result struct {
	Channel string `json:"channel"`
	Err     error  `json:"-"`
}

// Each tells n on every channel of c at once, each on its own, and says how
// each went, ntfy first.
func (s Sender) Each(ctx context.Context, c Config, n Notice) []Result {
	var out []Result
	if c.Ntfy != "" {
		out = append(out, Result{Channel: "ntfy"})
	}
	if len(c.Hook) > 0 {
		out = append(out, Result{Channel: "hook"})
	}
	var wg sync.WaitGroup
	for i := range out {
		wg.Go(func() {
			if out[i].Channel == "ntfy" {
				out[i].Err = s.ntfy(ctx, c.Ntfy, n)
			} else {
				out[i].Err = s.hook(ctx, c.Hook, n)
			}
		})
	}
	wg.Wait()
	return out
}

// Send is Each, with the failures as one error.
func (s Sender) Send(ctx context.Context, c Config, n Notice) error {
	var errs []error
	for _, r := range s.Each(ctx, c, n) {
		if r.Err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.Channel, r.Err))
		}
	}
	return errors.Join(errs...)
}

func (s Sender) timeout() time.Duration {
	if s.Timeout > 0 {
		return s.Timeout
	}
	return Timeout
}

func (s Sender) ntfy(ctx context.Context, url string, n Notice) error {
	ctx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(n.body()))
	if err != nil {
		return err
	}
	req.Header.Set("Title", n.title())
	req.Header.Set("Tags", n.Event)
	client := s.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s", resp.Status)
	}
	return nil
}

// hookEnv is all a hook gets of the environment: never the credentials of the Job.
func hookEnv() []string {
	var env []string
	for _, name := range []string{"PATH", "HOME", "LANG"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

func (s Sender) hook(ctx context.Context, argv []string, n Notice) error {
	payload, err := json.Marshal(n)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // the person's own program, from their config
	cmd.Env = hookEnv()
	cmd.Stdin = bytes.NewReader(payload)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("took longer than %s", s.timeout())
		}
		return err
	}
	return nil
}

// Claim reports whether this is the first claim of key in dir: one notice per
// key, whoever asks first, however many ask at once.
func Claim(dir, key string) (bool, error) {
	claims := filepath.Join(dir, "notified")
	if err := os.MkdirAll(claims, 0o700); err != nil {
		return false, err
	}
	f, err := os.OpenFile(filepath.Join(claims, key), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // a file of the launch
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, f.Close()
}
