package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type fakeJobs struct {
	usage    JobUsage
	list     JobList
	ran      RunRequest
	attached []string
	listed   string
	called   []string
	err      error
}

func (f *fakeJobs) Run(_ context.Context, r RunRequest) (JobView, error) {
	f.ran = r
	return JobView{ID: "job-aaaaaaaaaa", State: "running"}, f.err
}

func (f *fakeJobs) List(_ context.Context, peer string) (JobList, error) {
	f.listed = peer
	return f.list, f.err
}

func (f *fakeJobs) Peers(context.Context) ([]PeerView, error) {
	return []PeerView{{Name: "laptop", This: true, Reachable: true, Jobs: 1}, {Name: "mini", Problem: "exit status 255: Permission denied (publickey)"}}, f.err
}

func (f *fakeJobs) Show(_ context.Context, id string) (JobView, error) {
	return JobView{ID: id, State: "waiting", Repo: "h/o/r", Branch: "cflk/" + id}, f.err
}

func (f *fakeJobs) ShowUsage(ctx context.Context, id string) (JobWithUsage, error) {
	v, err := f.Show(ctx, id)
	return JobWithUsage{JobView: v, Usage: f.usage}, err
}

func (f *fakeJobs) ListUsage(_ context.Context, peer string) (UsageList, error) {
	f.listed = peer
	out := UsageList{Unreachable: f.list.Unreachable}
	for _, v := range f.list.Jobs {
		out.Jobs = append(out.Jobs, JobWithUsage{JobView: v, Usage: f.usage})
	}
	return out, f.err
}

func (f *fakeJobs) Transcript(context.Context, string, string) (TranscriptPage, error) {
	return TranscriptPage{EOF: true}, f.err
}

func (f *fakeJobs) Stop(_ context.Context, id string) (JobView, error) {
	return JobView{ID: id, State: "stopped"}, f.err
}

func (f *fakeJobs) Resume(_ context.Context, id string) (JobView, error) {
	return JobView{ID: id, State: "running"}, f.err
}

func (f *fakeJobs) ResumeForce(_ context.Context, id string) (JobView, error) {
	f.called = append(f.called, "resume-force "+id)
	return JobView{ID: id, State: "running"}, f.err
}

func (f *fakeJobs) Move(_ context.Context, r MoveRequest) (JobView, error) {
	f.called = append(f.called, fmt.Sprintf("move %s to=%s retry=%v abort=%v", r.ID, r.To, r.Retry, r.Abort))
	return JobView{ID: r.ID, State: "moved", MovedTo: r.To}, f.err
}

func (f *fakeJobs) Pull(_ context.Context, r PullRequest) (JobView, error) {
	f.called = append(f.called, fmt.Sprintf("pull %s finish=%v push=%v abort=%v", r.ID, r.Finish, r.Push, r.Abort))
	return JobView{ID: r.ID, Branch: "cflk/" + r.ID, State: "done"}, f.err
}

func (f *fakeJobs) Clean(_ context.Context, id string, _ bool) (JobView, error) {
	f.called = append(f.called, "clean "+id)
	return JobView{ID: id, State: "moved"}, f.err
}
func (f *fakeJobs) Screen(context.Context, string) (string, error) { return "the screen\n", f.err }
func (f *fakeJobs) Send(_ context.Context, id, text string) (JobView, error) {
	return JobView{ID: id, State: "running", Problem: text}, f.err
}

func (f *fakeJobs) Attach(_ context.Context, id string, readOnly bool) error {
	f.attached = append(f.attached, id)
	if readOnly {
		f.attached = append(f.attached, "ro")
	}
	return f.err
}

func runWith(opts Options, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = RunContextWith(context.Background(), opts, args, strings.NewReader(""), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestRunPassesTheFlagsAndThePromptAfterTheSeparator(t *testing.T) {
	f := &fakeJobs{}
	code, out, errOut := runWith(Options{Jobs: f}, "run", "--harness", "codex", "--branch", "main", "--", "fix $(it); now")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	want := RunRequest{Harness: "codex", Branch: "main", Prompt: "fix $(it); now"}
	if f.ran != want {
		t.Errorf("request = %+v, want %+v", f.ran, want)
	}
	if !strings.Contains(out, "job-aaaaaaaaaa") {
		t.Errorf("stdout = %q", out)
	}
}

func TestPsIsATableAndJSONHasBothListsEvenWhenEmpty(t *testing.T) {
	f := &fakeJobs{list: JobList{Jobs: []JobView{{ID: "job-aaaaaaaaaa", Peer: "mini", State: "waiting", Harness: "codex", Repo: "h/o/r", Branch: "cflk/x"}}}}
	_, out, _ := runWith(Options{Jobs: f}, "ps")
	for _, want := range []string{"JOB", "STATE", "job-aaaaaaaaaa", "waiting", "mini"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
	_, out, _ = runWith(Options{Jobs: f}, "ps", "--json")
	var got JobList
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got.Jobs) != 1 || got.Jobs[0].State != "waiting" {
		t.Errorf("--json = %q, %v", out, err)
	}
}

func TestEachJobCommandReachesItsOperation(t *testing.T) {
	f := &fakeJobs{}
	for _, c := range []struct{ args, want string }{
		{"show job-bbbbbbbbbb", "waiting"},
		{"stop job-bbbbbbbbbb", "stopped"},
		{"resume job-bbbbbbbbbb", "running"},
		{"screen job-bbbbbbbbbb", "the screen"},
		{"send job-bbbbbbbbbb hola", "hola"},
		{"attach job-bbbbbbbbbb", ""},
		{"attach --read-only job-bbbbbbbbbb", ""},
	} {
		code, out, errOut := runWith(Options{Jobs: f}, strings.Fields(c.args)...)
		if code != 0 || !strings.Contains(out, c.want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", c.args, code, out, errOut)
		}
	}
	if strings.Join(f.attached, ",") != "job-bbbbbbbbbb,job-bbbbbbbbbb,ro" {
		t.Errorf("attached = %v", f.attached)
	}
}

func TestScreenJSONCarriesTheText(t *testing.T) {
	_, out, _ := runWith(Options{Jobs: &fakeJobs{}}, "screen", "--json", "job-bbbbbbbbbb")
	if v := oneJSONValue(t, out); v["screen"] != "the screen\n" {
		t.Errorf("json = %q", out)
	}
}

func TestAnErrorOfTheJobsKeepsItsExitCode(t *testing.T) {
	code, out, _ := runWith(Options{Jobs: &fakeJobs{err: errors.New("boom")}}, "show", "--json", "job-bbbbbbbbbb")
	if code != 1 || errorOf(t, out)["message"] != "boom" {
		t.Errorf("exit %d, stdout %q", code, out)
	}
}

func TestJobCommandsWithoutJobsAreNotImplemented(t *testing.T) {
	code, out, _ := runWith(Options{}, "ps", "--json")
	if code == 0 || errorOf(t, out)["code"] != "CF_NOT_IMPLEMENTED" {
		t.Errorf("exit %d, stdout %q", code, out)
	}
}

func TestWrongArgumentCountsAreUsageErrors(t *testing.T) {
	for _, args := range [][]string{{"run"}, {"run", "a", "b"}, {"send", "job-bbbbbbbbbb"}, {"stop"}, {"ps", "x"}} {
		if code, _, _ := runWith(Options{Jobs: &fakeJobs{}}, args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestTheInternalCommandsAreHiddenAndCallTheirHandlers(t *testing.T) {
	var wrapped string
	var notified []string
	opts := Options{
		Wrapper: func(dir string) error { wrapped = dir; return nil },
		Notify:  func(m, s, p string) error { notified = []string{m, s, p}; return nil },
	}
	_, help, _ := runWith(opts, "--help")
	if strings.Contains(help, "internal") {
		t.Errorf("help shows the internal commands:\n%s", help)
	}
	if code, _, e := runWith(opts, "internal", "wrapper", "/launch"); code != 0 || wrapped != "/launch" {
		t.Errorf("wrapper: exit %d, dir %q, %s", code, wrapped, e)
	}
	if code, _, e := runWith(opts, "internal", "notify", "/m", "/s", `{"type":"x"}`); code != 0 || strings.Join(notified, "|") != `/m|/s|{"type":"x"}` {
		t.Errorf("notify: exit %d, args %v, %s", code, notified, e)
	}
}

func TestPsPassesThePeerAndListsAnUnreachablePeerApartFromTheJobs(t *testing.T) {
	f := &fakeJobs{list: JobList{
		Jobs:        []JobView{{ID: "job-aaaaaaaaaa", Peer: "laptop", State: "running"}},
		Unreachable: []UnreachablePeer{{Peer: "mini", Problem: "Connection refused\x1b[2J"}},
	}}
	_, out, _ := runWith(Options{Jobs: f}, "ps", "--peer", "mini")
	if f.listed != "mini" || !strings.Contains(out, "unreachable: mini (Connection refused[2J)") || strings.Contains(out, "unreachable?") {
		t.Errorf("listed %q:\n%s", f.listed, out)
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("a control character reached the terminal: %q", out)
	}

	_, out, _ = runWith(Options{Jobs: f}, "ps", "--json")
	var got JobList
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got.Jobs) != 1 || got.Jobs[0].ID != "job-aaaaaaaaaa" || len(got.Unreachable) != 1 || got.Unreachable[0].Peer != "mini" {
		t.Errorf("--json = %q, %v", out, err)
	}

	_, out, _ = runWith(Options{Jobs: &fakeJobs{}}, "ps", "--json")
	if !strings.Contains(out, `"jobs":[]`) || !strings.Contains(out, `"unreachable":[]`) {
		t.Errorf("an empty listing has null lists: %q", out)
	}
}

func TestPeersIsATableWithThisMachineAndTheOnesThatDoNotAnswer(t *testing.T) {
	_, out, _ := runWith(Options{Jobs: &fakeJobs{}}, "peers")
	for _, want := range []string{"laptop (this)", "reachable", "mini", "unreachable", "Permission denied (publickey)"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
	_, out, _ = runWith(Options{Jobs: &fakeJobs{}}, "peers", "--json")
	var got []PeerView
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got) != 2 || got[1].Reachable {
		t.Errorf("--json = %q, %v", out, err)
	}
}

func TestMoveNeedsADestinationUnlessItResolvesAMoveAndTheFlagsAreAlternatives(t *testing.T) {
	for _, args := range [][]string{
		{"move", "job-aaaaaaaaaa"},
		{"move", "--to", "mini", "--retry", "job-aaaaaaaaaa"},
		{"move", "--retry", "--abort", "job-aaaaaaaaaa"},
	} {
		f := &fakeJobs{}
		if code, _, _ := runWith(Options{Jobs: f}, args...); code == 0 || len(f.called) != 0 {
			t.Errorf("%v: exit %d, called %v", args, code, f.called)
		}
	}
	for args, want := range map[string]string{
		"move --to mini job-aaaaaaaaaa": "move job-aaaaaaaaaa to=mini retry=false abort=false",
		"move --retry job-aaaaaaaaaa":   "move job-aaaaaaaaaa to= retry=true abort=false",
		"move --abort job-aaaaaaaaaa":   "move job-aaaaaaaaaa to= retry=false abort=true",
		"resume --force job-aaaaaaaaaa": "resume-force job-aaaaaaaaaa",
		"clean job-aaaaaaaaaa":          "clean job-aaaaaaaaaa",
	} {
		f := &fakeJobs{}
		if code, _, errOut := runWith(Options{Jobs: f}, strings.Fields(args)...); code != 0 || len(f.called) != 1 || f.called[0] != want {
			t.Errorf("%s: exit %d, called %v, stderr %q", args, code, f.called, errOut)
		}
	}
}

func TestPullFlagsGoWithFinishAndDoNotMix(t *testing.T) {
	for _, args := range [][]string{
		{"pull", "--push", "job-aaaaaaaaaa"},
		{"pull", "--abort", "job-aaaaaaaaaa"},
		{"pull", "--finish", "--push", "--abort", "job-aaaaaaaaaa"},
	} {
		f := &fakeJobs{}
		if code, _, _ := runWith(Options{Jobs: f}, args...); code == 0 || len(f.called) != 0 {
			t.Errorf("%v: exit %d, called %v", args, code, f.called)
		}
	}
	for args, want := range map[string]string{
		"pull job-aaaaaaaaaa":                  "pull job-aaaaaaaaaa finish=false push=false abort=false",
		"pull --finish job-aaaaaaaaaa":         "pull job-aaaaaaaaaa finish=true push=false abort=false",
		"pull --finish --push job-aaaaaaaaaa":  "pull job-aaaaaaaaaa finish=true push=true abort=false",
		"pull --finish --abort job-aaaaaaaaaa": "pull job-aaaaaaaaaa finish=true push=false abort=true",
	} {
		f := &fakeJobs{}
		if code, _, errOut := runWith(Options{Jobs: f}, strings.Fields(args)...); code != 0 || len(f.called) != 1 || f.called[0] != want {
			t.Errorf("%s: exit %d, called %v, stderr %q", args, code, f.called, errOut)
		}
	}
}

func TestAForcedResumeWarnsOfTheOtherCopy(t *testing.T) {
	_, _, errOut := runWith(Options{Jobs: &fakeJobs{}}, "resume", "--force", "job-aaaaaaaaaa")
	if !strings.Contains(errOut, "a copy may be running on another peer") {
		t.Errorf("stderr = %q", errOut)
	}
}

func okUsage() JobUsage {
	n := func(v int64) *int64 { return &v }
	return JobUsage{Status: UsageOK, Models: []ModelUsage{
		{Model: "claude-a", Tokens: Tokens{Input: n(10), Output: n(5), CacheRead: n(100)}},
		{Model: "claude-b", Tokens: Tokens{Input: n(1), Output: n(2)}},
	}}
}

func TestShowPrintsTheTokensTotalAndPerModel(t *testing.T) {
	code, out, errOut := runWith(Options{Jobs: &fakeJobs{usage: okUsage()}}, "show", "job-aaaaaaaaaa")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"tokens:", "total  input 11  output 7  cache_read 100", "tokens claude-a:", "input 10  output 5  cache_read 100", "tokens claude-b:"} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "cache_write") {
		t.Errorf("a figure nobody wrote is printed:\n%s", out)
	}
}

func TestShowSaysWhyThereAreNoTokensAndStillSucceeds(t *testing.T) {
	for _, c := range []struct {
		usage JobUsage
		want  string
	}{
		{JobUsage{Status: UsageNotObservable, Reason: "the Job has no session"}, "no observable (the Job has no session)"},
		{JobUsage{Status: UsageError, Reason: "peer mini: no answer"}, "error (peer mini: no answer)"},
	} {
		code, out, errOut := runWith(Options{Jobs: &fakeJobs{usage: c.usage}}, "show", "job-aaaaaaaaaa")
		if code != 0 || !strings.Contains(out, c.want) || strings.Contains(out, "total") {
			t.Errorf("%s: exit %d: %s%s", c.want, code, out, errOut)
		}
	}
}

func TestShowPrintsTheTokensWithoutControlCharacters(t *testing.T) {
	_, out, _ := runWith(Options{Jobs: &fakeJobs{usage: JobUsage{Status: UsageNotObservable, Reason: "bad\x1b[2Jreason"}}}, "show", "job-aaaaaaaaaa")
	if strings.ContainsRune(out, 0x1b) {
		t.Errorf("an escape reached the terminal: %q", out)
	}
	_, out, _ = runWith(Options{Jobs: &fakeJobs{usage: JobUsage{Status: UsageOK, Models: []ModelUsage{{Model: "m\x1b[2J"}}}}}, "show", "job-aaaaaaaaaa")
	if strings.ContainsRune(out, 0x1b) {
		t.Errorf("an escape in a model name reached the terminal: %q", out)
	}
}

func TestShowJSONCarriesTheUsageAndNoFigureThatIsNotThere(t *testing.T) {
	code, out, errOut := runWith(Options{Jobs: &fakeJobs{usage: okUsage()}}, "show", "--json", "job-aaaaaaaaaa")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var got struct {
		ID    string `json:"id"`
		Usage struct {
			Status string `json:"status"`
			Models []map[string]any
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.ID != "job-aaaaaaaaaa" || got.Usage.Status != "ok" || len(got.Usage.Models) != 2 {
		t.Fatalf("%v: %s", err, out)
	}
	if _, has := got.Usage.Models[1]["cache_read"]; has {
		t.Errorf("a missing figure is in the JSON: %v", got.Usage.Models[1])
	}
}

func TestPsWithoutUsageDoesNotChange(t *testing.T) {
	f := &fakeJobs{list: JobList{Jobs: []JobView{{ID: "job-aaaaaaaaaa", Peer: "laptop", State: "running"}}}, usage: okUsage()}
	_, out, _ := runWith(Options{Jobs: f}, "ps", "--json")
	if strings.Contains(out, "usage") {
		t.Errorf("ps --json carries usage without being asked: %s", out)
	}
}

func TestPsUsageJSONAddsTheUsageOfEachJobAndKeepsUnreachable(t *testing.T) {
	f := &fakeJobs{
		list:  JobList{Jobs: []JobView{{ID: "job-aaaaaaaaaa", Peer: "laptop", State: "running"}}, Unreachable: []UnreachablePeer{{Peer: "off", Problem: "offline"}}},
		usage: JobUsage{Status: UsageNotObservable, Reason: "the Job has no session"},
	}
	code, out, errOut := runWith(Options{Jobs: f}, "ps", "--json", "--usage", "--peer", "laptop")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var got UsageList
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Jobs) != 1 || got.Jobs[0].ID != "job-aaaaaaaaaa" || got.Jobs[0].Usage.Status != UsageNotObservable || got.Jobs[0].Usage.Models != nil {
		t.Errorf("jobs = %+v", got.Jobs)
	}
	if len(got.Unreachable) != 1 || f.listed != "laptop" {
		t.Errorf("unreachable = %+v, listed %q", got.Unreachable, f.listed)
	}
	if !strings.Contains(out, `"usage":{"status":"not_observable","reason":"the Job has no session"}`) {
		t.Errorf("a not observable usage carries figures: %s", out)
	}
}

func TestPsUsageNeedsJSON(t *testing.T) {
	code, _, errOut := runWith(Options{Jobs: &fakeJobs{}}, "ps", "--usage")
	if code == 0 || !strings.Contains(errOut, "--json") {
		t.Errorf("exit %d: %s", code, errOut)
	}
}
