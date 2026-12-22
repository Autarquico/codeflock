package flock_test

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/support/flock"
)

func TestLock_ExcludesASecondHolderUntilReleased(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	release, err := flock.Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan func(), 1)
	go func() {
		r, err := flock.Lock(path)
		if err != nil {
			t.Error(err)
		}
		got <- r
	}()
	select {
	case <-got:
		t.Fatal("a second holder got the lock while the first still had it")
	case <-time.After(100 * time.Millisecond): // real time: waiting for something that must not happen
	}
	release()
	select {
	case r := <-got:
		r()
	case <-time.After(5 * time.Second):
		t.Fatal("the second holder never got the lock after the release")
	}
}

// A holder that unlinks the file before it releases must not let a waiter on the
// old file and a newcomer on a new one hold the lock together.
func TestLock_AnUnlinkedFileDoesNotLetTwoHoldersIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	first, err := flock.Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	var holding, overlaps atomic.Int32
	var done sync.WaitGroup
	contend := func() {
		defer done.Done()
		release, err := flock.Lock(path)
		if err != nil {
			t.Error(err)
			return
		}
		if holding.Add(1) > 1 {
			overlaps.Add(1)
		}
		time.Sleep(100 * time.Millisecond) // real time: long enough for an overlap to show
		holding.Add(-1)
		release()
	}
	done.Add(2)
	go contend()                       // waits on the file the first holder has
	time.Sleep(100 * time.Millisecond) // real time: let it block on the old file
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	first()
	go contend() // creates the file anew
	done.Wait()
	if overlaps.Load() != 0 {
		t.Error("two holders held the lock together")
	}
}

func TestTryLock_SkipsAHeldLockAndTakesAFreeOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	release, err := flock.Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := flock.TryLock(path); ok || err != nil {
		t.Fatalf("held: ok=%v err=%v", ok, err)
	}
	release()
	again, ok, err := flock.TryLock(path)
	if !ok || err != nil {
		t.Fatalf("free: ok=%v err=%v", ok, err)
	}
	again()
}

func TestTryLock_DoesNotCreateTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	if _, ok, err := flock.TryLock(path); ok || err != nil {
		t.Fatalf("missing: ok=%v err=%v", ok, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the file was created: %v", err)
	}
}
