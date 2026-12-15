package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/Autarquico/codeflock/internal/config"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/notify"
	"github.com/Autarquico/codeflock/internal/peer/runner"
	"github.com/Autarquico/codeflock/internal/support/redact"
	"github.com/Autarquico/codeflock/internal/worker/execwrap"
)

// endKey is the event of the notice of how a launch ended, done or failed, as
// the Job says; it claims the notice of the exit of the launch, and finishKey
// the one of the `pull --finish` that ended it.
const (
	endKey    = "exit"
	finishKey = "finish"
)

// noticeConfig is the [notify] table of this peer.
func noticeConfig() (notify.Config, error) {
	path, err := discovery.DefaultConfigPath()
	if err != nil {
		return notify.Config{}, err
	}
	return notify.ReadConfig(path)
}

// spawnNotice tells the person, from a process of its own, about the launch in
// launchDir: event is notify.Waiting or endKey (done or failed, which the
// notice decides from the Job), key the claim that makes it one notice. It
// returns at once, whatever the channels do; without [notify] it does nothing.
func spawnNotice(launchDir, event, key string) {
	c, err := noticeConfig()
	if err != nil || !c.Configured() {
		return
	}
	if event == notify.Waiting && !c.Wants(notify.Waiting) {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	cmd := exec.Command(exe, "internal", "notice", launchDir, event, key) //nolint:gosec,noctx // cflk itself; it must outlive this process
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() == nil {
		_ = cmd.Process.Release()
	}
}

// hookWaiting is `cflk internal hook waiting LAUNCHDIR`, Claude's Stop hook: it
// writes the marker and, when it is the hook that wrote it, starts a turn and
// tells it.
func hookWaiting(event, launchDir string) error {
	if event != notify.Waiting {
		return fmt.Errorf("unknown hook %q", event)
	}
	created, err := runner.MarkWaiting(filepath.Join(launchDir, job.WaitingFile))
	if err != nil || !created {
		return err
	}
	spawnNotice(launchDir, notify.Waiting, strconv.FormatInt(time.Now().UnixNano(), 36))
	return nil
}

// codexNotify is `cflk internal notify`, the program Codex runs at the end of a turn.
func codexNotify(marker, sessionFile, payload string) error {
	turn, err := runner.NotifyTurn(marker, sessionFile, payload)
	if err != nil || turn == "" {
		return err
	}
	spawnNotice(filepath.Dir(marker), notify.Waiting, turn)
	return nil
}

// runWrapper is `cflk internal wrapper`: execwrap on the launch, then the
// notice of how it ended.
func runWrapper(dir string) error {
	useToolDirs()
	err := runner.RunWrapper(dir)
	spawnNotice(dir, endKey, endKey)
	return err
}

// launchOf reads where a launch directory is: <root>/jobs/<id>/launches/<launch>.
func launchOf(launchDir string) (root, id string, ok bool) {
	launches := filepath.Dir(launchDir)
	jobDir := filepath.Dir(launches)
	if filepath.Base(launches) != "launches" || filepath.Base(filepath.Dir(jobDir)) != "jobs" {
		return "", "", false
	}
	return filepath.Dir(filepath.Dir(jobDir)), filepath.Base(jobDir), job.ValidID(filepath.Base(jobDir))
}

// runNotice is `cflk internal notice LAUNCHDIR EVENT KEY`: the detached process
// that claims the notice and sends it. A failure goes to events.jsonl of the launch.
func runNotice(launchDir, event, key string) error {
	root, id, ok := launchOf(launchDir)
	if !ok {
		return fmt.Errorf("%s is not the directory of a launch", launchDir)
	}
	c, err := noticeConfig()
	if err != nil || !c.Configured() {
		return err
	}
	claim := key
	if event == notify.Waiting {
		claim = "waiting-" + key
	}
	if claim != endKey && claim != finishKey && !strings.HasPrefix(claim, "waiting-") {
		return fmt.Errorf("unknown notice %q", key)
	}
	first, err := notify.Claim(launchDir, claim)
	if err != nil || !first {
		return err
	}
	l := newLocalJobs("", overrides{root: root})
	p, err := l.open()
	if err != nil {
		return err
	}
	j, err := p.store.Get(id)
	if err != nil {
		return err
	}
	n, ok := noticeOf(p, j, launchDir, event)
	if !ok || !c.Wants(n.Event) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*notify.Timeout+5*time.Second)
	defer cancel()
	if c.Preview && n.Event == notify.Waiting {
		n.Preview = preview(ctx, p, j.ID)
	}
	for _, r := range (notify.Sender{}).Each(ctx, c, n) {
		if r.Err != nil {
			recordFailure(launchDir, n, r)
		}
	}
	return nil
}

// noticeOf is what the person is told about j; not ok when there is nothing to
// tell: a Job stopped, moved or finished on purpose did not end on its own.
func noticeOf(p *peer, j job.Job, launchDir, event string) (notify.Notice, bool) {
	n := notify.Notice{Job: j.ID, Peer: p.name, Repo: j.Repo, Branch: j.Branch, Harness: j.Harness}
	if event == notify.Waiting {
		n.Event, n.State = notify.Waiting, string(job.Waiting)
		return n, true
	}
	if j.State == job.Done {
		n.Event, n.State = notify.Done, string(job.Done)
		return n, true
	}
	if j.StoppingFrom != "" {
		return n, false
	}
	switch j.State {
	case job.Running, job.Waiting, job.Lost, job.Failed:
	default:
		return n, false
	}
	var exit execwrap.Exit
	if ok, err := execwrap.Read(launchDir, execwrap.ExitFile, &exit); err != nil || !ok || exit.ExitCode == nil {
		return n, false
	}
	if *exit.ExitCode == 0 {
		n.Event, n.State = notify.Done, string(job.Done)
		return n, true
	}
	n.Event, n.State, n.Exit = notify.Failed, string(job.Failed), exit.ExitCode
	return n, true
}

// credentialVars are the variables of the logins of the harnesses that a Job
// keeps in its environment: their values never leave in a preview.
var credentialVars = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY", "CODEX_API_KEY"}

// preview is the last line of the Job's screen that is not empty, without the
// credentials of the Job; empty when it cannot be had.
func preview(ctx context.Context, p *peer, id string) string {
	screen, err := p.runner.Screen(ctx, id)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(screen), "\n \t"), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	var secrets []string
	for _, name := range credentialVars {
		if v := os.Getenv(name); v != "" {
			secrets = append(secrets, v)
		}
	}
	return redact.Secrets(last, secrets...)
}

// recordFailure adds a failed channel to events.jsonl of the launch; never the preview.
func recordFailure(launchDir string, n notify.Notice, r notify.Result) {
	line, err := json.Marshal(map[string]string{
		"at": time.Now().UTC().Format(time.RFC3339), "type": "notify_failed", "event": n.Event, "channel": r.Channel, "error": redact.Text(r.Err.Error()),
	})
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(launchDir, "events.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // a file of the launch
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
}

// endedOnFinish tells that a `pull --finish` made the Job done.
func endedOnFinish(p *peer, j job.Job) {
	if j.Launch != nil {
		spawnNotice(p.store.LaunchDir(j.ID, j.Launch.ID), endKey, finishKey)
	}
}

// newNotifyCommand is `cflk notify test`.
func newNotifyCommand() *cobra.Command {
	test := &cobra.Command{
		Use: "test", Short: "send a test notice on every channel of [notify]", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := noticeConfig()
			if err != nil {
				return err
			}
			if !c.Configured() {
				return fmt.Errorf("no channel: add ntfy or hook to [notify] in ~/.config/cflk/config.toml")
			}
			hostname, _ := os.Hostname()
			n := notify.Notice{
				Event: notify.Waiting, Job: "job-test000000", Peer: config.MachineName(hostname, "this machine"),
				Repo: "example/test", Branch: "cflk/test", Harness: "test", State: string(job.Waiting),
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			failed := false
			for _, r := range (notify.Sender{}).Each(cmd.Context(), c, n) {
				what := "ok"
				if r.Err != nil {
					what, failed = "failed: "+r.Err.Error(), true
				}
				fmt.Fprintf(w, "%s\t%s\n", r.Channel, what)
			}
			if err := w.Flush(); err != nil {
				return err
			}
			if failed {
				return fmt.Errorf("a channel failed")
			}
			return nil
		},
	}
	cmd := &cobra.Command{Use: "notify", Short: "notices when a Job waits or ends"}
	cmd.AddCommand(test)
	return cmd
}
