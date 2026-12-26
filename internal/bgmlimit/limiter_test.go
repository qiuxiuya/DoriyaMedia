package bgmlimit

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newTestLimiter(clock *fakeClock, rate float64, burst int) *Limiter {
	l := &Limiter{now: clock.Now, sleep: func(_ context.Context, d time.Duration) error {
		clock.Advance(d)
		return nil
	}}
	l.configureLocked(rate, burst)
	l.last = clock.Now()
	l.tokens = l.burst
	return l
}

func TestLimiterReservesTokensInOrder(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	l := newTestLimiter(clock, 1, 2)
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if err := l.Wait(ctx); err != nil {
			t.Fatalf("burst wait %d: %v", i, err)
		}
	}
	start := clock.Now()
	if err := l.Wait(ctx); err != nil {
		t.Fatalf("reserved wait: %v", err)
	}
	if got := clock.Now().Sub(start); got != time.Second {
		t.Fatalf("third request waited %s, want 1s", got)
	}
}

func TestLimiter429UsesExponentialCooldownAndResetsOnSuccess(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	l := newTestLimiter(clock, 10, 3)
	ctx := context.Background()

	l.OnResponse(http.StatusTooManyRequests, 0)
	err := l.Wait(ctx)
	var retry *RetryError
	if !errors.As(err, &retry) || !errors.Is(err, ErrCooldown) {
		t.Fatalf("want cooldown RetryError, got %v", err)
	}
	if retry.RetryAfter() != time.Minute {
		t.Fatalf("first cooldown = %s, want 1m", retry.RetryAfter())
	}

	clock.Advance(61 * time.Second)
	if err := l.Wait(ctx); err != nil {
		t.Fatalf("wait after cooldown: %v", err)
	}
	l.OnResponse(http.StatusTooManyRequests, 0)
	if d := l.CooldownRemaining(); d != 2*time.Minute {
		t.Fatalf("second cooldown = %s, want 2m", d)
	}

	clock.Advance(121 * time.Second)
	l.OnResponse(http.StatusOK, 0)
	l.OnResponse(http.StatusTooManyRequests, 0)
	if d := l.CooldownRemaining(); d != time.Minute {
		t.Fatalf("cooldown after success = %s, want reset to 1m", d)
	}
}

func TestLimiter429HonorsRetryAfterHeader(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	l := newTestLimiter(clock, 1, 3)
	l.OnResponse(http.StatusTooManyRequests, 5*time.Minute)
	if d := l.CooldownRemaining(); d != 5*time.Minute {
		t.Fatalf("cooldown = %s, want 5m", d)
	}
}

func TestLimiterServerErrorOpensCircuit(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	l := newTestLimiter(clock, 10, 3)
	l.OnResponse(http.StatusServiceUnavailable, 0)
	start := clock.Now()
	err := l.Wait(context.Background())
	var retry *RetryError
	if !errors.As(err, &retry) || !errors.Is(err, ErrUnreachable) {
		t.Fatalf("503 should open circuit, got %v", err)
	}
	if clock.Now() != start {
		t.Fatal("open circuit must not sleep")
	}
	// A later success clears the circuit.
	clock.Advance(DefaultUnreachableTTL + time.Second)
	l.OnResponse(http.StatusOK, 0)
	if err := l.Wait(context.Background()); err != nil {
		t.Fatalf("circuit did not clear after success: %v", err)
	}
}

func TestLimiterUnreachableCircuitFailsFast(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	l := newTestLimiter(clock, 1, 3)
	ctx := context.Background()

	l.OnError(&net.OpError{Op: "dial", Err: errors.New("connection refused")})
	start := clock.Now()
	err := l.Wait(ctx)
	var retry *RetryError
	if !errors.As(err, &retry) || !errors.Is(err, ErrUnreachable) {
		t.Fatalf("want unreachable RetryError, got %v", err)
	}
	if clock.Now() != start {
		t.Fatal("open circuit must fail fast instead of sleeping")
	}
	if retry.RetryAfter() != DefaultUnreachableTTL {
		t.Fatalf("retry after = %s, want %s", retry.RetryAfter(), DefaultUnreachableTTL)
	}

	clock.Advance(DefaultUnreachableTTL + time.Second)
	if err := l.Wait(ctx); err != nil {
		t.Fatalf("circuit did not close after TTL: %v", err)
	}
}

func TestRetryAfterUnwraps(t *testing.T) {
	wrapped := errors.Join(errors.New("outer"), &RetryError{Err: ErrCooldown, After: 42 * time.Second})
	d, ok := RetryAfter(wrapped)
	if !ok || d != 42*time.Second {
		t.Fatalf("RetryAfter = %s, %v", d, ok)
	}
}

func TestParseRetryAfter(t *testing.T) {
	if got := ParseRetryAfter("120"); got != 2*time.Minute {
		t.Fatalf("seconds form = %s", got)
	}
	if got := ParseRetryAfter(""); got != 0 {
		t.Fatalf("empty = %s", got)
	}
}
