package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
)

func TestApproverTemplateAcceptance(t *testing.T) {
	dsn := testingDSN(t)
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN or config dsn")
	}
	db, err := store.Open("postgres", dsn)
	if err != nil {
		if strings.Contains(err.Error(), "must be owner") {
			t.Skip(err.Error())
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	suf := strings.ReplaceAll(time.Now().Format("150405.000"), ".", "") + uuid.NewString()[:6]
	now := time.Now().UTC().Format(time.RFC3339)
	tid := "tenant-aft-" + suf
	if _, err := db.Exec(`INSERT INTO tbl_tenants(id, code, name, status, created_at, updated_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT (id) DO NOTHING`, tid, "af"+suf[:10], "aft-"+suf, store.TenantStatusActive, now, now); err != nil {
		t.Fatal(err)
	}
	role := mustTestRole(t, db)
	owner := &store.User{Username: "aft-owner-" + suf, DisplayName: "owner", Role: "developer", RoleID: role.ID}
	outsider := &store.User{Username: "aft-out-" + suf, DisplayName: "out", Role: "developer", RoleID: role.ID}
	fallback := &store.User{Username: "aft-def-" + suf, DisplayName: "def", Role: "developer", RoleID: role.ID}
	for _, u := range []*store.User{owner, outsider, fallback} {
		if err := db.CreateUser(u, "x"); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []*store.User{owner, fallback} {
		if err := db.UpsertTenantMember(&store.TenantMember{
			TenantID: tid, UserID: u.ID, RoleIDs: []string{role.ID}, Status: store.MemberStatusActive,
		}); err != nil {
			t.Fatal(err)
		}
	}
	inst := &store.Instance{TenantID: tid, Name: "aft-i-" + suf, DomainName: "aft-" + suf + ".local", Port: 5432, DBType: "postgres", Host: "127.0.0.1", IDC: "default"}
	otherInst := &store.Instance{TenantID: tid, Name: "aft-j-" + suf, DomainName: "aftj-" + suf + ".local", Port: 5432, DBType: "postgres", Host: "127.0.0.1", IDC: "default"}
	if err := db.CreateInstance(inst); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateInstance(otherInst); err != nil {
		t.Fatal(err)
	}
	emptyDB := &store.Database{TenantID: tid, InstanceID: inst.ID, DBName: "empty_" + suf[:8], Visibility: "global"}
	ownedDB := &store.Database{TenantID: tid, InstanceID: inst.ID, DBName: "owned_" + suf[:8], Visibility: "global", Approvers: []string{owner.Username}}
	otherDB := &store.Database{TenantID: tid, InstanceID: inst.ID, DBName: "other_" + suf[:8], Visibility: "global", Approvers: []string{owner.Username}}
	borrowed := &store.Database{TenantID: tid, InstanceID: otherInst.ID, DBName: "logic_" + suf[:8], Visibility: "global", Approvers: []string{owner.Username}}
	for _, rec := range []*store.Database{emptyDB, ownedDB, otherDB, borrowed} {
		if err := db.CreateDatabase(rec); err != nil {
			t.Fatal(err)
		}
	}
	onlyLevel1, err := db.CreateApproverTemplate(tid, "only-"+suf, "", "", nil, "", false)
	if err != nil {
		t.Fatal(err)
	}
	withCustom, err := db.CreateApproverTemplate(tid, "custom-"+suf, "", "", []store.ApproverStage{{Title: "产品经理", Approvers: []string{outsider.Username}}}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	otherTpl, err := db.CreateApproverTemplate(tid, "other-"+suf, "", "", nil, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetDatabaseApproverTemplate(emptyDB.ID, withCustom.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDatabaseApproverTemplate(ownedDB.ID, withCustom.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDatabaseApproverTemplate(otherDB.ID, otherTpl.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDatabaseApproverTemplate(borrowed.ID, withCustom.ID); err != nil {
		t.Fatal(err)
	}
	prevDefault, _ := db.GetGlobalArg("sync_default_approver")
	if err := db.SetGlobalArg("sync_default_approver", fallback.Username, "test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.SetGlobalArg("sync_default_approver", prevDefault, "test")
		_, _ = db.Exec(`DELETE FROM tbl_issues WHERE instance_id IN (?,?)`, inst.ID, otherInst.ID)
		_, _ = db.Exec(`DELETE FROM tbl_databases WHERE id IN (?,?,?,?)`, emptyDB.ID, ownedDB.ID, otherDB.ID, borrowed.ID)
		_, _ = db.Exec(`DELETE FROM tbl_instances WHERE id IN (?,?)`, inst.ID, otherInst.ID)
		_, _ = db.Exec(`DELETE FROM tbl_approver_templates WHERE id IN (?,?,?)`, onlyLevel1.ID, withCustom.ID, otherTpl.ID)
		_, _ = db.Exec(`DELETE FROM tbl_tenant_members WHERE user_id IN (?,?)`, owner.ID, fallback.ID)
		_, _ = db.Exec(`DELETE FROM tbl_user_roles WHERE user_id IN (?,?,?)`, owner.ID, outsider.ID, fallback.ID)
		_, _ = db.Exec(`DELETE FROM tbl_users WHERE id IN (?,?,?)`, owner.ID, outsider.ID, fallback.ID)
		_, _ = db.Exec(`DELETE FROM tbl_tenants WHERE id=?`, tid)
	})

	h := &TicketHandler{Store: db}
	gin.SetMode(gin.TestMode)

	t.Run("no template falls back to default approver", func(t *testing.T) {
		body := getApprovers(t, h, tid, owner, inst.ID, otherDB.DBName, "")
		if body["template_id"] != nil && body["template_id"] != "" {
			t.Fatalf("empty issue_type must stay flat: %#v", body["template_id"])
		}
		plain := &store.Database{TenantID: tid, InstanceID: inst.ID, DBName: "plain_" + suf[:8], Visibility: "global"}
		if err := db.CreateDatabase(plain); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM tbl_databases WHERE id=?`, plain.ID) })
		body = getApprovers(t, h, tid, owner, inst.ID, plain.DBName, store.IssueTypeDDL)
		if _, ok := body["template_id"]; ok && strings.TrimSpace(flowText(body["template_id"])) != "" {
			t.Fatalf("unbound target returned a template: %#v", body["template_id"])
		}
		names := namesOf(body["data"])
		if !hasName(names, fallback.Username) {
			t.Fatalf("sync_default_approver missing: %#v", names)
		}
	})

	t.Run("empty level1 rejects and does not assign stage 2", func(t *testing.T) {
		flow, msg := h.buildSubmitApprovalFlow(store.IssueTypeDDL,
			[]approverTarget{{InstanceID: inst.ID, DBName: emptyDB.DBName}},
			[]string{outsider.Username, outsider.Username},
			nil,
		)
		if flow != nil || !strings.Contains(msg, "请先在已登记库配置库审核人") {
			t.Fatalf("flow=%v msg=%s", flow, msg)
		}
		if strings.Contains(msg, outsider.Username) {
			t.Fatalf("empty level1 fell through to stage 2: %s", msg)
		}
	})

	t.Run("single stage approves once", func(t *testing.T) {
		if err := db.SetDatabaseApproverTemplate(ownedDB.ID, onlyLevel1.ID); err != nil {
			t.Fatal(err)
		}
		flow, msg := h.buildSubmitApprovalFlow(store.IssueTypeDDL, []approverTarget{{InstanceID: inst.ID, DBName: ownedDB.DBName}}, []string{owner.Username}, nil)
		if msg != "" || flow == nil || len(flow.Stages) != 1 {
			t.Fatalf("flow=%+v msg=%s", flow, msg)
		}
		advanced, _, _, _, err := advanceApprovalFlow(flow, owner.Username)
		if err != nil || advanced {
			t.Fatalf("advanced=%v err=%v", advanced, err)
		}
		if err := db.SetDatabaseApproverTemplate(ownedDB.ID, withCustom.ID); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("advance reject and privileged one stage", func(t *testing.T) {
		flow, msg := h.buildSubmitApprovalFlow(store.IssueTypeDDL, []approverTarget{{InstanceID: inst.ID, DBName: ownedDB.DBName}}, []string{owner.Username, outsider.Username}, nil)
		if msg != "" || flow == nil || len(flow.Stages) != 2 {
			t.Fatalf("flow=%+v msg=%s", flow, msg)
		}
		raw, err := store.EncodeApprovalFlow(flow)
		if err != nil {
			t.Fatal(err)
		}
		dqlExtra := `{"dba_assigned_to":"dba-should-not-run","security_assigned_to":"sec-should-not-run","dql_approval_phase":"assignee"}`
		first := &store.Issue{
			IssueType: store.IssueTypeDQL, InstanceID: inst.ID, DBName: ownedDB.DBName, SQLContent: "select 1",
			Status: store.StatusPending, Submitter: "submitter-" + suf, AssignedTo: owner.Username,
			TenantID: tid, ApprovalFlow: raw, NeedRollback: dqlExtra,
		}
		if err := db.CreateIssue(first); err != nil {
			t.Fatal(err)
		}
		code, _ := callApprove(t, h, first.ID, owner.Username, "developer", tid)
		if code != http.StatusOK {
			t.Fatalf("first approve code=%d", code)
		}
		got, err := db.GetIssue(first.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != store.StatusPending || !strings.EqualFold(got.AssignedTo, outsider.Username) {
			t.Fatalf("after first approve status=%s assigned=%s", got.Status, got.AssignedTo)
		}
		if strings.Contains(got.NeedRollback, "dql_approval_phase\":\"dba") {
			t.Fatalf("template dql entered DBA phase: %s", got.NeedRollback)
		}
		if !strings.Contains(got.AssigneeTransferHistory, "库审批已通过") {
			t.Fatalf("history=%s", got.AssigneeTransferHistory)
		}

		code, _ = callApprove(t, h, first.ID, outsider.Username, "developer", "other-tenant")
		if code != http.StatusOK {
			t.Fatalf("outside assignee approve code=%d", code)
		}
		got, _ = db.GetIssue(first.ID)
		if got.Status != store.StatusApproved {
			t.Fatalf("last approve status=%s", got.Status)
		}

		adminIssue := &store.Issue{
			IssueType: store.IssueTypeDQL, InstanceID: inst.ID, DBName: ownedDB.DBName, SQLContent: "select 2",
			Status: store.StatusPending, Submitter: "submitter-" + suf, AssignedTo: owner.Username,
			TenantID: tid, ApprovalFlow: raw,
		}
		if err := db.CreateIssue(adminIssue); err != nil {
			t.Fatal(err)
		}
		code, _ = callApprove(t, h, adminIssue.ID, "aft-admin-"+suf, "admin", tid)
		if code != http.StatusOK {
			t.Fatalf("admin approve code=%d", code)
		}
		got, _ = db.GetIssue(adminIssue.ID)
		if got.Status != store.StatusPending || !strings.EqualFold(got.AssignedTo, outsider.Username) {
			t.Fatalf("admin should advance one stage, status=%s assigned=%s", got.Status, got.AssignedTo)
		}

		rejectIssue := &store.Issue{
			IssueType: store.IssueTypeDQL, InstanceID: inst.ID, DBName: ownedDB.DBName, SQLContent: "select 3",
			Status: store.StatusPending, Submitter: "submitter-" + suf, AssignedTo: owner.Username,
			TenantID: tid, ApprovalFlow: raw,
		}
		if err := db.CreateIssue(rejectIssue); err != nil {
			t.Fatal(err)
		}
		code = callReject(t, h, rejectIssue.ID, owner.Username, tid)
		if code != http.StatusOK {
			t.Fatalf("reject code=%d", code)
		}
		got, _ = db.GetIssue(rejectIssue.ID)
		parsed := store.ParseApprovalFlow(got.ApprovalFlow)
		if got.Status != store.StatusRejected || parsed == nil || parsed.Current != 0 || parsed.RejectedTitle != "库审批" || parsed.RejectedBy != owner.Username {
			t.Fatalf("reject status=%s flow=%+v", got.Status, parsed)
		}
		if !strings.Contains(got.AssigneeTransferHistory, "驳回 库审批") {
			t.Fatalf("reject history=%s", got.AssigneeTransferHistory)
		}
	})

	t.Run("snapshot ignores later template edits and mixed targets fail", func(t *testing.T) {
		flow, msg := h.buildSubmitApprovalFlow(store.IssueTypeDDL, []approverTarget{{InstanceID: inst.ID, DBName: ownedDB.DBName}}, []string{owner.Username, outsider.Username}, nil)
		if msg != "" || flow == nil {
			t.Fatal(msg)
		}
		raw, err := store.EncodeApprovalFlow(flow)
		if err != nil {
			t.Fatal(err)
		}
		issue := &store.Issue{
			IssueType: store.IssueTypeFlashback, InstanceID: inst.ID, DBName: ownedDB.DBName, SQLContent: "flashback",
			Status: store.StatusPending, Submitter: owner.Username, AssignedTo: flow.Stages[0].Assignee,
			TenantID: tid, ApprovalFlow: raw,
		}
		if err := db.CreateIssue(issue); err != nil {
			t.Fatal(err)
		}
		if _, err := db.UpdateApproverTemplate(withCustom.ID, tid, "renamed-"+suf, "", "", []store.ApproverStage{{Title: "CTO", Approvers: []string{outsider.Username}}}); err != nil {
			t.Fatal(err)
		}
		if err := db.DeleteApproverTemplate(withCustom.ID, tid); err != nil {
			t.Fatal(err)
		}
		got, err := db.GetIssue(issue.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.ApprovalFlow != raw || got.AssignedTo != owner.Username {
			t.Fatalf("inflight ticket changed assigned=%s flow=%s", got.AssignedTo, got.ApprovalFlow)
		}
		reloaded, _ := db.GetDatabase(ownedDB.ID)
		if reloaded == nil || strings.TrimSpace(reloaded.ApproverTemplateID) != "" {
			t.Fatalf("delete should clear binding, id=%v", reloaded)
		}
		if len(reloaded.Approvers) == 0 || !strings.EqualFold(reloaded.Approvers[0], owner.Username) {
			t.Fatalf("delete cleared approvers: %#v", reloaded.Approvers)
		}

		_, msg = h.buildSubmitApprovalFlow(store.IssueTypeDDL, []approverTarget{
			{InstanceID: inst.ID, DBName: otherDB.DBName},
			{InstanceID: otherInst.ID, DBName: borrowed.DBName},
		}, []string{owner.Username}, nil)
		if msg != "所选目标的审核人模版不一致，请分开提交" {
			t.Fatalf("mismatch msg=%s", msg)
		}
	})

	t.Run("redis migration createdb and other instance ignore template", func(t *testing.T) {
		for _, issueType := range []string{store.IssueTypeRedis, store.IssueTypeMigration, store.IssueTypeCreateDB} {
			body := getApprovers(t, h, tid, owner, inst.ID, ownedDB.DBName, issueType)
			if id := strings.TrimSpace(flowText(body["template_id"])); id != "" {
				t.Fatalf("%s returned template %s", issueType, id)
			}
		}
		body := getApprovers(t, h, tid, owner, inst.ID, borrowed.DBName, store.IssueTypeDDL)
		if id := strings.TrimSpace(flowText(body["template_id"])); id != "" {
			t.Fatalf("instance without this database borrowed template %s", id)
		}
	})

	t.Run("plain dql still advances to dba", func(t *testing.T) {
		it := &store.Issue{
			IssueType: store.IssueTypeDQL, Status: store.StatusPending, AssignedTo: owner.Username,
			NeedRollback: `{"dba_assigned_to":"dba1","security_assigned_to":"sec1","dql_approval_phase":"assignee","export_assigned_to":"` + owner.Username + `"}`,
		}
		advanced, err := advanceDQLApproval(it, owner.Username)
		if err != nil || !advanced || it.AssignedTo != "dba1" {
			t.Fatalf("advanced=%v assigned=%s err=%v", advanced, it.AssignedTo, err)
		}
	})
}

func getApprovers(t *testing.T, h *TicketHandler, tenantID string, user *store.User, instanceID, dbName, issueType string) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	q := "/tickets/target-approvers?instance_id=" + instanceID + "&db_name=" + dbName
	if issueType != "" {
		q += "&issue_type=" + issueType
	}
	c.Request = httptest.NewRequest(http.MethodGet, q, nil)
	c.Set(middleware.CtxTenantID, tenantID)
	c.Set(middleware.CtxUsername, user.Username)
	c.Set(middleware.CtxUserID, user.ID)
	h.GetTargetApprovers(c)
	if w.Code != http.StatusOK {
		t.Fatalf("approvers %s code=%d body=%s", issueType, w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func callApprove(t *testing.T, h *TicketHandler, id, username, role, tenant string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/tickets/"+id+"/approve", nil)
	c.Params = gin.Params{{Key: "id", Value: id}}
	c.Set(middleware.CtxUsername, username)
	c.Set(middleware.CtxRole, role)
	c.Set(middleware.CtxTenantID, tenant)
	c.Set(middleware.CtxUserID, "user-"+username)
	h.Approve(c)
	return w.Code, w.Body.String()
}

func callReject(t *testing.T, h *TicketHandler, id, username, tenant string) int {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/tickets/"+id+"/reject", strings.NewReader(`{"reason":"no"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "id", Value: id}}
	c.Set(middleware.CtxUsername, username)
	c.Set(middleware.CtxRole, "developer")
	c.Set(middleware.CtxTenantID, tenant)
	c.Set(middleware.CtxUserID, "user-"+username)
	h.Reject(c)
	if w.Code != http.StatusOK {
		t.Log(w.Body.String())
	}
	return w.Code
}

func namesOf(raw any) []string {
	list, _ := raw.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		row, _ := item.(map[string]any)
		out = append(out, flowText(row["name"]))
	}
	return out
}

func hasName(names []string, want string) bool {
	for _, name := range names {
		if strings.EqualFold(name, want) {
			return true
		}
	}
	return false
}

func flowText(v any) string {
	s, _ := v.(string)
	return s
}
