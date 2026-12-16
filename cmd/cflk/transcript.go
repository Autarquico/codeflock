package main

import (
	"context"
	"errors"

	"github.com/Autarquico/codeflock/internal/adapters/harness"
	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/sessions"
	"github.com/Autarquico/codeflock/internal/peer/sessions/transcript"
	"github.com/Autarquico/codeflock/internal/peer/wire"
)

// transcriptWindow is the most bytes of a session one read takes: what a page
// costs in memory, whatever the size of the file or of its lines.
const transcriptWindow = 4 << 20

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
	t, err := s.l.transcript(ctx, id, gen, after)
	var coded *domain.Error
	if err != nil && !errors.As(err, &coded) {
		// What fails on this machine (a path, a permission) is not for another peer.
		return wire.Transcript{}, domain.NewError(domain.CodeInternal, "the transcript could not be read", nil)
	}
	return t, err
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

// servePage is the page that follows the cursor: it decodes it, has the
// transcript package read the page, and encodes the cursor that follows.
func servePage(ctx context.Context, path, adapter, session, after string) (wire.Transcript, error) {
	cur := wire.Cursor{Session: session}
	if after != "" {
		c, err := wire.DecodeCursor(after)
		if err != nil || c.Session != session {
			return wire.Transcript{}, reset("the cursor is not of this session")
		}
		cur = c
	}
	res, err := transcript.Page(ctx, path, adapter, transcript.Position{Offset: cur.Offset, Tail: cur.Tail}, transcriptWindow, wire.MaxBody)
	if errors.Is(err, transcript.ErrNotLineEnd) || errors.Is(err, transcript.ErrTailMismatch) {
		return wire.Transcript{}, reset(err.Error())
	}
	if err != nil {
		return wire.Transcript{}, err
	}
	next := wire.Cursor{Session: session, Offset: res.Next.Offset, Tail: res.Next.Tail}
	return wire.Transcript{Entries: res.Entries, Next: next.Encode(), EOF: res.EOF}, nil
}

// TranscriptPage is the page of the conversation of the Job after the cursor
// (none is the first), read from this peer's own files when the Job is here and
// asked of its owner when it is not; the cursor is the one the last page gave.
func (f *fleet) TranscriptPage(ctx context.Context, id, after string) (wire.Transcript, error) {
	t, _, err := f.transcriptOf(ctx, id, after)
	return t, err
}

// transcriptOf is TranscriptPage with the Job as its owner had it, from the one
// locate the page costs.
func (f *fleet) transcriptOf(ctx context.Context, id, after string) (wire.Transcript, cli.JobView, error) {
	o, err := f.locate(ctx, id)
	if err != nil {
		return wire.Transcript{}, cli.JobView{}, err
	}
	if o.peer == nil {
		t, err := f.local.transcript(ctx, o.view.ID, o.view.Gen, after)
		return t, o.view, err
	}
	resp, _, err := f.callWith(ctx, o, wire.Request{Op: wire.OpTranscript, After: after}, nil)
	if err != nil {
		return wire.Transcript{}, cli.JobView{}, err
	}
	return *resp.Transcript, o.view, nil
}

// Transcript is TranscriptPage as the CLI and the MCP tools see it.
func (f *fleet) Transcript(ctx context.Context, id, after string) (cli.TranscriptPage, error) {
	t, view, err := f.transcriptOf(ctx, id, after)
	if err != nil {
		return cli.TranscriptPage{}, err
	}
	entries := make([]cli.TranscriptEntry, len(t.Entries))
	for i, e := range t.Entries {
		entries[i] = cli.TranscriptEntry(e)
	}
	return cli.TranscriptPage{Entries: entries, Next: t.Next, EOF: t.EOF, Job: view}, nil
}
