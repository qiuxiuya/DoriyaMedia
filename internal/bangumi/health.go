package bangumi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"doriyamedia/internal/bgmlimit"
)

// The timer is independent of the queue ticker: a probe is never delayed by
// the next tick, a long job, or the absence of pending progress writes.
func (s *Service) probeLoop(changed <-chan struct{}) {
	for {
		h := bgmlimit.CurrentHealth()
		var due <-chan time.Time
		var timer *time.Timer
		if !h.NextProbe.IsZero() && !h.Probing {
			timer = time.NewTimer(time.Until(h.NextProbe))
			due = timer.C
		}
		select {
		case <-s.stop:
			if timer != nil {
				timer.Stop()
			}
			return
		case <-changed:
			if timer != nil {
				timer.Stop()
			}
		case <-due:
			s.probe(false)
		}
	}
}

// ProbeNow never resets job attempts or bypasses a rate-limit cooldown.
func (s *Service) ProbeNow() bool { return s.probe(true) }

func (s *Service) probe(manual bool) bool {
	if !bgmlimit.BeginProbe(manual) {
		return false
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), bgmlimit.ProbeTimeout)
	defer cancel()
	ok := s.probeAPI(ctx)
	if bgmlimit.FinishProbe(ok, time.Since(started)) {
		s.Wake()
	}
	return true
}

// The public subject endpoint uses the configured API route and proxy but no
// user's token. A login page or a proxy's HTML 200 is not proof of recovery.
func (s *Service) probeAPI(ctx context.Context) bool {
	c := NewClient("", s.Cfg.BGM.APIBase, bgmHTTPClient(s.Cfg, bgmlimit.ProbeTimeout))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.APIBase+"/v0/subjects/1", nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		bgmlimit.OnResponse(resp.StatusCode, bgmlimit.ParseRetryAfter(resp.Header.Get("Retry-After")))
	}
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var subject struct {
		ID int `json:"id"`
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&subject) == nil && subject.ID == 1
}
