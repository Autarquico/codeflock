//go:build timing && (linux || darwin)

// The wall-clock bounds of the quota scenarios of docs/specs/claude-plan-quota.md
// (Endpoint lento, Arranque lento por ssh, Sin arranque lento): they run alone
// and without -race (make test-timing). The state each one leaves is asserted
// in quota_accept_test.go.

package main

import (
	"testing"
	"time"
)

func TestPlanQuotaTiming_EndpointQueNoContestaTardaLos2sDelPlazo(t *testing.T) {
	p, _ := slowEndpointPeer(t, time.Hour, 0)
	start := time.Now()
	quotaOf(t, p.localJobs)
	if took := time.Since(start); took < 1900*time.Millisecond || took > 3*time.Second {
		t.Errorf("the quota took %v, want about 2 s", took)
	}
}

func TestPlanQuotaTiming_ArranqueLentoPorSshTardaLos4sDelFleet(t *testing.T) {
	_, took := remoteQuotaTimed(t, quotaPeer(t, t.TempDir(), "claude", "codex"), 2500*time.Millisecond)
	if took < 3900*time.Millisecond || took > 6*time.Second {
		t.Errorf("the quota took %v, want the 4 s of the fleet", took)
	}
}

func TestPlanQuotaTiming_SinArranqueLentoTardaUnos2s500ms(t *testing.T) {
	_, took := remoteQuotaTimed(t, quotaPeer(t, t.TempDir(), "claude", "codex"), 500*time.Millisecond)
	if took > 3500*time.Millisecond {
		t.Errorf("the quota took %v, want about 2.5 s", took)
	}
}

// The local endpoint hangs (2 s) while the remote's quota op also takes its
// 4 s: asked at once, Peers costs the longest, not the sum (6 s).
func TestPlanQuotaTiming_LaCuotaLocalYLaRemotaSePidenALaVez(t *testing.T) {
	local, _ := slowEndpointPeer(t, time.Hour, 0)
	_, took := remoteQuotaTimed(t, local.localJobs, 2500*time.Millisecond)
	if took > 4500*time.Millisecond {
		t.Errorf("Peers took %v, want about 4 s (local and remote quota at once, not 6+)", took)
	}
}
