package handler

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestBoardTracking(t *testing.T) {
	a := releaseSideOf(ticketenv.CodeTest, "a", "CREATE TABLE x(id int)", "1", "alice", "", "orders", "")
	a.issue.TenantID = "a"
	b := a
	b.issue.TenantID = "b"
	b.issue.ID = "b"
	b.group = ticketenv.CodeProd
	c := a
	c.issue.ID = "c"
	c.issue.Status = store.StatusScheduled
	d := a
	d.issue.ID = "d"
	d.group = ""
	rows := []releaseSide{a, b, c, d}
	groups := newBoardIndex(rows, nil, nil).allGroups(rows)
	if len(groups) != 4 {
		t.Fatal(groups)
	}
	for _, g := range groups {
		if len(g.prods) > 0 && g.tests[0].issue.TenantID != "b" {
			t.Fatal("cross-tenant link")
		}
	}
	for _, s := range []string{"scheduled", "pending", "approved", "stopped", "failed", "canceled", "rejected", "running"} {
		r := releaseRow{Kind: "process", TestTickets: []prodTicket{{Status: s}}}
		if r.automaticStatus() == s || r.automaticStatus() == "已上线" {
			t.Fatal(s)
		}
	}
}

// Opt-in only on a disposable database: the test temporarily changes reviewer settings.
func TestBoardAudience(t *testing.T) {
	dsn := os.Getenv("AUTO_DBA_TEST_DSN")
	if dsn == "" || os.Getenv("AUTO_DBA_BOARD_FIXTURE") != "1" {
		t.Skip("requires isolated board fixture")
	}
	db, err := store.Open("postgres", dsn)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(err)
	defer db.Close()
	key := uuid.NewString()[:8]
	uid, user := uuid.NewString(), "viewer"+key
	tenant := func(code string) *store.Tenant {
		x := &store.Tenant{Name: code, Code: code, Status: store.TenantStatusActive}
		must(db.CreateTenant(x))
		return x
	}
	a, b := tenant("a"+key), tenant("b"+key)
	defer db.Exec("DELETE FROM tbl_tenants WHERE id IN (?,?)", a.ID, b.ID)
	dba, err := db.GetTenantByCode("dba")
	must(err)
	if dba == nil {
		dba = tenant("dba")
		defer db.Exec("DELETE FROM tbl_tenants WHERE id=?", dba.ID)
	}
	defer db.Exec("DELETE FROM tbl_tenant_members WHERE user_id=?", uid)
	defer func() {
		db.Exec("DELETE FROM tbl_issue_sql_versions WHERE issue_id IN (SELECT id FROM tbl_issues WHERE tenant_id IN (?,?))", a.ID, b.ID)
		for _, table := range []string{"tbl_ddl_release_events", "tbl_issues", "tbl_databases", "tbl_instances"} {
			db.Exec("DELETE FROM "+table+" WHERE tenant_id IN (?,?)", a.ID, b.ID)
		}
		db.Exec("DELETE FROM tbl_environments WHERE code IN (?,?)", "prod"+key, "test"+key)
	}()
	makeTicket := func(tid, env, who string) *store.Issue {
		e := &store.Environment{Name: env + key, Code: env + key}
		must(db.CreateEnvironment(e))
		inst := &store.Instance{Name: e.Name, DomainName: e.Name, IDC: e.Code, EnvID: e.ID, TenantID: tid, DBType: "postgres", Port: 5432}
		must(db.CreateInstance(inst))
		target := &store.Database{InstanceID: inst.ID, TenantID: tid, DBName: "orders"}
		must(db.CreateDatabase(target))
		it := &store.Issue{IssueType: store.IssueTypeDDL, TenantID: tid, InstanceID: inst.ID, DatabaseID: target.ID, DBName: "orders", Status: store.StatusExecuted, Submitter: who, SQLContent: "CREATE TABLE orders(id int)"}
		must(db.CreateIssue(it))
		return it
	}
	prod := makeTicket(a.ID, "prod", user)
	other := makeTicket(b.ID, "test", "someone")
	h := TicketHandler{Store: db}
	get := func(id, name, role, query string) releaseBoard {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Set(middleware.CtxTenantID, a.ID)
		c.Set(middleware.CtxUsername, name)
		c.Set(middleware.CtxUserID, id)
		c.Set(middleware.CtxRole, role)
		c.Request = httptest.NewRequest("GET", "/?"+query, nil)
		h.DDLReleaseCheck(c)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		var res releaseBoard
		must(json.Unmarshal(w.Body.Bytes(), &res))
		return res
	}
	r := get(uid, user, "member", "")
	if r.View != "mine" || len(r.Data) != 1 || r.Data[0].Kind != "prod" || r.Data[0].ProdTickets[0].TicketID != prod.ID || len(r.Data[0].TestTickets) != 0 {
		t.Fatal(r)
	}
	if r.CompletenessCounts["独立生产单"] != 1 || len(r.CompletenessCounts) != 1 {
		t.Fatal(r.CompletenessCounts)
	}
	if r = get(uid, "stranger", "member", "view=all"); len(r.Data) != 0 || len(r.CompletenessCounts) != 0 {
		t.Fatal(r)
	}
	checkLogical := func(id, name string, read, write int) {
		t.Helper()
		for method, want := range map[string]int{"GET": read, "POST": write} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Set(middleware.CtxTenantID, a.ID)
			c.Set(middleware.CtxUsername, name)
			c.Set(middleware.CtxUserID, id)
			c.Request = httptest.NewRequest(method, "/?tenant="+b.ID, nil)
			h.LogicalDatabases(c)
			if w.Code != want {
				t.Fatalf("logical %s: got %d want %d", method, w.Code, want)
			}
		}
	}
	checkLogical(uid, user, 403, 403)
	check := func(id, name, role string, restricted bool) {
		if id == uid {
			checkLogical(id, name, 200, 403)
		}
		r := get(id, name, role, "tenant="+b.ID)
		if !r.Global || r.View != "all" || len(r.Data) != 1 || r.Data[0].TestTicketID != other.ID || r.Data[0].Writable || r.Data[0].CanCreate || r.Data[0].Restricted != restricted || restricted && r.Data[0].SQLSnippet != "" {
			t.Fatal(r)
		}
		if r.Data[0].Completeness != "完整" || r.Data[0].Auto != "测试已完成" || r.CompletenessCounts["完整"] != 1 {
			t.Fatal("another tenant's same-name production database changed the test's completeness", r.CompletenessCounts)
		}
	}
	admin, err := db.GetUserByUsername("admin")
	must(err)
	if admin == nil {
		t.Fatal("missing admin")
	}
	check(admin.ID, "admin", "admin", false)
	_, err = db.Exec("INSERT INTO tbl_tenant_members(tenant_id,user_id,role_ids,status,created_at,updated_at) VALUES(?,?,'[]','active','','')", dba.ID, uid)
	must(err)
	check(uid, user, "member", false)
	_, err = db.Exec("DELETE FROM tbl_tenant_members WHERE user_id=?", uid)
	must(err)
	if get(uid, user, "member", "").Global {
		t.Fatal("removed membership")
	}
	old, err := db.GetGlobalArg(store.ArgIssueGlobalApproverWhitelist)
	must(err)
	defer db.SetGlobalArg(store.ArgIssueGlobalApproverWhitelist, old, "")
	must(db.SetGlobalArg(store.ArgIssueGlobalApproverWhitelist, user, ""))
	check(uid, user, "member", true)
	must(db.SetGlobalArg(store.ArgIssueGlobalApproverWhitelist, old, ""))
	if get(uid, user, "member", "").Global {
		t.Fatal("removed whitelist")
	}
	// Same registered database, but the issue was submitted under the grantee tenant.
	grant := &store.TenantGrant{FromTenantID: b.ID, ToTenantID: a.ID, ResourceType: "database", ResourceID: other.DatabaseID, Permission: "write"}
	must(db.CreateTenantGrant(grant))
	defer db.DeleteTenantGrant(grant.ID)
	access := *other
	access.ID, access.TicketNo, access.TenantID, access.Submitter, access.Status = "", "", a.ID, user, store.StatusPending
	must(db.CreateIssue(&access))
	r = get(uid, user, "member", "ticket="+access.TicketNo)
	if len(r.Data) != 1 || r.Data[0].Restricted || r.Data[0].SQLSnippet != access.SQLContent || r.Data[0].CanCreate {
		t.Fatal("granted", r)
	}
	must(db.DeleteTenantGrant(grant.ID))
	r = get(uid, user, "member", "ticket="+access.TicketNo)
	if len(r.Data) != 1 || !r.Data[0].Restricted || r.Data[0].SQLSnippet != "" || r.Data[0].Writable {
		t.Fatal("revoked", r)
	}
	_, err = db.Exec("UPDATE tbl_issues SET status='deleted' WHERE id=?", access.ID)
	must(err)
	r = get(admin.ID, "admin", "admin", "tenant="+a.ID+"&ticket="+prod.TicketNo)
	if len(r.Data) != 1 || r.Data[0].Kind != "prod" {
		t.Fatal(r)
	}
	correct := func(ticketID, kind, version string) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Set(middleware.CtxTenantID, a.ID)
		c.Set(middleware.CtxUsername, "admin")
		c.Set(middleware.CtxRole, "admin")
		c.Set(middleware.CtxUserID, admin.ID)
		payload, _ := json.Marshal(gin.H{"kind": kind, "test": ticketID, "value": "已上线", "reason": "verified", "basis": version})
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(string(payload)))
		h.EditDDLRelease(c)
		if w.Code != 200 {
			t.Fatal(w.Body)
		}
	}
	correct(prod.ID, "status_override", r.Data[0].Basis)
	r = get(uid, user, "member", "ticket="+prod.TicketNo)
	if r.Data[0].Override != "已上线" {
		t.Fatal("production override")
	}
	correct(prod.ID, "status_reset", r.Data[0].Basis)
	// A production submitter can find a group originating from someone else's test.
	test := *other
	test.ID = ""
	test.TicketNo = ""
	test.TenantID = a.ID
	test.DBName = "test_orders"
	target := &store.Database{InstanceID: test.InstanceID, TenantID: a.ID, DBName: test.DBName}
	must(db.CreateDatabase(target))
	test.DatabaseID = target.ID
	must(db.CreateIssue(&test))
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set(middleware.CtxTenantID, a.ID)
	c.Set(middleware.CtxUsername, "admin")
	c.Set(middleware.CtxRole, "admin")
	c.Set(middleware.CtxUserID, admin.ID)
	payload, _ := json.Marshal(gin.H{"kind": "reverse_link", "test": prod.ID, "prod": test.TicketNo, "reason": "verified"})
	c.Request = httptest.NewRequest("POST", "/", strings.NewReader(string(payload)))
	h.EditDDLRelease(c)
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	r = get(uid, user, "member", "")
	if len(r.Data) != 1 || r.Data[0].TestTicketID != test.ID || len(r.Data[0].ProdTickets) != 1 {
		t.Fatal(r)
	}

	// More than 1000 newer changes must not displace the older linked pair.
	_, err = db.Exec(`INSERT INTO tbl_issues(id,ticket_no,issue_type,tenant_id,instance_id,database_id,db_name,sql_content,status,submitter,created_at,updated_at)
 SELECT ?||n::text,?||n::text,?,?,?,?, 'orders','ALTER TABLE orders ADD COLUMN c'||n::text||' int','scheduled',?,'2099-01-01','2099-01-01' FROM generate_series(1,1005) n`, key, key, store.IssueTypeDDL, a.ID, prod.InstanceID, prod.DatabaseID, user)
	must(err)
	r = get(uid, user, "member", "page=51")
	if len(r.Data) != 6 || r.Total != 1006 || r.Counts["定时执行"] != 1005 {
		t.Fatalf("page: %d total %d counts %+v", len(r.Data), r.Total, r.Counts)
	}
	r = get(uid, user, "member", "ticket="+prod.TicketNo+"&creator="+user+"&env=prod"+key)
	if len(r.Data) != 1 || r.Data[0].SQLSnippet != prod.SQLContent || r.Data[0].TestTicketID != test.ID {
		t.Fatal("missing historical pair", r.Total)
	}
	r = get(uid, user, "member", "ticket="+key+"1")
	if r.Total != 1 || r.Data[0].Auto != "定时执行" || r.Data[0].CanCreate {
		t.Fatal("exact ticket status", r.Total)
	}
	r = get(uid, user, "member", "text=c999")
	if r.Total != 1 || !strings.Contains(r.Data[0].SQLSnippet, "c999") {
		t.Fatal("SQL search", r.Total)
	}
	// Two successful test tickets competing for the same production ticket.
	shared := target
	duplicate := test
	duplicate.ID, duplicate.TicketNo, duplicate.SQLContent = "", "", "CREATE TABLE receipts(id int)"
	must(db.CreateIssue(&duplicate))
	second := duplicate
	second.ID, second.TicketNo = "", ""
	must(db.CreateIssue(&second))
	candidate := *prod
	candidate.ID, candidate.TicketNo, candidate.SQLContent, candidate.DBName = "", "", duplicate.SQLContent, shared.DBName
	dest := &store.Database{InstanceID: prod.InstanceID, TenantID: a.ID, DBName: shared.DBName}
	must(db.CreateDatabase(dest))
	candidate.DatabaseID = dest.ID
	must(db.CreateIssue(&candidate))
	readDuplicate := func() releaseRow {
		got := get(admin.ID, "admin", "admin", "ticket="+duplicate.TicketNo)
		if len(got.Data) != 1 || !got.Correct || !got.Data[0].Writable {
			t.Fatalf("unexpected duplicate result: %d", len(got.Data))
		}
		return got.Data[0]
	}
	row := readDuplicate()
	if row.Auto != "待核实" || row.Completeness != "待核实" || len(row.ProdTickets) != 1 || !row.ProdTickets[0].Ambiguous || row.TestTickets[0].Status != "executed" || row.TestTickets[0].TargetID != shared.ID {
		t.Fatalf("missing execution evidence: %+v", row)
	}
	correct(duplicate.ID, "status_override", row.Basis)
	row = readDuplicate()
	if row.Override != "已上线" || row.Auto != "待核实" {
		t.Fatal("manual confirmation lost on rematch")
	}
	correct(duplicate.ID, "status_reset", row.Basis)
	if row = readDuplicate(); row.Override != "" || row.Auto != "待核实" {
		t.Fatal("restore automatic matching")
	}

}

func TestBoardLegacyConfirmation(t *testing.T) {
	r := releaseRow{TestTicketID: "t", Databases: []releaseDB{}, ProdTickets: []prodTicket{{Status: "executed"}}}
	legacy := releaseHash([]any{[]string(nil), r.Databases, r.Mapping, r.automaticStatus(), r.Intent, r.Reasons})
	r.Events = []store.DDLEvent{{Kind: "status_override", TestID: "t", Basis: legacy, Value: "已上线"}}
	r.resolveStatus(boardGroup{})
	if r.Override != "已上线" {
		t.Fatal("empty target list invalidated an earlier confirmation")
	}
}

func TestBoardCompleteness(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		row                  releaseRow
		status, completeness string
	}{
		{"test only", releaseRow{Kind: "test"}, "测试已完成", "完整"},
		{"historical test group", releaseRow{Kind: "test", Change: &store.DDLChange{Ready: true}, ReadyToPublish: true}, "测试已完成", "完整"},
		{"historical group pending", releaseRow{Kind: "test", Change: &store.DDLChange{}}, "测试中", "完整"},
		{"failed test only", releaseRow{Kind: "process", TestTickets: []prodTicket{{Status: "failed"}}}, "执行失败", "完整"},
		{"test pending", releaseRow{Kind: "process", TestTickets: []prodTicket{{Status: "pending"}}}, "待审批", "完整"},
		{"shards missing production ticket", releaseRow{Kind: "test", ProdScope: 64}, "待提交生产单", "不完整"},
		{"test intent", releaseRow{Kind: "test", Intent: "仅测试", ProdScope: 3}, "仅测试", "完整"},
		{"unresolved mapping", releaseRow{Kind: "test", Review: true}, "待核实", "待核实"},
		{"unknown environment", releaseRow{Kind: "other", Review: true, TestTickets: []prodTicket{{Status: "executed"}}}, "执行成功", "待核实"},
		{"ambiguous association", releaseRow{Kind: "test", Review: true, LinkState: "关联待确认", ProdScope: 1, ProdTickets: []prodTicket{{Status: "executed"}}}, "待核实", "待核实"},
		{"production only", releaseRow{Kind: "prod", ProdTickets: []prodTicket{{Status: "pending"}}}, "待审批", "独立生产单"},
		{"pending production", releaseRow{Kind: "test", ProdScope: 3, ProdTickets: []prodTicket{{Status: "pending"}}}, "待审批", "完整"},
		{"production failed", releaseRow{Kind: "test", ProdScope: 3, ProdTickets: []prodTicket{{Status: "failed"}}}, "执行失败", "完整"},
		{"production canceled", releaseRow{Kind: "test", ProdScope: 3, ProdTickets: []prodTicket{{Status: "canceled"}}}, "已取消", "完整"},
		{"production partial", releaseRow{Kind: "test", ProdScope: 3, ProdDone: 2, ProdTickets: []prodTicket{{Status: "executed"}}}, "部分执行", "完整"},
		{"production done", releaseRow{Kind: "test", ProdScope: 3, ProdDone: 3, ProdTickets: []prodTicket{{Status: "executed"}}}, "已上线", "完整"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.row
			r.resolveStatus(boardGroup{})
			r.resolveCompleteness()
			if r.status() != tc.status || r.Completeness != tc.completeness || r.CompletenessReason == "" {
				t.Fatalf("status=%s completeness=%s reason=%s", r.status(), r.Completeness, r.CompletenessReason)
			}
		})
	}
}

func TestBoardRenamedStatusPreservesCorrection(t *testing.T) {
	for _, scope := range []int{0, 1} {
		r := releaseRow{Kind: "test", TestTicketID: "test", ProdScope: scope, Databases: []releaseDB{}}
		if scope == 0 {
			r.Reasons = []string{"未匹配生产库，请核对库名、登记信息和生产环境分组"}
		} else {
			r.Databases = append(r.Databases, releaseDB{DBName: "orders"})
		}
		legacy := releaseHash([]any{[]string(nil), r.Databases, r.Mapping, "未关联生产单", r.Intent, r.Reasons})
		r.Events = []store.DDLEvent{{Kind: "status_override", TestID: "test", Basis: legacy, Value: "未上线"}}
		r.resolveStatus(boardGroup{})
		r.resolveCompleteness()
		if r.Override != "未上线" || r.Review || len(r.Reasons) > 0 || (r.Completeness == "完整") != (scope == 0) {
			t.Fatal(r)
		}
	}
}

func TestBoardMixedProductionResults(t *testing.T) {
	for _, pair := range [][2]string{{"failed", "executed"}, {"executed", "failed"}} {
		r := releaseRow{ProdTickets: []prodTicket{{Status: pair[0]}, {Status: pair[1]}}, ProdScope: 14, ProdDone: 10}
		r.resolveStatus(boardGroup{})
		if r.Auto != "生产已执行" || !strings.Contains(strings.Join(r.Reasons, ""), "10/14") {
			t.Fatalf("%s %v", r.Auto, r.Reasons)
		}
		r.ProdDone = 14
		if r.automaticStatus() != "已上线" {
			t.Fatal("full coverage")
		}
		r.ProdDone, r.ProdScope = 0, 0
		if r.automaticStatus() != "生产已执行" {
			t.Fatal("unknown scope")
		}
		r.ProdTickets = []prodTicket{{Status: "failed"}}
		if r.automaticStatus() != "执行失败" {
			t.Fatal("failure only")
		}
	}
}
