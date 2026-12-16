package handler

import (
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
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
		for _, table := range []string{"tbl_ddl_release_events", "tbl_db_revisions", "tbl_issues", "tbl_databases", "tbl_instances"} {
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
	value := ""
	request := func(role, kind string, want int) releaseRow {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Set(middleware.CtxTenantID, ten.ID)
		c.Set(middleware.CtxUsername, "u")
		c.Set(middleware.CtxRole, role)
		raw, _ := json.Marshal(gin.H{"test": test.ID, "prod": prod.TicketNo, "kind": kind, "value": value, "targets": []string{prod.DatabaseID}, "reason": "test"})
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
		if len(res.Data) != 1 {
			t.Fatalf("expected one change: %s", w.Body)
		}
		return res.Data[0]
	}
	if r := request("admin", "", 200); r.ProdScope != 0 || len(r.ProdTickets) != 0 {
		t.Fatal(r)
	}
	request("member", "map", 403)
	request("admin", "map", 200)
	if r := request("admin", "", 200); r.ProdDone != 1 || len(r.ProdTickets) != 1 {
		t.Fatal(r)
	}
	request("admin", "unlink", 200)
	if r := request("admin", "", 200); r.ProdDone != 0 || len(r.ProdTickets) != 0 {
		t.Fatal(r)
	}
	request("admin", "link", 200)
	if r := request("admin", "", 200); r.ProdDone != 1 || r.Method != "明确关联" || len(r.Events) != 3 {
		t.Fatal(r)
	}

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
}
