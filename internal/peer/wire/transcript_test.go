package wire

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/peer/sessions/transcript"
)

func cursorAt(offset int64) string {
	c := Cursor{Session: "s-1"}
	if offset > 0 {
		c.Offset, c.Tail = offset, strings.Repeat("a", 64)
	}
	return c.Encode()
}

func page(next string, eof bool, entries ...transcript.Entry) Response {
	return Response{Transcript: &Transcript{Next: next, EOF: eof, Entries: entries}}
}

var hello = transcript.Entry{At: time.Unix(1, 0).UTC(), Role: transcript.RoleUser, Text: "hola"}

// answer writes the response and reads it back, as the client does.
func answer(t *testing.T, resp Response) (Response, error) {
	t.Helper()
	var b bytes.Buffer
	if err := WriteResponse(&b, resp, nil); err != nil {
		return Response{}, err
	}
	got, _, err := ReadResponse(&b)
	return got, err
}

func TestATranscriptRequestNeedsTheJobAGenerationAndTakesOnlyACursor(t *testing.T) {
	for name, r := range map[string]Request{
		"first page": {Op: OpTranscript, Job: testJob, Gen: 1},
		"next page":  {Op: OpTranscript, Job: testJob, Gen: 1, After: cursorAt(10)},
	} {
		if err := r.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, r := range map[string]Request{
		"without gen":       {Op: OpTranscript, Job: testJob},
		"without job":       {Op: OpTranscript, Gen: 1},
		"a cursor of junk":  {Op: OpTranscript, Job: testJob, Gen: 1, After: "no es base64!"},
		"a cursor too long": {Op: OpTranscript, Job: testJob, Gen: 1, After: strings.Repeat("a", MaxCursor+1)},
		"a body":            {Op: OpTranscript, Job: testJob, Gen: 1, Size: 3},
		"a target":          {Op: OpTranscript, Job: testJob, Gen: 1, To: "mini"},
		"cursor in usage":   {Op: OpUsage, Job: testJob, Gen: 1, After: cursorAt(10)},
		"cursor in show":    {Op: OpShow, Job: testJob, After: cursorAt(10)},
	} {
		if err := r.Validate(); !errors.Is(err, ErrProtocol) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestOnlyTheTranscriptOpAdmitsAnAfterInTheHeader(t *testing.T) {
	line := func(op string) string {
		return `{"op":"` + op + `","job":"` + testJob + `","gen":1,"after":"` + cursorAt(10) + `"}` + "\n"
	}
	if _, _, err := ReadRequest(strings.NewReader(line("transcript"))); err != nil {
		t.Errorf("transcript: %v", err)
	}
	for _, op := range []string{"usage", "show", "screen", "stop"} {
		if _, _, err := ReadRequest(strings.NewReader(line(op))); !errors.Is(err, ErrProtocol) {
			t.Errorf("%s: %v", op, err)
		}
	}
	empty := `{"op":"usage","job":"` + testJob + `","gen":1,"after":""}` + "\n"
	if _, _, err := ReadRequest(strings.NewReader(empty)); !errors.Is(err, ErrProtocol) {
		t.Errorf("an empty after on usage: %v", err)
	}
}

func TestAPageTravelsAsAHeaderAndABodyOfEntries(t *testing.T) {
	req := Request{Op: OpTranscript, Job: testJob, Gen: 1, After: cursorAt(10)}
	want := page(cursorAt(50), false, hello, transcript.Entry{At: hello.At, Role: transcript.RoleToolCall, CallID: "c1", Tool: "Bash", Outcome: transcript.OutcomeUnknown})
	got, err := answer(t, want)
	if err != nil {
		t.Fatal(err)
	}
	if err := got.Expect(req); err != nil {
		t.Fatal(err)
	}
	if got.Transcript.Next != want.Transcript.Next || got.Transcript.EOF || len(got.Transcript.Entries) != 2 || got.Transcript.Entries[1].CallID != "c1" || !got.Transcript.Entries[0].At.Equal(hello.At) {
		t.Errorf("got %+v", got.Transcript)
	}
	last, err := answer(t, page(cursorAt(50), true))
	if err != nil || last.Expect(Request{Op: OpTranscript, Job: testJob, Gen: 1, After: cursorAt(50)}) != nil {
		t.Errorf("an empty last page that stays: %+v %v", last, err)
	}
}

func TestATranscriptAnswerIsTheOneOnlyTheTranscriptOpAsksFor(t *testing.T) {
	good := page(cursorAt(50), false, hello)
	good.Size = 10
	req := Request{Op: OpTranscript, Job: testJob, Gen: 1, After: cursorAt(10)}
	if err := good.Expect(req); err != nil {
		t.Fatal(err)
	}
	for _, op := range []Op{OpShow, OpUsage, OpScreen, OpPS, OpQuota, OpHello, OpFinish, OpPrepare} {
		if err := good.Expect(Request{Op: op, Job: testJob, Gen: 1}); !errors.Is(err, ErrProtocol) {
			t.Errorf("a page as the answer of %s: %v", op, err)
		}
	}
	for name, mix := range map[string]func(*Response){
		"a Job":   func(r *Response) { r.Job = &JobView{ID: testJob} },
		"a usage": func(r *Response) { r.Usage = &Usage{Status: UsageNotObservable} },
	} {
		r := page(cursorAt(50), false, hello)
		r.Size = 10
		mix(&r)
		if err := r.Validate(); !errors.Is(err, ErrProtocol) {
			t.Errorf("%s with a page: %v", name, err)
		}
	}
	other := Response{Usage: &Usage{Status: UsageNotObservable}}
	if err := other.Expect(req); !errors.Is(err, ErrProtocol) {
		t.Errorf("a usage as the answer of transcript: %v", err)
	}
}

func TestAHostilePageIsAProtocolErrorAndGivesNothing(t *testing.T) {
	header := func(next string, eof bool, size int) string {
		return `{"transcript":{"next":"` + next + `","eof":` + map[bool]string{true: "true", false: "false"}[eof] + `},"size":` + itoa(size) + "}\n"
	}
	cases := map[string]string{
		"an unknown field in an entry": header(cursorAt(5), false, len(`[{"at":"2026-01-01T00:00:00Z","role":"user","text":"x","extra":1}]`)) + `[{"at":"2026-01-01T00:00:00Z","role":"user","text":"x","extra":1}]`,
		"a field spelled by case":      header(cursorAt(5), false, len(`[{"at":"2026-01-01T00:00:00Z","Role":"user"}]`)) + `[{"at":"2026-01-01T00:00:00Z","Role":"user"}]`,
		"eof false without entries":    header(cursorAt(5), false, 2) + `[]`,
		"a null body":                  header(cursorAt(5), true, 4) + `null`,
		"an entry that is null":        header(cursorAt(5), true, 6) + `[null]`,
		"a role that does not exist":   header(cursorAt(5), true, len(`[{"at":"2026-01-01T00:00:00Z","role":"root"}]`)) + `[{"at":"2026-01-01T00:00:00Z","role":"root"}]`,
		"a cursor of junk":             header("%%%", true, 2) + `[]`,
		"no body":                      header(cursorAt(5), true, 0),
		"a body that is an object":     header(cursorAt(5), true, 2) + `{}`,
	}
	long, _ := json.Marshal([]transcript.Entry{{Role: transcript.RoleUser, Text: strings.Repeat("a", transcript.EntryLimit+len(transcript.Cut)+1)}})
	cases["a text longer than an entry"] = header(cursorAt(5), true, len(long)) + string(long)
	for name, stream := range cases {
		if _, _, err := ReadResponse(strings.NewReader(stream)); !errors.Is(err, ErrProtocol) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestAPageLongerThanMaxBodyIsRefusedByBothEnds(t *testing.T) {
	big := hello
	big.Text = strings.Repeat("a", transcript.EntryLimit)
	var entries []transcript.Entry
	for range MaxBody/transcript.EntryLimit + 2 {
		entries = append(entries, big)
	}
	var b bytes.Buffer
	if err := WriteResponse(&b, page(cursorAt(5), false, entries...), nil); !errors.Is(err, ErrProtocol) {
		t.Errorf("the owner writing it: %v", err)
	}
	raw, _ := json.Marshal(entries)
	stream := `{"transcript":{"next":"` + cursorAt(5) + `","eof":false},"size":` + itoa(len(raw)) + "}\n" + string(raw)
	if _, _, err := ReadResponse(strings.NewReader(stream)); !errors.Is(err, ErrProtocol) {
		t.Errorf("the client reading it: %v", err)
	}
}

func TestAPageThatDoesNotAdvanceIsNotTheAnswer(t *testing.T) {
	req := Request{Op: OpTranscript, Job: testJob, Gen: 1, After: cursorAt(10)}
	other := Cursor{Session: "s-2", Offset: 20, Tail: strings.Repeat("a", 64)}.Encode()
	for name, r := range map[string]Response{
		"the same cursor":                  page(cursorAt(10), false, hello),
		"a cursor behind":                  page(cursorAt(5), false, hello),
		"the same one with entries at eof": page(cursorAt(10), true, hello),
		"a behind one at eof":              page(cursorAt(5), true),
		"another session":                  page(other, false, hello),
	} {
		r.Size = 10
		if err := r.Expect(req); !errors.Is(err, ErrProtocol) {
			t.Errorf("%s: %v", name, err)
		}
	}
	first := page(cursorAt(5), false, hello)
	first.Size = 10
	if err := first.Expect(Request{Op: OpTranscript, Job: testJob, Gen: 1}); err != nil {
		t.Errorf("the first page: %v", err)
	}
	none := page(cursorAt(0), false, hello)
	none.Size = 10
	if err := none.Expect(Request{Op: OpTranscript, Job: testJob, Gen: 1}); !errors.Is(err, ErrProtocol) {
		t.Errorf("a first page that stays at 0: %v", err)
	}
}

func TestACursorIsOpaqueTextTheTwoEndsReadStrictly(t *testing.T) {
	c := Cursor{Session: "abc", Offset: 12, Tail: strings.Repeat("0", 64)}
	if got, err := DecodeCursor(c.Encode()); err != nil || got != c {
		t.Errorf("round trip: %+v %v", got, err)
	}
	if got, err := DecodeCursor(Cursor{Session: "abc"}.Encode()); err != nil || got.Offset != 0 {
		t.Errorf("the start: %+v %v", got, err)
	}
	enc := func(s string) string { return base64Raw(s) }
	for name, text := range map[string]string{
		"empty":                  "",
		"not JSON":               enc("hola"),
		"an unknown field":       enc(`{"s":"a","o":0,"x":1}`),
		"an offset with no hash": enc(`{"s":"a","o":5}`),
		"a hash with no offset":  enc(`{"s":"a","o":0,"t":"` + strings.Repeat("0", 64) + `"}`),
		"a short hash":           enc(`{"s":"a","o":5,"t":"abc"}`),
		"a negative offset":      enc(`{"s":"a","o":-5,"t":"` + strings.Repeat("0", 64) + `"}`),
		"no session":             enc(`{"s":"","o":0}`),
		"two keys alike":         enc(`{"s":"a","s":"b","o":0}`),
		"a null":                 enc(`{"s":null,"o":0}`),
	} {
		if _, err := DecodeCursor(text); !errors.Is(err, ErrProtocol) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func base64Raw(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
