package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/peer/stats"
)

var base = time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)

func summary(i int) stats.Summary {
	started, exited := base.Add(time.Duration(i)*time.Hour), base.Add(time.Duration(i)*time.Hour+time.Minute)
	return stats.Summary{
		Job: testID(i), Repo: "example.com/o/r", Harness: "claude", State: "done", Gen: 1,
		ActiveNS: int64(time.Minute), Launches: 1, Started: 1,
		Last: []stats.Launch{{StartedAt: &started, ExitedAt: &exited}},
	}
}

func statsAnswer(summaries ...stats.Summary) Response {
	if summaries == nil {
		summaries = []stats.Summary{}
	}
	return Response{Stats: &StatsResult{Count: len(summaries)}, Summaries: summaries}
}

func TestAStatsRequestCarriesOnlySince(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteRequest(&buf, Request{Op: OpStats, Since: "2026-10-01T00:00:00Z"}, nil); err != nil {
		t.Fatal(err)
	}
	req, _, err := ReadRequest(&buf)
	if err != nil || req.Since != "2026-10-01T00:00:00Z" {
		t.Fatalf("%+v %v", req, err)
	}
	if _, _, err := ReadRequest(strings.NewReader(`{"op":"stats"}` + "\n")); err != nil {
		t.Errorf("without since: %v", err)
	}
	for name, header := range map[string]string{
		"since on ps":   `{"op":"ps","since":"2026-10-01T00:00:00Z"}`,
		"since on show": `{"op":"show","job":"` + testJob + `","since":"2026-10-01T00:00:00Z"}`,
		"a date":        `{"op":"stats","since":"2026-10-01"}`,
		"since twice":   `{"op":"stats","since":"2026-10-01T00:00:00Z","since":"2026-10-01T00:00:00Z"}`,
		"null since":    `{"op":"stats","since":null}`,
		"a job":         `{"op":"stats","job":"` + testJob + `"}`,
		"unknown field": `{"op":"stats","by":"repo"}`,
		"a body":        `{"op":"stats","size":3}`,
	} {
		_, _, err := ReadRequest(strings.NewReader(header + "\n"))
		if !errors.Is(err, ErrProtocol) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAStatsRequestTakesNoBody(t *testing.T) {
	if _, _, err := ReadRequest(strings.NewReader(`{"op":"stats","size":3}` + "\nabc")); !errors.Is(err, ErrProtocol) {
		t.Errorf("%v", err)
	}
}

func TestStatsTravelInTheBodyAndSurviveTheWire(t *testing.T) {
	var buf bytes.Buffer
	want := statsAnswer(summary(1), summary(2))
	want.Stats.Truncated = true
	if err := WriteResponse(&buf, want, nil); err != nil {
		t.Fatal(err)
	}
	if header, _, _ := bytes.Cut(buf.Bytes(), []byte("\n")); len(header) > 100 {
		t.Errorf("the header carries the summaries: %d bytes", len(header))
	}
	got, _, err := ReadResponse(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := got.Expect(Request{Op: OpStats}); err != nil {
		t.Fatal(err)
	}
	if got.Stats.Count != 2 || !got.Stats.Truncated || len(got.Summaries) != 2 || got.Summaries[1].Job != testID(2) || !got.Summaries[0].Last[0].StartedAt.Equal(base.Add(time.Hour)) {
		t.Errorf("got %+v", got)
	}
	var empty bytes.Buffer
	if err := WriteResponse(&empty, statsAnswer(), nil); err != nil {
		t.Fatal(err)
	}
	if got, _, err := ReadResponse(&empty); err != nil || got.Summaries == nil || len(got.Summaries) != 0 {
		t.Errorf("an empty answer: %+v %v", got, err)
	}
}

func TestOnlyStatsIsAnsweredWithStatsAndStatsWithNothingElse(t *testing.T) {
	ok := statsAnswer(summary(1))
	if err := ok.Expect(Request{Op: OpPS}); err == nil {
		t.Error("stats answered a ps")
	}
	if err := ok.Expect(Request{Op: OpHello}); err == nil {
		t.Error("stats answered a hello")
	}
	if err := ok.Expect(Request{Op: OpScreen, Job: testJob}); err == nil {
		t.Error("stats answered a screen")
	}
	for name, resp := range map[string]Response{
		"a hello":   {Hello: &Hello{Name: "x", Version: "1"}},
		"a listing": {Jobs: []JobView{}},
		"a job":     {Job: &JobView{ID: testJob, State: "done"}},
		"nothing":   {},
	} {
		if err := resp.Expect(Request{Op: OpStats}); err == nil {
			t.Errorf("%s answered a stats", name)
		}
	}
	both := statsAnswer(summary(1))
	both.Hello = &Hello{Name: "x", Version: "1"}
	if err := both.Validate(); err == nil {
		t.Error("a response with stats and a hello")
	}
	var buf bytes.Buffer
	withJobs := statsAnswer(summary(1))
	withJobs.Jobs = []JobView{}
	if err := WriteResponse(&buf, withJobs, nil); err == nil {
		t.Error("stats and a listing were written")
	}
}

func hostile(mutate func(*stats.Summary)) stats.Summary {
	s := summary(1)
	mutate(&s)
	return s
}

// Scenario: Registro hostil.
func TestAPeerThatAnswersAHostileSummaryIsAProtocolError(t *testing.T) {
	before := base.Add(-time.Hour)
	seventeen := make([]stats.Launch, 17)
	cases := map[string]stats.Summary{
		"an id that is not a Job's":      hostile(func(s *stats.Summary) { s.Job = "../../etc" }),
		"a state that does not exist":    hostile(func(s *stats.Summary) { s.State = "exploded" }),
		"a repo of 5 KiB":                hostile(func(s *stats.Summary) { s.Repo = "example.com/o/" + strings.Repeat("r", 5<<10) }),
		"a repo that is a path":          hostile(func(s *stats.Summary) { s.Repo = "../x" }),
		"a harness with a newline":       hostile(func(s *stats.Summary) { s.Harness = "claude\nroot" }),
		"an end before the start":        hostile(func(s *stats.Summary) { s.Last[0].ExitedAt = &before }),
		"17 recent launches":             hostile(func(s *stats.Summary) { s.Last, s.Launches, s.Started = seventeen, 17, 17 }),
		"a negative launches":            hostile(func(s *stats.Summary) { s.Launches = -1 }),
		"a negative active time":         hostile(func(s *stats.Summary) { s.ActiveNS = -1 }),
		"an absurd active time":          hostile(func(s *stats.Summary) { s.ActiveNS = 1 << 62 }),
		"more started than launches":     hostile(func(s *stats.Summary) { s.Started = 2 }),
		"more recent than launches":      hostile(func(s *stats.Summary) { s.Launches, s.Started = 0, 0 }),
		"a moved flag that lies":         hostile(func(s *stats.Summary) { s.Moved = true }),
		"a signal that is a command":     hostile(func(s *stats.Summary) { s.Last[0].Signal = "$(rm -rf /)" }),
		"a negative gen":                 hostile(func(s *stats.Summary) { s.Gen = -1 }),
		"a summary with no recent field": hostile(func(s *stats.Summary) { s.Last = nil }),
	}
	for name, s := range cases {
		var buf bytes.Buffer
		if err := WriteResponse(&buf, statsAnswer(s), nil); err != nil {
			t.Fatalf("%s: the writer refused what the reader should: %v", name, err)
		}
		if _, _, err := ReadResponse(&buf); !errors.Is(err, ErrProtocol) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func rawStats(count int, body string) *bytes.Buffer {
	header, _ := json.Marshal(map[string]any{"stats": map[string]any{"count": count, "truncated": false}, "size": len(body)})
	return bytes.NewBufferString(string(header) + "\n" + body)
}

func TestTheBodyOfStatsIsReadAsStrictlyAsAHeader(t *testing.T) {
	good := func() map[string]any {
		return map[string]any{"job": testID(1), "repo": "example.com/o/r", "harness": "claude", "state": "done", "gen": 1, "moved": false, "active_ns": 0, "launches": 0, "started": 0, "last": []any{}}
	}
	encode := func(m map[string]any) string { raw, _ := json.Marshal([]any{m}); return string(raw) }
	if _, _, err := ReadResponse(rawStats(1, encode(good()))); err != nil {
		t.Fatalf("the control case: %v", err)
	}
	with := func(key string, value any) string { m := good(); m[key] = value; return encode(m) }
	for name, body := range map[string]string{
		"an unknown field":               with("transcript", "x"),
		"a field in the wrong case":      strings.Replace(encode(good()), `"job"`, `"Job"`, 1),
		"a null":                         with("repo", nil),
		"a date that is not RFC":         with("created_at", "yesterday"),
		"a date of numbers":              with("created_at", 1700000000),
		"a launch with an unknown field": with("last", []any{map[string]any{"started_at": "2026-11-03T10:00:00Z", "pid": 1}}),
		"a launch that is a string":      with("last", []any{"x"}),
		"not an array":                   `{"job":"x"}`,
		"data after":                     encode(good()) + "[]",
		"the same Job twice":             "[" + strings.Trim(encode(good()), "[]") + "," + strings.Trim(encode(good()), "[]") + "]",
		"a null body":                    `null`,
	} {
		if _, _, err := ReadResponse(rawStats(1, body)); !errors.Is(err, ErrProtocol) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := ReadResponse(rawStats(2, encode(good()))); !errors.Is(err, ErrProtocol) {
		t.Errorf("a count that is not the number of summaries: %v", err)
	}
	if _, _, err := ReadResponse(strings.NewReader(`{"stats":{"count":0,"truncated":false}}` + "\n")); !errors.Is(err, ErrProtocol) {
		t.Errorf("stats without a body: %v", err)
	}
	if _, _, err := ReadResponse(strings.NewReader(`{"stats":{"count":0,"truncated":false,"extra":1},"size":2}` + "\n[]")); !errors.Is(err, ErrProtocol) {
		t.Errorf("an unknown field in the result: %v", err)
	}
	if _, _, err := ReadResponse(strings.NewReader(fmt.Sprintf(`{"stats":{"count":%d,"truncated":false},"size":2}`+"\n[]", MaxListedJobs+1))); !errors.Is(err, ErrProtocol) {
		t.Errorf("a count over the limit: %v", err)
	}
}

func TestAStatsBodyIsBoundedLikeAListing(t *testing.T) {
	resp, _, err := ReadResponse(strings.NewReader(fmt.Sprintf(`{"stats":{"count":0,"truncated":false},"size":%d}`+"\n", MaxListBody+1)))
	if err == nil || !errors.Is(err, ErrProtocol) || resp.Stats != nil {
		t.Errorf("a body over the limit: %v", err)
	}
}

func TestMaxListedSummariesOfTheWorstSizeFitTheBody(t *testing.T) {
	worst := make([]stats.Summary, MaxListedJobs)
	for i := range worst {
		s := summary(i)
		s.Repo = "example.com/" + strings.Repeat("o", 479) + "/" + strings.Repeat("r", 20)
		s.Launches, s.Started = 999_999, 999_999
		s.Last = nil
		for k := range stats.MaxLast {
			start, end, code := base.Add(time.Duration(k)*time.Hour+123456789), base.Add(time.Duration(k)*time.Hour+time.Minute+123456789), -255
			s.Last = append(s.Last, stats.Launch{StartedAt: &start, ExitedAt: &end, ExitCode: &code, Signal: "SIGKILL"})
		}
		created := base
		s.CreatedAt, s.CleanedAt = &created, &created
		worst[i] = s
	}
	var buf bytes.Buffer
	if err := WriteResponse(&buf, statsAnswer(worst...), nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadResponse(&buf); err != nil {
		t.Fatal(err)
	}
	if err := WriteResponse(&buf, statsAnswer(append(worst, summary(5000))...), nil); err == nil {
		t.Error("more summaries than the limit were written")
	}
}

func TestAPageHoldsTheValidOnesNewestFirstAndSaysWhenItCutSome(t *testing.T) {
	all := make([]stats.Summary, 0, MaxListedJobs+3)
	for i := range MaxListedJobs + 2 {
		all = append(all, summary(i))
	}
	all = append(all, hostile(func(s *stats.Summary) { s.State = "exploded" }))
	page, truncated := Page(all)
	if !truncated || len(page) != MaxListedJobs {
		t.Fatalf("%d summaries, truncated %v", len(page), truncated)
	}
	if page[0].Job != testID(MaxListedJobs+1) || page[1].Job != testID(MaxListedJobs) {
		t.Errorf("not newest first: %s %s", page[0].Job, page[1].Job)
	}
	for _, s := range page {
		if s.Job == testID(0) || s.Job == testID(1) {
			t.Errorf("an old Job stayed while newer ones were cut: %s", s.Job)
		}
	}
	if page, truncated := Page(nil); page == nil || truncated {
		t.Errorf("an empty page: %v %v", page, truncated)
	}
}
