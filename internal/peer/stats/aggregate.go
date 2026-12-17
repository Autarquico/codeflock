package stats

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/Autarquico/codeflock/internal/peer/job"
)

// SmallSample is how many finished Jobs (done or failed) a group needs before a
// rate of success is worth saying.
const SmallSample = 5

// Grouping says what a report groups the Jobs by.
const (
	ByNone    = ""
	ByHarness = "harness"
	ByPeer    = "peer"
	ByRepo    = "repo"
)

// Unknown is the state, and the owner, of a Job that no peer that answered owns.
const Unknown = "unknown"

// Unconfirmed is the state of a Job that only moved records tell of, and whose
// pointer is known: it is in the peer the pointer names, which did not confirm it.
const Unconfirmed = "unconfirmed"

// PeerSummaries are the summaries one peer answered.
type PeerSummaries struct {
	Peer      string
	Summaries []Summary
	// Truncated says the peer had more Jobs than one answer carries.
	Truncated bool
}

// Group is the figures of the Jobs that have a key in common.
type Group struct {
	Key  string `json:"key"`
	Jobs int    `json:"jobs"`
	// States counts the Jobs by the state their owner reports (unknown when the
	// owner did not answer).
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
	// that did not answer; ApproxDate those whose date is the start of their first launch.
	PartialDuration int `json:"partial_duration,omitempty"`
	ApproxDate      int `json:"approx_date,omitempty"`
	// Launches counts every launch; NotStarted those whose agent never started,
	// Running those that have not ended in a Job that runs or waits, Unfinished those
	// that have not ended in any other (as far as the last launches of each peer show).
	Launches       int     `json:"launches"`
	LaunchesPerJob float64 `json:"launches_per_job"`
	NotStarted     int     `json:"not_started,omitempty"`
	Running        int     `json:"running,omitempty"`
	Unfinished     int     `json:"unfinished,omitempty"`
}

// Report is the groups and what is missing from them.
type Report struct {
	By     string  `json:"by,omitempty"`
	Groups []Group `json:"groups"`
	// TruncatedPeers are the peers that had more Jobs than they could answer: the
	// totals are partial.
	TruncatedPeers []string `json:"truncated_peers"`
}

type record struct {
	peer string
	Summary
}

// jobFigures is a Job once the records of every peer are put together.
type jobFigures struct {
	owner     *record
	pointer   string // where the Job moved to, if known and no peer owns it
	records   []record
	maxGen    int
	active    int64
	launches  int
	started   int
	approx    bool
	partial   bool
	open, cut int
	notStart  int
}

// Aggregate puts together the summaries of the peers that answered. A Job is
// counted once: its state is the one of the record that is not a moved one (the
// highest generation if more than one), its duration the sum of the active time of
// every record, its launches the sum of all of them. unreachable says that some
// peer did not answer, so a Job that moved may be missing a leg of its time.
func Aggregate(by string, peers []PeerSummaries, unreachable bool) Report {
	return AggregatePointing(by, peers, unreachable, nil)
}

// Unowned are the Jobs that only moved records tell of: no peer that answered
// owns them. The pointers of those are what AggregatePointing wants.
func Unowned(peers []PeerSummaries) []string {
	var ids []string
	byJob, order := gather(peers)
	for _, id := range order {
		byJob[id].settle(false)
		if byJob[id].owner == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// gather puts the records of every peer under their Job, in the order the Jobs appear.
func gather(peers []PeerSummaries) (map[string]*jobFigures, []string) {
	byJob := map[string]*jobFigures{}
	var order []string
	for _, p := range peers {
		for _, s := range p.Summaries {
			f := byJob[s.Job]
			if f == nil {
				f = &jobFigures{}
				byJob[s.Job] = f
				order = append(order, s.Job)
			}
			f.records = append(f.records, record{peer: p.Peer, Summary: s})
		}
	}
	return byJob, order
}

// AggregatePointing is Aggregate that knows where some Jobs went: pointers maps
// the id of a Job to the peer it moved to, which the summaries do not say. A Job
// without an owner that has one is grouped by peer under that peer, as
// unconfirmed. The name is the one the peer that moved the Job gave the target,
// so a target known by two names may show as two groups: a limit, not
// reconciled here as the listing does.
func AggregatePointing(by string, peers []PeerSummaries, unreachable bool, pointers map[string]string) Report {
	byJob, order := gather(peers)
	var truncated []string
	for _, p := range peers {
		if p.Truncated {
			truncated = append(truncated, p.Peer)
		}
	}
	groups := map[string]*groupBuilder{}
	for _, id := range order {
		f := byJob[id]
		f.pointer = strings.ToLower(pointers[id])
		f.settle(unreachable)
		key := f.key(by)
		g := groups[key]
		if g == nil {
			g = &groupBuilder{Group: Group{Key: key, States: map[string]int{}}}
			groups[key] = g
		}
		g.add(f)
	}
	report := Report{By: by, Groups: []Group{}, TruncatedPeers: []string{}}
	report.TruncatedPeers = append(report.TruncatedPeers, truncated...)
	for _, g := range groups {
		report.Groups = append(report.Groups, g.finish())
	}
	sort.Slice(report.Groups, func(a, b int) bool { return report.Groups[a].Key < report.Groups[b].Key })
	return report
}

func (f *jobFigures) settle(unreachable bool) {
	approx := true
	for i := range f.records {
		r := &f.records[i]
		f.maxGen = max(f.maxGen, r.Gen)
		f.active = saturatingAdd(f.active, r.ActiveNS)
		f.launches += r.Launches
		f.started += r.Started
		f.notStart += r.Launches - r.Started
		if r.CreatedAt != nil {
			approx = false
		}
		if !r.Moved && (f.owner == nil || r.Gen > f.owner.Gen) {
			f.owner = r
		}
		running := job.State(r.State) == job.Running || job.State(r.State) == job.Waiting
		for _, l := range r.Last {
			if l.StartedAt != nil && l.ExitedAt == nil {
				if running {
					f.open++
				} else {
					f.cut++
				}
			}
		}
	}
	f.approx = approx
	// A Job that moved may have run on a peer that did not answer; one that no
	// peer that answered owns certainly has.
	f.partial = unreachable && (f.maxGen > 1 || f.owner == nil)
}

func (f *jobFigures) state() string {
	switch {
	case f.owner != nil:
		return f.owner.State
	case f.pointer != "":
		return Unconfirmed
	}
	return Unknown
}

func (f *jobFigures) key(by string) string {
	ref := f.owner
	if ref == nil {
		ref = &f.records[0]
	}
	switch by {
	case ByHarness:
		return ref.Harness
	case ByRepo:
		return ref.Repo
	case ByPeer:
		if f.owner != nil {
			return strings.ToLower(f.owner.peer)
		}
		return cmp.Or(f.pointer, Unknown)
	}
	return "all"
}

type groupBuilder struct {
	Group
	durations []int64
}

func (g *groupBuilder) add(f *jobFigures) {
	g.Jobs++
	g.States[f.state()]++
	g.Launches += f.launches
	g.NotStarted += f.notStart
	g.Running += f.open
	g.Unfinished += f.cut
	if f.approx {
		g.ApproxDate++
	}
	if f.partial {
		g.PartialDuration++
	}
	if f.started > 0 {
		g.durations = append(g.durations, f.active)
	}
}

func (g *groupBuilder) finish() Group {
	done, failed := g.States[string(job.Done)], g.States[string(job.Failed)]
	g.Finished = done + failed
	if g.Finished < SmallSample {
		g.SmallSample = true
	} else {
		rate := float64(done) / float64(g.Finished)
		g.Success = &rate
	}
	g.LaunchesPerJob = float64(g.Launches) / float64(g.Jobs)
	g.DurationJobs = len(g.durations)
	slices.Sort(g.durations)
	g.ActiveP50NS, g.ActiveP95NS = percentile(g.durations, 0.5), percentile(g.durations, 0.95)
	return g.Group
}

// percentile is the nearest-rank percentile of sorted values, or 0 for none.
func percentile(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[max(0, int(math.Ceil(p*float64(len(sorted))))-1)]
}

func saturatingAdd(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}
