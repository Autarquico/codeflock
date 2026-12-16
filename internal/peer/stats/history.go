package stats

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Autarquico/codeflock/internal/support/atomicfile"
	"github.com/Autarquico/codeflock/internal/support/flock"
)

// MaxLine is the longest line of history.jsonl, newline included. A line that
// fits in one write to a file opened for append is never mixed with another.
const MaxLine = 4096

// History is history.jsonl, in the state root of a peer: the summary of every
// Job that `cflk clean` forgot whole. It is append-only and not rotated.
// It is a summary, not an audit record: whoever can write the file can edit it.
type History struct{ path, lock string }

// OpenHistory is the history of the peer whose state root is root.
func OpenHistory(root string) History {
	return History{path: filepath.Join(root, "history.jsonl"), lock: filepath.Join(root, "history.lock")}
}

// Path is the file.
func (h History) Path() string { return h.path }

// Append adds the summary as one line. Everyone who writes holds history.lock; the
// line is written with one write on a file open for append and is on disk when
// Append returns. If it cannot be written the error says so and nothing is half-written
// that a reader would take for a line: a torn last line is skipped on read.
func (h History) Append(s Summary) error {
	line, err := encodeLine(s)
	if err != nil {
		return err
	}
	root := filepath.Dir(h.path)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("stats: %w", err)
	}
	release, err := flock.Lock(h.lock)
	if err != nil {
		return err
	}
	defer release()
	_, statErr := os.Stat(h.path)
	f, err := os.OpenFile(h.path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600) //nolint:gosec // the state root of this peer
	if err != nil {
		return fmt.Errorf("stats: opening history: %w", err)
	}
	defer f.Close() //nolint:errcheck // closed for real below, on the success path
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stats: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errNotRegular
	}
	if info.Mode().Perm() != 0o600 {
		if err := f.Chmod(0o600); err != nil {
			return fmt.Errorf("stats: history is not private and cannot be made so: %w", err)
		}
	}
	if info.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, info.Size()-1); err != nil {
			return fmt.Errorf("stats: %w", err)
		}
		if last[0] != '\n' { // a torn line: ours must start on a line of its own
			line = append([]byte{'\n'}, line...)
		}
	}
	if n, err := f.Write(line); err != nil || n != len(line) {
		return fmt.Errorf("stats: writing history: %w", errors.Join(err, io.ErrShortWrite))
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("stats: syncing history: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("stats: closing history: %w", err)
	}
	if statErr != nil {
		return atomicfile.SyncDir(root)
	}
	return nil
}

// encodeLine is the summary as one line of at most MaxLine bytes: the oldest
// entries of Last go first, which changes no figure.
func encodeLine(s Summary) ([]byte, error) {
	s.Last = append([]Launch{}, s.Last...)
	for {
		raw, err := json.Marshal(s)
		if err != nil {
			return nil, fmt.Errorf("stats: encoding the summary of %s: %w", s.Job, err)
		}
		if len(raw)+1 <= MaxLine {
			return append(raw, '\n'), nil
		}
		if len(s.Last) == 0 {
			return nil, fmt.Errorf("stats: the summary of %s does not fit in a line of %d bytes", s.Job, MaxLine)
		}
		s.Last = s.Last[1:]
	}
}

// Read is the summaries in the file, one per Job: of the lines of a Job the last
// one is the one that counts (a clean that failed halfway and was repeated left two).
// A line that does not parse, one that is too long and an unfinished last line are skipped.
func (h History) Read() ([]Summary, error) {
	f, err := os.Open(h.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("stats: reading history: %w", err)
	}
	defer f.Close() //nolint:errcheck // read only
	br := bufio.NewReaderSize(f, 2*MaxLine)
	index := map[string]int{}
	var out []Summary
	for {
		line, err := br.ReadSlice('\n')
		for errors.Is(err, bufio.ErrBufferFull) {
			line, err = nil, skipRest(br)
		}
		if err != nil { // the end of the file: what has no newline was torn
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			return nil, fmt.Errorf("stats: reading history: %w", err)
		}
		var s Summary
		if line == nil || json.Unmarshal(line, &s) != nil || s.Job == "" {
			continue
		}
		if s.Last == nil {
			s.Last = []Launch{}
		}
		if i, seen := index[s.Job]; seen {
			out[i] = s
			continue
		}
		index[s.Job] = len(out)
		out = append(out, s)
	}
}

// skipRest drops the rest of a line that did not fit the buffer; it returns the
// error of the read that ended it (nil if it ended with a newline).
func skipRest(br *bufio.Reader) error {
	for {
		_, err := br.ReadSlice('\n')
		if !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
	}
}
