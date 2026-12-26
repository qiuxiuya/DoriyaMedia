// Package bgmlimit enforces one process-wide request budget for api.bgm.tv.
//
// Bangumi rate-limits aggressively (community measurements put it around
// 300 requests/minute/IP with a one-hour ban once exceeded), while DoriyaMedia
// talks to it from several places at once: metadata scraping, per-user progress
// sync, the collections shelf and cover downloads. A per-call pacer or per-job
// backoff cannot see the other callers, so a large backfill can still burst past
// the limit and receive 429s.
//
// The limiter below is shared by every Bangumi HTTP client in the process. It
// reserves tokens in advance (allowing the token count to go negative, so
// waiters queue in arrival order), freezes the bucket on 429 with exponential
// backoff, and opens a short circuit on transport failures so a dead network
// fails fast instead of making every queued job wait for its own timeout.
package bgmlimit

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	// ErrCooldown reports that Bangumi returned 429 and the shared bucket is
	// frozen until the cooldown ends.
	ErrCooldown = errors.New("Bangumi 请求限流冷却中")
	// ErrUnreachable reports that the shared circuit is open after transport
	// failures/timeouts.
	ErrUnreachable = errors.New("Bangumi 服务暂时不可达")
)

const (
	DefaultRate           = 1.0
	DefaultBurst          = 3
	DefaultCooldown       = 60 * time.Second
	MaxCooldown           = MaxProbeInterval
	DefaultUnreachableTTL = 5 * time.Minute

	// maxWait bounds one reservation. A rate below the documented minimum would
	// otherwise park a caller for minutes on a single token.
	maxWait = 30 * time.Second
)

// RetryError carries how long a caller should wait before trying again. The
// sync worker checks for this interface and requeues the job without consuming
// an attempt.
type RetryError struct {
	Err   error
	After time.Duration
}

func (e *RetryError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err == nil {
		return e.After.String()
	}
	if e.After > 0 {
		return fmt.Sprintf("%v（%s 后恢复）", e.Err, e.After.Round(time.Second))
	}
	return e.Err.Error()
}

func (e *RetryError) Unwrap() error { return e.Err }

func (e *RetryError) RetryAfter() time.Duration {
	if e == nil {
		return 0
	}
	return e.After
}

// RetryAfter extracts a RetryError's delay from a wrapped error chain.
func RetryAfter(err error) (time.Duration, bool) {
	if err == nil {
		return 0, false
	}
	var ra interface{ RetryAfter() time.Duration }
	if errors.As(err, &ra) {
		return ra.RetryAfter(), true
	}
	return 0, false
}

// Limiter is the shared token bucket plus 429/unreachable state.
type Limiter struct {
	mu sync.Mutex

	rate  float64
	burst float64

	tokens float64
	last   time.Time

	cooldownUntil time.Time
	cooldownStep  int

	unreachableUntil time.Time
	monitor          *monitor

	now   func() time.Time
	sleep func(context.Context, time.Duration) error
}

// NewLimiter creates a limiter with the given requests/second and burst size.
func NewLimiter(rate float64, burst int) *Limiter {
	l := &Limiter{now: time.Now, sleep: sleepContext}
	l.mu.Lock()
	l.configureLocked(rate, burst)
	l.last = l.now()
	l.tokens = l.burst
	l.mu.Unlock()
	return l
}

func (l *Limiter) configureLocked(rate float64, burst int) {
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 {
		rate = DefaultRate
	}
	if rate > 1000 {
		rate = 1000
	}
	if burst < 1 {
		burst = DefaultBurst
	}
	if burst > 1000 {
		burst = 1000
	}
	l.rate = rate
	l.burst = float64(burst)
	if l.tokens > l.burst {
		l.tokens = l.burst
	}
}

// Configure updates the process-wide limiter. Config values are clamped by the
// caller, so tests can also request a very high rate to avoid sleeping.
func Configure(rate float64, burst int) {
	defaultLimiter.mu.Lock()
	defaultLimiter.configureLocked(rate, burst)
	defaultLimiter.mu.Unlock()
}

// Wait acquires one token, either immediately, after reserving a future slot,
// or by failing fast while the bucket or circuit is frozen.
func (l *Limiter) Wait(ctx context.Context) error {
	l.mu.Lock()
	now := l.now()
	if err := l.blockedLocked(now); err != nil {
		l.mu.Unlock()
		return err
	}
	rate, burst := l.rate, l.burst
	if l.monitor != nil && l.monitor.State == "slow" {
		rate, burst = min(rate, 0.1), 1
	}
	if l.last.IsZero() {
		l.last = now
		l.tokens = l.burst
	}
	if elapsed := now.Sub(l.last); elapsed > 0 {
		l.tokens = math.Min(burst, l.tokens+elapsed.Seconds()*rate)
		l.last = now
	}
	l.tokens--
	var wait time.Duration
	if l.tokens < 0 {
		wait = time.Duration((-l.tokens / rate) * float64(time.Second))
	}
	if wait > maxWait {
		// Roll the reservation back: returning a retry delay is better than
		// holding a token for a long queue slot.
		l.tokens++
		l.mu.Unlock()
		return &RetryError{Err: ErrCooldown, After: wait}
	}
	l.mu.Unlock()

	if wait <= 0 {
		return nil
	}
	if err := l.sleep(ctx, wait); err != nil {
		return err
	}
	// Another request may have opened the circuit during this reservation.
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.blockedLocked(l.now())
}

// OnResponse feeds an HTTP status and Retry-After hint back into the limiter.
func (l *Limiter) OnResponse(status int, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if status == http.StatusTooManyRequests {
		l.cooldownStep++
		if l.cooldownStep < 1 {
			l.cooldownStep = 1
		}
		if l.cooldownStep > 6 {
			l.cooldownStep = 6
		}
		cooldown := DefaultCooldown * time.Duration(1<<uint(l.cooldownStep-1))
		if cooldown > MaxCooldown {
			cooldown = MaxCooldown
		}
		if retryAfter > cooldown {
			cooldown = retryAfter
		}
		if cooldown > MaxCooldown {
			cooldown = MaxCooldown
		}
		l.cooldownUntil = maxTime(l.cooldownUntil, now.Add(cooldown))
		if l.monitor != nil {
			l.monitor.pause("Bangumi 请求受限", l.cooldownUntil)
		}
		// Drop any queued debt so requests resume at the normal rate after the
		// cooldown instead of firing a burst.
		l.tokens = 0
		l.last = now
		return
	}
	if status >= http.StatusInternalServerError || status == http.StatusRequestTimeout {
		l.unavailableLocked("Bangumi 服务暂时不可用")
	} else {
		l.unreachableUntil = time.Time{}
	}
	if status < http.StatusBadRequest {
		l.cooldownStep = 0
	}
}

// OnError marks the circuit open for transport-level failures. A caller
// cancellation is not an upstream outage.
func (l *Limiter) OnError(err error) {
	if err == nil || errors.Is(err, context.Canceled) ||
		errors.Is(err, ErrCooldown) || errors.Is(err, ErrUnreachable) {
		return
	}
	l.mu.Lock()
	l.unavailableLocked("Bangumi 网络异常或请求超时")
	l.mu.Unlock()
}

// CooldownRemaining reports how long the bucket is still frozen, for tests and
// diagnostics.
func (l *Limiter) CooldownRemaining() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if l.unreachableUntil.After(now) {
		return l.unreachableUntil.Sub(now)
	}
	if l.cooldownUntil.After(now) {
		return l.cooldownUntil.Sub(now)
	}
	return 0
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Transport wraps an http.RoundTripper with the shared limiter.
type Transport struct {
	base    http.RoundTripper
	limiter *Limiter
}

// NewTransport returns a transport backed by the process-wide limiter.
func NewTransport(base http.RoundTripper) *Transport {
	return NewTransportWith(base, defaultLimiter)
}

// NewTransportWith is the injectable form used by tests.
func NewTransportWith(base http.RoundTripper, limiter *Limiter) *Transport {
	if base == nil {
		base = http.DefaultTransport
	}
	return &Transport{base: base, limiter: limiter}
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.limiter != nil {
		if err := t.limiter.Wait(req.Context()); err != nil {
			return nil, err
		}
	}
	started := time.Now() // exclude local rate-limit waits
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		if t.limiter != nil {
			t.limiter.OnError(err)
		}
		return nil, err
	}
	if t.limiter != nil {
		t.limiter.OnResponse(resp.StatusCode, ParseRetryAfter(resp.Header.Get("Retry-After")))
		if resp.StatusCode < 400 {
			t.limiter.latency(time.Since(started))
		}
	}
	return resp, nil
}

// ParseRetryAfter parses both forms of the HTTP Retry-After header.
func ParseRetryAfter(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(raw); err == nil {
		if d := time.Until(at); d > 0 {
			return d
		}
	}
	return 0
}

var defaultLimiter = NewLimiter(DefaultRate, DefaultBurst)

// Wait acquires a token from the shared limiter.
func Wait(ctx context.Context) error { return defaultLimiter.Wait(ctx) }

// OnResponse reports an upstream response to the shared limiter.
func OnResponse(status int, retryAfter time.Duration) {
	defaultLimiter.OnResponse(status, retryAfter)
}

// OnError reports a transport failure to the shared limiter.
func OnError(err error) { defaultLimiter.OnError(err) }

// CooldownRemaining reports how long the shared limiter is frozen by a 429 or
// an open unreachable circuit.
func CooldownRemaining() time.Duration {
	return defaultLimiter.CooldownRemaining()
}

// ResetForTest returns the shared limiter to a clean state.
func ResetForTest() {
	l := defaultLimiter
	l.mu.Lock()
	l.monitor = nil
	l.cooldownUntil = time.Time{}
	l.cooldownStep = 0
	l.unreachableUntil = time.Time{}
	l.last = l.now()
	l.tokens = l.burst
	l.mu.Unlock()
}
