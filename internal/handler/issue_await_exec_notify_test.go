package handler

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"auto-dba/internal/notify"
	"auto-dba/internal/store"
)

func TestAwaitExecNotifyReasonMatchesPackage(t *testing.T) {
	it := &store.Issue{IssueType: store.IssueTypeDDL}
	if notify.AwaitExecNotifyReason(it) != "审批已通过，等待执行" {
		t.Fatal(notify.AwaitExecNotifyReason(it))
	}
}

func TestNotifyStaleAwaitExecIssuesNilHandler(t *testing.T) {
	var h *TicketHandler
	n, err := h.notifyStaleAwaitExecIssues(t.Context(), time.Now())
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	h = &TicketHandler{}
	n, err = h.notifyStaleAwaitExecIssues(t.Context(), time.Now())
	if err != nil || n != 0 {
		t.Fatalf("empty n=%d err=%v", n, err)
	}
}

func TestCDCTasksAlreadyStarted(t *testing.T) {
	if cdcTasksAlreadyStarted(nil) {
		t.Fatal("empty")
	}
	pending := []store.CDCTask{{Status: store.StatusPending}, {Status: store.StatusRejected}, {Status: store.StatusCanceled}}
	if cdcTasksAlreadyStarted(pending) {
		t.Fatal("not started should still notify")
	}
	if !cdcTasksAlreadyStarted([]store.CDCTask{{Status: store.StatusPending}, {Status: store.StatusRunning}}) {
		t.Fatal("running should skip notify")
	}
	if !cdcTasksAlreadyStarted([]store.CDCTask{{Status: store.StatusInit}}) {
		t.Fatal("init")
	}
	if !cdcTasksAlreadyStarted([]store.CDCTask{{Status: "  " + store.StatusFailed}}) {
		t.Fatal("failed")
	}
}

func TestCDCAwaitExecAlreadyStarted(t *testing.T) {
	dsn := testingDSN(t)
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN or config dsn")
	}
	db, err := store.OpenWithoutMigrate("postgres", dsn)
	if err != nil {
		t.Skip(err.Error())
	}
	t.Cleanup(func() { db.Close() })

	suf := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	tid := "tenant-await-" + suf
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := db.Exec(`INSERT INTO tbl_tenants(id, code, name, status, created_at, updated_at) VALUES(?,?,?,?,?,?)`,
		tid, "await"+suf, "await"+suf, store.TenantStatusActive, now, now); err != nil {
		t.Fatal(err)
	}
	mkIssue := func(name string) *store.Issue {
		it := &store.Issue{
			IssueType: store.IssueTypeCDC, Type: store.IssueTypeCDC, Status: store.StatusApproved,
			DBName: "db_" + name, SQLContent: "cdc_sync add_table " + name,
			Submitter: "wangxiaotai", AssignedTo: "admin", TenantID: tid,
		}
		if err := db.CreateIssue(it); err != nil {
			t.Fatal(err)
		}
		return it
	}
	runningIssue := mkIssue("running")
	pendingIssue := mkIssue("pending")
	emptyIssue := mkIssue("empty")
	runningTask := &store.CDCTask{
		TenantID: tid, Name: "run-" + suf, TaskType: "add_table", Status: store.StatusRunning,
		IssueID: runningIssue.ID, SourceDB: "db_running",
	}
	pendingTask := &store.CDCTask{
		TenantID: tid, Name: "pend-" + suf, TaskType: "add_table", Status: store.StatusPending,
		IssueID: pendingIssue.ID, SourceDB: "db_pending",
	}
	if err := db.CreateCDC(runningTask); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateCDC(pendingTask); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM tbl_cdc_tasks WHERE id IN (?,?)`, runningTask.ID, pendingTask.ID)
		_, _ = db.Exec(`DELETE FROM tbl_issues WHERE id IN (?,?,?)`, runningIssue.ID, pendingIssue.ID, emptyIssue.ID)
		_, _ = db.Exec(`DELETE FROM tbl_tenants WHERE id=?`, tid)
	})

	h := &TicketHandler{Store: db}
	if !h.cdcAwaitExecAlreadyStarted(runningIssue) {
		t.Fatal("running task should not send await-exec mail")
	}
	if h.cdcAwaitExecAlreadyStarted(pendingIssue) {
		t.Fatal("pending task should still send await-exec mail")
	}
	if h.cdcAwaitExecAlreadyStarted(emptyIssue) {
		t.Fatal("issue without tasks should still send")
	}
	ddl := *pendingIssue
	ddl.IssueType = store.IssueTypeDDL
	if h.cdcAwaitExecAlreadyStarted(&ddl) {
		t.Fatal("non-cdc")
	}
}
