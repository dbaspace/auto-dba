package handler

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/dbprobe"
	"auto-dba/internal/dqlexport"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
)

func TestDQLPreviewSQLRewritesTailLimit(t *testing.T) {
	raw := "SELECT bom.id, CASE WHEN EXISTS (SELECT 1 FROM tbl_x) THEN '启用' ELSE '停用' END FROM bom LIMIT 5000"
	got, err := dqlPreviewSQL(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "SELECT 1") {
		t.Fatalf("inner select changed: %s", got)
	}
	if strings.Contains(got, "5000") {
		t.Fatalf("tail limit kept: %s", got)
	}
	if !strings.HasSuffix(strings.TrimSpace(got), "limit 1") {
		t.Fatalf("want tail limit 1: %s", got)
	}
}

func TestDQLPreviewSQLDropsOffset(t *testing.T) {
	cases := []string{
		"SELECT * FROM tbl_order_master_1 LIMIT 500000 OFFSET 100000",
		"SELECT * FROM tbl_order_master_1 LIMIT 100000, 500000",
		"SELECT id, CASE WHEN EXISTS (SELECT 1 FROM t2) THEN 1 END FROM t LIMIT 500000 OFFSET 10",
	}
	for _, raw := range cases {
		got, err := dqlPreviewSQL(raw)
		if err != nil {
			t.Fatal(err)
		}
		lower := strings.ToLower(got)
		if strings.Contains(lower, "offset") || strings.Contains(got, "500000") || strings.Contains(got, "100000") {
			t.Fatalf("offset kept: %s", got)
		}
		if !strings.HasSuffix(strings.TrimSpace(got), "limit 1") {
			t.Fatalf("want limit 1: %s", got)
		}
		if strings.Contains(raw, "SELECT 1") && !strings.Contains(got, "SELECT 1") {
			t.Fatalf("inner select changed: %s", got)
		}
	}
}

func TestParsePreviewCSVOneRow(t *testing.T) {
	res := &dbprobe.QueryResult{
		Columns: []string{"id", "name"},
		Rows:    [][]any{{int64(1), "a"}, {int64(2), "b"}},
	}
	body, _, _ := dqlexport.Encode(res, "csv", "t", "postgres")
	cols, rows, err := parsePreviewCSV(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(cols) != 2 || cols[0] != "id" || cols[1] != "name" {
		t.Fatalf("cols: %#v", cols)
	}
	if len(rows) != 1 || rows[0][0] != "1" || rows[0][1] != "a" {
		t.Fatalf("rows: %#v", rows)
	}
}

func TestDQLPhaseDenyMessageOver500(t *testing.T) {
	h := &TicketHandler{}
	it := &store.Issue{
		IssueType:    store.IssueTypeDQL,
		Status:       store.StatusPending,
		AssignedTo:   "chenjiachi",
		NeedRollback: `{"dba_assigned_to":"chenjiachi","security_assigned_to":"madanyang","dql_approval_phase":"dba","row_count":5000}`,
	}
	msg := h.dqlPhaseDenyMessage(it)
	if !strings.Contains(msg, "导出超过500行") || strings.Contains(msg, "启用脱敏") || strings.Contains(msg, "敏感数据脱敏中配置") {
		t.Fatalf("msg: %s", msg)
	}
	it.NeedRollback = `{"dba_assigned_to":"chenjiachi","security_assigned_to":"madanyang","dql_approval_phase":"security","row_count":10}`
	plain := h.dqlPhaseDenyMessage(it)
	if strings.Contains(plain, "超过500行") || strings.Contains(plain, "启用脱敏") || !strings.Contains(plain, "安全审批关") {
		t.Fatalf("plain: %s", plain)
	}
}

func TestDQLPhaseAdminCanApprove(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &TicketHandler{Store: &store.DB{}}
	it := &store.Issue{
		IssueType:    store.IssueTypeDQL,
		Status:       store.StatusPending,
		AssignedTo:   "chenjiachi",
		NeedRollback: `{"dba_assigned_to":"chenjiachi","security_assigned_to":"madanyang","dql_approval_phase":"dba","row_count":5000}`,
	}
	admin := httptest.NewRecorder()
	adminCtx, _ := gin.CreateTestContext(admin)
	adminCtx.Set(middleware.CtxUsername, "admin")
	adminCtx.Set(middleware.CtxRole, "admin")
	if !h.actorCanApproveIssue(adminCtx, it) {
		t.Fatal("平台管理员应能审批超过 500 行的 DBA 关")
	}
	other := httptest.NewRecorder()
	otherCtx, _ := gin.CreateTestContext(other)
	otherCtx.Set(middleware.CtxUsername, "nobody")
	otherCtx.Set(middleware.CtxRole, "user")
	if h.actorCanApproveIssue(otherCtx, it) {
		t.Fatal("名单外用户不应审批 DBA 关")
	}
}
