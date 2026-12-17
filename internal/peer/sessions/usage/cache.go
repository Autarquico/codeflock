package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/Autarquico/codeflock/internal/peer/sessions"
	"github.com/Autarquico/codeflock/internal/support/atomicfile"
)

// fileStamp is a file of a session as the cache saw it.
type fileStamp struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime_ns"`
}

// readerVersion changes with what the reader counts, so that a usage cached by
// an older reader is read again.
const readerVersion = 1

// cached is the content of a cache file: the usage and the files it was read from.
type cached struct {
	Reader  int         `json:"reader"`
	Adapter string      `json:"adapter"`
	Files   []fileStamp `json:"files"`
	Usage   Usage       `json:"usage"`
}

// ReadCached is Read with the result kept in the file cachePath (0600). The
// cache is valid while the resolved transcript and every file of the session
// (the subagents too) keep their path, size and mtime: it then answers without
// reading the session, and hit says so. A session that is not observable, or a
// cache that cannot be read or written, is never an answer.
func ReadCached(ctx context.Context, s *sessions.Local, cachePath, id, adapter string) (u Usage, hit bool, err error) {
	found, files, err := locate(ctx, s, id, adapter)
	if err != nil {
		return Usage{}, false, err
	}
	stamps, err := stampsOf(append([]string{files.Transcript}, files.Attachments...))
	if err != nil {
		return Usage{}, false, err
	}
	if raw, err := os.ReadFile(cachePath); err == nil { //nolint:gosec // the cache file of a Job of this peer
		var c cached
		if json.Unmarshal(raw, &c) == nil && c.Reader == readerVersion && c.Adapter == adapter && slices.Equal(c.Files, stamps) {
			return c.Usage, true, nil
		}
	}
	u, err = fromFiles(found, files)
	if err != nil {
		return Usage{}, false, err
	}
	// A cache that cannot be written costs the next read, not this answer.
	if raw, err := json.Marshal(cached{Reader: readerVersion, Adapter: adapter, Files: stamps, Usage: u}); err == nil {
		_ = atomicfile.Write(cachePath, raw, 0o600)
	}
	return u, false, nil
}

// stampsOf is the inventory of the files; the first is the transcript, so its
// path is part of the key as the others are.
func stampsOf(paths []string) ([]fileStamp, error) {
	stamps := make([]fileStamp, len(paths))
	for i, p := range paths {
		info, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil, notObservable("a file of the session is gone")
		}
		if err != nil {
			return nil, fmt.Errorf("usage: %w", err)
		}
		stamps[i] = fileStamp{Path: p, Size: info.Size(), MTime: info.ModTime().UnixNano()}
	}
	return stamps, nil
}
