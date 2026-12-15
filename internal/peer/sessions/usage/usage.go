// Package usage reads the tokens a session spent from the native files of its
// harness: the transcript of Claude Code (and of its subagents) and the rollout
// of Codex. A figure the harness did not write is absent, never 0, and a
// session the reader does not understand is not observable, never empty.
package usage

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/Autarquico/codeflock/internal/adapters/harness"
	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/adapters/harness/codex"
	"github.com/Autarquico/codeflock/internal/peer/sessions"
)

// Unknown is the model of tokens a session spent before it said which.
const Unknown = "desconocido"

// synthetic is the model of the messages Claude Code writes itself, with no
// model behind them (an error, a refusal to start): they spend nothing.
const synthetic = "<synthetic>"

// Tokens are the figures of one model; nil is a figure the harness did not write.
type Tokens struct {
	// Input is the input not read from the cache.
	Input      *int64 `json:"input,omitempty"`
	Output     *int64 `json:"output,omitempty"`
	CacheRead  *int64 `json:"cache_read,omitempty"`
	CacheWrite *int64 `json:"cache_write,omitempty"`
}

// Model is what a session spent with one model.
type Model struct {
	Model string `json:"model"`
	Tokens
}

// Usage is what a session spent, per model, sorted by model.
type Usage struct {
	Models []Model `json:"models"`
}

// NotObservable is a session whose usage cannot be read, and why.
type NotObservable struct{ Reason string }

func (e *NotObservable) Error() string { return "usage not observable: " + e.Reason }

func notObservable(format string, args ...any) error {
	return &NotObservable{Reason: fmt.Sprintf(format, args...)}
}

// IsNotObservable says whether err is a session that cannot be read.
func IsNotObservable(err error) bool {
	var e *NotObservable
	return errors.As(err, &e)
}

// lines are the lines of a session file: a last one that is not whole (no
// newline, not JSON) is left out, as a session being written has it; any other
// line that is not JSON makes the session not observable.
func lines(raw []byte) ([][]byte, error) {
	var out [][]byte
	for len(raw) > 0 {
		line, rest, whole := bytes.Cut(raw, []byte("\n"))
		raw = rest
		line = bytes.TrimSpace(line)
		switch {
		case len(line) == 0:
			continue
		case !json.Valid(line) && !whole:
			return out, nil
		case !json.Valid(line):
			return nil, notObservable("a line of the session is not JSON")
		}
		out = append(out, line)
	}
	return out, nil
}

// tally sums tokens per model.
type tally map[string]*Tokens

func (t tally) add(model string, in Tokens) {
	cur := t[model]
	if cur == nil {
		cur = &Tokens{}
		t[model] = cur
	}
	cur.Input = sum(cur.Input, in.Input)
	cur.Output = sum(cur.Output, in.Output)
	cur.CacheRead = sum(cur.CacheRead, in.CacheRead)
	cur.CacheWrite = sum(cur.CacheWrite, in.CacheWrite)
}

func sum(a, b *int64) *int64 {
	switch {
	case b == nil:
		return a
	case a == nil:
		v := *b
		return &v
	}
	v := *a + *b
	return &v
}

func (t tally) usage() Usage {
	u := Usage{Models: make([]Model, 0, len(t))}
	for m, tok := range t {
		u.Models = append(u.Models, Model{Model: m, Tokens: *tok})
	}
	slices.SortFunc(u.Models, func(a, b Model) int { return cmp.Compare(a.Model, b.Model) })
	return u
}

// Claude is the usage of a Claude Code session: its transcript and those of
// its subagents. Each response counts once, by its message id, however many
// lines it takes.
func Claude(files ...[]byte) (Usage, error) {
	t := tally{}
	seen := map[string]bool{}
	answers := 0
	for _, raw := range files {
		ls, err := lines(raw)
		if err != nil {
			return Usage{}, err
		}
		for _, line := range ls {
			var kind struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(line, &kind) != nil || kind.Type != "assistant" {
				continue
			}
			answers++
			var l struct {
				Message struct {
					ID    string `json:"id"`
					Model string `json:"model"`
					Usage *struct {
						Input      *int64 `json:"input_tokens"`
						Output     *int64 `json:"output_tokens"`
						CacheRead  *int64 `json:"cache_read_input_tokens"`
						CacheWrite *int64 `json:"cache_creation_input_tokens"`
					} `json:"usage"`
				} `json:"message"`
			}
			if err := json.Unmarshal(line, &l); err != nil {
				return Usage{}, unknownFormat()
			}
			if l.Message.Model == synthetic {
				answers-- // not an answer of a model
				continue
			}
			if l.Message.Usage == nil {
				continue
			}
			if id := l.Message.ID; id != "" {
				if seen[id] {
					continue
				}
				seen[id] = true
			}
			u := l.Message.Usage
			t.add(cmp.Or(l.Message.Model, Unknown), Tokens{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite})
		}
	}
	if answers > 0 && len(t) == 0 {
		return Usage{}, unknownFormat() // answers, none with a usage this reader knows
	}
	return t.usage(), nil
}

func unknownFormat() error {
	return notObservable("the format of the session is not one this peer knows")
}

// codexTokens are the figures of Codex, whose input counts the cache read.
type codexTokens struct {
	Input      *int64 `json:"input_tokens"`
	CachedIn   *int64 `json:"cached_input_tokens"`
	CacheWrite *int64 `json:"cache_write_input_tokens"`
	Output     *int64 `json:"output_tokens"`
}

func (c codexTokens) tokens() Tokens {
	in := c.Input
	if in != nil && c.CachedIn != nil {
		v := max(*in-*c.CachedIn, 0)
		in = &v
	}
	return Tokens{Input: in, Output: c.Output, CacheRead: c.CachedIn, CacheWrite: c.CacheWrite}
}

// Codex is the usage of a Codex rollout. A rollout that records each response
// (token_usage_record, with its model) is summed by response; an older one, by
// the differences between its running totals (token_count), each to the model of
// the turn it is in, the ones before any turn to Unknown, and a total that goes
// down counted again from 0.
func Codex(raw []byte) (Usage, error) {
	ls, err := lines(raw)
	if err != nil {
		return Usage{}, err
	}
	type entry struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	perResponse, byTotals := tally{}, tally{}
	responses := map[string]bool{}
	model := Unknown
	var last *codexTokens
	turns, counts := 0, 0
	for _, line := range ls {
		var e entry
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		switch e.Type {
		case "token_usage_record":
			var p struct {
				ResponseID string      `json:"response_id"`
				Model      string      `json:"model"`
				Usage      codexTokens `json:"usage"`
			}
			if json.Unmarshal(e.Payload, &p) != nil || p.ResponseID == "" {
				return Usage{}, unknownFormat()
			}
			if responses[p.ResponseID] {
				continue
			}
			responses[p.ResponseID] = true
			perResponse.add(cmp.Or(p.Model, Unknown), p.Usage.tokens())
		case "turn_context":
			var p struct {
				Model string `json:"model"`
			}
			if json.Unmarshal(e.Payload, &p) == nil && p.Model != "" {
				model = p.Model
			}
			turns++
		case "event_msg":
			var p struct {
				Type string `json:"type"`
				Info *struct {
					Total codexTokens `json:"total_token_usage"`
				} `json:"info"`
			}
			if json.Unmarshal(e.Payload, &p) != nil || p.Type != "token_count" || p.Info == nil {
				continue
			}
			byTotals.add(model, delta(last, p.Info.Total).tokens())
			last = &p.Info.Total
			counts++
		}
	}
	switch {
	case len(responses) > 0:
		return perResponse.usage(), nil
	case turns > 1 && counts == 0:
		return Usage{}, unknownFormat() // a turn ended, and no usage this reader knows: the last may still be under way
	}
	return byTotals.usage(), nil
}

// delta is what a running total grew since the one before; a total any of
// whose figures went down started again from 0.
func delta(prev *codexTokens, cur codexTokens) codexTokens {
	if prev == nil || wentDown(*prev, cur) {
		return cur
	}
	sub := func(a, b *int64) *int64 {
		if a == nil {
			return nil
		}
		if b == nil {
			return a
		}
		v := *a - *b
		return &v
	}
	return codexTokens{Input: sub(cur.Input, prev.Input), CachedIn: sub(cur.CachedIn, prev.CachedIn), CacheWrite: sub(cur.CacheWrite, prev.CacheWrite), Output: sub(cur.Output, prev.Output)}
}

func wentDown(prev, cur codexTokens) bool {
	pairs := [][2]*int64{{prev.Input, cur.Input}, {prev.CachedIn, cur.CachedIn}, {prev.CacheWrite, cur.CacheWrite}, {prev.Output, cur.Output}}
	for _, p := range pairs {
		if p[0] != nil && p[1] != nil && *p[1] < *p[0] {
			return true
		}
	}
	return false
}

// Read is the usage of the session id of the harness adapter on this machine.
func Read(ctx context.Context, s *sessions.Local, id, adapter string) (Usage, error) {
	found, files, err := locate(ctx, s, id, adapter)
	if err != nil {
		return Usage{}, err
	}
	return fromFiles(found, files)
}

// locate finds the files of the session, and the harness they are of.
func locate(ctx context.Context, s *sessions.Local, id, adapter string) (string, harness.SessionFiles, error) {
	if id == "" {
		return "", harness.SessionFiles{}, notObservable("the Job has no session")
	}
	ref, files, err := s.Files(ctx, id, adapter)
	if errors.Is(err, sessions.ErrNotFound) || errors.Is(err, harness.ErrSessionNotFound) {
		return "", harness.SessionFiles{}, notObservable("the session %s is not on this peer", id)
	}
	return ref.Adapter, files, err
}

func fromFiles(adapter string, files harness.SessionFiles) (Usage, error) {
	read := func(path string) ([]byte, error) {
		return os.ReadFile(path) //nolint:gosec // a file of a session the harness located
	}
	transcript, err := read(files.Transcript)
	if err != nil {
		return Usage{}, err
	}
	switch adapter {
	case claude.ID:
		all := [][]byte{transcript}
		for _, p := range files.Attachments {
			if filepath.Ext(p) != ".jsonl" {
				continue
			}
			raw, err := read(p)
			if err != nil {
				return Usage{}, err
			}
			all = append(all, raw)
		}
		return Claude(all...)
	case codex.ID:
		return Codex(transcript)
	}
	return Usage{}, notObservable("%s keeps no usage this peer reads", adapter)
}
