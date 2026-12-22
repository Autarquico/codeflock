package job

import (
	"bytes"
	"os"
	"testing"
)

func TestAnOldRecordIsReadWithLowercasePeerNamesAndNotRewritten(t *testing.T) {
	s := newTestStore(t)
	old := sample()
	old.Peer = "Mac-Mini"
	old.History = []Entry{{Gen: 0, Peer: "Omarch02"}, {Gen: 1, Peer: "Mac-Mini"}}
	old.Move = &Move{To: "OMARCH02"}
	old.MovedTo = &Location{Peer: "Omarch02"}
	created, err := s.Create(old)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.jobFile(created.ID))
	if err != nil {
		t.Fatal(err)
	}

	var got Job
	if err := s.WithLock(created.ID, func(j *Job) error { got = *j; return nil }); err != nil {
		t.Fatal(err)
	}

	if got.Peer != "mac-mini" || got.History[0].Peer != "omarch02" || got.History[1].Peer != "mac-mini" ||
		got.Move.To != "omarch02" || got.MovedTo.Peer != "omarch02" {
		t.Errorf("names = %q %+v %+v %+v", got.Peer, got.History, got.Move, got.MovedTo)
	}
	after, err := os.ReadFile(s.jobFile(created.ID))
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("reading rewrote the record: %v", err)
	}
}
