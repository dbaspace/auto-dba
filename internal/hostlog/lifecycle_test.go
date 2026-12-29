package hostlog

import (
	"strings"
	"testing"
	"time"
)

func TestHostLogLifecycle(t *testing.T) {
	r, d, j := fixture(sample)
	r.current = func() bool { return false }
	if _, e := r.Run(t.Context(), j); e != ErrPolicy || len(d.names) != 0 {
		t.Fatal("disabled")
	}
	r.current = func() bool { return len(d.names) == 0 }
	if res, e := r.Run(t.Context(), j); e != ErrPolicy || len(res.Records) != 0 {
		t.Fatal("rotated policy returned content")
	}
	r.current = nil
	j.Filter.Keyword = "no match"
	out, e := r.Run(t.Context(), j)
	if e != nil || len(out.Records) != 0 || len(out.Stats) != 0 {
		t.Fatal("cross-request state", e)
	}
	for key := range r.limits.counters {
		if strings.Contains(key, j.Directory) || strings.Contains(key, j.Filter.Keyword) {
			t.Fatal("quota retained input")
		}
	}
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"2026-11-01T01:30:00", "2026-03-08T02:30:00"} {
		if _, err := wallTime("2006-01-02T15:04:05", v, loc); err == nil {
			t.Fatal("ambiguous or missing time")
		}
	}
}
