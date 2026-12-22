package main

import (
	"testing"

	"github.com/Autarquico/codeflock/internal/adapters/runtime/tmux"
	"github.com/Autarquico/codeflock/internal/peer/job"
)

func TestAttachStatusLine_NamesTheMachineAndWhereTheJobCameFrom(t *testing.T) {
	for _, c := range []struct {
		name, here, peer, from string
		history                []string
	}{
		{name: "not moved", here: "omarch02", peer: "omarch02", history: []string{"omarch02"}},
		{name: "no history", here: "omarch02", peer: "omarch02"},
		{name: "moved", here: "omarch02", peer: "omarch02", from: "mac-mini", history: []string{"mac-mini", "omarch02"}},
		{name: "moved twice", here: "a", peer: "a", from: "c", history: []string{"b", "c", "a"}},
		{name: "same peer in another case", here: "omarch02", peer: "omarch02", history: []string{"Omarch02", "omarch02"}},
		{name: "a name that names no peer", here: "omarch02", peer: "omarch02", history: []string{"#(x)", "omarch02"}},
		{name: "a machine that names no peer", here: "a b", from: "mac-mini", history: []string{"mac-mini", "a b"}},
	} {
		j := job.Job{ID: "job-abcdefghij", Harness: "claude"}
		for _, p := range c.history {
			j.History = append(j.History, job.Entry{Peer: p})
		}
		want := tmux.StatusLine{Job: j.ID, Peer: c.peer, From: c.from, Harness: "claude", WaitingMarker: "/w"}
		if got := statusLine(j, c.here, "/w"); got != want {
			t.Errorf("%s: %+v, want %+v", c.name, got, want)
		}
	}
}
