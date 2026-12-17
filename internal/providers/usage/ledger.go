package usage

import (
	"cmp"
	"math/big"
	"slices"
	"sync"
)

// ledger adds up the rows of a provider by model.
type ledger struct {
	mu     sync.Mutex // the two requests of a provider fill it at once
	models map[string]*Model
	costs  map[string]*big.Rat
}

func newLedger() *ledger {
	return &ledger{models: map[string]*Model{}, costs: map[string]*big.Rat{}}
}

// addTokens is false for a count that cannot be: the answer is not what it says.
func (l *ledger) addTokens(name string, t Tokens) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t.Input < 0 || t.Output < 0 || t.CacheRead < 0 || t.CacheWrite < 0 {
		return false
	}
	m := l.model(name)
	m.Input += t.Input
	m.Output += t.Output
	m.CacheRead += t.CacheRead
	m.CacheWrite += t.CacheWrite
	return true
}

func (l *ledger) addCost(name string, cents *big.Rat) {
	l.mu.Lock()
	defer l.mu.Unlock()
	name = l.model(name).Name // costs are kept under the name the model is listed with
	if l.costs[name] == nil {
		l.costs[name] = new(big.Rat)
	}
	l.costs[name].Add(l.costs[name], cents)
}

func (l *ledger) model(name string) *Model {
	name = cut(name, maxModel)
	if name == "" {
		name = "(no model)"
	}
	if l.models[name] == nil {
		l.models[name] = &Model{Name: name}
	}
	return l.models[name]
}

// list is the models by name, each with its cost if it has one.
func (l *ledger) list() []Model {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Model, 0, len(l.models))
	for _, m := range l.models {
		if c := l.costs[m.Name]; c != nil {
			m.CostUSD = usd(new(big.Rat).Quo(c, big.NewRat(100, 1))) // the cost comes in cents
		}
		out = append(out, *m)
	}
	slices.SortFunc(out, func(a, b Model) int { return cmp.Compare(a.Name, b.Name) })
	return out
}
