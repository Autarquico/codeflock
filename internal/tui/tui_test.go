package tui

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Autarquico/codeflock/internal/cli"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// fakeJobs is the fleet of a test: it answers from memory and records orders.
type fakeJobs struct {
	mu      sync.Mutex
	list    cli.JobList
	listErr error
	screens map[string]string
	calls   []string
	failOn  string

	peers    []cli.PeerView
	peersErr error
	usage    map[string]cli.JobUsage
	usageErr error
	answerAt map[string]int // the gen ShowUsage answers for a Job, when it is not the listed one
}

func (f *fakeJobs) record(call string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	if f.failOn == call {
		return errors.New("peer said no")
	}
	return nil
}

func (f *fakeJobs) List(context.Context, string) (cli.JobList, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "list")
	f.mu.Unlock()
	return f.list, f.listErr
}

func (f *fakeJobs) Screen(_ context.Context, id string) (string, error) {
	return f.screens[id], f.record("screen " + id)
}

func (f *fakeJobs) Peers(context.Context) ([]cli.PeerView, error) { return f.peers, f.peersErr }
func (f *fakeJobs) ShowUsage(_ context.Context, id string) (cli.JobWithUsage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "usage "+id)
	if f.usageErr != nil {
		return cli.JobWithUsage{}, f.usageErr
	}
	var view cli.JobView
	for _, j := range f.list.Jobs {
		if j.ID == id {
			view = j
		}
	}
	if gen, ok := f.answerAt[id]; ok {
		view.Gen = gen
	}
	return cli.JobWithUsage{JobView: view, Usage: f.usage[id]}, nil
}

func (f *fakeJobs) Send(_ context.Context, id, text string) (cli.JobView, error) {
	return cli.JobView{}, f.record("send " + id + " " + text)
}

func (f *fakeJobs) Stop(_ context.Context, id string) (cli.JobView, error) {
	return cli.JobView{}, f.record("stop " + id)
}

func (f *fakeJobs) Resume(_ context.Context, id string) (cli.JobView, error) {
	return cli.JobView{}, f.record("resume " + id)
}

func (f *fakeJobs) Attach(_ context.Context, id string, readOnly bool) error {
	if readOnly {
		return errors.New("attach must not be read-only from the TUI")
	}
	return f.record("attach " + id)
}

func fleet() *fakeJobs {
	return &fakeJobs{
		list: cli.JobList{
			Jobs: []cli.JobView{
				{ID: "j-01", Peer: "mac", Repo: "codeflock", Branch: "cflk/j-01", Harness: "claude", State: "waiting", Gen: 1},
				{ID: "j-02", Peer: "mac", Repo: "codeflock", Branch: "cflk/j-02", Harness: "codex", State: "running", Gen: 1},
				{ID: "j-03", Peer: "pi", Repo: "site", Branch: "cflk/j-03", Harness: "claude", State: "stopped", Gen: 2, Problem: "peer slow"},
			},
			Unreachable: []cli.UnreachablePeer{{Peer: "nas", Problem: "ssh: timeout"}},
		},
		screens: map[string]string{
			"j-01": "Do you want to run the tests?\n❯ 1. Yes\n  2. No\n",
			"j-02": "working…\n",
		},
		peers: []cli.PeerView{
			{Name: "mac", Reachable: true, Quota: macQuota()},
			{Name: "pi", Reachable: true, Quota: &cli.Quota{Harnesses: []cli.HarnessQuota{{Harness: "claude", Status: cli.QuotaUnsupported}}}},
		},
		usage: map[string]cli.JobUsage{
			"j-01": {Status: cli.UsageOK, Models: []cli.ModelUsage{{Model: "claude-sonnet", Tokens: cli.Tokens{Input: i64(1200), Output: i64(340)}}}},
			"j-02": {Status: cli.UsageNotObservable, Reason: "no session yet"},
		},
	}
}

// clock is the instant every test of the quota reads the clock at.
var clock = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func i64(n int64) *int64 { return &n }

// macQuota is Codex 85 % full in its 5 h window and 12 % in its 7 d one, and
// Claude 36 % in its 7 d one, observed a minute ago.
func macQuota() *cli.Quota {
	codex := harnessAt("codex", time.Minute, windowAt(12, week, time.Hour), windowAt(85.4, fiveHours, time.Hour))
	claude := harnessAt("claude", time.Minute, windowAt(36, week, time.Hour))
	return &cli.Quota{Harnesses: []cli.HarnessQuota{claude, codex}}
}

const (
	fiveHours = 300
	week      = 7 * 24 * 60
)

func windowAt(used float64, minutes int, resetsIn time.Duration) cli.QuotaWindow {
	return cli.QuotaWindow{UsedPercent: used, WindowMinutes: minutes, ResetsAt: clock.Add(resetsIn).Format(time.RFC3339)}
}

func harnessAt(harness string, observed time.Duration, windows ...cli.QuotaWindow) cli.HarnessQuota {
	return cli.HarnessQuota{
		Harness: harness, Status: cli.QuotaOK,
		ObservedAt: clock.Add(-observed).Format(time.RFC3339), Windows: windows,
	}
}

// drive runs a command and feeds what it produces back to the model, as the
// program would, until nothing is left (ticks are not followed).
func drive(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			drive(m, c)
		}
		return
	}
	_, next := m.Update(msg)
	drive(m, next)
}

func opened(t *testing.T, f *fakeJobs, w, h int) *Model {
	t.Helper()
	m := New(context.Background(), f, Options{Now: func() time.Time { return clock }})
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	drive(m, m.fetchList())
	drive(m, m.fetchQuota())
	return m
}

func press(m *Model, keys ...string) {
	for _, k := range keys {
		var msg tea.KeyPressMsg
		switch k {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "backspace":
			msg = tea.KeyPressMsg{Code: tea.KeyBackspace}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		default:
			msg = tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
		}
		_, cmd := m.Update(msg)
		drive(m, cmd)
	}
}

func screenOf(m *Model) string { return ansi.Strip(m.View().Content) }

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path) //nolint:gosec // a fixed golden under testdata
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if string(want) != got {
		t.Errorf("%s differs:\n--- want\n%s\n--- got\n%s", name, want, got)
	}
}

func TestFleet_ListsJobsWithWaitingAndUnreachablePeers(t *testing.T) {
	m := opened(t, fleet(), 80, 24)
	golden(t, "fleet-80x24", screenOf(m))
}

func TestFleet_ShowsTheScreenOfTheSelectedJob(t *testing.T) {
	m := opened(t, fleet(), 80, 24)
	drive(m, m.fetchScreen())
	got := screenOf(m)
	if !strings.Contains(got, "Do you want to run the tests?") {
		t.Fatalf("screen of j-01 missing:\n%s", got)
	}
	press(m, "j")
	got = screenOf(m)
	if !strings.Contains(got, "working…") || strings.Contains(got, "run the tests") {
		t.Fatalf("screen did not follow the selection:\n%s", got)
	}
}

func TestFleet_NarrowTerminalTruncatesAndShortOneScrolls(t *testing.T) {
	m := opened(t, fleet(), 40, 12)
	drive(m, m.fetchScreen())
	golden(t, "fleet-40x12", screenOf(m))
}

func TestFleet_Empty(t *testing.T) {
	m := opened(t, &fakeJobs{}, 80, 24)
	golden(t, "empty-80x24", screenOf(m))
}

func TestFleet_ListError(t *testing.T) {
	m := opened(t, &fakeJobs{listErr: errors.New("no peers file")}, 80, 24)
	if got := screenOf(m); !strings.Contains(got, "cannot list: no peers file") {
		t.Fatalf("error not shown:\n%s", got)
	}
}

func TestSend_TypesAndSendsToTheSelectedJob(t *testing.T) {
	f := fleet()
	m := opened(t, f, 80, 24)
	press(m, "s", "y", "e", "s", "x", "backspace")
	if got := screenOf(m); !strings.Contains(got, "send› yes") {
		t.Fatalf("input line missing:\n%s", got)
	}
	press(m, "enter")
	if !contains(f.calls, "send j-01 yes") {
		t.Fatalf("calls = %v", f.calls)
	}
	if got := screenOf(m); !strings.Contains(got, "send done") {
		t.Fatalf("no feedback:\n%s", got)
	}
}

func TestSend_ADraftIsNeverSentToAnotherJobWhenItsTargetLeavesTheList(t *testing.T) {
	f := fleet()
	m := opened(t, f, 80, 24)
	press(m, "s", "h", "i")
	f.list.Jobs = f.list.Jobs[1:] // j-01 drops out and j-02 is now under the cursor
	drive(m, m.fetchList())
	press(m, "enter")
	for _, c := range f.calls {
		if strings.HasPrefix(c, "send") {
			t.Fatalf("sent %q", c)
		}
	}
	if got := screenOf(m); !strings.Contains(got, "j-01 is not in the list") {
		t.Fatalf("no refusal shown:\n%s", got)
	}
}

func TestSend_EscCancelsAndEmptyTextSendsNothing(t *testing.T) {
	f := fleet()
	m := opened(t, f, 80, 24)
	press(m, "s", "h", "i", "esc", "s", "enter")
	for _, c := range f.calls {
		if strings.HasPrefix(c, "send") {
			t.Fatalf("sent %q", c)
		}
	}
}

func TestOrders_StopResumeAttachActOnTheSelectedJob(t *testing.T) {
	f := fleet()
	m := opened(t, f, 80, 24)
	press(m, "j", "x", "u")
	for _, want := range []string{"stop j-02", "resume j-02"} {
		if !contains(f.calls, want) {
			t.Errorf("missing %q in %v", want, f.calls)
		}
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if cmd == nil {
		t.Fatal("attach returned no command")
	}
}

func TestOrders_FailureIsShownNotFatal(t *testing.T) {
	f := fleet()
	f.failOn = "stop j-01"
	m := opened(t, f, 80, 24)
	press(m, "x")
	if got := screenOf(m); !strings.Contains(got, "stop failed: peer said no") {
		t.Fatalf("failure not shown:\n%s", got)
	}
}

func TestAttach_RunsTheUseCaseForTheSelectedJob(t *testing.T) {
	f := fleet()
	m := opened(t, f, 80, 24)
	if err := (attachCmd{func() error { return m.jobs.Attach(m.ctx, "j-01", false) }}).Run(); err != nil {
		t.Fatal(err)
	}
	if !contains(f.calls, "attach j-01") {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestRefresh_KeepsTheSelectionOnTheSameJobWhenTheListChanges(t *testing.T) {
	f := fleet()
	m := opened(t, f, 80, 24)
	press(m, "j")
	f.list.Jobs = append([]cli.JobView{{ID: "j-00", Peer: "mac", State: "running"}}, f.list.Jobs...)
	press(m, "r")
	if j, _ := m.selected(); j.ID != "j-02" {
		t.Fatalf("selection moved to %s", j.ID)
	}
}

func TestSanitizing_PeerTextCannotDriveTheTerminal(t *testing.T) {
	f := fleet()
	f.screens["j-01"] = "\x1b[2Jcleared\x1b]0;title\x07\n"
	f.list.Jobs[0].Repo = "re\x1b[31mpo"
	m := opened(t, f, 80, 24)
	drive(m, m.fetchScreen())
	if raw := m.View().Content; strings.Contains(raw, "\x1b[2J") || strings.Contains(raw, "\x1b]0") || strings.Contains(ansi.Strip(raw), "[31m") {
		t.Fatalf("escape sequence reached the view: %q", raw)
	}
}

func TestInterval_DefaultsWhenZero(t *testing.T) {
	if m := New(context.Background(), &fakeJobs{}, Options{}); m.interval != DefaultInterval {
		t.Fatalf("interval = %v", m.interval)
	}
}

func contains(calls []string, want string) bool {
	for _, c := range calls {
		if c == want {
			return true
		}
	}
	return false
}

// slowJobs blocks List until released, and counts the calls.
type slowJobs struct {
	*fakeJobs
	release chan cli.JobList
	started int
}

func (s *slowJobs) List(ctx context.Context, _ string) (cli.JobList, error) {
	s.mu.Lock()
	s.started++
	s.mu.Unlock()
	select {
	case l := <-s.release:
		return l, nil
	case <-ctx.Done():
		return cli.JobList{}, ctx.Err()
	}
}

func TestRefresh_OneListInFlightAndTheOrdersAfterItGetAFreshOne(t *testing.T) {
	s := &slowJobs{fakeJobs: fleet(), release: make(chan cli.JobList, 4)}
	m := New(context.Background(), s, Options{})
	first := m.fetchList()
	if m.fetchList() != nil {
		t.Fatal("a second list fetch started while one was in flight")
	}
	_, cmd := m.Update(tickMsg{})
	if cmd == nil {
		t.Fatal("the tick must schedule the next one")
	}
	s.release <- cli.JobList{}
	msg := first()
	if s.started != 1 {
		t.Fatalf("List called %d times", s.started)
	}
	_, next := m.Update(msg) // the fetch asked for meanwhile runs now
	s.release <- cli.JobList{}
	drive(m, next)
	if s.started != 2 {
		t.Fatalf("List called %d times, want the one asked for meanwhile", s.started)
	}
}

func TestRefresh_AStaleScreenDoesNotReplaceANewerOne(t *testing.T) {
	f := fleet()
	m := opened(t, f, 80, 24)
	j, _ := m.selected()
	old := m.fetchScreen()()
	f.screens[j.ID] = "newer"
	fresh := m.fetchScreen()()
	m.Update(fresh)
	m.Update(old)
	if m.screen != "newer" {
		t.Fatalf("screen = %q", m.screen)
	}
}

func TestFleet_AfterAListErrorNoOrderReachesTheHiddenJobs(t *testing.T) {
	f := fleet()
	m := opened(t, f, 80, 24)
	f.listErr = errors.New("peers gone")
	press(m, "r")
	if got := screenOf(m); !strings.Contains(got, "cannot list") || !strings.Contains(got, "j-01") {
		t.Fatalf("want the stale list under the error:\n%s", got)
	}
	n := len(f.calls)
	press(m, "x", "u", "s", "a")
	if len(f.calls) != n {
		t.Fatalf("orders reached Jobs: %v", f.calls[n:])
	}
}

func headerTexts(m *Model) string {
	var out []string
	for _, e := range m.headerQuota() {
		out = append(out, e.full)
	}
	return strings.Join(out, "|")
}

func headerOf(m *Model) string { return strings.SplitN(screenOf(m), "\n", 2)[0] }

// peerQuota is a peer with the given quotas.
func peerQuota(name string, hs ...cli.HarnessQuota) cli.PeerView {
	return cli.PeerView{Name: name, Reachable: true, Quota: &cli.Quota{Harnesses: hs}}
}

func codexAt(used float64, observed time.Duration, resetsIn time.Duration) cli.HarnessQuota {
	return harnessAt("codex", observed, windowAt(used, fiveHours, resetsIn))
}

func TestQuota_WithoutPanelTheHeaderShowsEveryHarnessAndOnlyFullOnesWarn(t *testing.T) {
	f := fleet()
	f.peers = []cli.PeerView{
		peerQuota("omarch01", codexAt(42, time.Minute, time.Hour)),
		peerQuota("mac", harnessAt("claude", time.Minute, windowAt(85, week, time.Hour))),
		peerQuota("pi", cli.HarnessQuota{Harness: "other", Status: cli.QuotaUnsupported}),
	}
	m := opened(t, f, 100, 15)
	header := headerOf(m)
	for _, want := range []string{"omarch01 codex 42%", "mac claude 85%"} {
		if !strings.Contains(header, want) {
			t.Errorf("header %q lacks %q", header, want)
		}
	}
	if strings.Contains(header, "pi") {
		t.Errorf("a peer without Claude or Codex is in the header: %q", header)
	}
	if got := headerTexts(m); !strings.Contains(got, m.theme.Warning.Render("mac claude 85%")) || strings.Contains(got, m.theme.Warning.Render("omarch01 codex 42%")) {
		t.Errorf("only the 85 %% is a warning: %q", got)
	}
}

func TestQuota_OldObservationIsFaintWithItsAgeAndAResetWindowShowsTheNext(t *testing.T) {
	f := fleet()
	reset := codexAt(95, time.Minute, -time.Minute) // its fullest window has reset
	reset.Windows = append(reset.Windows, windowAt(30, week, 24*time.Hour))
	f.peers = []cli.PeerView{peerQuota("old", codexAt(90, 3*time.Hour, time.Hour)), peerQuota("next", reset)}
	m := opened(t, f, 120, 15)
	header := headerOf(m)
	if !strings.Contains(header, "old codex 90% vieja hace 3 h") {
		t.Errorf("old observation not marked: %q", header)
	}
	if !strings.Contains(header, "next codex 30%") {
		t.Errorf("a reset window must give way to the next: %q", header)
	}
	if got := headerTexts(m); !strings.Contains(got, m.theme.Faint.Render("old codex 90% vieja hace 3 h")) {
		t.Errorf("an old observation is faint: %q", got)
	}
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	got := screenOf(m)
	for _, want := range []string{"7d ███░░░░░░░  30%", "5h reiniciada", "vieja hace 3 h"} {
		if !strings.Contains(got, want) {
			t.Errorf("panel lacks %q:\n%s", want, got)
		}
	}
	if raw := m.View().Content; strings.Contains(raw, m.theme.Warning.Render("codex ")) {
		t.Errorf("neither an old nor a reset window warns: %q", raw)
	}
}

func TestQuota_UnsupportedAndUnknownAreNotAFigure(t *testing.T) {
	f := fleet()
	f.peers = []cli.PeerView{
		peerQuota("a", cli.HarnessQuota{Harness: "codex", Status: cli.QuotaUnsupported}),
		peerQuota("mac", cli.HarnessQuota{Harness: "codex", Status: cli.QuotaUnknown, Reason: "no rollout\x1b[2J"}),
	}
	m := opened(t, f, 120, 24)
	press(m, "j") // the Codex Job
	got := screenOf(m)
	for _, want := range []string{"a    codex   unsupported", "mac  codex   ? · no rollout", "quota ? (unknown): no rollout"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(m.View().Content, "\x1b[2J") {
		t.Error("a peer's reason drove the terminal")
	}
}

func TestQuota_TheWarningFindsThePeerOfAJobStoredUnderAnotherCase(t *testing.T) {
	f := fleet()
	for i := range f.list.Jobs {
		f.list.Jobs[i].Peer = strings.ToUpper(f.list.Jobs[i].Peer[:1]) + f.list.Jobs[i].Peer[1:] // "Mac": a record from before names were lowercase
	}
	f.peers = []cli.PeerView{peerQuota("mac", cli.HarnessQuota{Harness: "codex", Status: cli.QuotaUnknown, Reason: "no rollout"})}
	m := opened(t, f, 120, 24)
	press(m, "j")
	if got := screenOf(m); !strings.Contains(got, "quota ? (unknown): no rollout") {
		t.Errorf("the warning is gone:\n%s", got)
	}
}

func TestQuota_AFailedRefreshShowsQuestionMarkWithItsReason(t *testing.T) {
	f := fleet()
	m := opened(t, f, 100, 24)
	f.peersErr = errors.New("peers gone")
	drive(m, m.fetchQuota())
	got := screenOf(m)
	if !strings.Contains(got, "quota ?") || !strings.Contains(got, "quota ?: peers gone") {
		t.Fatalf("want ? and its reason:\n%s", got)
	}
	if !strings.Contains(got, "j-01") || !strings.Contains(got, "Do you want") {
		t.Fatalf("a quota failure touched the list or the screen:\n%s", got)
	}
}

func TestUsage_FollowsTheSelectionAndNotObservableIsNotZero(t *testing.T) {
	m := opened(t, fleet(), 100, 24)
	if got := screenOf(m); len(rowsWith(got, "claude-sonnet   1200     340")) != 1 {
		t.Fatalf("tokens of the selected Job missing:\n%s", got)
	}
	press(m, "j")
	got := screenOf(m)
	if !strings.Contains(got, "tokens:  no observable (no session yet)") || strings.Contains(got, "claude-sonnet") {
		t.Fatalf("second Job:\n%s", got)
	}
	if strings.Contains(got, "input 0") || strings.Contains(got, "total  0") {
		t.Fatalf("no observable shown as 0:\n%s", got)
	}
}

func TestUsage_TextOfAPeerIsCleaned(t *testing.T) {
	f := fleet()
	f.usage["j-01"] = cli.JobUsage{Status: cli.UsageOK, Models: []cli.ModelUsage{{Model: "m\x1b[2Jx", Tokens: cli.Tokens{Input: i64(1)}}}}
	m := opened(t, f, 100, 24)
	if strings.Contains(m.View().Content, "\x1b[2J") || len(rowsWith(screenOf(m), "mx ")) != 1 {
		t.Fatalf("model name not cleaned:\n%q", m.View().Content)
	}
}

// collect runs a command and returns the messages it produces without feeding
// them to the model: answers that arrive later than the model moved on.
func collect(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range batch {
			out = append(out, collect(c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

func pressKey(m *Model, k string) []tea.Msg {
	_, cmd := m.Update(tea.KeyPressMsg{Code: []rune(k)[0], Text: k})
	return collect(cmd)
}

func TestUsage_ALateAnswerIsDroppedAndEachJobGetsItsOwn(t *testing.T) {
	f := fleet()
	m := opened(t, f, 100, 24)
	f.usage["j-01"] = cli.JobUsage{Status: cli.UsageOK, Models: []cli.ModelUsage{{Model: "first", Tokens: cli.Tokens{Input: i64(1)}}}}
	late := collect(m.fetchUsage()) // A, slow
	toB := pressKey(m, "j")         // B asked for while A's is in flight
	f.usage["j-01"] = cli.JobUsage{Status: cli.UsageOK, Models: []cli.ModelUsage{{Model: "last", Tokens: cli.Tokens{Input: i64(2)}}}}
	toA := pressKey(m, "k") // back on A before anything arrived

	for _, msg := range late {
		m.Update(msg)
	}
	if got := screenOf(m); strings.Contains(got, "first") || strings.Contains(got, "last") {
		t.Fatalf("the late answer of A was applied:\n%s", got)
	}
	for _, msg := range toB {
		m.Update(msg)
	}
	if got := screenOf(m); strings.Contains(got, "no observable") {
		t.Fatalf("the answer of B was applied while A is selected:\n%s", got)
	}
	for _, msg := range toA {
		m.Update(msg)
	}
	if got := screenOf(m); len(rowsWith(got, "last        2       -")) != 1 {
		t.Fatalf("A does not show the answer of its last request:\n%s", got)
	}
}

func TestUsage_BGetsItsOwnWhileTheRequestOfAIsInFlight(t *testing.T) {
	m := opened(t, fleet(), 100, 24)
	late := collect(m.fetchUsage()) // A's, still in flight
	for _, msg := range pressKey(m, "j") {
		m.Update(msg)
	}
	if got := screenOf(m); !strings.Contains(got, "tokens:  no observable (no session yet)") {
		t.Fatalf("B did not get its own:\n%s", got)
	}
	for _, msg := range late {
		m.Update(msg)
	}
	if got := screenOf(m); strings.Contains(got, "claude-sonnet") {
		t.Fatalf("B shows the tokens of A:\n%s", got)
	}
}

func TestUsage_AFailureIsAnErrorRowNotAZero(t *testing.T) {
	f := fleet()
	f.usage["j-01"] = cli.JobUsage{Status: cli.UsageError, Reason: "peer slow"}
	m := opened(t, f, 100, 24)
	if got := screenOf(m); !strings.Contains(got, "tokens:  error (peer slow)") {
		t.Fatalf("want an error row:\n%s", got)
	}
}

// gatedJobs blocks Peers until released.
type gatedJobs struct {
	*fakeJobs
	gate chan struct{}
}

func (g *gatedJobs) Peers(ctx context.Context) ([]cli.PeerView, error) {
	select {
	case <-g.gate:
		return g.peers, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// peerCounter counts the questions to Peers.
type peerCounter struct {
	gatedJobs
	pmu sync.Mutex
	n   int
}

func (g *peerCounter) Peers(ctx context.Context) ([]cli.PeerView, error) {
	g.pmu.Lock()
	g.n++
	g.pmu.Unlock()
	return g.gatedJobs.Peers(ctx)
}

func (g *peerCounter) asked() int {
	g.pmu.Lock()
	defer g.pmu.Unlock()
	return g.n
}

func (f *fakeJobs) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

// fastTick sends a tick through Update and feeds back what its commands read,
// as the program would; the next tick is not followed.
func fastTick(m *Model) {
	_, cmd := m.Update(tickMsg{})
	for _, msg := range collect(cmd) {
		if _, isTick := msg.(tickMsg); !isTick {
			m.Update(msg)
		}
	}
}

func TestSlowRefresh_DoesNotDelayTheFastOne(t *testing.T) {
	g := &peerCounter{gatedJobs: gatedJobs{fakeJobs: fleet(), gate: make(chan struct{})}}
	m := New(context.Background(), g, Options{Interval: time.Millisecond, Now: func() time.Time { return clock }})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	drive(m, m.fetchList())

	slow := make(chan tea.Msg, 1)
	quota := m.fetchQuota()
	go func() { slow <- quota() }() // the slow refresh, blocked on its gate
	for deadline := time.Now().Add(5 * time.Second); g.asked() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the quota was never asked for")
		}
		time.Sleep(time.Millisecond)
	}

	lists, screens := g.count("list"), g.count("screen j-01")
	g.screens["j-01"] = "first"
	fastTick(m)
	g.screens["j-01"] = "second"
	fastTick(m)

	if got := g.count("list") - lists; got != 2 {
		t.Fatalf("the list was read %d times in two ticks with the quota pending, want 2", got)
	}
	if got := g.count("screen j-01") - screens; got != 2 {
		t.Fatalf("the screen was read %d times in two ticks with the quota pending, want 2", got)
	}
	if got := screenOf(m); !strings.Contains(got, "second") {
		t.Fatalf("the screen did not follow the fast refresh:\n%s", got)
	}
	m.Update(slowTickMsg{}) // another slow refresh while one is in flight: it must wait, not ask
	if n := g.asked(); n != 1 {
		t.Fatalf("Peers asked %d times with one in flight, want 1", n)
	}

	close(g.gate)
	_, next := m.Update(<-slow)
	drive(m, next)
	if n := g.asked(); n != 2 {
		t.Fatalf("Peers asked %d times, want the one queued meanwhile to run after the first", n)
	}
}

func TestInterval_SlowDefaultsWhenZero(t *testing.T) {
	if m := New(context.Background(), &fakeJobs{}, Options{}); m.slow != DefaultSlowInterval {
		t.Fatalf("slow interval = %v", m.slow)
	}
}

func longScreen(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString("line " + strconv.Itoa(i) + "\n")
	}
	return b.String()
}

func TestDetail_TokensStayWhenTheScreenIsLongerThanThePane(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {40, 12}} {
		f := fleet()
		f.screens["j-01"] = longScreen(30)
		m := opened(t, f, size[0], size[1])
		got := screenOf(m)
		if size[1] >= 24 && len(rowsWith(got, "claude-sonnet   1200")) != 1 {
			t.Errorf("%dx%d: tokens table lost under a long screen:\n%s", size[0], size[1], got)
		}
		if !strings.Contains(got, "line 29") {
			t.Errorf("%dx%d: the screen lost its last line:\n%s", size[0], size[1], got)
		}
		if n := len(strings.Split(got, "\n")); n > size[1] {
			t.Errorf("%dx%d: %d rows", size[0], size[1], n)
		}
	}
}

func TestDetail_QuotaReasonStaysWhenTheScreenIsLong(t *testing.T) {
	f := fleet()
	f.screens["j-02"] = longScreen(30)
	f.peers = []cli.PeerView{peerQuota("mac", cli.HarnessQuota{Harness: "codex", Status: cli.QuotaUnknown, Reason: "no rollout"})}
	m := opened(t, f, 80, 24)
	press(m, "j")
	if got := screenOf(m); !strings.Contains(got, "quota ? (unknown): no rollout") {
		t.Fatalf("reason lost under a long screen:\n%s", got)
	}
}

func TestQuota_AnOkWithoutWindowsSaysSo(t *testing.T) {
	f := fleet()
	f.peers = []cli.PeerView{peerQuota("mac", cli.HarnessQuota{Harness: "codex", Status: cli.QuotaOK})}
	m := opened(t, f, 100, 24)
	press(m, "j")
	got := screenOf(m)
	if !strings.Contains(got, "quota ?: codex: sin ventanas abiertas") || strings.Contains(got, "(ok)") {
		t.Fatalf("want a reason for an ok without windows:\n%s", got)
	}
}

func TestQuota_TheWarningSurvivesTruncation(t *testing.T) {
	f := fleet()
	f.peers = []cli.PeerView{
		peerQuota("omarch01", codexAt(42, time.Minute, time.Hour)),
		peerQuota("omarch02", codexAt(85, time.Minute, time.Hour)),
	}
	m := opened(t, f, 80, 15)
	header := headerOf(m)
	if !strings.Contains(header, "omarch02 codex 85%") {
		t.Errorf("80 cols: the warning was cut: %q", header)
	}
	if strings.Index(header, "85%") > strings.Index(header, "42%") && strings.Contains(header, "42%") {
		t.Errorf("80 cols: the fullest must come first: %q", header)
	}
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 15})
	header = headerOf(m)
	if !strings.Contains(header, "85%") || ansi.StringWidth(header) > 40 {
		t.Errorf("40 cols: want the worst entry within the width: %q", header)
	}
}

func TestQuota_OldAndWithoutFigureGiveWayToTheCurrent(t *testing.T) {
	f := fleet()
	f.peers = []cli.PeerView{
		peerQuota("a", cli.HarnessQuota{Harness: "codex", Status: cli.QuotaUnknown}),
		peerQuota("b", codexAt(95, 3*time.Hour, time.Hour)),
		peerQuota("c", codexAt(10, time.Minute, time.Hour)),
	}
	m := opened(t, f, 120, 24)
	var order []string
	for _, e := range m.quotaEntries() {
		order = append(order, e.peer)
	}
	if strings.Join(order, "") != "cba" {
		t.Fatalf("order = %v, want current, old, no figure", order)
	}
}

func TestUsage_AnAnswerOfAnotherGenIsNotShown(t *testing.T) {
	f := fleet()
	f.answerAt = map[string]int{"j-01": 2}
	m := opened(t, f, 100, 24)
	if got := screenOf(m); strings.Contains(got, "claude-sonnet") {
		t.Fatalf("the usage of another gen shown under this one:\n%s", got)
	}
}

func TestUsage_AFailedAskIsAnErrorRowAndTheRestKeepsWorking(t *testing.T) {
	f := fleet()
	f.usageErr = errors.New("locate failed")
	m := opened(t, f, 100, 24)
	got := screenOf(m)
	if !strings.Contains(got, "tokens:  error (locate failed)") {
		t.Fatalf("want an error row:\n%s", got)
	}
	if !strings.Contains(got, "j-01") || !strings.Contains(got, "Do you want") {
		t.Fatalf("a usage failure touched the list or the screen:\n%s", got)
	}
}

func threeModels() cli.JobUsage {
	u := cli.JobUsage{Status: cli.UsageOK}
	for _, name := range []string{"claude-opus", "claude-sonnet", "claude-haiku"} {
		u.Models = append(u.Models, cli.ModelUsage{Model: name, Tokens: cli.Tokens{Input: i64(1200), Output: i64(340)}})
	}
	return u
}

func TestDetail_TheQuestionSurvivesTheHeadAt40x12(t *testing.T) {
	m := opened(t, fleet(), 40, 12)
	got := screenOf(m)
	for _, want := range []string{"Do you want to run the tests?", "1. Yes", "2. No"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q kept at 40x12:\n%s", want, got)
		}
	}
	if n := len(strings.Split(got, "\n")); n > 12 {
		t.Errorf("%d rows", n)
	}
}

func TestDetail_ThreeModelsCollapseToTheTotalAndKeepTheScreen(t *testing.T) {
	for _, h := range []int{12, 13} {
		f := fleet()
		f.usage["j-01"] = threeModels()
		m := opened(t, f, 40, h)
		got := screenOf(m)
		if !strings.Contains(got, "2. No") || !strings.Contains(got, "Do you want") {
			t.Errorf("40x%d: the screen lost rows to the tokens:\n%s", h, got)
		}
		if strings.Contains(got, "claude-opus") {
			t.Errorf("40x%d: per-model rows must collapse:\n%s", h, got)
		}
		if !strings.Contains(got, "tokens:") {
			t.Errorf("40x%d: the total row must stay:\n%s", h, got)
		}
	}
}

func TestDetail_ThreeModelsShowPerModelRowsWhenThereIsRoom(t *testing.T) {
	f := fleet()
	f.usage["j-01"] = threeModels()
	got := screenOf(opened(t, f, 80, 24))
	for _, want := range []string{"claude-opus ", "claude-sonnet ", "claude-haiku ", "total ", "Do you want"} {
		if !strings.Contains(got, want) {
			t.Errorf("80x24 want %q:\n%s", want, got)
		}
	}
}

func TestDetail_TokensKeepTheirNumbersAt40Columns(t *testing.T) {
	f := fleet()
	f.usage["j-01"] = threeModels()
	got := screenOf(opened(t, f, 40, 24))
	if strings.Contains(got, "input 120…") || !strings.Contains(got, "total  input 3600") {
		t.Errorf("40 cols: the padding cut the numbers:\n%s", got)
	}
}

// rowsWith are the lines of the screen that contain sub.
func rowsWith(screen, sub string) []string {
	var out []string
	for l := range strings.SplitSeq(screen, "\n") {
		if strings.Contains(l, sub) {
			out = append(out, l)
		}
	}
	return out
}

func assertFits(t *testing.T, m *Model, w, h int) {
	t.Helper()
	content := m.View().Content
	lines := strings.Split(content, "\n")
	if h > 0 && len(lines) != h {
		t.Errorf("%dx%d: %d rows", w, h, len(lines))
	}
	for _, l := range lines {
		if n := ansi.StringWidth(l); n > w {
			t.Errorf("%dx%d: %d columns: %q", w, h, n, ansi.Strip(l))
		}
	}
}

// crowd is n peers with Claude and Codex, each fuller than the one before.
func crowd(n int) []cli.PeerView {
	var peers []cli.PeerView
	for i := range n {
		used := float64(10 * (i + 1))
		peers = append(peers, peerQuota("a-rather-long-peer-name-"+strconv.Itoa(i),
			harnessAt("claude", time.Minute, windowAt(used, fiveHours, time.Hour), windowAt(used/2, week, time.Hour)),
			harnessAt("codex", 3*time.Hour, windowAt(used, fiveHours, -time.Hour), windowAt(used, week, time.Hour))))
	}
	return peers
}

func TestPanel_BothHarnessesInOneTableTheWarningFirst(t *testing.T) {
	m := opened(t, fleet(), 80, 24)
	got := screenOf(m)
	rows := append(rowsWith(got, "mac  codex "), rowsWith(got, "mac  claude ")...)
	if len(rows) != 2 || strings.Index(got, rows[0]) > strings.Index(got, rows[1]) {
		t.Fatalf("panel rows = %q\n%s", rows, got)
	}
	for _, want := range []string{"5h ████████░░  85%", "7d █░░░░░░░░░  12%", "hace 1 min"} {
		if !strings.Contains(rows[0], want) {
			t.Errorf("codex row %q lacks %q", rows[0], want)
		}
	}
	if !strings.Contains(rows[1], "7d ███░░░░░░░  36%") {
		t.Errorf("claude row: %q", rows[1])
	}
	if raw := m.View().Content; !strings.Contains(raw, m.theme.Warning.Render("codex ")) || strings.Contains(raw, m.theme.Warning.Render("claude")) {
		t.Errorf("only the Codex row is a warning: %q", raw)
	}
	if strings.Contains(headerOf(m), "85%") {
		t.Errorf("the header repeats the panel: %q", headerOf(m))
	}
	assertFits(t, m, 80, 24)
}

func TestPanel_WithoutAFigureSaysWhyFaintAndLast(t *testing.T) {
	f := fleet()
	f.peers = []cli.PeerView{
		peerQuota("a", cli.HarnessQuota{Harness: "claude", Status: cli.QuotaUnknown, Reason: "sin login de Claude (claude /login)"}),
		peerQuota("b", cli.HarnessQuota{Harness: "claude", Status: cli.QuotaUnsupported, Reason: "desactivado en este peer"}),
		peerQuota("c", codexAt(10, time.Minute, time.Hour)),
	}
	m := opened(t, f, 80, 30)
	got := screenOf(m)
	figure := strings.Index(got, "c  codex")
	unknown := strings.Index(got, "? · sin login de Claude (claude /login)")
	unsupported := strings.Index(got, "unsupported · desactivado en este peer")
	if figure < 0 || unknown < figure || unsupported < unknown {
		t.Fatalf("want the figure, then ? and unsupported:\n%s", got)
	}
	if raw := m.View().Content; !strings.Contains(raw, m.theme.Faint.Render("? · sin login de Claude (claude /login)")) {
		t.Errorf("not faint: %q", raw)
	}
}

func TestPanel_MoreThanFitAreCountedAfterSorting(t *testing.T) {
	f := fleet()
	f.peers = crowd(8)
	m := opened(t, f, 80, 24)
	got := screenOf(m)
	if !strings.Contains(got, "+12 más") { // 16 quotas, a quarter of a body of 20
		t.Fatalf("no count of the hidden:\n%s", got)
	}
	rows := rowsWith(got, "claude  5h")
	if len(rows) != 4 || !strings.Contains(rows[0], "80%") || !strings.Contains(rows[0], "…") {
		t.Errorf("want the four fullest of the current, names cut: %q\n%s", rows, got)
	}
	assertFits(t, m, 80, 24)
}

func TestPanel_NarrowTerminalHasTheQuotaInTheHeader(t *testing.T) {
	m := opened(t, fleet(), 40, 12)
	got := screenOf(m)
	if strings.ContainsAny(got, "█░") {
		t.Errorf("a panel at 40x12:\n%s", got)
	}
	if !strings.Contains(headerOf(m), "mac 85%") {
		t.Errorf("header = %q", headerOf(m))
	}
	assertFits(t, m, 40, 12)
}

func TestPanel_ALongPeerNameNeverPushesTheFigureOffTheHeader(t *testing.T) {
	f := fleet()
	name := strings.Repeat("p", 64)
	f.peers = []cli.PeerView{peerQuota(name, codexAt(85, time.Minute, time.Hour))}
	m := opened(t, f, 40, 12)
	if got := headerOf(m); !strings.Contains(got, "pp… 85%") {
		t.Errorf("header = %q", got)
	}
	if raw := m.View().Content; !strings.Contains(raw, m.theme.Warning.Render(strings.Repeat("p", 33)+"… 85%")) {
		t.Errorf("not a warning: %q", raw)
	}
	assertFits(t, m, 40, 12)
	m.Update(tea.WindowSizeMsg{Width: 6, Height: 12})
	if got := headerOf(m); !strings.Contains(got, "85%") {
		t.Errorf("6 cols: the figure wins: %q", got)
	}
	assertFits(t, m, 6, 12)
}

func TestPanel_AtMinimumWidthCompactsBeforeDroppingAndCountsTheDropped(t *testing.T) {
	two := []cli.QuotaWindow{windowAt(40, fiveHours, time.Hour), windowAt(10, week, -time.Hour)}
	for _, tc := range []struct {
		windows []cli.QuotaWindow
		want    []string
		dropped bool
	}{
		{two, []string{"5h█", "40%", "7d reiniciada", "vieja 47 h"}, false},
		{append(slices.Clone(two), windowAt(20, 60, time.Hour)), []string{"5h█", "40%", "1h█", "20%", "+1", "vieja 47 h"}, true},
	} {
		f := fleet()
		f.peers = []cli.PeerView{peerQuota("mac", harnessAt("claude", 47*time.Hour, tc.windows...))}
		m := opened(t, f, panelMinWidth, 24)
		rows := rowsWith(screenOf(m), "mac  claude")
		if len(rows) != 1 {
			t.Fatalf("rows = %q\n%s", rows, screenOf(m))
		}
		for _, want := range tc.want {
			if !strings.Contains(rows[0], want) {
				t.Errorf("row %q lacks %q", rows[0], want)
			}
		}
		if strings.Contains(rows[0], "+") != tc.dropped {
			t.Errorf("marker in %q, want %v", rows[0], tc.dropped)
		}
		assertFits(t, m, panelMinWidth, 24)
	}
}

func TestPanel_NeedsSixtyColumnsAndSixteenRows(t *testing.T) {
	for _, tc := range []struct {
		w, h  int
		panel bool
	}{{60, 16, true}, {59, 30, false}, {80, 15, false}} {
		f := fleet()
		f.screens["j-01"] = longScreen(30)
		m := opened(t, f, tc.w, tc.h)
		if got := screenOf(m); (len(rowsWith(got, "mac  codex ")) == 1) != tc.panel {
			t.Errorf("%dx%d: panel = %v, want %v:\n%s", tc.w, tc.h, !tc.panel, tc.panel, got)
		}
		assertFits(t, m, tc.w, tc.h)
	}
}

func TestPanel_AFailedRefreshDropsTheOldReading(t *testing.T) {
	f := fleet()
	m := opened(t, f, 80, 24)
	f.peersErr = errors.New("peers gone")
	drive(m, m.fetchQuota())
	if got := screenOf(m); len(rowsWith(got, "mac  codex ")) != 0 || !strings.Contains(headerOf(m), "quota ?") {
		t.Errorf("the old reading is still shown:\n%s", got)
	}
}

func TestRender_EverySizeFitsAndNeverPanics(t *testing.T) {
	f := fleet()
	f.screens["j-01"] = longScreen(30)
	f.peers = append(crowd(8), peerQuota("x", cli.HarnessQuota{Harness: "claude", Status: cli.QuotaUnknown, Reason: strings.Repeat("long reason ", 20)}))
	f.list.Jobs[0].Problem = "peer slow"
	m := opened(t, f, 80, 24)
	drive(m, m.fetchScreen())
	sizes := [][2]int{{20, 5}, {60, 16}, {59, 30}, {200, 60}, {1, 1}, {0, 0}, {80, 24}}
	for w := 0; w <= 90; w += 3 {
		for h := range 30 {
			sizes = append(sizes, [2]int{w, h})
		}
	}
	for _, size := range sizes {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		assertFits(t, m, size[0], size[1])
		if t.Failed() {
			return
		}
	}
}

// jobUsage opens the fleet with models as the usage of the selected Job.
func jobUsage(t *testing.T, w, h int, models ...cli.ModelUsage) *Model {
	t.Helper()
	f := fleet()
	f.usage["j-01"] = cli.JobUsage{Status: cli.UsageOK, Models: models}
	return opened(t, f, w, h)
}

func opusAndHaiku() []cli.ModelUsage {
	return []cli.ModelUsage{
		{Model: "opus", Tokens: cli.Tokens{Input: i64(6000), Output: i64(3000)}},
		{Model: "haiku", Tokens: cli.Tokens{Input: i64(1000)}},
	}
}

// tableRows are the fields of the table lines, from its header to its total.
func tableRows(screen string) [][]string {
	var rows [][]string
	for l := range strings.SplitSeq(screen, "\n") {
		if rows == nil && !strings.HasPrefix(l, "tokens ") {
			continue
		}
		fields := strings.Fields(l)
		rows = append(rows, fields)
		if len(fields) > 0 && fields[0] == "total" {
			break
		}
	}
	return rows
}

func TestUsoDelJobEnTabla(t *testing.T) {
	m := jobUsage(t, 80, 24, opusAndHaiku()...)
	got := screenOf(m)
	want := []string{
		"tokens input output cache read cache write",
		"opus 6000 3000 - - █████████░",
		"haiku 1000 - - - █░░░░░░░░░",
		"total 7000 3000 - -",
	}
	rows := tableRows(got)
	if len(rows) != len(want) {
		t.Fatalf("rows = %q\n%s", rows, got)
	}
	for i, row := range rows {
		if joined := strings.Join(row, " "); joined != want[i] {
			t.Errorf("row %d = %q, want %q", i, joined, want[i])
		}
	}
	assertFits(t, m, 80, 24)

	m.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
	got = screenOf(m)
	if !strings.Contains(got, "tokens:  total  input 7000  output 3000") || strings.Contains(got, "opus") || strings.Contains(got, "haiku") {
		t.Errorf("40x12 wants the total only:\n%s", got)
	}
	for _, want := range []string{"Do you want to run the tests?", "1. Yes", "2. No"} {
		if !strings.Contains(got, want) {
			t.Errorf("40x12: the screen lost %q:\n%s", want, got)
		}
	}
	assertFits(t, m, 40, 12)
}

func TestUsage_NoBarsWhenTheTotalIsZero(t *testing.T) {
	m := jobUsage(t, 80, 24, cli.ModelUsage{Model: "opus", Tokens: cli.Tokens{Input: i64(0)}})
	got := screenOf(m)
	if rows := tableRows(got); len(rows) != 3 || strings.ContainsAny(fmt.Sprint(rows), "█░") {
		t.Errorf("want a table without bars: %q\n%s", rows, got)
	}
}

func TestUsage_TheBarShrinksAndThenTheTableGivesWayToTheTotal(t *testing.T) {
	// The columns alone take 46: names 6, figures 5+6+10+11 and their gaps.
	for _, tc := range []struct {
		width, bar int
	}{{58, 10}, {51, 3}, {50, 0}} {
		m := jobUsage(t, tc.width, 24, opusAndHaiku()...)
		got := screenOf(m)
		rows := rowsWith(got, "opus")
		if tc.bar == 0 {
			if len(rows) != 0 || !strings.Contains(got, "tokens:  total  input 7000") {
				t.Errorf("%d cols: want the total only:\n%s", tc.width, got)
			}
		} else if len(rows) != 1 || strings.Count(rows[0], "█")+strings.Count(rows[0], "░") != tc.bar {
			t.Errorf("%d cols: want a bar of %d: %q\n%s", tc.width, tc.bar, rows, got)
		}
		assertFits(t, m, tc.width, 24)
	}
}

func TestDetail_QuotaProblemsAreOfTheHarnessOfTheJob(t *testing.T) {
	broken := func(harness string) cli.HarnessQuota {
		return cli.HarnessQuota{Harness: harness, Status: cli.QuotaUnknown, Reason: harness + " is broken"}
	}
	fine := func(harness string) cli.HarnessQuota {
		return harnessAt(harness, time.Minute, windowAt(10, week, time.Hour))
	}
	for _, tc := range []struct {
		name          string
		claude, codex cli.HarnessQuota
		job           string // j-01 is Claude, j-02 Codex
		want          string
	}{
		{"claude job, claude broken", broken("claude"), fine("codex"), "j-01", "claude is broken"},
		{"claude job, codex broken", fine("claude"), broken("codex"), "j-01", ""},
		{"codex job, codex broken", fine("claude"), broken("codex"), "j-02", "codex is broken"},
		{"codex job, claude broken", broken("claude"), fine("codex"), "j-02", ""},
		{"claude job, no window", cli.HarnessQuota{Harness: "claude", Status: cli.QuotaOK}, fine("codex"), "j-01", "claude: sin ventanas abiertas"},
	} {
		f := fleet()
		f.peers = []cli.PeerView{peerQuota("mac", tc.claude, tc.codex)}
		m := opened(t, f, 100, 24)
		if tc.job == "j-02" {
			press(m, "j")
		}
		j, _ := m.selected()
		got := ansi.Strip(strings.Join(m.quotaProblems(j), "\n"))
		if (tc.want == "" && got != "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: problems = %q, want %q", tc.name, got, tc.want)
		}
	}
}
