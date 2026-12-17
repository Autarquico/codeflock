package cli

import (
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/Autarquico/codeflock/internal/domain"
)

// The groupings of a stats.
const (
	StatsByHarness = "harness"
	StatsByPeer    = "peer"
	StatsByRepo    = "repo"
)

// StatsUnknownState is the state of a Job whose owner did not answer.
const StatsUnknownState = "unknown"

// StatsUnconfirmedState is the state of a Job only a moved pointer tells of.
const StatsUnconfirmedState = "unconfirmed"

// StatsRequest asks how the Jobs went. By is StatsByHarness, StatsByPeer,
// StatsByRepo or empty for one group; Since is the zero time for all there is.
type StatsRequest struct {
	By    string
	Since time.Time
}

// StatsGroup is the figures of the Jobs that have a key in common.
type StatsGroup struct {
	Key  string `json:"key"`
	Jobs int    `json:"jobs"`
	// States counts the Jobs by the state their owner reports.
	States map[string]int `json:"states"`
	// Finished is the Jobs done or failed, the ones a rate of success is made of;
	// Success is done / finished, absent for a small sample.
	Finished    int      `json:"finished"`
	Success     *float64 `json:"success,omitempty"`
	SmallSample bool     `json:"small_sample,omitempty"`
	// ActiveP50NS and ActiveP95NS are the percentiles of the active time of the
	// Jobs that started an agent; DurationJobs says how many those are.
	DurationJobs int   `json:"duration_jobs"`
	ActiveP50NS  int64 `json:"active_p50_ns,omitempty"`
	ActiveP95NS  int64 `json:"active_p95_ns,omitempty"`
	// PartialDuration counts the Jobs whose duration lacks the launches of a peer
	// that did not answer; ApproxDate those dated by the start of their first launch.
	PartialDuration int `json:"partial_duration,omitempty"`
	ApproxDate      int `json:"approx_date,omitempty"`
	// Launches counts every launch; NotStarted those whose agent never started,
	// Running those that have not ended in a Job that runs or waits, Unfinished
	// those that have not ended in any other.
	Launches       int     `json:"launches"`
	LaunchesPerJob float64 `json:"launches_per_job"`
	NotStarted     int     `json:"not_started,omitempty"`
	Running        int     `json:"running,omitempty"`
	Unfinished     int     `json:"unfinished,omitempty"`
}

// StatsReport is what `cflk stats` shows: the groups of the peers that answered
// and, apart from them, the peers that did not.
type StatsReport struct {
	By     string       `json:"by,omitempty"`
	Groups []StatsGroup `json:"groups"`
	// TruncatedPeers are the peers that had more Jobs than they could answer: the
	// totals are partial.
	TruncatedPeers []string          `json:"truncated_peers"`
	Unreachable    []UnreachablePeer `json:"unreachable"`
}

var sinceDays = regexp.MustCompile(`^([0-9]{1,5})([dw])$`)

// sinceOf reads the --since of stats: 30d, 2w, a Go duration (36h) or a date (2026-11-01).
func sinceOf(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if m := sinceDays.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		if m[2] == "w" {
			n *= 7
		}
		return now.AddDate(0, 0, -n), nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, nil
	}
	return time.Time{}, domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("%q is not a time to start at: use 30d, 2w, 36h or a date such as 2026-11-01", s), nil)
}

// StatsOf reads the flags a person (or a tool) gave for a stats.
func StatsOf(by, since string, now time.Time) (StatsRequest, error) {
	switch by {
	case "", StatsByHarness, StatsByPeer, StatsByRepo:
	default:
		return StatsRequest{}, domain.NewError(domain.CodeInvalidRequest, fmt.Sprintf("cannot group by %q: use harness, peer or repo", by), nil)
	}
	from, err := sinceOf(since, now)
	return StatsRequest{By: by, Since: from}, err
}

// Normalized is the report with no null where a list is: what a person or a tool reads as JSON.
func (r StatsReport) Normalized() StatsReport {
	if r.Groups == nil {
		r.Groups = []StatsGroup{}
	}
	if r.Unreachable == nil {
		r.Unreachable = []UnreachablePeer{}
	}
	if r.TruncatedPeers == nil {
		r.TruncatedPeers = []string{}
	}
	return r
}

func newStatsCmd(opts Options) *cobra.Command {
	cmd := jobCmd(opts, "stats [--by harness|peer|repo] [--since 30d]", "How the Jobs of every peer went: success, duration and launches", cobra.NoArgs,
		func(cmd *cobra.Command, jobs Jobs, _ []string) error {
			by, _ := cmd.Flags().GetString("by")
			since, _ := cmd.Flags().GetString("since")
			req, err := StatsOf(by, since, time.Now())
			if err != nil {
				return err
			}
			report, err := jobs.Stats(cmd.Context(), req)
			if err != nil {
				return err
			}
			report = report.Normalized()
			return emit(cmd, report, func(w io.Writer) error { return printStats(w, report) })
		})
	cmd.Flags().String("by", "", "group the Jobs by harness, peer (the one that owns the Job) or repo")
	cmd.Flags().String("since", "", "only Jobs created or launched since then: 30d, 2w, 36h or a date (default: all there is)")
	return cmd
}

func printStats(w io.Writer, r StatsReport) error {
	if len(r.Groups) == 0 {
		if _, err := fmt.Fprintln(w, "no Jobs"); err != nil {
			return err
		}
	} else {
		t := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintf(t, "%s\tJOBS\tSUCCESS\tACTIVE P50\tACTIVE P95\tLAUNCHES/JOB\tNOTES\n", strings.ToUpper(cmpOr(r.By, "ALL")))
		for _, g := range r.Groups {
			fmt.Fprintf(t, "%s\t%d\t%s\t%s\t%s\t%.1f\t%s\n", dash(printable(g.Key)), g.Jobs, successOf(g),
				durationOf(g.ActiveP50NS), durationOf(g.ActiveP95NS), g.LaunchesPerJob, notesOf(g))
		}
		if err := t.Flush(); err != nil {
			return err
		}
	}
	for _, p := range r.TruncatedPeers {
		if _, err := fmt.Fprintf(w, "partial: %s has more Jobs than it can answer, the most recent are counted\n", printable(p)); err != nil {
			return err
		}
	}
	for _, u := range r.Unreachable {
		if _, err := fmt.Fprintf(w, "unreachable: %s (%s)\n", printable(u.Peer), printable(u.Problem)); err != nil {
			return err
		}
	}
	return nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func successOf(g StatsGroup) string {
	if g.Success == nil {
		return fmt.Sprintf("small sample (%d finished)", g.Finished)
	}
	done := g.States["done"]
	return fmt.Sprintf("%d/%d  %.0f%%", done, g.Finished, *g.Success*100)
}

func durationOf(ns int64) string {
	if ns == 0 {
		return "-"
	}
	d := time.Duration(ns)
	if d >= time.Minute {
		return d.Round(time.Second).String()
	}
	return d.Round(time.Millisecond).String()
}

func notesOf(g StatsGroup) string {
	var notes []string
	for _, n := range []struct {
		count int
		what  string
	}{
		{g.PartialDuration, "partial duration"},
		{g.ApproxDate, "approximate date"},
		{g.NotStarted, "launches did not start"},
		{g.Running, "launches running"},
		{g.Unfinished, "launches without an end"},
		{g.States[StatsUnknownState], "Jobs of unknown state"},
		{g.States[StatsUnconfirmedState], "Jobs moved, unconfirmed"},
	} {
		if n.count > 0 {
			notes = append(notes, fmt.Sprintf("%d %s", n.count, n.what))
		}
	}
	return dash(strings.Join(notes, ", "))
}
