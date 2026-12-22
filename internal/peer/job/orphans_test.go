package job

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Autarquico/codeflock/internal/support/flock"
)

func orphanStart(t *testing.T, s *Store, id string) {
	t.Helper()
	release, err := s.LockStart(id)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func sweep(t *testing.T, s *Store, want int) {
	t.Helper()
	if n, err := s.RemoveOrphanStarts(); err != nil || n != want {
		t.Fatalf("removed %d, %v; want %d", n, err, want)
	}
}

func assertStart(t *testing.T, s *Store, id string, kept bool) {
	t.Helper()
	if _, err := os.Stat(s.startFile(id)); (err == nil) != kept {
		t.Errorf("start lock of %s kept = %v, want %v", id, err == nil, kept)
	}
}

func TestRemoveOrphanStarts_DeletesAStartLockWithoutAJob(t *testing.T) {
	s := newTestStore(t)
	sweep(t, s, 0) // no jobs directory yet
	id := NewID()
	orphanStart(t, s, id)
	foreign := filepath.Join(s.root, "jobs", "not-a-job.start")
	if err := os.WriteFile(foreign, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sweep(t, s, 1)
	assertStart(t, s, id, false)
	if _, err := os.Stat(foreign); err != nil {
		t.Errorf("a file that is not a Job's was touched: %v", err)
	}
}

func TestRemoveOrphanStarts_SkipsALockThatIsHeld(t *testing.T) {
	s := newTestStore(t)
	id := NewID()
	orphanStart(t, s, id)
	release, ok, err := flock.TryLock(s.startFile(id))
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	defer release()
	sweep(t, s, 0)
	assertStart(t, s, id, true)
}

func TestRemoveOrphanStarts_KeepsTheStartLockOfAJobEvenAFinishedOne(t *testing.T) {
	s := newTestStore(t)
	for _, state := range []State{Running, Done} {
		j := sample()
		j.State = state
		created, err := s.Create(j)
		if err != nil {
			t.Fatal(err)
		}
		orphanStart(t, s, created.ID)
		sweep(t, s, 0)
		assertStart(t, s, created.ID, true)
	}
}

func TestRemoveOrphanStarts_KeepsTheStartLockWhenTheJobCannotBeLookedAt(t *testing.T) {
	s := newTestStore(t)
	id := NewID()
	orphanStart(t, s, id)
	// A Job directory that is a file makes the stat fail with something that is not ENOENT.
	if err := os.WriteFile(s.Dir(id), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sweep(t, s, 0)
	assertStart(t, s, id, true)
}

func TestRemoveOrphanStarts_AFileThatVanishesUnderTheSweepIsNotAnError(t *testing.T) {
	s := newTestStore(t)
	if gone, err := s.removeOrphanStart(NewID()); gone || err != nil {
		t.Fatalf("vanished before the lock: %v, %v", gone, err)
	}
	const orphans = 50
	for range orphans {
		orphanStart(t, s, NewID())
	}
	var total atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			n, err := s.RemoveOrphanStarts()
			if err != nil {
				t.Error(err)
			}
			total.Add(int32(n)) //nolint:gosec // at most the orphans
		})
	}
	wg.Wait()
	// A sweep that finds a lock held by another skips it, and the holder removes it.
	if total.Load() != orphans {
		t.Errorf("removed %d in all, want %d", total.Load(), orphans)
	}
}
