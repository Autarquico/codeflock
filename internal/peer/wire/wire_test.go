package wire

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

const (
	testJob    = "job-abcdefghij"
	testCommit = "0123456789abcdef0123456789abcdef01234567"
)

func runRequest() Request {
	return Request{Op: OpRun, Job: testJob, Harness: "claude", Repo: "example.com/o/r", Commit: testCommit, CreatedBy: "mac-mini"}
}

func TestARequestSurvivesTheWire(t *testing.T) {
	var buf bytes.Buffer
	prompt := []byte("fix \"the\" tests; $(rm -rf /)\nthen `stop`")
	if err := WriteRequest(&buf, runRequest(), prompt); err != nil {
		t.Fatal(err)
	}
	req, body, err := ReadRequest(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if req.Job != testJob || req.Size != int64(len(prompt)) || !bytes.Equal(body, prompt) {
		t.Errorf("got %+v %q", req, body)
	}
}

func TestARequestThatDoesNotMatchItsOpIsRefused(t *testing.T) {
	bad := map[string]Request{
		"unknown op":         {Op: "exec"},
		"show without job":   {Op: OpShow},
		"ps with a job":      {Op: OpPS, Job: testJob},
		"job id with shell":  {Op: OpShow, Job: "job-$(id)aaaaa"},
		"upper case id":      {Op: OpShow, Job: "job-ABCDEFGHIJ"},
		"negative gen":       {Op: OpShow, Job: testJob, Gen: -1},
		"gen on run":         {Op: OpRun, Job: testJob, Gen: 2},
		"repo not normal":    {Op: OpMirror, Repo: "https://example.com/o/r.git"},
		"repo with dots":     {Op: OpMirror, Repo: "example.com/../r"},
		"hello with a body":  {Op: OpHello, Size: 3},
		"run with a bad sha": {Op: OpRun, Job: testJob, Harness: "claude", Repo: "example.com/o/r", Commit: "main", CreatedBy: "a", Size: 1},
		"run name is an opt": {Op: OpRun, Job: testJob, Harness: "claude", Repo: "example.com/o/r", Commit: testCommit, CreatedBy: "-oProxyCommand=x", Size: 1},
		"commit outside run": {Op: OpShow, Job: testJob, Commit: testCommit},
		"send without body":  {Op: OpSend, Job: testJob},
	}
	for name, req := range bad {
		if err := req.Validate(); !errors.Is(err, ErrProtocol) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAStreamThatDoesNotMatchItsHeaderIsRefusedWhole(t *testing.T) {
	good := `{"op":"send","job":"` + testJob + `","size":5}` + "\n"
	bad := map[string]string{
		"truncated body":     good + "abc",
		"extra after body":   good + "abcdef",
		"unknown field":      `{"op":"ps","cwd":"/"}` + "\n",
		"two values":         `{"op":"ps"}{"op":"ps"}` + "\n",
		"no newline":         `{"op":"ps"}`,
		"not json":           "ps\n",
		"header too long":    `{"op":"` + strings.Repeat("a", MaxHeader) + `"}` + "\n",
		"duplicate trailing": `{"op":"ps"}` + "\n" + `{"op":"ps"}` + "\n",
	}
	for name, stream := range bad {
		if _, _, err := ReadRequest(strings.NewReader(stream)); !errors.Is(err, ErrProtocol) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, body, err := ReadRequest(strings.NewReader(good + "abcde")); err != nil || string(body) != "abcde" {
		t.Errorf("the good stream: %q, %v", body, err)
	}
}

func TestAHeaderOfExactlyTheLimitIsRead(t *testing.T) {
	pad := MaxHeader - len(`{"mirror":""}`)
	var resp Response
	line := `{"mirror":"` + strings.Repeat("a", pad) + `"}`
	if len(line) != MaxHeader {
		t.Fatalf("test header is %d bytes", len(line))
	}
	if _, err := ReadFrame(strings.NewReader(line+"\n"), &resp, func() int64 { return 0 }); err != nil {
		t.Errorf("a header at the limit: %v", err)
	}
}

func TestAResponseCannotNameAJobItDoesNotHave(t *testing.T) {
	stream := `{"job":{"id":"../../etc","peer":"p","repo":"r","branch":"b","harness":"claude","state":"running","gen":1}}` + "\n"
	if _, _, err := ReadResponse(strings.NewReader(stream)); !errors.Is(err, ErrProtocol) {
		t.Errorf("a view with a path for an id: %v", err)
	}
	stream = `{"job":{"id":"` + testJob + `","peer":"p","repo":"r","branch":"b","harness":"claude","state":"flying","gen":1}}` + "\n"
	if _, _, err := ReadResponse(strings.NewReader(stream)); !errors.Is(err, ErrProtocol) {
		t.Errorf("a view with an invented state: %v", err)
	}
}

func TestMirrorRefIsBuiltOnlyFromAValidJobAndGen(t *testing.T) {
	if ref, err := MirrorRef(testJob, 1); err != nil || ref != "refs/cflk/"+testJob+"/g1" {
		t.Errorf("ref = %q, %v", ref, err)
	}
	for _, id := range []string{"", "job-x", "../x", testJob + "/g1"} {
		if _, err := MirrorRef(id, 1); err == nil {
			t.Errorf("a ref for %q", id)
		}
	}
	if _, err := MirrorRef(testJob, 0); err == nil {
		t.Error("a ref for gen 0")
	}
}

func FuzzReadRequest(f *testing.F) {
	var buf bytes.Buffer
	_ = WriteRequest(&buf, runRequest(), []byte("prompt"))
	f.Add(buf.Bytes())
	f.Add([]byte(`{"op":"ps"}` + "\n"))
	f.Add([]byte(`{"op":"send","job":"` + testJob + `","size":2}` + "\nhi"))
	f.Add([]byte("{"))
	f.Fuzz(func(t *testing.T, stream []byte) {
		req, body, err := ReadRequest(bytes.NewReader(stream))
		if err != nil {
			if !errors.Is(err, ErrProtocol) {
				t.Fatalf("a refusal that is not a protocol error: %v", err)
			}
			return
		}
		if err := req.Validate(); err != nil {
			t.Fatalf("an accepted request does not validate: %v", err)
		}
		if int64(len(body)) != req.Size {
			t.Fatalf("body of %d bytes for size %d", len(body), req.Size)
		}
	})
}

func TestAResponseSaysOneThingAndItsTextIsBounded(t *testing.T) {
	view := &JobView{ID: testJob, State: "running"}
	bad := map[string]Response{
		"error and result":    {Error: &Error{Code: "CF_X", Message: "m"}, Job: view},
		"two results":         {Job: view, Mirror: "/a"},
		"hello and jobs":      {Hello: &Hello{}, Jobs: []JobView{*view}},
		"error with a body":   {Error: &Error{Code: "CF_X"}, Size: 1},
		"code with a newline": {Error: &Error{Code: "CF_X\nfake"}},
		"lowercase code":      {Error: &Error{Code: "oops"}},
		"huge message":        {Error: &Error{Code: "CF_X", Message: strings.Repeat("m", maxErrorMessage+1)}},
		"negative jobs":       {Hello: &Hello{Jobs: -1}},
		"harness not a name":  {Hello: &Hello{Harnesses: []string{"a b"}}},
		"too many harnesses":  {Hello: &Hello{Harnesses: make([]string, maxHarnesses+1)}},
		"long name":           {Hello: &Hello{Name: strings.Repeat("n", maxHelloText+1)}},
	}
	for name, r := range bad {
		if err := r.Validate(); !errors.Is(err, ErrProtocol) {
			t.Errorf("%s: %v", name, err)
		}
	}
	good := []Response{
		{},
		{Job: view, Size: 0},
		{Mirror: "/a/b.git"},
		{Size: 3},
		{Jobs: []JobView{*view}},
		{Hello: &Hello{Name: "this machine", Harnesses: []string{"claude", "codex"}, Jobs: 2}},
		{Error: &Error{Code: "CF_NOT_FOUND", Message: "gone"}},
	}
	for i, r := range good {
		if err := r.Validate(); err != nil {
			t.Errorf("good response %d: %v", i, err)
		}
	}
}

func FuzzReadResponse(f *testing.F) {
	var buf bytes.Buffer
	_ = WriteResponse(&buf, Response{Job: &JobView{ID: testJob, State: "running"}}, nil)
	f.Add(buf.Bytes())
	buf.Reset()
	_ = WriteResponse(&buf, Response{}, []byte("screen"))
	f.Add(buf.Bytes())
	buf.Reset()
	_ = WriteResponse(&buf, Response{Jobs: []JobView{{ID: testJob, State: "running"}}}, nil)
	f.Add(buf.Bytes())
	f.Add([]byte(`{"error":{"code":"CF_NOT_FOUND","message":"gone"}}` + "\n"))
	f.Add([]byte(`{"hello":{"name":"x","version":"1","harnesses":["claude"],"jobs":1}}` + "\n"))
	f.Add([]byte("{"))
	f.Fuzz(func(t *testing.T, stream []byte) {
		resp, body, err := ReadResponse(bytes.NewReader(stream))
		if err != nil {
			if !errors.Is(err, ErrProtocol) {
				t.Fatalf("a refusal that is not a protocol error: %v", err)
			}
			return
		}
		if err := resp.Validate(); err != nil {
			t.Fatalf("an accepted response does not validate: %v", err)
		}
		if int64(len(body)) != resp.Size {
			t.Fatalf("body of %d bytes for size %d", len(body), resp.Size)
		}
	})
}

func TestAHelloAnswerWithABodyIsNotTheAnswerToHello(t *testing.T) {
	req := Request{Op: OpHello}
	if err := (Response{Hello: &Hello{Name: "mac-mini"}}).Expect(req); err != nil {
		t.Fatalf("a plain hello: %v", err)
	}
	if err := (Response{Hello: &Hello{Name: "mac-mini"}, Size: 3}).Expect(req); err == nil {
		t.Error("a hello with a body was accepted")
	}
}

func TestTheOrdersOfAMovementCarryOnlyWhatTheyNeed(t *testing.T) {
	transfer := "abcdefghijklmnop"
	ok := map[string]Request{
		"move":     {Op: OpMove, Job: testJob, Gen: 1, To: "mac-mini"},
		"retry":    {Op: OpMoveRetry, Job: testJob, Gen: 1},
		"abort":    {Op: OpMoveAbort, Job: testJob, Gen: 1},
		"activate": {Op: OpActivate, Job: testJob, Gen: 2, Transfer: transfer},
		"abort-t":  {Op: OpAbortTransfer, Job: testJob, Gen: 2, Transfer: transfer},
		"force":    {Op: OpResume, Job: testJob, Force: true},
	}
	for name, req := range ok {
		if err := req.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := map[string]Request{
		"move without destination":  {Op: OpMove, Job: testJob, Gen: 1},
		"move without generation":   {Op: OpMove, Job: testJob, To: "mac-mini"},
		"retry names a destination": {Op: OpMoveRetry, Job: testJob, Gen: 1, To: "mac-mini"},
		"activate without transfer": {Op: OpActivate, Job: testJob, Gen: 2},
		"transfer with shell":       {Op: OpActivate, Job: testJob, Gen: 2, Transfer: "$(id)aaaaaaaaaaaa"},
		"stop forced":               {Op: OpStop, Job: testJob, Force: true},
	}
	for name, req := range bad {
		if err := req.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestTheOrdersOfAFinishCarryOnlyWhatTheyNeedAndTheAnswerIsTheOneAsked(t *testing.T) {
	finish := "abcdefghijklmnop"
	for name, req := range map[string]Request{
		"finish":       {Op: OpFinish, Job: testJob, Gen: 1, To: "mac-mini"},
		"done":         {Op: OpFinishDone, Job: testJob, Gen: 1, Finish: finish},
		"abort of one": {Op: OpFinishAbort, Job: testJob, Gen: 1, Finish: finish},
	} {
		if err := req.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, req := range map[string]Request{
		"abort without the finish":   {Op: OpFinishAbort, Job: testJob, Gen: 1},
		"finish without destination": {Op: OpFinish, Job: testJob, Gen: 1},
		"finish without generation":  {Op: OpFinish, Job: testJob, To: "mac-mini"},
		"finish names a finish":      {Op: OpFinish, Job: testJob, Gen: 1, To: "mac-mini", Finish: finish},
		"done without finish":        {Op: OpFinishDone, Job: testJob, Gen: 1},
		"finish with shell":          {Op: OpFinishDone, Job: testJob, Gen: 1, Finish: "$(id)aaaaaaaaaaaa"},
		"move names a finish":        {Op: OpMove, Job: testJob, Gen: 1, To: "mac-mini", Finish: finish},
	} {
		if err := req.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	commit := strings.Repeat("a", 40)
	if err := (Response{Finish: &Finish{ID: finish, Commit: commit}}).Expect(Request{Op: OpFinish, Job: testJob}); err != nil {
		t.Errorf("a finish answered with its finish: %v", err)
	}
	if err := (Response{Job: &JobView{ID: testJob, State: "done"}}).Expect(Request{Op: OpFinish, Job: testJob}); err == nil {
		t.Error("a finish answered with a Job view was accepted")
	}
	if err := (Response{Finish: &Finish{ID: "x", Commit: commit}}).Validate(); err == nil {
		t.Error("a finish with a bad id was accepted")
	}
	if err := (Response{Finish: &Finish{ID: finish, Commit: commit}, Mirror: "/m"}).Validate(); err == nil {
		t.Error("two results were accepted")
	}
}

func TestAViewThatNamesAPullRequestIsRefused(t *testing.T) {
	v := JobView{ID: "job-aaaaaaaaaa", State: "done", PR: "https://evil.example/\x1b[2J"}
	if err := v.Validate(); err == nil {
		t.Error("a peer named a pull request")
	}
}

func TestASnapshotNamesItsJobAndThePeerThatGetsIt(t *testing.T) {
	ok := Request{Op: OpSnapshot, Job: "job-aaaaaaaaaa", Gen: 1, To: "laptop"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]Request{
		"no peer":          {Op: OpSnapshot, Job: "job-aaaaaaaaaa", Gen: 1},
		"no gen":           {Op: OpSnapshot, Job: "job-aaaaaaaaaa", To: "laptop"},
		"a base":           {Op: OpSnapshot, Job: "job-aaaaaaaaaa", Gen: 1, To: "laptop", Base: strings.Repeat("a", 40)},
		"a date on a stop": {Op: OpStop, Job: "job-aaaaaaaaaa", CreatedAt: "2026-12-15T10:00:00Z"},
	} {
		if err := r.Validate(); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	snap := Response{Snapshot: &Snapshot{Commit: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), Ref: "refs/cflk/job-aaaaaaaaaa/snap/x"}}
	if err := snap.Validate(); err != nil || snap.Expect(ok) != nil {
		t.Errorf("snapshot answer: %v / %v", err, snap.Expect(ok))
	}
	if (Response{Finish: &Finish{ID: "x"}}).Expect(ok) == nil {
		t.Error("a finish answered a snapshot")
	}
	if (JobView{ID: "job-aaaaaaaaaa", State: "running", Base: "nope"}).Validate() == nil {
		t.Error("a view with a base that is not a commit")
	}
}

func TestASnapshotAnswerNamesARefOfTheJobAsked(t *testing.T) {
	req := Request{Op: OpSnapshot, Job: "job-aaaaaaaaaa", Gen: 1, To: "laptop"}
	other := Response{Snapshot: &Snapshot{Commit: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), Ref: "refs/cflk/job-bbbbbbbbbb/snap/x"}}
	if other.Expect(req) == nil {
		t.Error("a ref of another Job was taken")
	}
	branch := Response{Snapshot: &Snapshot{Commit: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), Ref: "refs/heads/main"}}
	if branch.Expect(req) == nil {
		t.Error("a branch was taken as a snapshot")
	}
}

func TestAnEvalCarriesItsOrderAndAnswersWithTheEval(t *testing.T) {
	order := Request{Op: OpEval, Job: "job-aaaaaaaaaa", Gen: 1, Size: 10}
	if err := order.Validate(); err != nil {
		t.Fatal(err)
	}
	show := Request{Op: OpEvalShow, Job: "job-aaaaaaaaaa", Eval: "ev-0000000000001"}
	if err := show.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]Request{
		"an eval without gen":    {Op: OpEval, Job: "job-aaaaaaaaaa", Size: 10},
		"an eval naming an eval": {Op: OpEval, Job: "job-aaaaaaaaaa", Gen: 1, Eval: "ev-0000000000001"},
		"an eval id with a path": {Op: OpEvalShow, Job: "job-aaaaaaaaaa", Eval: "../x"},
		"a stop naming an eval":  {Op: OpStop, Job: "job-aaaaaaaaaa", Eval: "ev-0000000000001"},
	} {
		if r.Validate() == nil {
			t.Errorf("%s was taken", name)
		}
	}
	ok := Response{Eval: &Eval{ID: "ev-0000000000001", Status: "running", Commit: strings.Repeat("a", 40)}}
	if err := ok.Validate(); err != nil || ok.Expect(order) != nil || ok.Expect(show) != nil {
		t.Errorf("an eval answer: %v / %v / %v", err, ok.Expect(order), ok.Expect(show))
	}
	other := Response{Eval: &Eval{ID: "ev-0000000000002", Status: "passed"}}
	if other.Expect(show) == nil {
		t.Error("eval-show answered with another eval")
	}
	if (Response{Eval: &Eval{ID: "ev-0000000000001", Status: "won"}}).Validate() == nil {
		t.Error("an unknown status")
	}
	if (Response{Snapshot: &Snapshot{Commit: strings.Repeat("a", 40), Base: strings.Repeat("a", 40), Ref: "refs/cflk/job-aaaaaaaaaa/snap/x"}}).Expect(order) == nil {
		t.Error("a snapshot answered an eval")
	}
}

func TestAViewSaysItsLastEvalWithinBounds(t *testing.T) {
	ok := JobView{ID: "job-aaaaaaaaaa", State: "running", LastEval: "passed", LastEvalCommit: strings.Repeat("a", 40), LastEvalAt: "2026-12-15T10:00:00Z"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]JobView{
		"a status": {ID: "job-aaaaaaaaaa", State: "running", LastEval: "great"},
		"a commit": {ID: "job-aaaaaaaaaa", State: "running", LastEvalCommit: "HEAD"},
		"a time":   {ID: "job-aaaaaaaaaa", State: "running", LastEvalAt: "yesterday"},
	} {
		if v.Validate() == nil {
			t.Errorf("%s that is not one was taken", name)
		}
	}
}

func TestOnlyARunOrAMovementSaysWhatItIsAForkOf(t *testing.T) {
	run := Request{Op: OpRun, Job: "job-aaaaaaaaaa", Harness: "codex", Repo: "github.com/o/r", Commit: strings.Repeat("a", 40), CreatedBy: "laptop", ForkedFrom: "job-bbbbbbbbbb", Size: 1}
	if err := run.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := run
	bad.ForkedFrom = "../x"
	if bad.Validate() == nil {
		t.Error("a fork of something that is not a Job")
	}
	if (Request{Op: OpStop, Job: "job-aaaaaaaaaa", ForkedFrom: "job-bbbbbbbbbb"}).Validate() == nil {
		t.Error("a stop that is a fork")
	}
	if (JobView{ID: "job-aaaaaaaaaa", State: "running", ForkedFrom: "nope"}).Validate() == nil {
		t.Error("a view forked from what is not a Job")
	}
}

func TestAForkAbortNamesTheJobAndItsRepository(t *testing.T) {
	req := Request{Op: OpForkAbort, Job: "job-aaaaaaaaaa", Repo: "github.com/o/r"}
	if err := req.Validate(); err != nil {
		t.Fatal(err)
	}
	if (Request{Op: OpForkAbort, Job: "job-aaaaaaaaaa"}).Validate() == nil {
		t.Error("a fork abort without its repository")
	}
	if (Response{}).Expect(req) != nil {
		t.Error("the bare answer was refused")
	}
	if (Response{Job: &JobView{ID: "job-aaaaaaaaaa", State: "running"}}).Expect(req) == nil {
		t.Error("a Job answered a fork abort")
	}
}

func TestAForkSessionNamesTheForkAndItsTransfer(t *testing.T) {
	ok := Request{Op: OpForkSession, Job: "job-aaaaaaaaaa", Gen: 1, To: "laptop", Transfer: "abcdefghijklmnop", ForkID: "job-bbbbbbbbbb"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]Request{
		"no fork id":     {Op: OpForkSession, Job: "job-aaaaaaaaaa", Gen: 1, To: "laptop", Transfer: ok.Transfer},
		"itself":         {Op: OpForkSession, Job: "job-aaaaaaaaaa", Gen: 1, To: "laptop", Transfer: ok.Transfer, ForkID: "job-aaaaaaaaaa"},
		"no transfer":    {Op: OpForkSession, Job: "job-aaaaaaaaaa", Gen: 1, To: "laptop", ForkID: ok.ForkID},
		"no gen":         {Op: OpForkSession, Job: "job-aaaaaaaaaa", To: "laptop", Transfer: ok.Transfer, ForkID: ok.ForkID},
		"fork id on run": {Op: OpShow, Job: "job-aaaaaaaaaa", ForkID: ok.ForkID},
	} {
		if r.Validate() == nil {
			t.Errorf("%s was taken", name)
		}
	}
	good := Response{Job: &JobView{ID: ok.ForkID, State: "running", ForkedFrom: ok.Job}}
	if err := good.Expect(ok); err != nil {
		t.Error(err)
	}
	other := Response{Job: &JobView{ID: ok.ForkID, State: "running"}}
	if other.Expect(ok) == nil {
		t.Error("a Job that is not the fork of the Job asked was taken")
	}
}
