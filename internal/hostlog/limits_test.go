package hostlog

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHostLogQuota(t *testing.T) {
	_, _, j := fixture(sample)
	for _, dimension := range []string{"user", "token", "host", "dir"} {
		t.Run(dimension, func(t *testing.T) {
			now := instant
			l := NewLimiter(2, func() time.Time { return now })
			now = now.Add(time.Minute)
			j := j
			cap := map[string]int{"token": 8, "user": 12, "dir": 12, "host": 16}[dimension]
			for i := 0; i <= cap; i++ {
				if dimension != "token" {
					j.Token = fmt.Sprint(i)
				}
				if dimension == "dir" || dimension == "host" {
					j.User = fmt.Sprint(i)
				}
				if dimension == "host" {
					j.Directory = "/logs/" + fmt.Sprint(i)
				}
				j.Filter.From = j.Filter.From.Add(time.Second)
				u, e := l.begin(j)
				if e != nil {
					t.Fatal(e)
				}
				settle, e := u.reserve(MaxRead)
				if i == cap {
					if e != ErrBudget {
						t.Fatal("missing cap", e)
					}
				} else {
					if e != nil {
						t.Fatal(e)
					}
					settle(MaxRead)
				}
				u.end()
			}
			now = now.Add(time.Minute)
			u, e := l.begin(j)
			if e != nil {
				t.Fatal(e)
			}
			reconcile, e := u.reserve(MaxRead)
			if e != nil {
				t.Fatal(e)
			}
			reconcile(512)
			u.end()
			if l.counters["host"].bytes != 512 || len(l.counters) != 4 {
				t.Fatal("window or refund")
			}
		})
	}
	l := NewLimiter(1, func() time.Time { return instant })
	for i := 0; i < 10; i++ {
		u, e := l.begin(j)
		if e != nil {
			t.Fatal(e)
		}
		if i < 5 {
			finish, e := u.reserve(MaxRead)
			if i == 4 {
				if e != ErrBudget {
					t.Fatal("cold start")
				}
			} else {
				if e != nil {
					t.Fatal(e)
				}
				finish(MaxRead)
			}
		}
		u.end()
	}
	if _, e := l.begin(j); e != ErrBudget {
		t.Fatal("request rate")
	}
}

func TestHostLogReplicas(t *testing.T) {
	_, _, j := fixture(sample)
	l := NewLimiter(2, func() time.Time { return instant })
	var started, done sync.WaitGroup
	var active atomic.Int64
	stop := make(chan struct{})
	for i := 0; i < 16; i++ {
		started.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			u, e := l.begin(j)
			if e == nil {
				active.Add(1)
				defer u.end()
			}
			started.Done()
			if e == nil {
				<-stop
			}
		}()
	}
	started.Wait()
	close(stop)
	done.Wait()
	if active.Load() != 2 || l.active != 0 {
		t.Fatal("concurrency failure")
	}
}

func TestHostLogPressure(t *testing.T) {
	good := Pressure{instant, 10, 2000, 1, true}
	for _, p := range []Pressure{{instant, 90, 2000, 0, true}, {instant, 0, 1, 0, true}, {instant.Add(-11 * time.Second), 1, 2000, 2, true}, {instant, 1, 2000, 1, false}, {instant, 1, 2000, 100, true}} {
		r, d, j := fixture(sample)
		r.load.load = func() (Pressure, error) { return p, nil }
		if _, e := r.Run(t.Context(), j); e != ErrLoad || r.limits.active != 0 || len(d.files["service0.log"].reads) > 0 {
			t.Fatal("busy", p, e)
		}
		p = Pressure{instant, 85, 2000, 1, true}
		if _, e := r.Run(t.Context(), j); e != ErrLoad {
			t.Fatal("hysteresis")
		}
		p = good
		if _, e := r.Run(t.Context(), j); e != nil {
			t.Fatal("recovery", e)
		}
	}
	r, _, _ := fixture(sample)
	r.load.load = func() (Pressure, error) { return Pressure{instant, 1, 2000, 80, true}, nil }
	if n, e := r.load.check(t.Context(), false); e != nil || n != Block/4 {
		t.Fatal(n, e)
	}
	r, d, j := fixture(sample)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checks := 0
	r.load.load = func() (Pressure, error) {
		checks++
		if checks == 2 {
			cancel()
		}
		return good, nil
	}
	if _, err := r.Run(ctx, j); err != context.Canceled || !d.files["service0.log"].closed || r.limits.active != 0 || len(d.files["service0.log"].reads) != 0 {
		t.Fatal("canceled read", err)
	}
}
