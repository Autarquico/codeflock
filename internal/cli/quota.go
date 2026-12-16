package cli

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The statuses of the quota of a harness.
const (
	QuotaOK          = "ok"
	QuotaUnknown     = "unknown"
	QuotaUnsupported = "unsupported"
)

// quotaStale is how old an observation is before it is not shown as current.
const quotaStale = time.Hour

// Quota is the quota of the harnesses of a peer, as the peer says it: the
// object `peers --json` and the MCP tool peers_quota carry.
type Quota struct {
	Harnesses []HarnessQuota `json:"harnesses"`
}

// HarnessQuota is the quota of one harness; Windows and ObservedAt are there
// when Status is ok, Reason when it is not.
type HarnessQuota struct {
	Harness    string        `json:"harness"`
	Status     string        `json:"status"`
	Reason     string        `json:"reason,omitempty"`
	Source     string        `json:"source"`
	Windows    []QuotaWindow `json:"windows,omitempty"`
	ObservedAt string        `json:"observed_at,omitempty"`
}

// QuotaWindow is how full one window is; ResetsAt and ObservedAt are RFC 3339.
type QuotaWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int     `json:"window_minutes"`
	ResetsAt      string  `json:"resets_at,omitempty"`
	Clamped       bool    `json:"clamped,omitempty"`
}

// quotaText is the QUOTA cell of a peer at time now: `-` when there is nothing
// to say, else one entry per harness.
func quotaText(q *Quota, now time.Time) string {
	if q == nil || len(q.Harnesses) == 0 {
		return "-"
	}
	parts := make([]string, len(q.Harnesses))
	for i, h := range q.Harnesses {
		parts[i] = harnessQuotaText(h, now)
	}
	return printable(strings.Join(parts, "; "))
}

func harnessQuotaText(h HarnessQuota, now time.Time) string {
	switch h.Status {
	case QuotaOK:
		return okQuotaText(h, now)
	case QuotaUnsupported:
		return h.Harness + " unsupported"
	}
	return fmt.Sprintf("%s unknown (%s)", h.Harness, h.Reason)
}

type quotaShown struct {
	text  string
	used  float64
	reset bool
}

// orderedWindows are the windows that have not reset, the fullest first, then
// the ones that have, as `reiniciada`.
func orderedWindows(h HarnessQuota, now time.Time) []quotaShown {
	var windows []quotaShown
	for _, w := range h.Windows {
		label := windowLabel(w.WindowMinutes)
		if at, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil && !at.After(now) {
			windows = append(windows, quotaShown{text: "reiniciada/" + label, reset: true})
			continue
		}
		windows = append(windows, quotaShown{text: fmt.Sprintf("%s%%/%s", percent(w.UsedPercent), label), used: w.UsedPercent})
	}
	slices.SortStableFunc(windows, func(a, b quotaShown) int {
		if a.reset != b.reset {
			if a.reset {
				return 1
			}
			return -1
		}
		return cmp.Compare(b.used, a.used)
	})
	return windows
}

// okQuotaText shows the windows in the order of orderedWindows, then how old the
// observation is.
func okQuotaText(h HarnessQuota, now time.Time) string {
	windows := orderedWindows(h, now)
	texts := make([]string, len(windows))
	for i, w := range windows {
		texts[i] = w.text
	}
	return fmt.Sprintf("%s %s · %s", h.Harness, strings.Join(texts, " "), observationAge(h.ObservedAt, now))
}

// QuotaHeadline is the one figure of a harness with a quota that a narrow place
// shows: the fullest window that has not reset (or `reiniciada` when all have)
// and how old the observation is, by the same rules as `cflk peers`.
type QuotaHeadline struct {
	Used  float64 // percent of the window; 0 when Reset
	Reset bool    // every window has reset: there is no figure to show
	Age   string  // `hace 3 min`, `vieja hace 3 h`
	Stale bool    // the observation is older than an hour
}

// Percent is Used as a whole number, rounded down like `cflk peers`.
func (q QuotaHeadline) Percent() string { return percent(q.Used) }

// Headline is the headline of h at time now; false when h has no usable windows.
func (h HarnessQuota) Headline(now time.Time) (QuotaHeadline, bool) {
	if h.Status != QuotaOK {
		return QuotaHeadline{}, false
	}
	windows := orderedWindows(h, now)
	if len(windows) == 0 {
		return QuotaHeadline{}, false
	}
	first := windows[0]
	return QuotaHeadline{
		Used:  first.used,
		Reset: first.reset,
		Age:   observationAge(h.ObservedAt, now),
		Stale: observationStale(h.ObservedAt, now),
	}, true
}

// observationStale is the one rule for an old observation: more than an hour
// old. One without a date is not stale, it is `sin fecha`.
func observationStale(observedAt string, now time.Time) bool {
	at, err := time.Parse(time.RFC3339, observedAt)
	return err == nil && now.Sub(at) > quotaStale
}

// observationAge is `hace 3 min`, or `vieja hace 3 h` when the observation is
// more than an hour old.
func observationAge(observedAt string, now time.Time) string {
	at, err := time.Parse(time.RFC3339, observedAt)
	if err != nil {
		return "sin fecha"
	}
	age := max(now.Sub(at), 0)
	var text string
	switch {
	case age < time.Minute:
		text = "hace <1 min"
	case age < time.Hour:
		text = fmt.Sprintf("hace %d min", age/time.Minute)
	case age < 48*time.Hour:
		text = fmt.Sprintf("hace %d h", age/time.Hour)
	default:
		text = fmt.Sprintf("hace %d d", age/(24*time.Hour))
	}
	if observationStale(observedAt, now) {
		return "vieja " + text
	}
	return text
}

// windowLabel is a window as `7d`, `5h` or `90m`.
func windowLabel(minutes int) string {
	switch {
	case minutes%(24*60) == 0:
		return fmt.Sprintf("%dd", minutes/(24*60))
	case minutes%60 == 0:
		return fmt.Sprintf("%dh", minutes/60)
	}
	return fmt.Sprintf("%dm", minutes)
}

// percent is a whole number, rounded down so that 99.6 is never shown as full.
func percent(v float64) string { return strconv.Itoa(int(v)) }
