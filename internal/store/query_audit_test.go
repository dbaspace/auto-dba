package store

import (
	"database/sql/driver"
	"strings"
	"testing"
)

func TestListQueryAuditsTimePagination(t *testing.T) {
	ok := false
	f := QueryAuditFilter{
		Username: "alice", Kind: "db", Success: &ok, ClientType: "cli", Q: "SELECT",
		DateFrom: "2026-12-28T09:50:44Z", DateTo: "2026-12-28T09:50:47Z",
		Page: 2, PageSize: 10,
	}
	var countWhere string
	db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		_, where, found := strings.Cut(q, "FROM tbl_query_audits ")
		if !found || !strings.HasSuffix(strings.Split(where, " ORDER BY")[0], " AND created_at>=$8 AND created_at<=$9") {
			t.Fatalf("missing inclusive time bounds: %s", q)
		}
		want := []any{"%alice%", "db", int64(0), "cli", "%SELECT%", "%SELECT%", "%SELECT%", f.DateFrom, f.DateTo}
		count := strings.HasPrefix(q, "SELECT COUNT")
		if count {
			countWhere = where
		} else {
			if where != countWhere+" ORDER BY created_at DESC LIMIT $10 OFFSET $11" {
				t.Fatalf("list filter differs from count: %s", q)
			}
			want = append(want, int64(10), int64(10))
		}
		if len(args) != len(want) {
			t.Fatalf("args: %v, want %v", args, want)
		}
		for i, v := range want {
			if args[i].Value != v {
				t.Fatalf("arg %d: got %v, want %v", i, args[i].Value, v)
			}
		}
		if count {
			return &ticketRows{1, [][]driver.Value{{int64(11)}}}, nil
		}
		row := []driver.Value{
			"id", "db", "user", "alice", "", "", "", "", "", "", "", "SELECT 1",
			int64(0), "", int64(0), int64(1), "cli", "", f.DateFrom,
		}
		return &ticketRows{len(row), [][]driver.Value{row}}, nil
	})
	rows, total, err := db.ListQueryAudits(f)
	if err != nil || total != 11 || len(rows) != 1 || rows[0].CreatedAt != f.DateFrom {
		t.Fatalf("rows=%v total=%d err=%v", rows, total, err)
	}
}

func TestTruncateQueryAuditStatement(t *testing.T) {
	if TruncateQueryAuditStatement("  select 1  ") != "select 1" {
		t.Fatal("trim")
	}
	long := strings.Repeat("a", maxQueryAuditStatement+10)
	got := TruncateQueryAuditStatement(long)
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("want ellipsis, got len=%d", len(got))
	}
}

func TestBuildQueryAuditWhere(t *testing.T) {
	ok := true
	where, args := buildQueryAuditWhere(QueryAuditFilter{
		Username: "alice",
		Kind:     "kafka",
		Success:  &ok,
		Q:        "SELECT",
		DateFrom: "2026-01-01",
		DateTo:   "2026-12-31",
	})
	if !strings.Contains(where, "username LIKE") || !strings.Contains(where, "kind=?") {
		t.Fatalf("where=%s", where)
	}
	if len(args) != 8 {
		t.Fatalf("args=%d %#v", len(args), args)
	}
}

func TestBuildQueryAuditWhereWorkflowTicketName(t *testing.T) {
	where, args := buildQueryAuditWhere(QueryAuditFilter{Q: "DQL-Tcb714eea3773"})
	if strings.Count(where, "instance_name LIKE") != 2 {
		t.Fatalf("where=%s", where)
	}
	if len(args) != 6 || args[0] != "%DQL-Tcb714eea3773%" || args[3] != "%Tcb714eea3773%" {
		t.Fatalf("args=%#v", args)
	}
	_, plain := buildQueryAuditWhere(QueryAuditFilter{Q: "Tcb714eea3773"})
	if len(plain) != 3 || plain[0] != "%Tcb714eea3773%" {
		t.Fatalf("plain=%#v", plain)
	}
	_, other := buildQueryAuditWhere(QueryAuditFilter{Q: "SELECT-1"})
	if len(other) != 3 {
		t.Fatalf("other=%#v", other)
	}
}
