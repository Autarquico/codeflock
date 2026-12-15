package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/domain"
)

// scripted answers the pages of a conversation one after another (a function
// each, so a page can be an error) and the states of the Job one per Show.
type scripted struct {
	*fakeJobs
	pages  []func() (TranscriptPage, error)
	afters []string
	states []JobView
	shows  int
}

func page(next string, eof bool, es ...TranscriptEntry) func() (TranscriptPage, error) {
	return func() (TranscriptPage, error) { return TranscriptPage{Entries: es, Next: next, EOF: eof}, nil }
}

func failing(err error) func() (TranscriptPage, error) {
	return func() (TranscriptPage, error) { return TranscriptPage{}, err }
}

func (s *scripted) Transcript(_ context.Context, _, after string) (TranscriptPage, error) {
	s.afters = append(s.afters, after)
	if len(s.pages) == 0 {
		return TranscriptPage{}, errors.New("asked more pages than scripted")
	}
	p := s.pages[0]
	s.pages = s.pages[1:]
	return p()
}

func (s *scripted) Show(context.Context, string) (JobView, error) {
	v := s.states[min(s.shows, len(s.states)-1)]
	s.shows++
	return v, nil
}

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func entry(role, text string) TranscriptEntry { return TranscriptEntry{At: t0, Role: role, Text: text} }

func reset() error {
	return domain.NewError(domain.CodeTranscriptReset, "the cursor is not valid", nil)
}

func TestTranscriptPrintsEachEntryWithRoleToolAndPrintableText(t *testing.T) {
	s := &scripted{fakeJobs: &fakeJobs{}, pages: []func() (TranscriptPage, error){
		page("c1", false,
			entry("user", "hola\x1b[31m\nsegunda"),
			TranscriptEntry{At: t0, Role: "tool_call", CallID: "x", Tool: "Bash", Outcome: "unknown", Text: "ls"}),
		page("c2", true,
			TranscriptEntry{At: t0, Role: "tool_result", CallID: "x", Outcome: "error", Text: "boom"},
			TranscriptEntry{Role: "other", Kind: "line_too_large"},
			TranscriptEntry{At: t0, Role: "other", Kind: "entries_omitted"},
			TranscriptEntry{At: t0, Role: "other", Kind: "weird\x07type"}),
	}}
	code, out, errOut := runWith(Options{Jobs: s}, "transcript", "job-aaaaaaaaaa")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if strings.ContainsAny(out, "\x1b\x07") {
		t.Errorf("control characters reach the terminal: %q", out)
	}
	for _, want := range []string{
		"user  hola[31m", "  segunda", "tool_call Bash [unknown]  ls",
		"tool_result Bash [error]  boom", // the tool of its call, from the page before
		"[a line too large to show was skipped]", "[more entries of this line were left out]", "other weirdtype",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "line too large") && strings.Contains(l, "0001") {
			t.Errorf("a date for an entry without one: %q", l)
		}
	}
	if got := strings.Join(s.afters, ","); got != ",c1" {
		t.Errorf("cursors asked = %q", got)
	}
}

func TestTranscriptJSONIsOneEntryPerLine(t *testing.T) {
	s := &scripted{fakeJobs: &fakeJobs{}, pages: []func() (TranscriptPage, error){
		page("c1", false, TranscriptEntry{At: t0, Role: "tool_call", CallID: "x", Tool: "Bash", Outcome: "unknown"}),
		page("c2", true, TranscriptEntry{At: t0, Role: "tool_result", CallID: "x", Outcome: "ok", Text: "a\nb"}),
	}}
	_, out, _ := runWith(Options{Jobs: s}, "transcript", "--json", "job-aaaaaaaaaa")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %d:\n%s", len(lines), out)
	}
	var got TranscriptEntry
	if err := json.Unmarshal([]byte(lines[1]), &got); err != nil || got.Tool != "Bash" || got.Text != "a\nb" {
		t.Errorf("second entry = %+v, %v", got, err)
	}
}

func TestToolsCountsCallsByToolWithTheOutcomeOfTheirResultsOnLaterPages(t *testing.T) {
	s := &scripted{fakeJobs: &fakeJobs{}, pages: []func() (TranscriptPage, error){
		page("c1", false,
			TranscriptEntry{Role: "tool_call", CallID: "1", Tool: "Bash", Outcome: "unknown"},
			TranscriptEntry{Role: "tool_call", CallID: "2", Tool: "Bash", Outcome: "unknown"},
			TranscriptEntry{Role: "tool_call", CallID: "3", Tool: "Read", Outcome: "unknown"}),
		page("c2", true,
			TranscriptEntry{Role: "tool_result", CallID: "1", Outcome: "ok"},
			TranscriptEntry{Role: "tool_result", CallID: "2", Outcome: "error"},
			TranscriptEntry{Role: "tool_result", CallID: "9", Outcome: "ok"},
			entry("user", "not a call")),
	}}
	_, out, _ := runWith(Options{Jobs: s}, "transcript", "--tools", "--json", "job-aaaaaaaaaa")
	var got ToolReport
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := []ToolCount{{Tool: "", OK: 1}, {Tool: "Bash", OK: 1, Error: 1}, {Tool: "Read", Unknown: 1}}
	if len(got.Tools) != 3 || got.Tools[0] != want[0] || got.Tools[1] != want[1] || got.Tools[2] != want[2] {
		t.Errorf("report = %+v, want %+v", got.Tools, want)
	}
	s.pages = []func() (TranscriptPage, error){page("c", true, TranscriptEntry{Role: "tool_call", CallID: "1", Tool: "Bash", Outcome: "ok"})}
	_, out, _ = runWith(Options{Jobs: s}, "transcript", "--tools", "job-aaaaaaaaaa")
	if !strings.Contains(out, "TOOL") || !strings.Contains(out, "Bash") {
		t.Errorf("table = %q", out)
	}
}

func TestToolsDoesNotCombineWithFollow(t *testing.T) {
	code, _, errOut := runWith(Options{Jobs: &fakeJobs{}}, "transcript", "--tools", "--follow", "job-aaaaaaaaaa")
	if code == 0 || !strings.Contains(errOut, "--follow") {
		t.Errorf("code %d, %q", code, errOut)
	}
}

func TestTranscriptStartsOverAtMostThreeTimesThenFails(t *testing.T) {
	s := &scripted{fakeJobs: &fakeJobs{}, pages: []func() (TranscriptPage, error){
		page("c1", false, entry("user", "uno")),
		failing(reset()), // 1
		page("c1", false, entry("user", "uno")),
		failing(reset()), // 2
		failing(reset()), // 3
		failing(reset()), // 4: fails
	}}
	code, _, errOut := runWith(Options{Jobs: s}, "transcript", "job-aaaaaaaaaa")
	if code == 0 || !strings.Contains(errOut, string(domain.CodeTranscriptReset)) {
		t.Errorf("code %d, %q", code, errOut)
	}
	if got := strings.Join(s.afters, ","); got != ",c1,,c1,," {
		t.Errorf("cursors asked = %q", got)
	}
}

func TestTranscriptRecoversFromAReset(t *testing.T) {
	s := &scripted{fakeJobs: &fakeJobs{}, pages: []func() (TranscriptPage, error){
		failing(reset()), page("c", true, entry("user", "uno")),
	}}
	code, out, errOut := runWith(Options{Jobs: s}, "transcript", "job-aaaaaaaaaa")
	if code != 0 || !strings.Contains(out, "uno") || !strings.Contains(errOut, "starting over") {
		t.Errorf("code %d, %q, %q", code, out, errOut)
	}
}

func TestAFailedPagePrintsNothingOfItAndNotSharedKeepsItsCode(t *testing.T) {
	notShared := domain.NewError(domain.CodeTranscriptNotShared, "this peer does not share its transcripts", nil)
	s := &scripted{fakeJobs: &fakeJobs{}, pages: []func() (TranscriptPage, error){failing(notShared)}}
	code, out, errOut := runWith(Options{Jobs: s}, "transcript", "job-aaaaaaaaaa")
	if code == 0 || out != "" || !strings.Contains(errOut, string(domain.CodeTranscriptNotShared)) {
		t.Errorf("code %d, out %q, err %q", code, out, errOut)
	}
	hostile := errors.New("protocol: transcript page too large")
	s = &scripted{fakeJobs: &fakeJobs{}, pages: []func() (TranscriptPage, error){page("c1", false, entry("user", "uno")), failing(hostile)}}
	_, out, _ = runWith(Options{Jobs: s}, "transcript", "job-aaaaaaaaaa")
	if strings.Count(out, "\n") != 1 {
		t.Errorf("out = %q", out)
	}
}

func follower(s *scripted, ticks *int, wait func(context.Context) error) *transcriptRun {
	return &transcriptRun{jobs: s, id: "job-aaaaaaaaaa", out: &bytes.Buffer{}, notes: &bytes.Buffer{}, tools: map[string]string{}, wait: func(ctx context.Context) error {
		*ticks++
		return wait(ctx)
	}}
}

func TestFollowAsksAgainFromNextWhileRunningAndStopsWhenTheJobEnds(t *testing.T) {
	s := &scripted{
		fakeJobs: &fakeJobs{},
		states:   []JobView{{State: "running"}, {State: "waiting"}, {State: "done"}},
		pages: []func() (TranscriptPage, error){
			page("c1", true, entry("user", "uno")),
			page("c1", true), // nothing new
			page("c2", true, entry("assistant", "dos")),
		},
	}
	ticks := 0
	r := follower(s, &ticks, func(context.Context) error { return nil })
	if err := r.follow(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.afters, ","); got != ",c1,c1" || ticks != 2 {
		t.Errorf("cursors %q, ticks %d", got, ticks)
	}
	if out := r.out.(*bytes.Buffer).String(); !strings.Contains(out, "uno") || !strings.Contains(out, "dos") {
		t.Errorf("out = %q", out)
	}
}

func TestFollowStopsOnAMovedJobSayingWhere(t *testing.T) {
	s := &scripted{
		fakeJobs: &fakeJobs{},
		states:   []JobView{{State: "running"}, {State: "moved", MovedTo: "mini"}},
		pages:    []func() (TranscriptPage, error){page("c1", true, entry("user", "uno"))},
	}
	ticks := 0
	r := follower(s, &ticks, func(context.Context) error { return nil })
	if err := r.follow(t.Context()); err != nil {
		t.Fatal(err)
	}
	if notes := r.notes.(*bytes.Buffer).String(); !strings.Contains(notes, "moved to mini") || !strings.Contains(notes, "cflk transcript --follow job-aaaaaaaaaa") {
		t.Errorf("notes = %q", notes)
	}
	if len(s.afters) != 1 {
		t.Errorf("asked %d pages after the move", len(s.afters))
	}
}

func TestFollowEndsQuietlyOnCtrlC(t *testing.T) {
	s := &scripted{
		fakeJobs: &fakeJobs{},
		states:   []JobView{{State: "running"}},
		pages:    []func() (TranscriptPage, error){page("c1", true, entry("user", "uno"))},
	}
	ctx, cancel := context.WithCancel(t.Context())
	ticks := 0
	r := follower(s, &ticks, func(ctx context.Context) error { cancel(); return ctx.Err() })
	if err := r.follow(ctx); err != nil {
		t.Errorf("err = %v", err)
	}
}

func TestFollowShowsWhatTheJobWroteBeforeItStopped(t *testing.T) {
	s := &scripted{
		fakeJobs: &fakeJobs{},
		states:   []JobView{{State: "stopped"}},
		pages:    []func() (TranscriptPage, error){page("c1", true, entry("user", "last words"))},
	}
	ticks := 0
	r := follower(s, &ticks, func(context.Context) error { return nil })
	if err := r.follow(t.Context()); err != nil || ticks != 0 || !strings.Contains(r.out.(*bytes.Buffer).String(), "last words") {
		t.Errorf("err %v, ticks %d, out %q", err, ticks, r.out)
	}
}
