package bgmlimit

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func monitoredClock(t *testing.T) *fakeClock {
	t.Helper()
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	old := defaultLimiter
	defaultLimiter = newTestLimiter(clock, 1, 3)
	t.Cleanup(func() { defaultLimiter = old })
	EnableProbes()
	return clock
}

func TestProbeBackoffAndRecovery(t *testing.T) {
	clock := monitoredClock(t)
	OnError(context.Canceled)
	if CurrentHealth().State != "online" || BeginProbe(true) {
		t.Fatal("caller cancellation triggered a probe")
	}
	OnError(context.DeadlineExceeded)
	for i := 0; i < 40; i++ {
		h := CurrentHealth()
		delay := h.NextProbe.Sub(clock.Now())
		if h.State != "offline" || delay <= 0 || delay+ProbeTimeout > MaxProbeInterval+ProbeTimeout {
			t.Fatalf("probe %d: delay %s, health %+v", i, delay, h)
		}
		if i >= 10 && delay < 20*time.Minute {
			t.Fatalf("probe backoff did not reach its cap: %s", delay)
		}
		if BeginProbe(false) {
			t.Fatal("probe ran too early")
		}
		clock.Advance(delay)
		if !errors.Is(Wait(context.Background()), ErrUnreachable) || !BeginProbe(false) || BeginProbe(true) {
			t.Fatal("only a single probe may pass the offline gate")
		}
		if i == 39 {
			if !FinishProbe(true, time.Second) || Wait(context.Background()) != nil || !CurrentHealth().NextProbe.IsZero() {
				t.Fatal("successful probe did not reopen the gate")
			}
			return
		}
		clock.Advance(ProbeTimeout)
		if FinishProbe(false, ProbeTimeout) || CurrentHealth().NextProbe.Sub(h.NextProbe) > 30*time.Minute {
			t.Fatal("failed probe resumed sync or exceeded start-to-start limit")
		}
	}
}

func TestManualProbeAndCooldown(t *testing.T) {
	clock := monitoredClock(t)
	OnResponse(http.StatusServiceUnavailable, 0)
	next := CurrentHealth().NextProbe
	if !BeginProbe(true) || FinishProbe(false, time.Second) || BeginProbe(true) || !CurrentHealth().NextProbe.Equal(next) {
		t.Fatal("manual retries must be throttled and not postpone scheduled probes")
	}
	OnResponse(http.StatusTooManyRequests, 5*time.Minute)
	clock.Advance(4 * time.Minute)
	if BeginProbe(true) || !errors.Is(Wait(context.Background()), ErrCooldown) {
		t.Fatal("manual check bypassed 429")
	}
	clock.Advance(time.Minute)
	if !BeginProbe(false) {
		t.Fatal("missed scheduled probe")
	}
	OnResponse(http.StatusTooManyRequests, time.Minute)
	if FinishProbe(true, time.Second) || CurrentHealth().State != "offline" {
		t.Fatal("concurrent 429 was ignored")
	}
}

func TestSlowRequestsThrottleThenPause(t *testing.T) {
	monitoredClock(t)
	defaultLimiter.latency(slowThreshold)
	if CurrentHealth().State != "slow" {
		t.Fatal("first slow request must throttle")
	}
	defaultLimiter.latency(slowThreshold)
	if CurrentHealth().State != "offline" || !BeginProbe(true) || !FinishProbe(true, 5*time.Second) || CurrentHealth().State != "slow" {
		t.Fatal("expected a slow recovery after repeated slow requests")
	}
	defaultLimiter.latency(time.Second)
	if CurrentHealth().State != "online" {
		t.Fatal("normal response did not restore normal speed")
	}
}
