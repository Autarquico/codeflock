//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/remote"
	"github.com/Autarquico/codeflock/internal/peer/sessions/transcript"
	"github.com/Autarquico/codeflock/internal/peer/wire"
	"github.com/Autarquico/codeflock/internal/support/redact"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
)

// shareTranscripts is what the owner of peer writes in its config to let the others read.
func (n *moveNet) shareTranscripts(t *testing.T, peer string, share bool) {
	t.Helper()
	body := fmt.Sprintf("[transcript]\nshare = %v\n", share)
	if err := os.WriteFile(n.peers[peer].config, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (n *moveNet) sessionPath(t *testing.T, peer, id string) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(n.peers[peer].home, "projects", "*", n.record(t, peer, id).SessionID+".jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("transcript of %s: %v %v", id, paths, err)
	}
	return paths[0]
}

// conversation is the first line the harness wrote (it names the directory the
// session ran in, so the session can be found) and then the lines given. The
// first line is the entry "secretPlan".
func (n *moveNet) conversation(t *testing.T, peer, id string, lines ...string) string {
	t.Helper()
	path := n.sessionPath(t, peer, id)
	raw, err := os.ReadFile(path) //nolint:gosec // a file of the test
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := bytes.Cut(raw, []byte("\n"))
	if err := os.WriteFile(path, []byte(string(first)+"\n"+strings.Join(lines, "")), 0o600); err != nil { //nolint:gosec // a file of the test
		t.Fatal(err)
	}
	return path
}

func claudeLine(role string, blocks ...map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"type": role, "timestamp": "2026-01-01T00:00:00Z", "message": map[string]any{"role": role, "content": blocks}})
	return string(raw) + "\n"
}

func textBlock(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

// pages asks pages of the transcript until eof, as the client of 8.4c will, and
// returns what each one said.
func pages(t *testing.T, f *fleet, id string) []wire.Transcript {
	t.Helper()
	var out []wire.Transcript
	after := ""
	for range 100 {
		p, err := f.TranscriptPage(t.Context(), id, after)
		if err != nil {
			t.Fatalf("page %d after %q: %v", len(out)+1, after, err)
		}
		out = append(out, p)
		if p.EOF {
			return out
		}
		after = p.Next
	}
	t.Fatal("the transcript does not end")
	return nil
}

func texts(ps []wire.Transcript) []string {
	var out []string
	for _, p := range ps {
		for _, e := range p.Entries {
			out = append(out, e.Text)
		}
	}
	return out
}

func TestTranscriptOfAnOwnerThatDoesNotShareIsForItsOwnPeerOnly(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "laptop")

	_, err := n.fleet("mini").TranscriptPage(t.Context(), v.ID, "")
	requireCode(t, err, domain.CodeTranscriptNotShared)
	here, err := n.fleet("laptop").TranscriptPage(t.Context(), v.ID, "")
	if err != nil || len(here.Entries) != 1 || here.Entries[0].Text != secretPlan {
		t.Fatalf("the owner reading its own Job: %+v, %v", here, err)
	}

	n.shareTranscripts(t, "laptop", false)
	_, err = n.fleet("mini").TranscriptPage(t.Context(), v.ID, "")
	requireCode(t, err, domain.CodeTranscriptNotShared)

	n.shareTranscripts(t, "laptop", true)
	there, err := n.fleet("mini").TranscriptPage(t.Context(), v.ID, "")
	if err != nil || len(there.Entries) != 1 || there.Entries[0].Text != secretPlan || !there.EOF {
		t.Fatalf("another peer once it shares: %+v, %v", there, err)
	}
	if _, err := n.peers["laptop"].transcript(t.Context(), v.ID, 99, ""); codeOf(err) != domain.CodeStaleLease {
		t.Errorf("a generation that is not the Job's: %v", err)
	}
}

func TestTranscriptCarriesTheRedactedTextAndNothingTheRedactionKnowsToHide(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "laptop")
	n.shareTranscripts(t, "laptop", true)
	const (
		email  = "write to alice@example.com please"
		url    = "see https://example.com/cb?token=SECRETTOKEN123&x=1 now"
		bearer = "Authorization: Bearer abcdef0123456789"
		key    = "the key is sk-ant-abcdefghijklmnopqrstuvwxyz0123"
		pem    = "-----BEGIN PRIVATE KEY-----\nMIIBVgIBADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----"
	)
	raw := []string{email, url, bearer, key, pem}
	var lines []string
	for _, s := range raw {
		lines = append(lines, claudeLine("user", textBlock(s)))
	}
	n.conversation(t, "laptop", v.ID, lines...)

	// What the owner puts on the wire, byte by byte.
	var answer bytes.Buffer
	var request bytes.Buffer
	if err := wire.WriteRequest(&request, wire.Request{Op: wire.OpTranscript, Job: v.ID, Gen: n.record(t, "laptop", v.ID).Gen, Version: remote.Version}, nil); err != nil {
		t.Fatal(err)
	}
	if err := n.peers["laptop"].servePeer(t.Context(), &request, &answer); err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"alice", "example.com", "SECRETTOKEN123", "https://"} {
		if strings.Contains(answer.String(), leak) {
			t.Errorf("the response carries %q: %s", leak, answer.String())
		}
	}
	resp, _, err := wire.ReadResponse(bytes.NewReader(answer.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	got := resp.Transcript.Entries
	if len(got) != 1+len(raw) {
		t.Fatalf("%d entries: %+v", len(got), got)
	}
	for i, s := range raw {
		if got[i+1].Text != redact.Text(s) {
			t.Errorf("entry %d = %q, want what redact.Text gives: %q", i, got[i+1].Text, redact.Text(s))
		}
	}
	if got[1].Text != "write to <redacted> please" || got[2].Text != "see <redacted> now" {
		t.Errorf("email and URL: %q, %q", got[1].Text, got[2].Text)
	}
	// What the redaction does not know how to hide: if it learns, this test says so.
	for i, s := range []string{bearer, key, pem} {
		if got[i+3].Text != s {
			t.Errorf("%q changed on the wire: %q", s, got[i+3].Text)
		}
	}
}

func TestTranscriptPairsACallWithItsResultWithinAPage(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop")
	v := n.started(t, "laptop")
	n.conversation(t, "laptop", v.ID,
		claudeLine("assistant", map[string]any{"type": "tool_use", "id": "c1", "name": "Bash", "input": map[string]any{"command": "ls"}}),
		claudeLine("user", map[string]any{"type": "tool_result", "tool_use_id": "c1", "content": "a b", "is_error": false}),
		claudeLine("assistant", map[string]any{"type": "tool_use", "id": "c2", "name": "Bash", "input": map[string]any{}}),
	)
	ps := pages(t, n.fleet("laptop"), v.ID)
	if len(ps) != 1 || len(ps[0].Entries) != 4 {
		t.Fatalf("pages = %+v", ps)
	}
	e := ps[0].Entries
	if e[1].Outcome != transcript.OutcomeOK || e[2].Tool != "Bash" || e[3].Outcome != transcript.OutcomeUnknown {
		t.Errorf("entries = %+v", e)
	}
}

func TestTranscriptOfABigSessionComesInPagesWithoutRepeatingOrLosingAnEntry(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "laptop")
	n.shareTranscripts(t, "laptop", true)
	var lines []string
	var want []string
	add := func(s string) {
		lines = append(lines, claudeLine("user", textBlock(s)))
		want = append(want, s)
	}
	filler := strings.Repeat("x", 4<<10)
	for i := range 400 {
		add(fmt.Sprintf("line-%04d %s", i, filler))
	}
	big := "big " + strings.Repeat("y", 2<<20)
	lines = append(lines, claudeLine("user", textBlock(big)))
	want = append(want, "") // the one that comes cut
	for i := 400; i < 800; i++ {
		add(fmt.Sprintf("line-%04d %s", i, filler))
	}
	path := n.conversation(t, "laptop", v.ID, lines...)
	if info, _ := os.Stat(path); info.Size() < 5<<20 {
		t.Fatalf("the session is only %d bytes", info.Size())
	}

	ps := pages(t, n.fleet("mini"), v.ID) // every page crosses the wire: none can pass MaxBody
	if len(ps) < 3 {
		t.Errorf("%d pages", len(ps))
	}
	for i, p := range ps {
		if body, _ := json.Marshal(p); len(body) > wire.MaxBody {
			t.Errorf("page %d is %d bytes encoded, over MaxBody %d", i, len(body), wire.MaxBody)
		}
	}
	got := texts(ps)
	if len(got) != 1+len(want) || got[0] != secretPlan {
		t.Fatalf("%d entries, want %d", len(got), 1+len(want))
	}
	for i, w := range want {
		switch {
		case w == "":
			if !strings.HasPrefix(got[i+1], "big y") || !strings.HasSuffix(got[i+1], transcript.Cut) || len(got[i+1]) != transcript.EntryLimit+len(transcript.Cut) {
				t.Errorf("the big line: %d bytes", len(got[i+1]))
			}
		case got[i+1] != w[:min(len(w), transcript.EntryLimit)]:
			t.Fatalf("entry %d = %.20q, want %.20q", i, got[i+1], w)
		}
	}
	for i, p := range ps[:len(ps)-1] {
		if len(p.Entries) == 0 {
			t.Errorf("page %d has no entries and is not the last", i)
		}
	}
}

func TestTranscriptServesALineBiggerThanTheWindowAsAnEntryWithoutText(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "laptop")
	n.shareTranscripts(t, "laptop", true)
	n.conversation(t, "laptop", v.ID,
		claudeLine("user", textBlock("before")),
		claudeLine("user", textBlock(strings.Repeat("z", transcriptWindow+1<<20))),
		claudeLine("user", textBlock("after")),
	)
	ps := pages(t, n.fleet("mini"), v.ID)
	var kinds, got []string
	for _, p := range ps {
		for _, e := range p.Entries {
			kinds, got = append(kinds, e.Kind), append(got, e.Text)
		}
	}
	if len(got) != 4 || got[1] != "before" || kinds[2] != transcript.KindLineTooLarge || got[2] != "" || got[3] != "after" {
		t.Errorf("entries = %q kinds = %q", got, kinds)
	}
}

func TestTranscriptOfALineWithMoreEntriesThanAPageSaysItLeftOutTheRest(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "laptop")
	n.shareTranscripts(t, "laptop", true)
	blocks := make([]map[string]any, 100)
	for i := range blocks {
		blocks[i] = textBlock(strings.Repeat("w", 20<<10))
	}
	n.conversation(t, "laptop", v.ID, claudeLine("user", blocks...), claudeLine("user", textBlock("next")))
	ps := pages(t, n.fleet("mini"), v.ID)
	// The first page is the line of the plan, which leaves no room for the big one; the second is the big one alone.
	if len(ps) != 3 || len(ps[0].Entries) != 1 {
		t.Fatalf("%d pages, first has %d entries", len(ps), len(ps[0].Entries))
	}
	all := ps[1].Entries
	if len(all) < 10 || all[len(all)-1].Kind != transcript.KindEntriesOmitted || ps[2].Entries[0].Text != "next" {
		t.Errorf("the big line: %d entries, last %+v; then %+v", len(all), all[len(all)-1], ps[2].Entries)
	}
}

func TestTranscriptHalfWrittenLastLineIsNeitherServedNorSkipped(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop")
	v := n.started(t, "laptop")
	whole := claudeLine("user", textBlock("complete"))
	later := claudeLine("user", textBlock("written later"))
	path := n.conversation(t, "laptop", v.ID, whole, later[:len(later)/2])
	f := n.fleet("laptop")

	first, err := f.TranscriptPage(t.Context(), v.ID, "")
	if err != nil || !first.EOF || len(first.Entries) != 2 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	stay, err := f.TranscriptPage(t.Context(), v.ID, first.Next)
	if err != nil || !stay.EOF || len(stay.Entries) != 0 || stay.Next != first.Next {
		t.Fatalf("while it is half written = %+v, %v", stay, err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // a file of the test
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(later[len(later)/2:]); err != nil {
		t.Fatal(err)
	}
	done, err := f.TranscriptPage(t.Context(), v.ID, first.Next)
	if err != nil || len(done.Entries) != 1 || done.Entries[0].Text != "written later" {
		t.Fatalf("once whole = %+v, %v", done, err)
	}
}

func TestTranscriptCursorThatDoesNotFitTheSessionIsAResetNotAGuess(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "laptop")
	n.shareTranscripts(t, "laptop", true)
	line := func(s string) string { return claudeLine("user", textBlock(s)) }
	path := n.conversation(t, "laptop", v.ID, line("aaaaaaaa"), line("bbbbbbbb"), line("cccccccc"))
	f := n.fleet("mini")
	first, err := f.TranscriptPage(t.Context(), v.ID, "")
	if err != nil || len(first.Entries) != 4 {
		t.Fatal(first, err)
	}
	good, _ := wire.DecodeCursor(first.Next)

	inTheMiddle := wire.Cursor{Session: good.Session, Offset: good.Offset - 10, Tail: good.Tail}.Encode()
	if _, err := f.TranscriptPage(t.Context(), v.ID, inTheMiddle); codeOf(err) != domain.CodeTranscriptReset {
		t.Errorf("a cursor in the middle of a line: %v", err)
	}
	beyond := wire.Cursor{Session: good.Session, Offset: good.Offset + 1000, Tail: good.Tail}.Encode()
	if _, err := f.TranscriptPage(t.Context(), v.ID, beyond); codeOf(err) != domain.CodeTranscriptReset {
		t.Errorf("a cursor beyond the file: %v", err)
	}
	another := wire.Cursor{Session: "another-session", Offset: good.Offset, Tail: good.Tail}.Encode()
	if _, err := f.TranscriptPage(t.Context(), v.ID, another); codeOf(err) != domain.CodeTranscriptReset {
		t.Errorf("a cursor of another session: %v", err)
	}
	if _, err := n.fleet("laptop").TranscriptPage(t.Context(), v.ID, "AAAA"); codeOf(err) != domain.CodeTranscriptReset {
		t.Errorf("a cursor that is not one: %v", err)
	}

	// The session replaced by another of the same length: the line the cursor ends in is not the same.
	raw, _ := os.ReadFile(path)                                                                                      //nolint:gosec // a file of the test
	if err := os.WriteFile(path, bytes.Replace(raw, []byte("cccccccc"), []byte("dddddddd"), 1), 0o600); err != nil { //nolint:gosec // a file of the test
		t.Fatal(err)
	}
	if _, err := f.TranscriptPage(t.Context(), v.ID, first.Next); codeOf(err) != domain.CodeTranscriptReset {
		t.Errorf("the session replaced by another of the same length: %v", err)
	}
	if err := os.WriteFile(path, raw[:len(raw)/2], 0o600); err != nil { //nolint:gosec // a file of the test
		t.Fatal(err)
	}
	if _, err := f.TranscriptPage(t.Context(), v.ID, first.Next); codeOf(err) != domain.CodeTranscriptReset {
		t.Errorf("a session that is shorter: %v", err)
	}
}

func TestTranscriptErrorWithoutACodeReachesAPeerWithoutThePathOfTheFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "laptop")
	n.shareTranscripts(t, "laptop", true)
	path := n.conversation(t, "laptop", v.ID, claudeLine("user", textBlock("hello")))
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })

	_, err := n.fleet("mini").TranscriptPage(t.Context(), v.ID, "")
	if err == nil {
		t.Fatal("an unreadable session was served")
	}
	if strings.Contains(err.Error(), path) || strings.Contains(err.Error(), filepath.Dir(path)) || codeOf(err) != domain.CodeInternal {
		t.Errorf("the peer saw %q (code %q)", err, codeOf(err))
	}
}

func TestCflkTranscriptOverTheFleetPrintsTheConversationAndRefusesAnOwnerThatDoesNotShare(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "laptop")
	n.conversation(t, "laptop", v.ID,
		claudeLine("assistant", map[string]any{"type": "tool_use", "id": "c1", "name": "Bash", "input": map[string]any{"command": "ls"}}),
		claudeLine("user", map[string]any{"type": "tool_result", "tool_use_id": "c1", "content": "a b", "is_error": true}),
	)
	run := func(peer string, args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := cli.RunContextWith(t.Context(), cli.Options{Jobs: n.fleet(peer)}, append([]string{"transcript"}, args...), strings.NewReader(""), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	code, out, errOut := run("laptop", v.ID)
	if code != 0 || !strings.Contains(out, "tool_call Bash [error]") || !strings.Contains(out, "tool_result Bash [error]  a b") {
		t.Errorf("own peer: code %d, %q, %q", code, out, errOut)
	}
	code, out, errOut = run("mini", v.ID)
	if code == 0 || out != "" || !strings.Contains(errOut, string(domain.CodeTranscriptNotShared)) {
		t.Errorf("another peer: code %d, %q, %q", code, out, errOut)
	}
	n.shareTranscripts(t, "laptop", true)
	if code, out, errOut = run("mini", "--tools", "--json", v.ID); code != 0 || !strings.Contains(out, `"tool":"Bash","ok":0,"error":1,"unknown":0`) {
		t.Errorf("another peer that shares: code %d, %q, %q", code, out, errOut)
	}
}

// lockedBuffer is an output the test reads while the command still writes it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestFollowStopsWhenTheJobMovesToAnotherPeerSayingWhereAndPrintsNothingTwice(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "laptop")
	n.shareTranscripts(t, "laptop", true)
	n.shareTranscripts(t, "mini", true)

	var out, errOut lockedBuffer
	code := make(chan int, 1)
	go func() {
		code <- cli.RunContextWith(t.Context(), cli.Options{Jobs: n.fleet("laptop")}, []string{"transcript", "--follow", v.ID}, strings.NewReader(""), &out, &errOut)
	}()
	eventually(t, "the first page is shown", func() bool { return strings.Contains(out.String(), secretPlan) })

	mustMove(t, n.fleet("laptop"), cli.MoveRequest{ID: v.ID, To: "mini"})

	select {
	case c := <-code:
		if c != 0 {
			t.Errorf("exit %d: %s", c, errOut.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("--follow did not stop when the Job moved")
	}
	if notes := errOut.String(); !strings.Contains(notes, "moved to mini") || !strings.Contains(notes, "cflk transcript --follow "+v.ID) {
		t.Errorf("notes = %q", notes)
	}
	if got := strings.Count(out.String(), secretPlan); got != 1 {
		t.Errorf("the first entry was printed %d times:\n%s", got, out.String())
	}
}
