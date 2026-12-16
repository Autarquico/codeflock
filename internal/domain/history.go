package domain

// HistoryStep is one ownership step of a Job as views show it: the generation,
// the peer that held it and when it got it (RFC 3339 in UTC; empty in a Job
// recorded before 0.8).
type HistoryStep struct {
	Gen  int    `json:"gen"`
	Peer string `json:"peer"`
	At   string `json:"at,omitempty"`
}
