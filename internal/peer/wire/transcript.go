package wire

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"regexp"
	"unicode/utf8"

	"github.com/Autarquico/codeflock/internal/peer/sessions/transcript"
)

// Transcript is one page of the conversation of a Job. Next is the cursor to ask
// the following page with. Entries travel in the body, as a JSON array, so that
// a page is bounded by MaxBody and not by what fits in a header.
type Transcript struct {
	Next    string             `json:"next"`
	EOF     bool               `json:"eof"`
	Entries []transcript.Entry `json:"-"`
}

// Cursor says where a page ended: the session it is of, the offset after the
// last line served and the hash of that line. It travels as opaque text, but
// the two ends read it: the owner to resume, the client to see that a page
// advances.
type Cursor struct {
	Session string `json:"s"`
	Offset  int64  `json:"o"`
	Tail    string `json:"t,omitempty"`
}

// MaxCursor bounds the text of a cursor.
const MaxCursor = 1024

const maxCursorSession = 256

var (
	cursorTextPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	tailPattern       = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func validCursorText(s string) bool { return len(s) <= MaxCursor && cursorTextPattern.MatchString(s) }

// Encode is the opaque text of the cursor.
func (c Cursor) Encode() string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeCursor reads the text a peer gave as a cursor, as strictly as a header.
func DecodeCursor(s string) (Cursor, error) {
	if !validCursorText(s) {
		return Cursor{}, protocolf("the cursor is not valid")
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Cursor{}, protocolf("the cursor is not valid")
	}
	var c Cursor
	if _, err := strictKeys(raw, reflect.TypeOf(c)); err != nil {
		return Cursor{}, protocolf("the cursor is not valid")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	switch {
	case dec.Decode(&c) != nil, c.Session == "", len(c.Session) > maxCursorSession, !utf8.ValidString(c.Session), c.Offset < 0,
		(c.Offset == 0) != (c.Tail == ""), c.Tail != "" && !tailPattern.MatchString(c.Tail):
		return Cursor{}, protocolf("the cursor is not valid")
	}
	return c, nil
}

// Validate bounds what a peer says of a page: its cursor and each entry. The
// entries come with the body, so whether there are any is checked once it is read.
func (t Transcript) Validate() error {
	if _, err := DecodeCursor(t.Next); err != nil {
		return err
	}
	for _, e := range t.Entries {
		if err := validEntry(e); err != nil {
			return err
		}
	}
	return nil
}

// checkNotEmpty refuses a page that is not the last and has nothing in it: it
// would make the reader ask for ever.
func (t Transcript) checkNotEmpty() error {
	if !t.EOF && len(t.Entries) == 0 {
		return protocolf("a transcript page that is not the last has no entries")
	}
	return nil
}

// advances says whether the page goes beyond the cursor it was asked after (none
// is the start): a page with entries or not the last must; the last one with
// nothing may stay where it was.
func (t Transcript) advances(after string) bool {
	next, err := DecodeCursor(t.Next)
	if err != nil {
		return false
	}
	var from Cursor
	if after != "" {
		if from, err = DecodeCursor(after); err != nil {
			return false
		}
		if next.Session != from.Session {
			return false
		}
	}
	if t.EOF && len(t.Entries) == 0 {
		return next.Offset >= from.Offset
	}
	return next.Offset > from.Offset
}

var knownRoles = map[string]bool{
	transcript.RoleUser: true, transcript.RoleAssistant: true, transcript.RoleToolCall: true,
	transcript.RoleToolResult: true, transcript.RoleOther: true,
}

// validEntry bounds an entry to what the normalization of the owner can write.
func validEntry(e transcript.Entry) error {
	switch {
	case !knownRoles[e.Role]:
		return protocolf("transcript entry with role %q", e.Role)
	case e.Outcome != "" && e.Outcome != transcript.OutcomeOK && e.Outcome != transcript.OutcomeError && e.Outcome != transcript.OutcomeUnknown:
		return protocolf("transcript entry with outcome %q", e.Outcome)
	case len(e.Text) > transcript.EntryLimit+len(transcript.Cut) || !utf8.ValidString(e.Text):
		return protocolf("transcript entry with a text that is not valid")
	}
	for _, name := range []string{e.CallID, e.Tool, e.Kind} {
		if len(name) > transcript.NameLimit || !utf8.ValidString(name) {
			return protocolf("transcript entry with a name that is not valid")
		}
	}
	return nil
}

// decodeEntries reads the body of a transcript page: a JSON array of entries, read as strictly as a header.
func decodeEntries(body []byte) ([]transcript.Entry, error) {
	entries := []transcript.Entry{}
	if _, err := strictKeys(body, reflect.TypeOf(entries)); err != nil {
		return nil, protocolf("transcript: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&entries); err != nil {
		return nil, protocolf("transcript: %v", err)
	}
	return entries, nil
}
