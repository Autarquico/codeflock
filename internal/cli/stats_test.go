package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func rate(r float64) *float64 { return &r }

var sampleReport = StatsReport{
	By: "harness", Groups: []StatsGroup{
		{
			Key: "claude", Jobs: 11, States: map[string]int{"done": 6, "failed": 2, "stopped": 3}, Finished: 8, Success: rate(0.75),
			DurationJobs: 11, ActiveP50NS: int64(90 * time.Second), ActiveP95NS: int64(20 * time.Minute), Launches: 14, LaunchesPerJob: 14.0 / 11,
			NotStarted: 1, PartialDuration: 2, ApproxDate: 11,
		},
		{Key: "codex", Jobs: 3, States: map[string]int{"done": 3}, Finished: 3, SmallSample: true, Launches: 3, LaunchesPerJob: 1},
	}, TruncatedPeers: []string{"mini"},
	Unreachable: []UnreachablePeer{{Peer: "studio", Problem: "offline (Tailscale)"}},
}

func TestStatsPrintsOneRowPerGroupWithItsMarksAndTheSilentPeers(t *testing.T) {
	f := &fakeJobs{report: sampleReport}
	code, out, _ := runWith(Options{Jobs: f}, "stats", "--by", "harness")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	rows := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 {
			rows[fields[0]] = line
		}
	}
	if !strings.HasPrefix(rows["HARNESS"], "HARNESS") {
		t.Errorf("the header does not name the grouping:\n%s", out)
	}
	for _, want := range []string{"11", "6/8", "75%", "1m30s", "20m0s", "1.3", "2 partial duration", "11 approximate date", "1 launches did not start"} {
		if !strings.Contains(rows["claude"], want) {
			t.Errorf("claude row lacks %q: %q", want, rows["claude"])
		}
	}
	if !strings.Contains(rows["codex"], "small sample (3 finished)") || strings.Contains(rows["codex"], "%") {
		t.Errorf("codex row: %q", rows["codex"])
	}
	for _, want := range []string{"partial: mini has more Jobs", "unreachable: studio (offline (Tailscale))"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if f.statsReq.By != "harness" || !f.statsReq.Since.IsZero() {
		t.Errorf("request = %+v", f.statsReq)
	}
}

func TestStatsJSONIsOneValueWithTheGroupsAndEveryListEvenWhenEmpty(t *testing.T) {
	_, out, _ := runWith(Options{Jobs: &fakeJobs{report: sampleReport}}, "stats", "--json")
	var got StatsReport
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got.Groups) != 2 || *got.Groups[0].Success != 0.75 || got.Groups[1].Success != nil || len(got.Unreachable) != 1 {
		t.Fatalf("%q: %v", out, err)
	}
	_, out, _ = runWith(Options{Jobs: &fakeJobs{}}, "stats", "--json")
	for _, key := range []string{`"groups":[]`, `"unreachable":[]`, `"truncated_peers":[]`} {
		if !strings.Contains(out, key) {
			t.Errorf("%s missing from %s", key, out)
		}
	}
	_, out, _ = runWith(Options{Jobs: &fakeJobs{}}, "stats")
	if !strings.Contains(out, "no Jobs") {
		t.Errorf("empty table: %q", out)
	}
}

func TestStatsSinceIsTurnedIntoAMomentAndBadFlagsAreUsageErrors(t *testing.T) {
	f := &fakeJobs{}
	before := time.Now()
	if code, _, _ := runWith(Options{Jobs: f}, "stats", "--since", "30d"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := before.AddDate(0, 0, -30); f.statsReq.Since.Before(got.Add(-time.Minute)) || f.statsReq.Since.After(got.Add(time.Minute)) {
		t.Errorf("since = %v, want about %v", f.statsReq.Since, got)
	}
	for _, args := range [][]string{{"stats", "--by", "color"}, {"stats", "--since", "last week"}, {"stats", "extra"}} {
		code, _, _ := runWith(Options{Jobs: &fakeJobs{}}, args...)
		if code == 0 {
			t.Errorf("%v: accepted", args)
		}
	}
}

func TestParseSinceTakesDaysWeeksDurationsAndDates(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"":           {},
		"30d":        now.AddDate(0, 0, -30),
		"2w":         now.AddDate(0, 0, -14),
		"36h":        now.Add(-36 * time.Hour),
		"2026-11-01": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
	} {
		if got, err := parseSince(in, now); err != nil || !got.Equal(want) {
			t.Errorf("%q: %v, %v (want %v)", in, got, err, want)
		}
	}
	for _, bad := range []string{"d", "-3d", "0h", "-5h", "yesterday", "2026-13-01", "30D"} {
		if _, err := parseSince(bad, now); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestStatsIsNotImplementedWithoutJobs(t *testing.T) {
	code, out, _ := runWith(Options{}, "stats", "--json")
	if code == 0 || errorOf(t, out)["code"] != "CF_NOT_IMPLEMENTED" {
		t.Errorf("exit %d, stdout %q", code, out)
	}
}
