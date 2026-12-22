package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/domain"
)

type orphanJobs struct {
	*fakeJobs
	swept int
}

func (o *orphanJobs) CleanOrphans(context.Context) (int, error) { o.swept++; return 3, nil }

func TestCleanOrphansTakesNoJobAndSaysHowManyWent(t *testing.T) {
	jobs := &orphanJobs{fakeJobs: &fakeJobs{}}
	code, stdout, _ := runWith(Options{Jobs: jobs}, "clean", "--orphans")
	if code != 0 || !strings.Contains(stdout, "removed 3 ") {
		t.Errorf("exit %d, %q", code, stdout)
	}
	if _, stdout, _ = runWith(Options{Jobs: jobs}, "clean", "--orphans", "--json"); strings.TrimSpace(stdout) != `{"removed":3}` {
		t.Errorf("json = %q", stdout)
	}
	for _, args := range [][]string{
		{"clean", "--orphans", "job-abcdefghij"},
		{"clean", "--orphans", "--force"},
		{"clean"},
	} {
		if code, _, _ := runWith(Options{Jobs: jobs}, args...); code == 0 {
			t.Errorf("%v was accepted", args)
		}
	}
	if jobs.swept != 2 {
		t.Errorf("swept %d times, want 2", jobs.swept)
	}
}

func TestCleanOrphansWithoutASweeperIsNotImplemented(t *testing.T) {
	code, _, _ := runWith(Options{Jobs: &fakeJobs{}}, "clean", "--orphans")
	if code != domain.ExitCode(domain.CodeNotImplemented) {
		t.Errorf("exit %d", code)
	}
}
