//go:build timing

// Tests that compare wall-clock times: a busy machine trips them, so they run
// alone and without -race (make test-timing), never inside the parallel suite.

package domain

import (
	"math"
	"runtime"
	"slices"
	"testing"
	"time"
)

func fastest(runs int, f func()) time.Duration {
	best := time.Duration(math.MaxInt64)
	for range runs {
		runtime.GC() // a collection left over from the last run is not charged to this one
		start := time.Now()
		f()
		best = min(best, time.Since(start))
	}
	return best
}

// Client blobs reach this on the Controller: many distinct markers must not
// cost the square of their number (105k markers took 6.9 s when it did).
// Eight times the markers costs about nine times as much when linearithmic and
// sixty-four times when quadratic. Measured alone, the linearithmic code lands
// between nine and nineteen times, so the bound is thirty-two: far from both. It
// takes the fastest of five runs so a collection or a busy moment does not trip it.
func TestSecretRefsInManyDistinctMarkersIsNotQuadratic(t *testing.T) {
	small, large := distinctMarkers(5_000), distinctMarkers(40_000)
	if refs := SecretRefsIn(large); len(refs) != 40_000 || !slices.IsSorted(refs) || HasDanglingSecretMarker(large) {
		t.Fatalf("got %d refs", len(refs))
	}
	tSmall := fastest(5, func() { SecretRefsIn(small) })
	tLarge := fastest(5, func() { SecretRefsIn(large) })
	if tLarge > 32*tSmall {
		t.Fatalf("8x the markers took %.1fx as long (%v for %v)", float64(tLarge)/float64(tSmall), tLarge, tSmall)
	}
}
