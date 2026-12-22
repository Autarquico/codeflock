package cli

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

var quotaNow = time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) string      { return quotaNow.Add(-d).Format(time.RFC3339) }
func inFuture(d time.Duration) string { return quotaNow.Add(d).Format(time.RFC3339) }

func codexQuota(observed string, windows ...QuotaWindow) HarnessQuota {
	return HarnessQuota{Harness: "codex", Status: QuotaOK, Source: "harness", Windows: windows, ObservedAt: observed}
}

func TestQuotaTextFollowsThePresentationRules(t *testing.T) {
	week := QuotaWindow{UsedPercent: 71, WindowMinutes: 10080, ResetsAt: inFuture(48 * time.Hour)}
	fiveHours := QuotaWindow{UsedPercent: 42, WindowMinutes: 300, ResetsAt: inFuture(time.Hour)}
	for name, tc := range map[string]struct {
		q    *Quota
		want string
	}{
		"nothing":         {nil, "-"},
		"no harness":      {&Quota{}, "-"},
		"fullest first":   {&Quota{Harnesses: []HarnessQuota{codexQuota(ago(3*time.Minute), fiveHours, week)}}, "codex 71%/7d 42%/5h · hace 3 min"},
		"already ordered": {&Quota{Harnesses: []HarnessQuota{codexQuota(ago(30*time.Second), week, fiveHours)}}, "codex 71%/7d 42%/5h · hace <1 min"},
		"a reset window has no percentage and goes last": {&Quota{Harnesses: []HarnessQuota{
			codexQuota(ago(5*time.Minute), QuotaWindow{UsedPercent: 99, WindowMinutes: 300, ResetsAt: ago(time.Second)}, week),
		}}, "codex 71%/7d reiniciada/5h · hace 5 min"},
		"a window that resets now has reset": {&Quota{Harnesses: []HarnessQuota{
			codexQuota(ago(time.Minute), QuotaWindow{UsedPercent: 5, WindowMinutes: 90, ResetsAt: quotaNow.Format(time.RFC3339)}),
		}}, "codex reiniciada/90m · hace 1 min"},
		"a window that does not say when it resets is not reset": {&Quota{Harnesses: []HarnessQuota{
			codexQuota(ago(time.Minute), QuotaWindow{UsedPercent: 5.9, WindowMinutes: 300}),
		}}, "codex 5%/5h · hace 1 min"},
		"an hour is current":            {&Quota{Harnesses: []HarnessQuota{codexQuota(ago(time.Hour), fiveHours)}}, "codex 42%/5h · hace 1 h"},
		"more than an hour is old":      {&Quota{Harnesses: []HarnessQuota{codexQuota(ago(time.Hour+time.Second), fiveHours)}}, "codex 42%/5h · vieja hace 1 h"},
		"old by days":                   {&Quota{Harnesses: []HarnessQuota{codexQuota(ago(3*24*time.Hour), fiveHours)}}, "codex 42%/5h · vieja hace 3 d"},
		"observed in the future":        {&Quota{Harnesses: []HarnessQuota{codexQuota(inFuture(time.Hour), fiveHours)}}, "codex 42%/5h · hace <1 min"},
		"an observation without a date": {&Quota{Harnesses: []HarnessQuota{codexQuota("", fiveHours)}}, "codex 42%/5h · sin fecha"},
		"unsupported": {&Quota{Harnesses: []HarnessQuota{
			{Harness: "claude", Status: QuotaUnsupported, Reason: "no file", Source: "harness"},
		}}, "claude unsupported (no file)"},
		"unsupported without a reason": {&Quota{Harnesses: []HarnessQuota{
			{Harness: "claude", Status: QuotaUnsupported, Source: "harness"},
		}}, "claude unsupported"},
		"unknown with its reason": {&Quota{Harnesses: []HarnessQuota{
			{Harness: "codex", Status: QuotaUnknown, Reason: "formato desconocido", Source: "harness"},
		}}, "codex unknown (formato desconocido)"},
		"two harnesses": {&Quota{Harnesses: []HarnessQuota{
			{Harness: "claude", Status: QuotaUnsupported, Reason: "r", Source: "harness"},
			codexQuota(ago(2*time.Minute), week),
		}}, "claude unsupported (r); codex 71%/7d · hace 2 min"},
		"text from a peer is printable": {&Quota{Harnesses: []HarnessQuota{
			{Harness: "co\x1b[2Jdex", Status: QuotaUnknown, Reason: "a\x1b]0;x\x07b\nc", Source: "harness"},
		}}, "co[2Jdex unknown (a]0;xbc)"},
	} {
		if got := quotaText(tc.q, quotaNow); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestShownWindows(t *testing.T) {
	window := func(used float64, minutes int, resets string) QuotaWindow {
		return QuotaWindow{UsedPercent: used, WindowMinutes: minutes, ResetsAt: resets}
	}
	later, now := inFuture(time.Hour), quotaNow.Format(time.RFC3339)
	for name, tc := range map[string]struct {
		windows []QuotaWindow
		want    []ShownWindow
	}{
		"99.6 is not full": {
			[]QuotaWindow{window(99.6, 300, later)},
			[]ShownWindow{{Label: "5h", Percent: "99", Used: 99.6}},
		},
		"a tie keeps the order of the peer": {
			[]QuotaWindow{window(40, 10080, later), window(40, 300, later)},
			[]ShownWindow{{Label: "7d", Percent: "40", Used: 40}, {Label: "5h", Percent: "40", Used: 40}},
		},
		"a reset exactly at now": {
			[]QuotaWindow{window(90, 300, now), window(10, 10080, later)},
			[]ShownWindow{{Label: "7d", Percent: "10", Used: 10}, {Label: "5h", Reset: true}},
		},
		"all windows reset": {
			[]QuotaWindow{window(90, 300, now), window(50, 10080, ago(time.Hour))},
			[]ShownWindow{{Label: "5h", Reset: true}, {Label: "7d", Reset: true}},
		},
	} {
		if got := codexQuota(ago(time.Minute), tc.windows...).ShownWindows(quotaNow); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestPeersHasAQuotaColumnAndDashesForThePeerThatDoesNotAnswer(t *testing.T) {
	peers := []PeerView{
		{Name: "laptop", This: true, Reachable: true, Jobs: 1, Quota: &Quota{Harnesses: []HarnessQuota{codexQuota(ago(3*time.Minute), QuotaWindow{UsedPercent: 71, WindowMinutes: 10080, ResetsAt: inFuture(time.Hour)})}}},
		{Name: "mini", Problem: "no answer"},
	}
	var out bytes.Buffer
	if err := printPeersAt(&out, peers, quotaNow); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "PEER") || !strings.Contains(lines[0], "QUOTA") {
		t.Fatalf("table:\n%s", out.String())
	}
	if !strings.Contains(lines[1], "codex 71%/7d · hace 3 min") {
		t.Errorf("laptop: %q", lines[1])
	}
	if fields := strings.Fields(lines[2]); fields[1] != "unreachable" || fields[2] != "-" || fields[3] != "-" || fields[4] != "-" || fields[5] != "-" || fields[6] != "no" {
		t.Errorf("mini: %q", lines[2])
	}
}

func TestPeersJSONCarriesTheQuotaOfEachPeer(t *testing.T) {
	peers := []PeerView{{Name: "laptop", Reachable: true, Quota: &Quota{Harnesses: []HarnessQuota{codexQuota(ago(time.Minute), QuotaWindow{UsedPercent: 100, WindowMinutes: 300, Clamped: true})}}}, {Name: "mini"}}
	raw, err := json.Marshal(peers)
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	q, _ := got[0]["quota"].(map[string]any)
	hs, _ := q["harnesses"].([]any)
	h, _ := hs[0].(map[string]any)
	ws, _ := h["windows"].([]any)
	w, _ := ws[0].(map[string]any)
	if len(hs) != 1 || h["harness"] != "codex" || h["source"] != "harness" || h["status"] != "ok" || len(ws) != 1 || w["clamped"] != true {
		t.Errorf("quota = %v", got[0]["quota"])
	}
	if _, has := got[1]["quota"]; has {
		t.Errorf("a peer that did not answer has a quota: %v", got[1])
	}
}
