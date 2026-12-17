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

// lockOnce is the lock of the file now at path, or nil if the path changed
// while it waited.
func lockOnce(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // the caller names its own lock file
	if err != nil {
		return nil, fmt.Errorf("flock: opening %s: %w", path, err)
	}
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX) //nolint:gosec // a descriptor fits an int
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("flock: locking %s: %w", path, err)
	}
	if stillAt(f, path) {
		return f, nil
	}
	_ = f.Close()
	return nil, nil
}

func stillAt(f *os.File, path string) bool {
	held, err := f.Stat()
	if err != nil {
		return false
	}
	now, err := os.Stat(path)
	return err == nil && os.SameFile(held, now)
}
