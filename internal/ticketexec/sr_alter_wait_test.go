package ticketexec

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestFormatExecTimeKeepsMillisInSameSecond(t *testing.T) {
	start := time.Date(2026, 11, 24, 11, 59, 52, 0, time.UTC)
	end := start.Add(417 * time.Millisecond)
	a := formatExecTime(start)
	b := formatExecTime(end)
	if a == b {
		t.Fatalf("same-second times collapsed: %s", a)
	}
	if !strings.Contains(a, ".000") || !strings.Contains(b, ".417") {
		t.Fatalf("want millisecond timestamps, got %s %s", a, b)
	}
	pa, ok1 := parseExecTime(a)
	pb, ok2 := parseExecTime(b)
	if !ok1 || !ok2 || pb.Sub(pa) != 417*time.Millisecond {
		t.Fatalf("parse diff ok=%v %v diff=%s", ok1, ok2, pb.Sub(pa))
	}
	old, ok := parseExecTime("2026-11-24T11:59:52Z")
	if !ok || !old.Equal(start) {
		t.Fatalf("old second-precision time not parsed: %v %v", old, ok)
	}
}

func TestCompactSummaryParsesMillisAndLegacy(t *testing.T) {
	start := time.Date(2026, 11, 24, 11, 59, 52, 0, time.UTC)
	withMs := compactSummary(1, 0, formatExecTime(start), formatExecTime(start.Add(1500*time.Millisecond)), nil)
	if !strings.Contains(withMs, "耗时") {
		t.Fatalf("millis summary=%q", withMs)
	}
	legacy := compactSummary(1, 0, "2026-11-24T11:59:52Z", "2026-11-24T12:00:52Z", nil)
	if !strings.Contains(legacy, "耗时 1m0s") {
		t.Fatalf("legacy summary=%q", legacy)
	}
}

func TestParseSRAlterTable(t *testing.T) {
	schema, table, ok := parseSRAlterTable("ALTER TABLE `db_ods`.`t_order` ADD COLUMN c INT")
	if !ok || schema != "db_ods" || table != "t_order" {
		t.Fatalf("qualified got %q %q %v", schema, table, ok)
	}
	schema, table, ok = parseSRAlterTable("-- c\nALTER TABLE t_order ADD COLUMN c INT")
	if !ok || schema != "" || table != "t_order" {
		t.Fatalf("plain got %q %q %v", schema, table, ok)
	}
	if _, _, ok = parseSRAlterTable("CREATE TABLE t(id int)"); ok {
		t.Fatal("create should not wait")
	}
}

func TestWaitSRSchemaChangeUntilFinished(t *testing.T) {
	calls := 0
	var ended bool
	err := waitSRSchemaChange(context.Background(), func(context.Context) ([]string, bool, error) {
		calls++
		if calls == 1 {
			if ended {
				t.Fatal("recorded end while still RUNNING")
			}
			return []string{"RUNNING"}, true, nil
		}
		ended = true
		return []string{"FINISHED"}, true, nil
	}, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if calls < 2 || !ended {
		t.Fatalf("calls=%d ended=%v", calls, ended)
	}
}

func TestWaitSRSchemaChangeCancelled(t *testing.T) {
	calls := 0
	err := waitSRSchemaChange(context.Background(), func(context.Context) ([]string, bool, error) {
		calls++
		if calls == 1 {
			return []string{"RUNNING"}, true, nil
		}
		return []string{"CANCELLED"}, true, nil
	}, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "已取消") {
		t.Fatalf("err=%v", err)
	}
}

func TestWaitSRSchemaChangeIgnoresOldCancel(t *testing.T) {
	err := waitSRSchemaChange(context.Background(), func(context.Context) ([]string, bool, error) {
		return []string{"CANCELLED"}, true, nil
	}, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
}

func TestWaitSRSchemaChangeUnsupportedKeepsGoing(t *testing.T) {
	err := waitSRSchemaChange(context.Background(), func(context.Context) ([]string, bool, error) {
		return nil, false, nil
	}, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
}

func TestSRAlterOutcomeActiveNotDone(t *testing.T) {
	wait, cancelled := srAlterOutcome([]string{"FINISHED", "RUNNING"})
	if !wait || cancelled {
		t.Fatalf("wait=%v cancelled=%v", wait, cancelled)
	}
	wait, cancelled = srAlterOutcome([]string{"FINISHED"})
	if wait || cancelled {
		t.Fatalf("finished wait=%v cancelled=%v", wait, cancelled)
	}
}
