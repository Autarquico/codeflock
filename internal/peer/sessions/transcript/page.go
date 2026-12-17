package transcript

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
)

const (
	// tailChunk is how far back each step looks for the start of the line a position ends in.
	tailChunk = 64 << 10
	// omittedReserve is what a page keeps free for the entry that says some were left out.
	omittedReserve = 512
)

// The kinds of the entries a page writes itself, when a line cannot be served as it is.
const (
	KindLineTooLarge   = "line_too_large"
	KindEntriesOmitted = "entries_omitted"
)

// A Position that does not fit the file is one of these: the reader cannot
// know where the page it asks for would begin.
var (
	ErrNotLineEnd   = errors.New("the cursor is not at the end of a line")
	ErrTailMismatch = errors.New("the session is not the one the cursor was given for")
)

// Position is where a page begins: Offset is right after a newline (0 is the
// start), and Tail the hash of the line that ends there.
type Position struct {
	Offset int64
	Tail   string
}

// Result is a page: its entries (redacted and bounded, as everything that
// leaves this package), where the next one begins, and whether the end of the
// file was reached.
type Result struct {
	Entries []Entry
	Next    Position
	EOF     bool
}

// source is a file that can be read at any offset and whose size can be asked.
type source interface {
	io.ReaderAt
	size() (int64, error)
}

type fileSource struct{ *os.File }

func (f fileSource) size() (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// Page reads the page of the session file at path that begins at at. Paging is
// by whole lines: a page ends where a line ends, Next says where, and a last
// line that is not whole yet is not served and does not advance it. A read
// takes at most window bytes; the calls and results are paired among the lines
// one read takes, so that a call whose result is on a later page is unknown on
// this one, and its result has no tool of its own: each page is consistent in
// itself and nothing is repeated. The entries of a page encode in at most
// budget bytes, unless budget leaves no room even for one.
func Page(ctx context.Context, path, adapter string, at Position, window, budget int) (Result, error) {
	f, err := os.Open(path) //nolint:gosec // the transcript of a session the harness located
	if err != nil {
		return Result{}, err
	}
	defer f.Close()
	return page(ctx, fileSource{f}, adapter, at, window, budget)
}

func page(ctx context.Context, src source, adapter string, at Position, window, budget int) (Result, error) {
	if at.Offset > 0 {
		if err := checkPosition(src, at); err != nil {
			return Result{}, err
		}
	}
	// A window with nothing to show (lines the harness wrote for itself) is not a page: the next one is read.
	for {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		res, err := readWindow(src, adapter, at, window, budget)
		if err != nil {
			return Result{}, err
		}
		if len(res.Entries) > 0 || res.EOF {
			return res, nil
		}
		at = res.Next
	}
}

// checkPosition is whether the position still fits the file: its offset is
// right after a newline, and the line that ends there is the one it hashed.
func checkPosition(src source, at Position) error {
	var nl [1]byte
	if n, _ := src.ReadAt(nl[:], at.Offset-1); n != 1 || nl[0] != '\n' {
		return ErrNotLineEnd
	}
	start, err := lineStart(src, at.Offset-1)
	if err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(src, start, at.Offset-start)); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != at.Tail {
		return ErrTailMismatch
	}
	return nil
}

// lineStart is where the line whose newline is at nl begins.
func lineStart(src io.ReaderAt, nl int64) (int64, error) {
	buf := make([]byte, tailChunk)
	for end := nl; end > 0; {
		n := min(int64(len(buf)), end)
		if _, err := src.ReadAt(buf[:n], end-n); err != nil {
			return 0, err
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return end - n + int64(i) + 1, nil
		}
		end -= n
	}
	return 0, nil
}

// readWindow serves what fits of the whole lines of the next window after at,
// and says where it ended.
func readWindow(src source, adapter string, at Position, window, budget int) (Result, error) {
	size, err := src.size()
	if err != nil {
		return Result{}, err
	}
	// One byte more than what the file has, so that a read that reaches the end says so.
	buf := make([]byte, min(int64(window), max(size-at.Offset, 0)+1))
	n, err := src.ReadAt(buf, at.Offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return Result{}, err
	}
	data, atEnd := buf[:n], n < len(buf)
	ends := lineEnds(data)
	if len(ends) == 0 {
		if atEnd || len(data) < window {
			return Result{EOF: true, Next: at}, nil // a line being written: not served, no advance
		}
		return oversize(src, data, at)
	}

	lines := make([][]byte, len(ends))
	for i, end := range ends {
		lines[i] = bytes.TrimSpace(data[lineBegin(ends, i):end])
	}
	groups, err := readLines(adapter, lines)
	if err != nil {
		return Result{}, err
	}
	entries, consumed := fill(groups, budget)
	last := ends[consumed-1]
	next := Position{Offset: at.Offset + int64(last), Tail: hashOf(data[lineBegin(ends, consumed-1):last])}
	return Result{Entries: entries, Next: next, EOF: atEnd && consumed == len(ends)}, nil
}

// lineEnds are the offsets right after each newline.
func lineEnds(data []byte) []int {
	var ends []int
	for at := 0; ; {
		i := bytes.IndexByte(data[at:], '\n')
		if i < 0 {
			return ends
		}
		at += i + 1
		ends = append(ends, at)
	}
}

func lineBegin(ends []int, i int) int {
	if i == 0 {
		return 0
	}
	return ends[i-1]
}

func hashOf(line []byte) string {
	sum := sha256.Sum256(line)
	return hex.EncodeToString(sum[:])
}

// fill scrubs the entries of the lines, in order, for as long as the page has
// room, and says how many lines it took. A page takes at least one line; one
// whose entries alone do not fit keeps the first and says it left out the rest.
func fill(groups [][]Entry, budget int) (entries []Entry, consumed int) {
	used := 2
	for i, g := range groups {
		scrubbed := make([]Entry, len(g))
		cost := 0
		for j, e := range g {
			scrubbed[j] = scrub(e)
			cost += entrySize(scrubbed[j])
		}
		if len(entries) > 0 && used+cost > budget {
			return entries, i
		}
		if cost > budget-used {
			scrubbed = leave(scrubbed, budget)
		}
		entries = append(entries, scrubbed...)
		used += cost
		consumed = i + 1
	}
	return entries, consumed
}

// leave keeps the leading entries of one line that fit in a page, and an entry
// that says the others were left out.
func leave(g []Entry, budget int) []Entry {
	used, kept := 2+omittedReserve, 0
	for kept < len(g) && used+entrySize(g[kept]) <= budget {
		used += entrySize(g[kept])
		kept++
	}
	return append(g[:kept:kept], Entry{At: g[0].At, Role: RoleOther, Kind: KindEntriesOmitted})
}

func entrySize(e Entry) int {
	raw, _ := json.Marshal(e)
	return len(raw) + 1
}

// oversize serves a line that does not end inside the window as one entry that
// has no text: it is read on, not kept, to find where it ends. A line that
// does not end in the file is one being written.
func oversize(src io.ReaderAt, data []byte, at Position) (Result, error) {
	h := sha256.New()
	h.Write(data)
	chunk := make([]byte, tailChunk)
	for off := at.Offset + int64(len(data)); ; {
		n, err := src.ReadAt(chunk, off)
		if err != nil && !errors.Is(err, io.EOF) {
			return Result{}, err
		}
		if i := bytes.IndexByte(chunk[:n], '\n'); i >= 0 {
			h.Write(chunk[:i+1])
			next := Position{Offset: off + int64(i) + 1, Tail: hex.EncodeToString(h.Sum(nil))}
			return Result{Entries: []Entry{{Role: RoleOther, Kind: KindLineTooLarge}}, Next: next}, nil
		}
		if n < len(chunk) {
			return Result{EOF: true, Next: at}, nil
		}
		h.Write(chunk[:n])
		off += int64(n)
	}
}
