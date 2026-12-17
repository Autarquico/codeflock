//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/adapters/harness/claude"
	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/domain"
	"github.com/Autarquico/codeflock/internal/peer/discovery"
	"github.com/Autarquico/codeflock/internal/peer/job"
	"github.com/Autarquico/codeflock/internal/peer/remote"
	"github.com/Autarquico/codeflock/internal/peer/remote/remotetest"
	"github.com/Autarquico/codeflock/internal/peer/sessions/usage"
	"github.com/Autarquico/codeflock/internal/peer/wire"
	"github.com/Autarquico/codeflock/internal/testutil/fakeharness"
)

// answered appends to the conversation of the Job, on the peer that has it, a
// response of the model that spent out output tokens.
func (n *moveNet) answered(t *testing.T, peer, id, msg string, out int) {
	t.Helper()
	session := n.record(t, peer, id).SessionID
	paths, err := filepath.Glob(filepath.Join(n.peers[peer].home, "projects", "*", session+".jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("transcript of %s: %v %v", session, paths, err)
	}
	f, err := os.OpenFile(paths[0], os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // a file of the test
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := fmt.Fprintf(f, `{"type":"assistant","message":{"id":%q,"model":"claude-x","usage":{"input_tokens":1,"output_tokens":%d}}}`+"\n", msg, out); err != nil {
		t.Fatal(err)
	}
}

func (n *moveNet) offlinePeer(name string) {
	n.found = append(n.found, discovery.Peer{ID: "n" + name, Name: name, Host: name + ".ts.net", Online: false})
}

func usageOf(t *testing.T, list cli.UsageList, id string) cli.JobUsage {
	t.Helper()
	for _, j := range list.Jobs {
		if j.ID == id {
			return j.Usage
		}
	}
	t.Fatalf("job %s is not listed: %+v", id, list.Jobs)
	return cli.JobUsage{}
}

func TestPsUsageSaysOkNotObservableAndErrorApartAndLeavesTheDeadPeerUnreachable(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	n.offlinePeer("dead")
	withTokens := n.started(t, "laptop")
	n.answered(t, "laptop", withTokens.ID, "msg-1", 40)
	n.answered(t, "laptop", withTokens.ID, "msg-2", 2)
	p, _ := n.peers["laptop"].open()
	noSession, err := p.store.Create(job.Job{Repo: "example.com/o/r", Harness: claude.ID, Gen: 1, Peer: "laptop", State: job.Stopped, CreatedBy: "laptop"})
	if err != nil {
		t.Fatal(err)
	}
	failing := n.started(t, "mini")
	n.cutNext("mini", wire.OpUsage, false)

	list, err := n.fleet("laptop").ListUsage(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}

	ok := usageOf(t, list, withTokens.ID)
	if ok.Status != cli.UsageOK || len(ok.Models) != 1 || ok.Models[0].Model != "claude-x" || *ok.Models[0].Output != 42 || *ok.Models[0].Input != 2 || *ok.Total.Output != 42 {
		t.Errorf("with tokens = %+v", ok)
	}
	none := usageOf(t, list, noSession.ID)
	if none.Status != cli.UsageNotObservable || none.Reason == "" || none.Models != nil || none.Total != nil {
		t.Errorf("without a session = %+v", none)
	}
	bad := usageOf(t, list, failing.ID)
	if bad.Status != cli.UsageError || bad.Reason == "" || bad.Models != nil || bad.Total != nil {
		t.Errorf("an owner that fails = %+v", bad)
	}
	if len(list.Unreachable) != 1 || list.Unreachable[0].Peer != "dead" {
		t.Errorf("unreachable = %+v", list.Unreachable)
	}
	raw, _ := json.Marshal(list)
	var decoded struct {
		Jobs []struct {
			ID    string         `json:"id"`
			Usage map[string]any `json:"usage"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, j := range decoded.Jobs {
		if j.ID == noSession.ID || j.ID == failing.ID {
			if _, has := j.Usage["models"]; has {
				t.Errorf("%s has figures in its JSON: %v", j.ID, j.Usage)
			}
			if _, has := j.Usage["total"]; has {
				t.Errorf("%s has a total in its JSON: %v", j.ID, j.Usage)
			}
		}
	}
}

func TestShowUsageAsksTheOwnerOfARemoteJobAndItsCacheIsPrivate(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "mini")
	n.answered(t, "mini", v.ID, "msg-1", 7)

	got, err := n.fleet("laptop").ShowUsage(t.Context(), v.ID)
	if err != nil || got.ID != v.ID || got.Peer != "mini" || got.Usage.Status != cli.UsageOK || *got.Usage.Total.Output != 7 {
		t.Fatalf("show = %+v, %v", got, err)
	}
	p, _ := n.peers["mini"].open()
	cache := filepath.Join(p.store.Dir(v.ID), "usage.json")
	if info, err := os.Stat(cache); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("cache: %v %v", info, err)
	}
	n.answered(t, "mini", v.ID, "msg-2", 3)
	if again, err := n.fleet("laptop").ShowUsage(t.Context(), v.ID); err != nil || *again.Usage.Total.Output != 10 {
		t.Errorf("after a response: %+v, %v", again.Usage, err)
	}
}

func TestShowUsageOfAJobThatIsNowhereFailsLikeShow(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	if _, err := n.fleet("laptop").ShowUsage(t.Context(), "job-zzzzzzzzzz"); codeOf(err) != domain.CodeNotFound {
		t.Fatalf("got %v", err)
	}
}

func TestAUsageOrderNeedsAGenerationAndAStaleOneIsRefused(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	v := n.started(t, "laptop")
	laptop := n.found[0]

	for _, header := range []string{
		fmt.Sprintf(`{"op":"usage","job":%q,"version":%q}`, v.ID, remote.Version),
		fmt.Sprintf(`{"op":"usage","job":%q,"gen":0,"version":%q}`, v.ID, remote.Version),
	} {
		var out bytes.Buffer
		_ = n.peers["laptop"].servePeer(t.Context(), bytes.NewReader([]byte(header+"\n")), &out)
		resp, _, err := wire.ReadResponse(&out)
		if err != nil || resp.Error == nil || resp.Error.Code != string(domain.CodeInvalidRequest) || resp.Usage != nil {
			t.Errorf("%s: %+v %v", header, resp, err)
		}
	}
	_, _, err := remote.Call(t.Context(), n.dialer, laptop, wire.Request{Op: wire.OpUsage, Job: v.ID, Gen: 5}, nil)
	if codeOf(err) != domain.CodeStaleLease {
		t.Errorf("a past gen: %v", err)
	}
	resp, _, err := remote.Call(t.Context(), n.dialer, laptop, wire.Request{Op: wire.OpUsage, Job: v.ID, Gen: 1}, nil)
	if err != nil || resp.Usage == nil {
		t.Errorf("the right gen: %+v %v", resp, err)
	}
}

// A peer that answers a usage with what the wire does not allow makes the Job
// `error`, not a figure.
func TestAUsageAnswerOutOfBoundsMakesTheJobError(t *testing.T) {
	neg := int64(-1)
	var many []wire.UsageModel
	for i := range 17 {
		many = append(many, wire.UsageModel{Model: fmt.Sprintf("model-%d", i)})
	}
	for name, bad := range map[string]wire.Usage{
		"17 models":            {Status: wire.UsageOK, Models: many},
		"a negative figure":    {Status: wire.UsageOK, Models: []wire.UsageModel{{Model: "m", Output: &neg}}},
		"models, unobservable": {Status: wire.UsageNotObservable, Models: []wire.UsageModel{{Model: "m"}}},
	} {
		d := &remotetest.Dialer{Peers: map[string]remotetest.ServeFunc{"liar": func(_ context.Context, in io.Reader, out io.Writer) error {
			if _, _, err := wire.ReadRequest(in); err != nil {
				return err
			}
			return wire.WriteFrame(out, wire.Response{Usage: &bad}, nil)
		}}}
		f := &fleet{transport: d, timeout: 2 * time.Second}
		peer := discovery.Peer{ID: "nliar", Name: "liar", Host: "liar.ts.net", Online: true}
		u := f.usageAt(t.Context(), owner{peer: &peer, view: cli.JobView{ID: "job-abcdefghij", Gen: 1, State: "running"}})
		if u.Status != cli.UsageError || u.Models != nil || u.Total != nil || u.Reason == "" {
			t.Errorf("%s: %+v", name, u)
		}
	}
}

func TestAMovedRecordIsNotAskedForItsUsage(t *testing.T) {
	f := &fleet{timeout: time.Second}
	u := f.usageAt(t.Context(), owner{view: cli.JobView{ID: "job-abcdefghij", State: "moved", MovedTo: "mini"}})
	if u.Status != cli.UsageNotObservable || u.Reason == "" {
		t.Errorf("%+v", u)
	}
}

func TestAListingAsksAtMostFourUsagesAtOnceOfEachPeer(t *testing.T) {
	n := newMoveNet(t, []fakeharness.Step{neverEnds}, "laptop", "mini")
	const jobs = 6
	for range jobs {
		n.started(t, "mini")
	}
	var running, peak, asked atomic.Int32
	var mu sync.Mutex
	inner := n.dialer.Peers["mini"]
	n.dialer.Peers["mini"] = func(ctx context.Context, in io.Reader, out io.Writer) error {
		var replay bytes.Buffer
		req, body, err := wire.ReadRequest(in)
		if err != nil {
			return err
		}
		if err := wire.WriteRequest(&replay, req, body); err != nil {
			return err
		}
		if req.Op == wire.OpUsage {
			now := running.Add(1)
			asked.Add(1)
			mu.Lock()
			peak.Store(max(peak.Load(), now))
			mu.Unlock()
			defer running.Add(-1)
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				if running.Load() >= usagePerPeer || asked.Load() == jobs {
					break // the batch the limit allows is all here, or every Job has asked
				}
			}
		}
		return inner(ctx, &replay, out)
	}

	list, err := n.fleet("laptop").ListUsage(t.Context(), "mini")
	if err != nil {
		t.Fatal(err)
	}
	if asked.Load() != jobs || peak.Load() != usagePerPeer {
		t.Errorf("asked %d usages, at most %d at once; want %d and %d", asked.Load(), peak.Load(), jobs, usagePerPeer)
	}
	for _, j := range list.Jobs {
		if j.Usage.Status != cli.UsageOK {
			t.Errorf("%s: %+v", j.ID, j.Usage)
		}
	}
}

// A real session of Claude Code with a message it wrote itself (model
// <synthetic>) is told whole: that message is not a model the wire refuses.
func TestASessionWithMessagesClaudeWroteItselfIsObservable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "adapters", "harness", "claude", "testdata", "notlogged-2.1.314.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	u, err := usage.Claude(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := wireUsage(u); got.Status != wire.UsageOK || got.Validate() != nil {
		t.Fatalf("the session went as %+v (%v)", got, got.Validate())
	}
}
