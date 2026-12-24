package store

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOfflineTicketSchedule(t *testing.T) {
	target := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	for _, v := range []struct{ raw, utc string }{
		{"2026-12-23T22:00:00+08:00", "2026-12-23T14:00:00Z"},
		{"2026-12-23T06:00:00-08:00", "2026-12-23T14:00:00Z"},
		{"2026-12-23T14:00:00Z", "2026-12-23T14:00:00Z"},
		{"2026-12-24T02:00:00+12:00", "2026-12-23T14:00:00Z"},
		{"2026-12-23T22:00:00.000000001+08:00", "2026-12-23T14:00:00.000000001Z"},
	} {
		s, err := NormalizeIssueSchedule(v.raw)
		if err != nil || s != v.utc {
			t.Fatalf("%s -> %s %v", v.raw, s, err)
		}
		at, err := time.Parse(time.RFC3339Nano, v.utc)
		if err != nil {
			t.Fatal(err)
		}
		for _, loc := range []*time.Location{time.UTC, time.FixedZone("UTC+8", 8*3600)} {
			parsed, legacy, err := parseIssueSchedule(v.raw, loc)
			if err != nil || legacy || !parsed.Equal(at) {
				t.Fatalf("%s %s: %v %v", v.raw, loc, parsed, err)
			}
			// 旧版按 local 解析带偏移的 RFC3339 也必须落在同一时刻。
			old, err := time.ParseInLocation(time.RFC3339, v.raw, loc)
			if err != nil || !old.Equal(at) {
				t.Fatal(old, err)
			}
		}
		it := Issue{Status: StatusApproved, ScheduledAt: s}
		if it.AutomaticExecutionDue(at.Add(-time.Nanosecond)) || !it.AutomaticExecutionDue(at) || !it.AutomaticExecutionDue(at.Add(time.Second)) {
			t.Fatal(v.raw)
		}
	}
	for _, raw := range []string{"2026-12-23 22:00:00", "2026-12-23T22:00:00"} {
		normalized, err := NormalizeIssueSchedule(raw)
		if err != nil || normalized != raw {
			t.Fatalf("legacy changed: %s %v", normalized, err)
		}
		east, legacy, err := parseIssueSchedule(raw, time.FixedZone("UTC+8", 8*3600))
		utc, _, errUTC := parseIssueSchedule(raw, time.UTC)
		if err != nil || errUTC != nil || !legacy || !east.Equal(target) || utc.Sub(east) != 8*time.Hour {
			t.Fatal(east, utc, err, errUTC)
		}
	}
	for _, status := range []string{StatusPending, StatusRejected, StatusCanceled, StatusRunning, StatusExecuted, StatusFailed, StatusStopped} {
		it := Issue{ScheduledAt: "2026-12-23T14:00:00Z", Status: status}
		if it.AutomaticExecutionDue(target) {
			t.Fatal(status)
		}
	}
	if s, err := NormalizeIssueSchedule("  "); err != nil || s != "" || IssueScheduleAt(s, target) != ScheduleUnset {
		t.Fatal(s, err)
	}
	for _, raw := range []string{"bad", "2026-02-30 10:00:00", "2026-12-23T22:00:00+24:00", "2026-12-23T22:00:00+08:60"} {
		it := Issue{ScheduledAt: raw, Status: StatusApproved}
		if _, err := NormalizeIssueSchedule(raw); err == nil || it.AutomaticExecutionDue(target) || !ScheduledAtDueOrEmpty(raw, target) {
			t.Fatalf("invalid value must alert without auto-execution: %q", raw)
		}
	}
}

func TestOfflineTicketConcurrentClaim(t *testing.T) {
	const when = "2026-12-23T14:00:00Z"
	var status atomic.Value
	status.Store(StatusPending)
	db := mockTicketStore(t, true, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if !strings.Contains(q, "WHERE id=$3 AND status=$4 AND scheduled_at=$5 RETURNING id") ||
			len(args) != 5 || args[2].Value != "ticket" {
			return nil, fmt.Errorf("missing reservation guard: %s %v", q, args)
		}
		if args[4].Value != when || !status.CompareAndSwap(args[3].Value, args[0].Value) {
			return &ticketRows{width: 1}, nil
		}
		return &ticketRows{1, [][]driver.Value{{"ticket"}}}, nil
	})
	if err := db.ApproveScheduledIssue(t.Context(), "ticket", when); err != nil || status.Load() != StatusApproved {
		t.Fatal(status.Load(), err)
	}
	if err := db.ClaimScheduledIssue(t.Context(), "ticket", "old"); !errors.Is(err, ErrScheduleChanged) {
		t.Fatal(err)
	}
	results := make(chan error, 3)
	for range 3 {
		go func() { results <- db.ClaimScheduledIssue(t.Context(), "ticket", when) }()
	}
	var launches int
	for range 3 {
		if err := <-results; err == nil {
			launches++
		} else if !errors.Is(err, ErrScheduleChanged) {
			t.Fatal(err)
		}
	}
	if err := db.ApproveScheduledIssue(t.Context(), "ticket", when); !errors.Is(err, ErrScheduleChanged) || status.Load() != StatusRunning {
		t.Fatalf("stale approval reset execution: %v %v", status.Load(), err)
	}
	if launches != 1 {
		t.Fatalf("launched %d times", launches)
	}
}

func TestOfflineTicketDueScan(t *testing.T) {
	db := mockTicketStore(t, true, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if !strings.Contains(q, "WHERE status=$1") || args[0].Value != StatusApproved {
			t.Fatal(q, args)
		}
		rows := &ticketRows{width: 18}
		for _, raw := range []string{"", "invalid", "2026-12-23T14:00:00.001Z", "2026-12-23T22:00:00+08:00", "2026-12-23T13:00:00Z"} {
			r := make([]driver.Value, 18)
			for i := range r {
				r[i] = ""
			}
			r[0], r[2], r[9], r[14] = "mock", IssueTypeDML, StatusApproved, raw
			rows.data = append(rows.data, r)
		}
		return rows, nil
	})
	at := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	got, err := db.ListDueScheduledIssuesContext(t.Context(), at, 50)
	if err != nil || len(got) != 2 || got[0].ScheduledAt != "2026-12-23T22:00:00+08:00" || got[1].ScheduledAt != "2026-12-23T13:00:00Z" {
		t.Fatal(got, err)
	}
}
