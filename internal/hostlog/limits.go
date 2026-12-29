package hostlog

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"
)

// Quotas are shared by every controller using this host's single log listener.
// Only short-lived counters and opaque IDs are retained.
type bucket struct{ requests, bytes int }
type Limiter struct {
	mu               sync.Mutex
	now              func() time.Time
	start, boot      time.Time
	counters         map[string]bucket
	active, parallel int
}
type quota struct {
	key             string
	requests, bytes int
}
type lease struct {
	l      *Limiter
	limits []quota
}

func NewLimiter(parallel int, now func() time.Time) *Limiter {
	if parallel != 2 {
		parallel = 1
	}
	return &Limiter{now: now, boot: now(), parallel: parallel}
}

func (l *Limiter) charge(quotas []quota, n, req int) bool {
	now := l.now()
	if l.counters == nil || !now.Before(l.start.Add(time.Minute)) {
		l.start = now
		l.counters = make(map[string]bucket)
		// Expire idle buckets even when no new request arrives.
		time.AfterFunc(time.Minute, func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.start.Equal(now) {
				l.counters = nil
			}
		})
	}
	for _, q := range quotas {
		b := l.counters[q.key]
		cap := q.bytes
		if now.Sub(l.boot) < time.Minute {
			cap /= 2
		}
		if b.bytes+n > cap || b.requests+req > q.requests {
			return false
		}
	}
	for _, q := range quotas {
		b := l.counters[q.key]
		b.requests += req
		b.bytes += n
		l.counters[q.key] = b
	}
	return true
}

func (l *Limiter) begin(j Job) (lease, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ks := []quota{
		{"host", 64, 64 << 20}, {fmt.Sprintf("dir:%x", sha256.Sum256([]byte(j.Directory))), 48, 48 << 20},
		{"user:" + j.Tenant + ":" + j.User, 20, 48 << 20}, {"token:" + j.Token, 10, 32 << 20},
	}
	if l.active >= l.parallel || !l.charge(ks, 0, 1) {
		return lease{}, ErrBudget
	}
	l.active++
	return lease{l, ks}, nil
}
func (u lease) end() { u.l.mu.Lock(); defer u.l.mu.Unlock(); u.l.active-- }
func (u lease) reserve(n int) (func(int), error) {
	l := u.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.charge(u.limits, n, 0) {
		return nil, ErrBudget
	}
	window := l.start
	return func(actual int) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.counters == nil || !l.start.Equal(window) {
			return
		}
		for _, k := range u.limits {
			x := l.counters[k.key]
			x.bytes -= n - actual
			l.counters[k.key] = x
		}
	}, nil
}

// A preauthorized external monitor publishes only these readings; the reader
// never runs commands, probes services or writes its own status file.
type Pressure struct {
	At      time.Time `json:"at"`
	CPU     int       `json:"cpu_percent"`
	Free    int       `json:"free_mib"`
	IO      int       `json:"io_percent"`
	Healthy bool      `json:"healthy"`
}
type Thresholds struct {
	MaxCPU  int `json:"max_cpu"`
	MinFree int `json:"min_free_mib"`
	MaxIO   int `json:"max_io"`
}

func (t Thresholds) valid() bool {
	return t.MaxCPU > 0 && t.MaxCPU <= 100 && t.MinFree > 0 && t.MaxIO > 0 && t.MaxIO <= 100
}

type controller struct {
	load      func() (Pressure, error)
	threshold Thresholds
	now       func() time.Time
	mu        sync.Mutex
	busy      bool
}

func (c *controller) check(ctx context.Context, enter bool) (int, error) {
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	p, err := c.load()
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.threshold
	age := c.now().Sub(p.At)
	if err != nil || !p.Healthy || age < 0 || age > 10*time.Second || p.Free < t.MinFree || p.CPU < 0 || p.CPU >= t.MaxCPU || p.IO < 0 || p.IO > 100 {
		c.busy = true
		return 0, ErrLoad
	}
	if c.busy {
		if p.CPU*10 > t.MaxCPU*9 || p.Free < t.MinFree+t.MinFree/10 || p.IO*10 > t.MaxIO*9 {
			return 0, ErrLoad
		}
		c.busy = false
	}
	if p.IO >= t.MaxIO {
		if !enter {
			c.busy = true
			return 0, ErrLoad
		}
		return Block / 4, nil
	}
	if p.IO*10 >= t.MaxIO*8 {
		timer := time.NewTimer(10 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-timer.C:
		}
		return Block / 4, nil
	}
	return Block, nil
}
