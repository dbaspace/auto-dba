package handler

import (
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"auto-dba/internal/ticketexec"
	"auto-dba/internal/ticketver"
	"encoding/json"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestBoardIsolationAndLegacy(t *testing.T) {
	test := releaseSideOf(ticketenv.CodeTest, "test", "ALTER TABLE t ADD COLUMN x TEXT DEFAULT 'A'", "1", "u", "a,b", "orders", "")
	test.issue.TenantID = "tenant"
	prod := test
	prod.group = ticketenv.CodeProd
	prod.issue.ID = "prod"
	prod.issue.BizServiceID = "b,a"
	for _, tc := range []struct {
		name   string
		change func(*releaseSide)
		want   int
	}{
		{"same set", func(*releaseSide) {}, 1},
		{"legacy", func(p *releaseSide) { p.issue.BizServiceID = "" }, 1},
		{"tenant", func(p *releaseSide) { p.issue.TenantID = "other" }, 0},
		{"engine", func(p *releaseSide) { p.engine = "other" }, 0},
		{"db", func(p *releaseSide) { p.issue.DBName = "other" }, 0},
		{"service", func(p *releaseSide) { p.issue.BizServiceID = "c" }, 0},
		{"literal", func(p *releaseSide) { p.issue.SQLContent = strings.ReplaceAll(p.issue.SQLContent, "'A'", "'a'") }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := prod
			tc.change(&p)
			rows := []releaseSide{test, p}
			got := newBoardIndex(rows, nil, nil).groups(rows)
			if len(got) != 1 || len(got[0].prods) != tc.want {
				t.Fatalf("unexpected match: %+v", got)
			}
		})
	}
	second := test
	second.issue.ID = "second"
	rows := []releaseSide{test, second, prod}
	gs := newBoardIndex(rows, nil, nil).groups(rows)
	if len(gs) != 2 || !gs[0].review || !gs[1].review {
		t.Fatal("duplicate SHA must be visible and ambiguous")
	}
	if len(assembleReleaseGroups(rows)) != 1 {
		t.Fatal("legacy gate behavior changed")
	}
}

func TestBoardPostgres(t *testing.T) {
	dsn := os.Getenv("AUTO_DBA_TEST_DSN")
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN")
	}
	db, err := store.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	key := uuid.NewString()[:8]
	ten := &store.Tenant{Name: key, Code: key, Status: "active"}
	must(db.CreateTenant(ten))
	defer func() {
		for _, table := range []string{"tbl_logical_databases", "tbl_ddl_release_events", "tbl_db_revisions", "tbl_issues", "tbl_databases", "tbl_instances"} {
			if table == "tbl_issues" {
				db.Exec("DELETE FROM tbl_issue_sql_versions WHERE issue_id IN (SELECT id FROM tbl_issues WHERE tenant_id=?)", ten.ID)
			}
			db.Exec("DELETE FROM "+table+" WHERE tenant_id=?", ten.ID)
		}
		db.Exec("DELETE FROM tbl_environments WHERE code IN (?,?)", "test"+key, "prod"+key)
		db.Exec("DELETE FROM tbl_tenants WHERE id=?", ten.ID)
	}()
	makeIssue := func(env, dbName string) *store.Issue {
		e := &store.Environment{Code: env + key, Name: env + key}
		must(db.CreateEnvironment(e))
		inst := &store.Instance{TenantID: ten.ID, DBType: "mysql", Name: e.Name, DomainName: e.Name, EnvID: e.ID, IDC: e.Code, Port: 3306}
		must(db.CreateInstance(inst))
		target := &store.Database{TenantID: ten.ID, DBName: dbName, InstanceID: inst.ID}
		must(db.CreateDatabase(target))
		i := &store.Issue{TenantID: ten.ID, IssueType: store.IssueTypeDDL, InstanceID: inst.ID, DBName: dbName, DatabaseID: target.ID, SQLContent: "ALTER TABLE orders ADD COLUMN id INT", Status: store.StatusExecuted, Submitter: "u"}
		i.VersionLogicalSHA = ticketver.LogicalSHA(i.IssueType, i.SQLContent, "")
		must(db.CreateIssue(i))
		return i
	}
	test, prod := makeIssue("test", "test_orders"), makeIssue("prod", "orders")
	must(db.InsertDBRevision(prod, prod.InstanceID, prod.DatabaseID, prod.DBName, prod.VersionLogicalSHA))
	h := TicketHandler{Store: db}
	value, basis := "", ""
	request := func(role, kind string, want int) releaseRow {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Set(middleware.CtxTenantID, ten.ID)
		c.Set(middleware.CtxUsername, "u")
		c.Set(middleware.CtxRole, role)
		raw, _ := json.Marshal(gin.H{"basis": basis, "test": test.ID, "prod": prod.TicketNo, "kind": kind, "value": value, "targets": []string{prod.DatabaseID}, "reason": "test"})
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(string(raw)))
		c.Request.Header.Set("Content-Type", "application/json")
		if kind == "" {
			h.DDLReleaseCheck(c)
		} else {
			h.EditDDLRelease(c)
		}
		if w.Code != want {
			t.Fatalf("%s %d %s", kind, w.Code, w.Body)
		}
		if kind != "" {
			return releaseRow{}
		}
		var res struct {
			Data []releaseRow `json:"data"`
		}
		must(json.Unmarshal(w.Body.Bytes(), &res))
		for _, r := range res.Data {
			if r.TestTicketID == test.ID {
				basis = r.Basis
				return r
			}
		}
		t.Fatalf("missing test change: %s", w.Body)
		return releaseRow{}
	}
	if r := request("admin", "", 200); r.ProdScope != 0 || len(r.ProdTickets) != 0 || r.Auto != "测试已完成" || r.Completeness != "完整" || r.LinkState != "无需关联生产" || len(r.Reasons) != 0 {
		t.Fatal(r)
	}
	// Reuse the cached audience and change only the inventory or mapping.
	sameName := &store.Database{InstanceID: prod.InstanceID, DBName: test.DBName, TenantID: ten.ID}
	must(db.CreateDatabase(sameName))
	if r := request("admin", "", 200); r.ProdScope != 1 || r.Auto != "待提交生产单" || r.Completeness != "不完整" {
		t.Fatal(r)
	}
	l := store.LogicalDatabase{Tenant: ten.ID, Engine: "mysql", Name: "orders", Members: []string{test.DatabaseID}}
	must(db.SaveLogicalDatabase(l, "save", "u", false))
	if r := request("admin", "", 200); r.ProdScope != 0 || r.Completeness != "待核实" || r.Auto != "待核实" {
		t.Fatal(r)
	}
	logical, err := db.LogicalDatabases(ten.ID)
	must(err)
	l = logical[0]
	l.Members = append(l.Members, prod.DatabaseID)
	must(db.SaveLogicalDatabase(l, "save", "u", false))
	if r := request("admin", "", 200); r.ProdScope != 1 || r.ProdDone != 1 || r.Completeness != "完整" || len(r.ProdTickets) != 1 {
		t.Fatal(r)
	}
	l.Revision++
	must(db.SaveLogicalDatabase(l, "delete", "u", false))
	_, err = db.Exec("DELETE FROM tbl_databases WHERE tenant_id=? AND id=?", ten.ID, sameName.ID)
	must(err)
	if r := request("admin", "", 200); r.Auto != "测试已完成" || r.Completeness != "完整" {
		t.Fatal(r)
	}
	// Reproduce the reported case with no registered production target.
	_, err = db.Exec("UPDATE tbl_issues SET db_name=?,current_version_no=1 WHERE id=?", test.DBName, prod.ID)
	must(err)
	if r := request("admin", "", 200); r.Auto != "生产已执行" || r.ProdScope != 0 || len(r.ProdTickets) != 1 {
		t.Fatal(r)
	}
	value = "已上线"
	request("admin", "status_override", 200)
	if r := request("admin", "", 200); r.Override != "已上线" || r.ProdScope != 0 || r.ProdDone != 0 {
		t.Fatal(r)
	}
	request("admin", "status_reset", 200)
	if r := request("admin", "", 200); r.Override != "" || r.Auto != "生产已执行" {
		t.Fatal(r)
	}
	_, err = db.Exec("UPDATE tbl_issues SET db_name=?,current_version_no=? WHERE id=?", prod.DBName, prod.CurrentVersionNo, prod.ID)
	must(err)
	request("member", "map", 403)
	if menu, err := db.GetMenu("m-act-ddl-release-correct"); err != nil || menu == nil || menu.URN != store.URNReleaseCorrect {
		t.Fatal(menu, err)
	}
	request("admin", "map", 200)
	if r := request("admin", "", 200); r.ProdDone != 1 || len(r.ProdTickets) != 1 {
		t.Fatal(r)
	}
	request("admin", "unlink", 200)
	if r := request("admin", "", 200); r.ProdDone != 0 || len(r.ProdTickets) != 0 {
		t.Fatal(r)
	}
	request("admin", "link", 200)
	if r := request("admin", "", 200); r.ProdDone != 1 || r.Method != "明确关联" || len(r.Events) != 5 {
		t.Fatal(r)
	}

	must(h.persistExec(prod, &ticketexec.Result{Success: true}))
	if r := request("admin", "", 200); r.Snapshot == nil || r.Snapshot.Done != 1 || r.Snapshot.Value != "已上线" {
		t.Fatal(r)
	}
	value = "无效状态"
	request("admin", "status_override", 400)
	value = "未上线"
	request("member", "status_override", 403)
	request("admin", "status_override", 200)
	request("admin", "status_override", 409)
	if r := request("admin", "", 200); r.Override != "未上线" || r.Auto != "已上线" || r.CanCreate || r.ProdDone != 1 || r.Events[len(r.Events)-1].Previous != "已上线" {
		t.Fatal(r)
	}
	request("admin", "status_reset", 200)
	if r := request("admin", "", 200); r.Override != "" || r.Auto != "已上线" {
		t.Fatal(r)
	}
	basis = "stale"
	request("admin", "status_override", 409)
	value = "v2.1"
	request("admin", "version", 200)
	value = "暂缓"
	request("admin", "intent", 200)
	if r := request("admin", "", 200); r.Intent != "暂缓" || r.Version != "v2.1" {
		t.Fatal(r)
	}
	value = ""
	request("admin", "intent", 200)
	// 第二个生产分库尚未执行，前一个库不能再次补单。
	target := &store.Database{TenantID: ten.ID, DBName: "orders2", InstanceID: prod.InstanceID}
	must(db.CreateDatabase(target))
	must(db.SaveDDLEvent(store.DDLEvent{Kind: "map", TenantID: ten.ID, TestID: test.ID, Targets: []string{prod.DatabaseID, target.ID}}))
	next := &store.Issue{TenantID: ten.ID, IssueType: store.IssueTypeDDL, InstanceID: prod.InstanceID, DBName: target.DBName, DatabaseID: target.ID, SQLContent: test.SQLContent, Status: store.StatusPending, Submitter: "u", NeedRollback: "{}", ReleaseSource: test.ID}
	check := func(want bool) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/", nil)
		c.Set(middleware.CtxTenantID, ten.ID)
		c.Set(middleware.CtxUsername, "u")
		c.Set(middleware.CtxRole, "member")
		if got := h.validateReleaseSource(c, next, test.ID, false); got != want {
			t.Fatalf("validation %v want %v: %s", got, want, w.Body)
		}
	}
	next.DBName = prod.DBName
	check(false)
	next.DBName = target.DBName
	next.SQLContent += ";"
	check(false)
	next.SQLContent = test.SQLContent
	check(true)
	must(db.CreateIssue(next))
	duplicate := *next
	duplicate.ID = ""
	duplicate.TicketNo = ""
	if err := db.CreateIssue(&duplicate); err != store.ErrDuplicateRelease {
		t.Fatalf("duplicate: %v", err)
	}
	if issue, err := db.GetIssue(duplicate.ID); err != nil || issue != nil {
		t.Fatal("duplicate transaction did not roll back")
	}
	check(false)
	if r := request("admin", "", 200); r.ProdDone != 1 || r.ProdScope != 2 || len(r.ProdTickets) != 2 || r.Intent != "" {
		t.Fatal(r)
	}

	// A shared instance can belong to another tenant. Only the registered database owner is visible.
	_, err = db.Exec("UPDATE tbl_instances SET tenant_id=? WHERE id=?", ten.ID+"-shared", prod.InstanceID)
	must(err)
	defer db.Exec("UPDATE tbl_instances SET tenant_id=? WHERE id=?", ten.ID, prod.InstanceID)
	if r := request("admin", "", 200); r.ProdScope != 2 || r.ProdDone != 1 || r.Databases[0].Env != "prod"+key {
		t.Fatal(r)
	}
	value = "已上线"
	request("admin", "status_override", 200)
	if r := request("admin", "", 200); r.Override != "已上线" || r.ProdDone != 1 {
		t.Fatal(r)
	}
	_, err = db.Exec("UPDATE tbl_issues SET status='failed' WHERE id=?", next.ID)
	must(err)
	if r := request("admin", "", 200); r.Override != "" || !r.Review || r.Auto != "待核实" {
		t.Fatal(r)
	}
}

func TestReleaseDashboardUnknownScope(t *testing.T) {
	r := releaseRow{ProdTickets: []prodTicket{{Status: "executed"}}}
	if r.automaticStatus() != "生产已执行" {
		t.Fatal(r)
	}
	r.Review = true
	if r.automaticStatus() != "待核实" {
		t.Fatal(r)
	}
	s := releaseSide{engine: "postgres", issue: store.ReleaseDDL{TenantID: "a", DBName: " db_scheduler "}}
	db := releaseTarget{ID: "1", Engine: s.engine, Tenant: "a", DB: "DB_scheduler", Instance: "p"}
	other := db
	other.Tenant = "b"
	other.Instance = "other"
	b := newBoardIndex(nil, []releaseTarget{db, other, db}, nil)
	if scope, problem := b.scope(s, nil); len(scope) != 1 || problem != "" {
		t.Fatal(scope, problem)
	}
	db.DB = "db_scheduler"
	b.targets = append(b.targets, db)
	if scope, problem := b.scope(s, nil); len(scope) != 0 || problem == "" {
		t.Fatal(scope, problem)
	}
}

func TestReleaseDashboardShardsAndExpansion(t *testing.T) {
	test := releaseSideOf(ticketenv.CodeTest, "test", "ALTER TABLE orders ADD COLUMN x int", "1", "u", "", "db_order_000", "")
	test.issue.TenantID = "a"
	test.issue.NeedRollback = `{"shard_db":true,"shard_db_prefix":"db_order_"}`
	p := test
	p.group = ticketenv.CodeProd
	p.issue.ID = "p"
	p.issue.DBName = "db_order_001"
	p.issue.InstanceID = "inst1"
	q := p
	q.issue.ID = "q"
	q.issue.InstanceID = "inst2"
	rows := []releaseSide{test, p, q}
	first := releaseTarget{Tenant: "a", Engine: test.engine, Instance: "inst1", DB: "db_order_000", ID: "1"}
	second := first
	second.Instance = "inst2"
	second.ID = "2"
	second.DB = "DB_ORDER_003"
	b := newBoardIndex(rows, []releaseTarget{first, second}, nil)
	groups := b.groups(rows)
	if len(groups) != 1 || len(groups[0].prods) != 2 || groups[0].review {
		t.Fatal(groups)
	}
	if scope, problem := b.scope(test, groups[0].prods); problem != "" || len(scope) != 2 {
		t.Fatal(scope, problem)
	}
	test.issue.NeedRollback = `{"shard_db":true}`
	if scope, problem := b.scope(test, nil); problem == "" || len(scope) > 0 {
		t.Fatal(scope, problem)
	}
	r := releaseRow{TestTicketID: "test", ProdScope: 1, ProdDone: 1, ProdTickets: []prodTicket{{Status: "executed"}}, Databases: []releaseDB{{InstanceID: "inst1", DBName: "db_order_000", Landed: true}}}
	r.resolveStatus(groups[0])
	e := store.DDLEvent{TestID: "test", Kind: "scope_snapshot", Done: 1, Value: r.Auto}
	r.annotateEvent(&e)
	e.Basis = r.snapshotKey
	r.Events = []store.DDLEvent{e}
	r.ProdScope = 2
	r.Databases = append(r.Databases, releaseDB{InstanceID: "inst2", DBName: "db_order_003"})
	r.resolveStatus(groups[0])
	if r.Auto != "已上线" || r.ProdDone != 1 || len(r.NewTargets) != 1 {
		t.Fatal(r)
	}
	r.Databases[0].Landed = false
	r.ProdDone = 0
	r.resolveStatus(groups[0])
	if r.Auto == "已上线" {
		t.Fatal("lost evidence must not count")
	}
}
