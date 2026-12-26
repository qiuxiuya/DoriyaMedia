package bgmlimit

import (
	"math/rand/v2"
	"time"
)

const (
	MaxProbeInterval = 30 * time.Minute
	ProbeTimeout     = 8 * time.Second
	slowThreshold    = 8 * time.Second
)

// Health is a credential-free snapshot for the worker and settings UI.
type Health struct {
	State, Reason string
	NextProbe     time.Time
	Latency       time.Duration
	Probing       bool
}

// Guarded by Limiter.mu. Only the server enables probes; CLI scans have no
// worker, so they keep the ordinary circuit which expires on its own.
type monitor struct {
	Health
	changed     chan struct{}
	failures    int
	lastProbe   time.Time
	interrupted bool
	early       bool
}

func EnableProbes() <-chan struct{} {
	l := defaultLimiter
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.monitor == nil {
		l.monitor = &monitor{Health: Health{State: "online"}, changed: make(chan struct{}, 1)}
		if until := maxTime(l.unreachableUntil, l.cooldownUntil); until.After(l.now()) {
			l.monitor.pause("Bangumi 暂时不可用", until)
		}
	}
	return l.monitor.changed
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func CurrentHealth() Health {
	l := defaultLimiter
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.monitor == nil {
		return Health{State: "online"}
	}
	return l.monitor.Health
}

func (m *monitor) notify() {
	select {
	case m.changed <- struct{}{}:
	default:
	}
}

func (m *monitor) pause(reason string, next time.Time) {
	m.State, m.Reason, m.NextProbe = "offline", reason, next
	m.interrupted = m.Probing
	m.notify()
}

// Apply jitter before capping. Measure from probe start so even a timed-out
// probe doesn't add another eight seconds to the maximum interval.
func probeDelay(failures int) time.Duration {
	base := (2 * time.Minute) << min(max(failures-1, 0), 4)
	return min(MaxProbeInterval, time.Duration(float64(base)*(0.8+rand.Float64()*0.4)))
}

func (l *Limiter) unavailableLocked(reason string) {
	now := l.now()
	if m := l.monitor; m != nil {
		if m.State != "offline" {
			m.pause(reason, now.Add(probeDelay(m.failures)))
		}
		return
	}
	l.unreachableUntil = now.Add(DefaultUnreachableTTL)
}

func (l *Limiter) latency(d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	m := l.monitor
	if m == nil || m.State == "offline" {
		return
	}
	m.Latency = d
	if d >= slowThreshold {
		if m.State == "slow" {
			l.unavailableLocked("Bangumi 连续响应缓慢")
			return
		}
		m.slow(l.now())
		l.tokens = min(l.tokens, 0)
	} else if m.State == "slow" && d < slowThreshold/2 {
		m.Health = Health{State: "online", Latency: d, Probing: m.Probing}
		m.failures = 0
		m.notify()
	}
}

func (m *monitor) slow(now time.Time) {
	m.State, m.Reason = "slow", "Bangumi 响应较慢，已降低请求频率"
	m.NextProbe = now.Add(probeDelay(0))
	m.notify()
}

// A manual check can shorten network backoff but never bypass a 429 cooldown.
func BeginProbe(manual bool) bool {
	l := defaultLimiter
	l.mu.Lock()
	defer l.mu.Unlock()
	m, now := l.monitor, l.now()
	if m == nil || m.State == "online" || m.Probing || l.cooldownUntil.After(now) {
		return false
	}
	early := m.NextProbe.After(now)
	if early && (!manual || now.Sub(m.lastProbe) < 30*time.Second) {
		return false
	}
	m.Probing, m.lastProbe, m.interrupted, m.early = true, now, false, early
	return true
}

// Concurrent outages (including 429 on the probe itself) take precedence.
func FinishProbe(ok bool, latency time.Duration) bool {
	l := defaultLimiter
	l.mu.Lock()
	defer l.mu.Unlock()
	m, now := l.monitor, l.now()
	if m == nil || !m.Probing {
		return false
	}
	defer m.notify()
	m.Probing, m.Latency = false, latency
	if m.interrupted {
		return false
	}
	if !ok || latency >= ProbeTimeout {
		next := m.NextProbe
		// An unsuccessful manual check must not postpone automatic recovery.
		if !m.early {
			m.failures = min(5, m.failures+1)
			next = maxTime(m.NextProbe, m.lastProbe.Add(probeDelay(m.failures)))
		}
		m.pause("Bangumi 探测未通过", next)
		return false
	}
	l.unreachableUntil = time.Time{}
	l.tokens, l.last = min(l.tokens, 1), now
	m.failures = 0
	m.Health = Health{State: "online", Latency: latency}
	if latency >= slowThreshold/2 {
		m.slow(now)
	}
	return true
}

func (l *Limiter) blockedLocked(now time.Time) error {
	if l.cooldownUntil.After(now) {
		return &RetryError{Err: ErrCooldown, After: l.cooldownUntil.Sub(now)}
	}
	if m := l.monitor; m != nil && m.State == "offline" {
		return &RetryError{Err: ErrUnreachable, After: max(time.Second, m.NextProbe.Sub(now))}
	}
	if l.unreachableUntil.After(now) {
		return &RetryError{Err: ErrUnreachable, After: l.unreachableUntil.Sub(now)}
	}
	return nil
}
