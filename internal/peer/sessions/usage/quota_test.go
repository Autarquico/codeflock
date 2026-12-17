package usage_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autarquico/codeflock/internal/peer/sessions/usage"
)

// rollout writes a rollout under home with the lines given and the mtime given,
// and returns its path and session id.
func rollout(t *testing.T, home string, n int, mtime time.Time, content string) (path, id string) {
	t.Helper()
	id = fmt.Sprintf("0192a000-0000-7000-8000-%012d", n)
	dir := filepath.Join(home, "sessions", "2026", "01", "01")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(dir, "rollout-2026-01-01T00-00-00-"+id+".jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil { //nolint:gosec // a file of the test
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return path, id
}

// count is a token_count line at timestamp ts, with a primary window used% full.
func count(ts string, used float64) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"primary":{"used_percent":%v,"window_minutes":300,"resets_at":1767229200},"secondary":{"used_percent":16.0,"window_minutes":10080,"resets_at":1767551096}}}}`+"\n", ts, used)
}

var now = time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)

func notObservable(t *testing.T, err error, wantReason string) {
	t.Helper()
	var unseen *usage.NotObservable
	if !errors.As(err, &unseen) {
		t.Fatalf("err = %v, want not observable", err)
	}
	if !strings.Contains(unseen.Reason, wantReason) {
		t.Errorf("reason = %q, want it to hold %q", unseen.Reason, wantReason)
	}
}

func TestTheQuotaOfARealRolloutIsItsLastObservation(t *testing.T) {
	home := t.TempDir()
	raw, err := os.ReadFile("testdata/codex-rollout.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	rollout(t, home, 1, now, string(raw))
	q, err := usage.CodexQuota(home, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !q.ObservedAt.Equal(time.Date(2026, 1, 1, 0, 1, 9, 0, time.UTC)) || len(q.Windows) != 2 {
		t.Fatalf("quota = %+v", q)
	}
	primary, secondary := q.Windows[0], q.Windows[1]
	if primary.UsedPercent != 28 || primary.WindowMinutes != 300 || !primary.ResetsAt.Equal(time.Unix(1767229200, 0)) || primary.Clamped {
		t.Errorf("primary = %+v", primary)
	}
	if secondary.UsedPercent != 16 || secondary.WindowMinutes != 10080 {
		t.Errorf("secondary = %+v", secondary)
	}
}

// Scenario: El rollout más nuevo no es la observación más nueva.
func TestTheNewestObservationWinsOverTheNewestFile(t *testing.T) {
	home := t.TempDir()
	// Created yesterday, still written today; and one created this morning, no longer written.
	rollout(t, home, 1, now, count("2026-01-01T09:00:00Z", 10)+count("2026-01-02T11:00:00Z", 40))
	rollout(t, home, 2, now.Add(-3*time.Hour), count("2026-01-02T08:00:00Z", 99))
	q, err := usage.CodexQuota(home, nil)
	if err != nil || q.Windows[0].UsedPercent != 40 || !q.ObservedAt.Equal(time.Date(2026, 1, 2, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("quota = %+v, %v", q, err)
	}
	// The file written last is not the one that has the newest observation.
	rollout(t, home, 3, now.Add(time.Hour), count("2026-01-01T01:00:00Z", 77))
	q, err = usage.CodexQuota(home, nil)
	if err != nil || q.Windows[0].UsedPercent != 40 {
		t.Fatalf("quota = %+v, %v", q, err)
	}
}

// Scenario: Cuota importada de otra cuenta.
func TestWhatAMoveImportedIsNotThisAccountsQuota(t *testing.T) {
	home := t.TempDir()
	imported := count("2026-01-02T10:00:00Z", 90) + count("2026-01-02T10:30:00Z", 91)
	path, id := rollout(t, home, 1, now, imported)
	skip := map[string]int64{id: int64(len(imported))}

	_, err := usage.CodexQuota(home, skip)
	notObservable(t, err, "propia")
	if q, err := usage.CodexQuota(home, nil); err != nil || q.Windows[0].UsedPercent != 91 {
		t.Fatalf("without the frontier the quota of the other account shows: %+v, %v", q, err)
	}

	own := count("2026-01-02T11:00:00Z", 12)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // a file of the test
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(own); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	q, err := usage.CodexQuota(home, skip)
	if err != nil || q.Windows[0].UsedPercent != 12 {
		t.Fatalf("the quota after the first own turn = %+v, %v", q, err)
	}
	_, err = usage.CodexQuota(home, map[string]int64{id: int64(len(imported) + len(own))})
	notObservable(t, err, "propia")
}

func TestOnlyTheLastMiBOfTheTwentyNewestRolloutsIsRead(t *testing.T) {
	home := t.TempDir()
	filler := strings.Repeat(`{"timestamp":"2026-01-02T00:00:00Z","type":"response_item","payload":{}}`+"\n", 20000) // > 1 MiB
	rollout(t, home, 1, now, count("2026-01-02T01:00:00Z", 55)+filler)
	_, err := usage.CodexQuota(home, nil)
	notObservable(t, err, "propia")

	// The 21st rollout by mtime is not read.
	home = t.TempDir()
	rollout(t, home, 100, now.Add(-time.Hour), count("2026-01-02T01:00:00Z", 55))
	for i := range 20 {
		rollout(t, home, i+1, now.Add(-time.Duration(i)*time.Second), `{"type":"session_meta"}`+"\n")
	}
	_, err = usage.CodexQuota(home, nil)
	notObservable(t, err, "propia")
}

func TestAPercentageAbove100IsClampedAndSaysSo(t *testing.T) {
	home := t.TempDir()
	rollout(t, home, 1, now, count("2026-01-02T01:00:00Z", 140.5))
	q, err := usage.CodexQuota(home, nil)
	if err != nil || q.Windows[0].UsedPercent != 100 || !q.Windows[0].Clamped || q.Windows[1].Clamped {
		t.Fatalf("quota = %+v, %v", q, err)
	}
}

// Scenario: Sin rollouts.
func TestWithoutRolloutsTheQuotaIsUnknownWithTheReason(t *testing.T) {
	_, err := usage.CodexQuota(t.TempDir(), nil)
	notObservable(t, err, "ningún rollout")
	home := t.TempDir()
	rollout(t, home, 1, now, `{"type":"session_meta"}`+"\n"+`{"timestamp":"2026-01-02T01:00:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":null}}`+"\n")
	_, err = usage.CodexQuota(home, nil)
	notObservable(t, err, "propia")
}

func TestARateLimitsThisReaderDoesNotKnowIsAnUnknownFormat(t *testing.T) {
	for name, limits := range map[string]string{
		"a percentage that is text": `{"primary":{"used_percent":"high","window_minutes":300,"resets_at":1}}`,
		"a window without minutes":  `{"primary":{"used_percent":3}}`,
		"no window at all":          `{"plan":"x"}`,
		"a negative percentage":     `{"primary":{"used_percent":-1,"window_minutes":300}}`,
	} {
		home := t.TempDir()
		line := `{"timestamp":"2026-01-02T01:00:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":` + limits + `}}` + "\n"
		rollout(t, home, 1, now, count("2026-01-02T00:00:00Z", 5)+line)
		_, err := usage.CodexQuota(home, nil)
		if !usage.IsNotObservable(err) {
			t.Errorf("%s: err = %v", name, err)
			continue
		}
		notObservable(t, err, "formato desconocido")
	}
}

func TestAHalfWrittenLastLineIsLeftOut(t *testing.T) {
	home := t.TempDir()
	rollout(t, home, 1, now, count("2026-01-02T01:00:00Z", 5)+`{"timestamp":"2026-01-02T02:00:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_per`)
	q, err := usage.CodexQuota(home, nil)
	if err != nil || q.Windows[0].UsedPercent != 5 {
		t.Fatalf("quota = %+v, %v", q, err)
	}
}
