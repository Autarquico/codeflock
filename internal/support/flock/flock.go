// Package flock is an exclusive advisory lock on a file, shared by processes.
package flock

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// Lock takes the exclusive lock of the file at path, creating it if needed,
// and blocks until it has it. A crash of the holder releases the lock too.
//
// The file may be unlinked by whoever holds it. A waiter that wakes on an
// unlinked file holds a lock nobody else contends for, so Lock checks that the
// path still names the file it locked and opens it again if not.
func Lock(path string) (release func(), err error) {
	for {
		f, err := lockOnce(path)
		if err != nil {
			return nil, err
		}
		if f != nil {
			return func() { _ = f.Close() }, nil
		}
	}
}

// TryLock is Lock without waiting and without creating the file. ok is false,
// with no error, when someone else holds the lock or the path names no file.
func TryLock(path string) (release func(), ok bool, err error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // the caller names its own lock file
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("flock: opening %s: %w", path, err)
	}
	err = flockFile(f, unix.LOCK_EX|unix.LOCK_NB)
	if err == nil && stillAt(f, path) {
		return func() { _ = f.Close() }, true, nil
	}
	_ = f.Close()
	if err != nil && !errors.Is(err, unix.EWOULDBLOCK) {
		return nil, false, fmt.Errorf("flock: locking %s: %w", path, err)
	}
	return nil, false, nil
}

// lockOnce is the lock of the file now at path, or nil if the path changed
// while it waited.
func lockOnce(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // the caller names its own lock file
	if err != nil {
		return nil, fmt.Errorf("flock: opening %s: %w", path, err)
	}
	if err := flockFile(f, unix.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("flock: locking %s: %w", path, err)
	}
	if stillAt(f, path) {
		return f, nil
	}
	_ = f.Close()
	return nil, nil
}

// flockFile is flock(2), retried when a signal interrupts it.
func flockFile(f *os.File, how int) error {
	for {
		err := unix.Flock(int(f.Fd()), how) //nolint:gosec // a descriptor fits an int
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func stillAt(f *os.File, path string) bool {
	held, err := f.Stat()
	if err != nil {
		return false
	}
	now, err := os.Stat(path)
	return err == nil && os.SameFile(held, now)
}
