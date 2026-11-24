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

func TestWaitSRAlterIgnoresOldFinished(t *testing.T) {
	old := srAlterJob{ID: 634095612, State: "FINISHED", Create: time.Date(2026, 11, 24, 11, 59, 52, 0, time.UTC), Finish: time.Date(2026, 11, 24, 12, 0, 8, 0, time.UTC)}
	calls := 0
	_, _, found, err := waitSRAlterJob(context.Background(), old.ID, func(context.Context) ([]srAlterJob, bool, error) {
		calls++
		return []srAlterJob{old}, true, nil
	}, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("old FINISHED job ended the wait")
	}
	if calls < srAlterMissLimit {
		t.Fatalf("calls=%d", calls)
	}
}

func TestWaitSRAlterUsesCreateAndFinish(t *testing.T) {
	createAt := time.Date(2026, 11, 24, 11, 59, 52, 0, time.UTC)
	finishAt := time.Date(2026, 11, 24, 12, 0, 8, 0, time.UTC)
	calls := 0
	create, finish, found, err := waitSRAlterJob(context.Background(), 100, func(context.Context) ([]srAlterJob, bool, error) {
		calls++
		if calls == 1 {
			return []srAlterJob{
				{ID: 100, State: "FINISHED"},
				{ID: 200, State: "RUNNING", Create: createAt},
			}, true, nil
		}
		return []srAlterJob{
			{ID: 100, State: "FINISHED"},
			{ID: 200, State: "FINISHED", Create: createAt, Finish: finishAt},
		}, true, nil
	}, time.Millisecond)
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	started, ended := applySRAlterTimes(time.Now(), time.Now(), create, finish, found, time.Time{})
	if !started.Equal(createAt) || !ended.Equal(finishAt) || ended.Sub(started) != 16*time.Second {
		t.Fatalf("start=%s end=%s diff=%s", started, ended, ended.Sub(started))
	}
}

func TestWaitSRAlterCancelled(t *testing.T) {
	calls := 0
	_, _, _, err := waitSRAlterJob(context.Background(), 100, func(context.Context) ([]srAlterJob, bool, error) {
		calls++
		if calls == 1 {
			return []srAlterJob{{ID: 200, State: "RUNNING"}}, true, nil
		}
		return []srAlterJob{{ID: 200, State: "CANCELLED"}}, true, nil
	}, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "已取消") {
		t.Fatalf("err=%v", err)
	}
}

func TestWaitSRAlterUnsupportedKeepsDriverTime(t *testing.T) {
	_, _, found, err := waitSRAlterJob(context.Background(), 0, func(context.Context) ([]srAlterJob, bool, error) {
		return nil, false, nil
	}, time.Millisecond)
	if err != nil || found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	start := time.Date(2026, 11, 24, 11, 59, 52, 0, time.UTC)
	end := start.Add(time.Millisecond)
	gotStart, gotEnd := applySRAlterTimes(start, end, time.Time{}, time.Time{}, false, time.Now())
	if !gotStart.Equal(start) || !gotEnd.Equal(end) {
		t.Fatalf("driver times changed: %s %s", gotStart, gotEnd)
	}
}

func TestParseSRAlterTime(t *testing.T) {
	got := parseSRAlterTime("2026-11-24 11:59:52")
	want := time.Date(2026, 11, 24, 11, 59, 52, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("got %s", got)
	}
	if !parseSRAlterTime("").IsZero() || !parseSRAlterTime("0000-00-00 00:00:00").IsZero() {
		t.Fatal("empty finish should be zero")
	}
}
