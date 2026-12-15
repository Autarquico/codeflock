package cli

import (
	"fmt"
	"strings"
)

// The statuses of a JobUsage.
const (
	UsageOK            = "ok"
	UsageNotObservable = "not_observable"
	// UsageError is a usage that could not be asked of the owner, or whose
	// answer was not valid: not the same as a session that cannot be read.
	UsageError = "error"
)

// Tokens are the figures of a session; nil is a figure the harness did not
// write, never 0.
type Tokens struct {
	Input      *int64 `json:"input,omitempty"`
	Output     *int64 `json:"output,omitempty"`
	CacheRead  *int64 `json:"cache_read,omitempty"`
	CacheWrite *int64 `json:"cache_write,omitempty"`
}

// ModelUsage is what a session spent with one model.
type ModelUsage struct {
	Model string `json:"model"`
	Tokens
}

// JobUsage is what a Job's session spent. Models and Total are only there
// when Status is ok; Reason when it is not.
type JobUsage struct {
	Status string       `json:"status"`
	Reason string       `json:"reason,omitempty"`
	Models []ModelUsage `json:"models,omitempty"`
	Total  *Tokens      `json:"total,omitempty"`
}

// JobWithUsage is a Job and what its session spent.
type JobWithUsage struct {
	JobView
	Usage JobUsage `json:"usage"`
}

// UsageList is JobList with the usage of each Job.
type UsageList struct {
	Jobs        []JobWithUsage    `json:"jobs"`
	Unreachable []UnreachablePeer `json:"unreachable"`
}

// SumTokens is the total of models: a figure is absent when no model has it.
func SumTokens(models []ModelUsage) Tokens {
	var t Tokens
	add := func(dst **int64, n *int64) {
		if n == nil {
			return
		}
		v := *n
		if *dst != nil {
			v += **dst
		}
		*dst = &v
	}
	for _, m := range models {
		add(&t.Input, m.Input)
		add(&t.Output, m.Output)
		add(&t.CacheRead, m.CacheRead)
		add(&t.CacheWrite, m.CacheWrite)
	}
	return t
}

// String is the figures that are there, as `input 10 output 5`; "-" if none.
func (t Tokens) String() string {
	var parts []string
	for _, f := range []struct {
		name string
		n    *int64
	}{{"input", t.Input}, {"output", t.Output}, {"cache_read", t.CacheRead}, {"cache_write", t.CacheWrite}} {
		if f.n != nil {
			parts = append(parts, fmt.Sprintf("%s %d", f.name, *f.n))
		}
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, "  ")
}

// UsageRows are the rows `show` prints for a usage: the total and one per model,
// or why there are none.
func UsageRows(u JobUsage) [][2]string {
	switch u.Status {
	case UsageOK:
		total := SumTokens(u.Models)
		rows := [][2]string{{"tokens", "total  " + total.String()}}
		for _, m := range u.Models {
			rows = append(rows, [2]string{"tokens " + m.Model, m.String()})
		}
		return rows
	case UsageNotObservable:
		return [][2]string{{"tokens", "no observable (" + u.Reason + ")"}}
	}
	return [][2]string{{"tokens", "error (" + u.Reason + ")"}}
}
