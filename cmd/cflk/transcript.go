package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/Autarquico/codeflock/internal/adapters/harness"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/sessions"
	"github.com/Autarquico/codeflock/internal/peer/sessions/transcript"
	"github.com/Autarquico/codeflock/internal/peer/wire"
)

const (
	// transcriptWindow is the most bytes of a session one read takes: what a page
	// costs in memory, whatever the size of the file or of its lines.
	transcriptWindow = 4 << 20
	// tailChunk is how far back each step looks for the start of the line a cursor ends in.
	tailChunk = 64 << 10
	// omittedReserve is what a page keeps free for the entry that says some were left out.
	omittedReserve = 512
)

// The kinds of the entries a page writes itself, when a line cannot be served as it is.
const (
	kindLineTooLarge   = "line_too_large"
	kindEntriesOmitted = "entries_omitted"
)

// shares says whether the owner lets other peers read the transcripts of its
// Jobs: [transcript] share = true in its config. A config it cannot read is a no.
func (l *localJobs) shares() bool {
	path := l.over.config
	if path == "" {
		var err error
		if path, err = discovery.DefaultConfigPath(); err != nil {
			return false
		}
	}
	cfg, err := discovery.ReadConfig(path)
	return err == nil && cfg.Transcript.Share
}

func (s peerService) Transcript(ctx context.Context, id string, gen int, after string) (wire.Transcript, error) {
	if !s.l.shares() {
		return wire.Transcript{}, domain.NewError(domain.CodeTranscriptNotShared,
			"this peer does not share its transcripts: its owner sets [transcript] share = true in its config", nil)
	}
	return s.l.transcript(ctx, id, gen, after)
}

// transcript is the page of the conversation of the Job after the cursor, for an
// order that expects the Job in generation gen. It does not ask whether the
// transcript is shared: that is for what comes from another peer.
func (l *localJobs) transcript(ctx context.Context, id string, gen int, after string) (wire.Transcript, error) {
	p, err := l.open()
	if err != nil {
		return wire.Transcript{}, err
	}
	var out wire.Transcript
	err = p.store.WithLock(id, func(j *job.Job) error {
		if err := j.ExpectGen(gen); err != nil {
			return err
		}
		if j.SessionID == "" {
			return domain.NewError(domain.CodeNotFound, "the Job has no session", nil)
		}
		_, files, err := p.sessions.Files(ctx, j.SessionID, j.Harness)
		if errors.Is(err, sessions.ErrNotFound) || errors.Is(err, harness.ErrSessionNotFound) {
			return domain.NewError(domain.CodeNotFound, "the session of the Job is not on this peer", nil)
		}
		if err != nil {
			return err
		}
		out, err = servePage(ctx, files.Transcript, j.Harness, j.SessionID, after)
		return err
	})
	return out, mapErr(err)
}

func reset(why string) error {
	return domain.NewError(domain.CodeTranscriptReset, why, nil)
}

// servePage reads the page that follows the cursor. Paging is by whole lines: a
// page ends where a line ends, the cursor says where, and a last line that is
// not whole yet is not served and does not advance it. Calls and results are
// paired among the lines one read takes (a window), so that a call whose result
// is on a later page is unknown on this one, and its result has no tool on its
// own: each page is consistent in itself and nothing is repeated.
func servePage(ctx context.Context, path, adapter, session, after string) (wire.Transcript, error) {
	cur := wire.Cursor{Session: session}
	if after != "" {
		c, err := wire.DecodeCursor(after)
		if err != nil || c.Session != session {
			return wire.Transcript{}, reset("the cursor is not of this session")
		}
		cur = c
	}
	f, err := os.Open(path) //nolint:gosec // the transcript of a session the harness located
	if err != nil {
		return wire.Transcript{}, err
	}
	defer f.Close()
	if cur.Offset > 0 {
		if err := checkCursor(f, cur); err != nil {
			return wire.Transcript{}, err
		}
	}
	// A window with nothing to show (lines the harness wrote for itself) is not a page: the next one is read.
	for {
		if err := ctx.Err(); err != nil {
			return wire.Transcript{}, err
		}
		t, next, err := readWindow(f, adapter, cur)
		if err != nil {
			return wire.Transcript{}, err
		}
		if len(t.Entries) > 0 || t.EOF {
			t.Next = next.Encode()
			return t, nil
		}
		cur = next
	}
}

// checkCursor is whether the cursor still fits the file: its offset is right
// after a newline, and the line that ends there is the one it hashed.
func checkCursor(f *os.File, cur wire.Cursor) error {
	var nl [1]byte
	if n, _ := f.ReadAt(nl[:], cur.Offset-1); n != 1 || nl[0] != '\n' {
		return reset("the cursor is not at the end of a line")
	}
	start, err := lineStart(f, cur.Offset-1)
	if err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, start, cur.Offset-start)); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != cur.Tail {
		return reset("the session is not the one the cursor was given for")
	}
	return nil
}

// lineStart is where the line whose newline is at nl begins.
func lineStart(f *os.File, nl int64) (int64, error) {
	buf := make([]byte, tailChunk)
	for end := nl; end > 0; {
		n := min(int64(len(buf)), end)
		if _, err := f.ReadAt(buf[:n], end-n); err != nil {
			return 0, err
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return end - n + int64(i) + 1, nil
		}
		end -= n
	}
	return 0, nil
}

// readWindow serves what fits of the whole lines of the next window after cur,
// and says where it ended.
func readWindow(f *os.File, adapter string, cur wire.Cursor) (wire.Transcript, wire.Cursor, error) {
	size, err := f.Stat()
	if err != nil {
		return wire.Transcript{}, cur, err
	}
	// One byte more than what the file has, so that a read that reaches the end says so.
	buf := make([]byte, min(transcriptWindow, max(size.Size()-cur.Offset, 0)+1))
	n, err := f.ReadAt(buf, cur.Offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return wire.Transcript{}, cur, err
	}
	data, atEnd := buf[:n], n < len(buf)
	ends := lineEnds(data)
	if len(ends) == 0 {
		if atEnd || len(data) < transcriptWindow {
			return wire.Transcript{EOF: true}, cur, nil // a line being written: not served, no advance
		}
		return oversize(f, data, cur)
	}

	lines := make([][]byte, len(ends))
	for i, end := range ends {
		lines[i] = bytes.TrimSpace(data[lineBegin(ends, i):end])
	}
	groups, err := transcript.Lines(adapter, lines)
	if err != nil {
		return wire.Transcript{}, cur, err
	}
	entries, consumed := fill(groups)
	last := ends[consumed-1]
	next := wire.Cursor{Session: cur.Session, Offset: cur.Offset + int64(last), Tail: hashOf(data[lineBegin(ends, consumed-1):last])}
	return wire.Transcript{EOF: atEnd && consumed == len(ends), Entries: entries}, next, nil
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
func fill(groups [][]transcript.Entry) (entries []transcript.Entry, consumed int) {
	used := 2
	for i, g := range groups {
		scrubbed := make([]transcript.Entry, len(g))
		cost := 0
		for j, e := range g {
			scrubbed[j] = transcript.Scrub(e)
			cost += entrySize(scrubbed[j])
		}
		if len(entries) > 0 && used+cost > wire.MaxBody {
			return entries, i
		}
		if cost > wire.MaxBody-used {
			scrubbed = leave(scrubbed)
		}
		entries = append(entries, scrubbed...)
		used += cost
		consumed = i + 1
	}
	return entries, consumed
}

// leave keeps the leading entries of one line that fit in a page, and an entry
// that says the others were left out.
func leave(g []transcript.Entry) []transcript.Entry {
	used, kept := 2+omittedReserve, 0
	for kept < len(g) && used+entrySize(g[kept]) <= wire.MaxBody {
		used += entrySize(g[kept])
		kept++
	}
	return append(g[:kept:kept], transcript.Entry{At: g[0].At, Role: transcript.RoleOther, Kind: kindEntriesOmitted})
}

func entrySize(e transcript.Entry) int {
	raw, _ := json.Marshal(e)
	return len(raw) + 1
}

// oversize serves a line that does not end inside the window as one entry that
// has no text: it is read on, not kept, to find where it ends. A line that
// does not end in the file is one being written.
func oversize(f *os.File, data []byte, cur wire.Cursor) (wire.Transcript, wire.Cursor, error) {
	h := sha256.New()
	h.Write(data)
	chunk := make([]byte, tailChunk)
	for at := cur.Offset + int64(len(data)); ; {
		n, err := f.ReadAt(chunk, at)
		if err != nil && !errors.Is(err, io.EOF) {
			return wire.Transcript{}, cur, err
		}
		if i := bytes.IndexByte(chunk[:n], '\n'); i >= 0 {
			h.Write(chunk[:i+1])
			next := wire.Cursor{Session: cur.Session, Offset: at + int64(i) + 1, Tail: hex.EncodeToString(h.Sum(nil))}
			return wire.Transcript{Entries: []transcript.Entry{{Role: transcript.RoleOther, Kind: kindLineTooLarge}}}, next, nil
		}
		if n < len(chunk) {
			return wire.Transcript{EOF: true}, cur, nil
		}
		h.Write(chunk[:n])
		at += int64(n)
	}
}

// TranscriptPage is the page of the conversation of the Job after the cursor
// (none is the first), read from this peer's own files when the Job is here and
// asked of its owner when it is not; the cursor is the one the last page gave.
func (f *fleet) TranscriptPage(ctx context.Context, id, after string) (wire.Transcript, error) {
	o, err := f.locate(ctx, id)
	if err != nil {
		return wire.Transcript{}, err
	}
	if o.peer == nil {
		return f.local.transcript(ctx, o.view.ID, o.view.Gen, after)
	}
	resp, _, err := f.callWith(ctx, o, wire.Request{Op: wire.OpTranscript, After: after}, nil)
	if err != nil {
		return wire.Transcript{}, err
	}
	return *resp.Transcript, nil
}
