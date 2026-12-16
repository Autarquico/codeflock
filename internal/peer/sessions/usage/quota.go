package usage

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"time"

	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
)

const (
	// quotaRollouts is how many rollouts, the ones written last, a quota is read from.
	quotaRollouts = 20
	// quotaTail is how much of the end of each is read.
	quotaTail = 1 << 20
)

// Window is how full one window of a quota is. ResetsAt is zero when the file
// does not say.
type Window struct {
	UsedPercent   float64
	WindowMinutes int
	ResetsAt      time.Time
	// Clamped says the file had more than 100 %, and UsedPercent is 100.
	Clamped bool
}

// Quota is the quota of an account as a harness last wrote it.
type Quota struct {
	Windows    []Window
	ObservedAt time.Time
}

// CodexQuota is the newest quota the rollouts of configDir say: of the quotaRollouts
// written last it reads the last quotaTail bytes, and keeps the observation with
// the latest timestamp, whatever rollout it is in. imported maps the session ids a
// move brought to the bytes of their rollout that came from another peer, and so
// from another account: they do not count. A quota that cannot be had is a
// NotObservable. Nothing is locked or written.
func CodexQuota(configDir string, imported map[string]int64) (Quota, error) {
	all, err := codex.Rollouts(configDir)
	if err != nil {
		return Quota{}, err
	}
	if len(all) == 0 {
		return Quota{}, notObservable("Codex no ha escrito ningún rollout en este peer")
	}
	recent := newest(all)
	var best *observation
	unreadable := false
	for _, r := range recent {
		skip := imported[r.rollout.ID]
		raw, err := readTail(r.rollout.Path, skip)
		if err != nil {
			unreadable = true
			continue
		}
		if o := newestObservation(raw); o != nil && (best == nil || o.at.After(best.at)) {
			best = o
		}
	}
	switch {
	case best == nil && unreadable:
		return Quota{}, notObservable("los rollouts recientes de Codex no se pueden leer")
	case best == nil:
		return Quota{}, notObservable("ningún rollout reciente de Codex trae cuota propia")
	case best.windows == nil:
		return Quota{}, notObservable("formato desconocido")
	}
	return Quota{Windows: best.windows, ObservedAt: best.at}, nil
}

type stamped struct {
	rollout codex.RolloutFile
	mtime   time.Time
}

// newest is the quotaRollouts rollouts written last.
func newest(all []codex.RolloutFile) []stamped {
	var out []stamped
	for _, r := range all {
		if info, err := os.Stat(r.Path); err == nil {
			out = append(out, stamped{r, info.ModTime()})
		}
	}
	slices.SortFunc(out, func(a, b stamped) int {
		return cmp.Or(b.mtime.Compare(a.mtime), cmp.Compare(b.rollout.Path, a.rollout.Path))
	})
	return out[:min(len(out), quotaRollouts)]
}

// readTail is the last quotaTail bytes of the file, from the first whole line,
// and never anything before offset: the lines of the file from there on.
func readTail(path string, offset int64) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // a rollout of this machine
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		return nil, err
	}
	start, partial := offset, false
	if cut := info.Size() - quotaTail; cut > start {
		start, partial = cut, true
	}
	if start >= info.Size() {
		return nil, nil
	}
	raw, err := io.ReadAll(io.NewSectionReader(f, start, info.Size()-start))
	if err != nil {
		return nil, err
	}
	if partial {
		_, rest, found := bytes.Cut(raw, []byte("\n"))
		if !found {
			return nil, nil
		}
		raw = rest
	}
	return raw, nil
}

// observation is a quota at the time its line was written; windows nil is one
// this reader does not understand.
type observation struct {
	at      time.Time
	windows []Window
}

// newestObservation is the latest of the token_count lines that carry rate_limits.
// A line that cannot be placed in time is older than any that can.
func newestObservation(raw []byte) *observation {
	var best *observation
	for len(raw) > 0 {
		line, rest, _ := bytes.Cut(raw, []byte("\n"))
		raw = rest
		if !bytes.Contains(line, []byte("rate_limits")) {
			continue
		}
		// A line that does not parse is the one being written, or no token_count.
		if o, ok := parseObservation(line); ok && (best == nil || !o.at.Before(best.at)) {
			best = &o
		}
	}
	return best
}

// parseObservation reads a line; ok is false when it carries no rate_limits.
func parseObservation(line []byte) (observation, bool) {
	var l struct {
		Timestamp string `json:"timestamp"`
		Type      string `json:"type"`
		Payload   struct {
			Type       string          `json:"type"`
			RateLimits json.RawMessage `json:"rate_limits"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &l) != nil || l.Type != "event_msg" || l.Payload.Type != "token_count" {
		return observation{}, false
	}
	if len(l.Payload.RateLimits) == 0 || string(l.Payload.RateLimits) == "null" {
		return observation{}, false
	}
	at, err := time.Parse(time.RFC3339, l.Timestamp)
	if err != nil {
		return observation{}, true
	}
	return observation{at: at.UTC(), windows: parseWindows(l.Payload.RateLimits)}, true
}

// parseWindows are the windows of a rate_limits (primary, then secondary); nil
// when any is not what Codex has been seen to write.
func parseWindows(raw json.RawMessage) []Window {
	var rl struct {
		Primary   *json.RawMessage `json:"primary"`
		Secondary *json.RawMessage `json:"secondary"`
	}
	if json.Unmarshal(raw, &rl) != nil {
		return nil
	}
	var out []Window
	for _, w := range []*json.RawMessage{rl.Primary, rl.Secondary} {
		if w == nil || string(*w) == "null" {
			continue
		}
		var f struct {
			UsedPercent   *float64 `json:"used_percent"`
			WindowMinutes *float64 `json:"window_minutes"`
			ResetsAt      *float64 `json:"resets_at"`
		}
		if json.Unmarshal(*w, &f) != nil || f.UsedPercent == nil || f.WindowMinutes == nil {
			return nil
		}
		used, minutes := *f.UsedPercent, *f.WindowMinutes
		if used < 0 || minutes < 1 || minutes != math.Trunc(minutes) || minutes > math.MaxInt32 {
			return nil
		}
		win := Window{UsedPercent: min(used, 100), WindowMinutes: int(minutes), Clamped: used > 100}
		if f.ResetsAt != nil {
			if *f.ResetsAt < 0 || *f.ResetsAt > math.MaxInt32*4 {
				return nil
			}
			win.ResetsAt = time.Unix(int64(*f.ResetsAt), 0).UTC()
		}
		out = append(out, win)
	}
	return out
}
