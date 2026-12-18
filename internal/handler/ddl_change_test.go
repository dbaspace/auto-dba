package handler

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketver"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestDDLChangePostgres(t *testing.T) {
	dsn := os.Getenv("AUTO_DBA_TEST_DSN")
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open("postgres", dsn)
	must(err)
	defer db.Close()
	h := TicketHandler{Store: db}
	key := uuid.NewString()[:8]
	ten := &store.Tenant{Name: key, Code: key, Status: "active"}
	must(db.CreateTenant(ten))
	defer func() {
		db.Exec("DELETE FROM tbl_issue_sql_versions WHERE issue_id IN (SELECT id FROM tbl_issues WHERE tenant_id=?)", ten.ID)
		for _, table := range []string{"tbl_ddl_change_groups", "tbl_logical_databases", "tbl_ddl_binding_policy", "tbl_ddl_release_events", "tbl_db_revisions", "tbl_issues", "tbl_databases", "tbl_instances"} {
			_, err := db.Exec("DELETE FROM "+table+" WHERE tenant_id=?", ten.ID)
			must(err)
		}
		db.Exec("DELETE FROM tbl_environments WHERE code IN (?,?)", "test"+key, "prod"+key)
		db.Exec("DELETE FROM tbl_tenants WHERE id=?", ten.ID)
	}()
	target := func(env, name string) *store.Database {
		e := &store.Environment{Code: env + key, Name: env + key}
		must(db.CreateEnvironment(e))
		inst := &store.Instance{TenantID: ten.ID, DBType: "mysql", Name: e.Name, DomainName: e.Name, EnvID: e.ID, IDC: e.Code, Port: 3306}
		must(db.CreateInstance(inst))
		d := &store.Database{TenantID: ten.ID, InstanceID: inst.ID, DBName: name}
		must(db.CreateDatabase(d))
		return d
	}
	a, b := target("test", "orders"), target("prod", "orders_001")
	provider := &store.Tenant{Name: key + "-owner", Code: key + "-owner", Status: "active"}
	must(db.CreateTenant(provider))
	defer func() {
		db.Exec("DELETE FROM tbl_tenant_grants WHERE to_tenant_id=?", ten.ID)
		db.Exec("DELETE FROM tbl_biz_services WHERE tenant_id=?", provider.ID)
		db.Exec("DELETE FROM tbl_tenants WHERE id=?", provider.ID)
	}()
	makeService := func(code string) string {
		s := &store.BizService{TenantID: provider.ID, Name: key + code, Code: key + code}
		must(db.CreateBizService(s))
		must(db.CreateTenantGrant(&store.TenantGrant{FromTenantID: provider.ID, ToTenantID: ten.ID, ResourceType: store.ResourceTypeBizService, ResourceID: s.ID, Permission: "read"}))
		return s.ID
	}
	service, unbound := makeService("primary"), makeService("other")
	logical := store.LogicalDatabase{Tenant: ten.ID, Name: "orders", Engine: "mysql", Members: []string{a.ID, b.ID}, Services: []string{service}}
	must(db.SaveLogicalDatabase(logical, "save", "u", false))
	admin, err := db.GetUserByUsername("admin")
	must(err)
	if admin == nil {
		t.Fatal("missing admin fixture")
	}
	callLogical := func(uid string, impersonate bool, query, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		method := "GET"
		if body != "" {
			method = "POST"
		}
		c.Request = httptest.NewRequest(method, "/tickets/logical-databases?"+query, strings.NewReader(body))
		c.Set(middleware.CtxUserID, uid)
		c.Set(middleware.CtxUsername, "admin")
		c.Set(middleware.CtxRole, "user")
		c.Set(middleware.CtxTenantID, ten.ID)
		c.Set(middleware.CtxImpersonate, impersonate)
		h.LogicalDatabases(c)
		if w.Code != want {
			t.Fatalf("logical %s %s: %d %s", method, query, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	got := callLogical(admin.ID, true, "service="+service, "", 200)
	if !strings.Contains(got, `"write":true`) || !strings.Contains(got, `"global":false`) || !strings.Contains(got, a.ID) {
		t.Fatal(got)
	}
	callLogical(admin.ID, true, "tenant="+provider.ID, "", 403)
	callLogical(admin.ID, true, "", `{"action":"policy","tenant":"`+provider.ID+`"}`, 403)
	callLogical(admin.ID, true, "service=unknown", "", 400)
	callLogical(uuid.NewString(), true, "access=1", "", 403)
	callLogical(admin.ID, false, "tenant="+provider.ID, "", 200)
	groups, err := db.LogicalDatabases(ten.ID)
	must(err)
	for _, link := range []bool{true, false} {
		change, err := json.Marshal(gin.H{"tenant": ten.ID, "action": "service", "edits": []store.LogicalServiceEdit{{ID: groups[0].ID, Revision: groups[0].Revision, Linked: link}}})
		must(err)
		callLogical(admin.ID, true, "service="+unbound, string(change), 200)
		callLogical(admin.ID, true, "service="+unbound, string(change), 409)
		groups, err = db.LogicalDatabases(ten.ID)
		must(err)
		if slices.Contains(groups[0].Services, unbound) != link || !slices.Contains(groups[0].Services, service) {
			t.Fatal(groups)
		}
	}
	bindings, _, err := h.ddlBindings(ten.ID, ticketSubmitReq{InstanceID: a.InstanceID, DBName: a.DBName})
	must(err)
	if !boundServices(service, bindings) || boundServices(service+","+unbound, bindings) {
		t.Fatal(bindings)
	}
	_, err = db.Exec("UPDATE tbl_tenants SET ddl_require_service=1 WHERE id=?", ten.ID)
	must(err)
	preview := ticketSubmitReq{InstanceID: a.InstanceID, DBName: a.DBName}
	view, _, err := h.previewDDLService(preview, false)
	must(err)
	if len(view.Suggested) != 1 || view.Suggested[0] != service || len(view.Services) != 2 {
		t.Fatalf("suggestion %+v", view)
	}
	must(db.SaveLogicalDatabase(store.LogicalDatabase{Tenant: ten.ID}, "policy", "u", true))
	view, _, err = h.previewDDLService(preview, false)
	must(err)
	if len(view.Services) != 1 || view.Services[0].ID != service {
		t.Fatal("strict service filter", view)
	}
	_, err = db.Exec("DELETE FROM tbl_tenant_grants WHERE resource_id=?", service)
	must(err)
	if _, _, err = h.previewDDLService(preview, true); err == nil {
		t.Fatal("revoked service accepted")
	}
	_, err = db.Exec("UPDATE tbl_tenants SET ddl_require_service=0 WHERE id=?", ten.ID)
	must(err)
	other, err := db.LogicalDatabases("other")
	must(err)
	if len(other) > 0 {
		t.Fatal("cross-tenant binding")
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/", nil)
	c.Set(middleware.CtxTenantID, ten.ID)
	c.Set(middleware.CtxRole, "admin")
	c.Set(middleware.CtxUsername, "u")
	issue := func(d *store.Database, sql string) *store.Issue {
		return &store.Issue{TenantID: ten.ID, InstanceID: d.InstanceID, DatabaseID: d.ID, DBName: d.DBName, SQLContent: sql, IssueType: store.IssueTypeDDL, NeedRollback: "{}", Submitter: "u", Status: store.StatusExecuted, VersionLogicalSHA: ticketver.LogicalSHA(store.IssueTypeDDL, sql, "{}")}
	}
	first := issue(a, "CREATE TABLE t(id INT);")
	must(h.prepareChange(c, first, ticketSubmitReq{ChangeName: "orders"}))
	must(db.CreateIssue(first))
	row := func() releaseRow {
		t.Helper()
		board, err := h.buildReleaseBoard(context.Background(), ten.ID, "", first.ID)
		must(err)
		if len(board.Data) != 1 {
			t.Fatal(board)
		}
		return board.Data[0]
	}
	r := row()
	if r.Auto != "测试中" || r.ProdScope != 1 {
		t.Fatalf("%+v", r)
	}
	second := issue(a, "ALTER TABLE t ADD name TEXT;")
	req := ticketSubmitReq{ChangeID: r.Change.ID, ChangeRevision: r.Change.Revision}
	must(h.prepareChange(c, second, req))
	must(db.CreateIssue(second))
	if h.prepareChange(c, issue(a, "SELECT 1"), req) == nil {
		t.Fatal("stale revision")
	}
	r = row()
	if len(r.TestTickets) != 2 || !strings.Contains(r.SQLSnippet, "ALTER") {
		t.Fatal(r)
	}
	post := func(role string, body gin.H, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(w)
		ctx.Set(middleware.CtxTenantID, ten.ID)
		ctx.Set(middleware.CtxRole, role)
		ctx.Set(middleware.CtxUsername, "u")
		raw, _ := json.Marshal(body)
		ctx.Request = httptest.NewRequest("POST", "/", strings.NewReader(string(raw)))
		h.EditDDLChange(ctx)
		if w.Code != want {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		var result struct{ Basis string }
		must(json.Unmarshal(w.Body.Bytes(), &result))
		return result.Basis
	}
	ready := gin.H{"action": "ready", "id": r.Change.ID, "revision": r.Change.Revision, "reason": "test"}
	ready["basis"] = post("member", ready, 200)
	post("member", ready, 200)
	r = row()
	if r.Auto != "待发布" {
		t.Fatal(r)
	}
	prod := issue(b, "CREATE TABLE t(id INT,name TEXT);")
	prod.ReleaseSource = first.ID
	req.ChangeRevision = r.Change.Revision
	req.ChangeReason = "consolidated"
	req.ChangeTargets = []string{b.ID}
	if !h.validateReleaseSource(c, prod, first.ID, true, r.Change.ID) {
		t.Fatal("merged release rejected")
	}
	must(h.prepareChange(c, prod, req))
	must(db.CreateIssue(prod))
	must(db.InsertDBRevision(prod, b.InstanceID, b.ID, b.DBName, prod.VersionLogicalSHA))
	r = row()
	if r.Auto != "已上线" || r.PlannedDone != 1 || r.ProdDone != 1 {
		t.Fatalf("%+v", r)
	}
	third := issue(a, "ALTER TABLE t ADD n INT")
	req.ChangeRevision = r.Change.Revision
	must(h.prepareChange(c, third, req))
	must(db.CreateIssue(third))
	if third.ChangeEdit.Change.Previous != r.Change.ID || len(row().TestTickets) != 2 {
		t.Fatal("changed frozen batch")
	}
	_, err = db.Exec("UPDATE tbl_issues SET current_version_no=2 WHERE id=?", prod.ID)
	must(err)
	if r = row(); r.Auto != "待核实" || r.ProdDone != 0 {
		t.Fatal(r)
	}
	remove := gin.H{"action": "remove", "id": r.Change.ID, "revision": r.Change.Revision, "reason": "test"}
	post("member", remove, 403)
	post("admin", remove, 200)
	merge := gin.H{"action": "merge", "name": "history", "tests": []string{first.TicketNo, second.TicketNo}, "prods": []string{prod.TicketNo}, "reason": "compare"}
	merge["basis"] = post("admin", merge, 200)
	post("admin", merge, 200)
	if r = row(); r.Auto != "已上线" || len(r.TestTickets) != 2 {
		t.Fatal(r)
	}
	post("admin", merge, 409)
	c.Set(middleware.CtxImpersonate, true)
	c.Set(middleware.CtxUserID, admin.ID)
	c.Set(middleware.CtxUsername, "admin")
	c.Set(middleware.CtxRole, "member")
	must(h.prepareChange(c, issue(a, "CREATE TABLE y(id int)"), ticketSubmitReq{ChangeName: "admin scoped"}))
	if h.prepareChange(c, &store.Issue{TenantID: provider.ID, IssueType: "ddl"}, ticketSubmitReq{ChangeName: "wrong"}) == nil {
		t.Fatal("cross tenant")
	}
	sql := "ALTER TABLE orders ADD COLUMN note TEXT;"
	test := issue(a, sql)
	must(db.CreateIssue(test))
	production := issue(b, sql)
	matchPreview := func() matchResult {
		r, err := h.matchCandidates(c, production, time.Now())
		must(err)
		return r
	}
	before := matchPreview()
	if len(before.Items) != 1 || before.Items[0].Grade == "A" || before.Policy != "recommend" {
		t.Fatal("legacy evidence", before)
	}
	must(db.MarkVersionLand(test.ID, 1))
	must(db.InsertDBRevision(test, a.InstanceID, a.ID, a.DBName, test.VersionLogicalSHA))
	strong := matchPreview()
	if len(strong.Items) != 1 || strong.Items[0].Grade != "A" {
		t.Fatal("expected unique candidate", strong)
	}
	choice := &matchChoice{IDs: []string{test.ID}, Basis: strong.Basis, Mode: "auto"}
	if h.prepareMatch(c, production, choice) == nil {
		t.Fatal("auto without opt-in")
	}
	must(db.SaveDDLEvent(store.DDLEvent{TenantID: ten.ID, TestID: "@match", Kind: "match_policy", Value: "auto", Actor: "admin", Reason: "fixture"}))
	if h.prepareMatch(c, production, choice) == nil {
		t.Fatal("stale matchPreview")
	}
	choice.Basis = matchPreview().Basis
	must(h.prepareMatch(c, production, choice))
	duplicate := issue(a, sql)
	duplicate.Submitter = "other"
	must(db.CreateIssue(duplicate))
	if err = db.CreateIssue(production); err != store.ErrChangeConflict {
		t.Fatal("race", err)
	}
	weak := matchPreview()
	if len(weak.Items) != 2 || weak.Items[0].Grade == "A" || weak.Items[1].Grade == "A" {
		t.Fatal("duplicate", weak)
	}
	skip := issue(b, sql)
	must(h.prepareMatch(c, skip, &matchChoice{Mode: "skip"}))
	must(db.CreateIssue(skip))
	if len(matchPreview().Items) != 2 {
		t.Fatal("legacy match overrode exclusion")
	}
	// Replay is read-only, even if the tenant opted into automatic matching.
	beforeReplay, err := db.BoardRevision(context.Background(), ten.ID)
	must(err)
	w := httptest.NewRecorder()
	replay, _ := gin.CreateTestContext(w)
	replay.Request = httptest.NewRequest("GET", "/?ticket="+skip.TicketNo, nil)
	replay.Set(middleware.CtxUserID, admin.ID)
	replay.Set(middleware.CtxTenantID, ten.ID)
	replay.Set(middleware.CtxImpersonate, true)
	h.ReplayDDLMatch(replay)
	afterReplay, err := db.BoardRevision(context.Background(), ten.ID)
	must(err)
	if w.Code != 200 || beforeReplay != afterReplay || !strings.Contains(w.Body.String(), `"basis":""`) {
		t.Fatalf("replay %d %s", w.Code, w.Body)
	}
	success := issue(a, "ALTER TABLE orders ADD COLUMN eligible INT;")
	must(db.CreateIssue(success))
	must(db.MarkVersionLand(success.ID, 1))
	must(db.InsertDBRevision(success, a.InstanceID, a.ID, a.DBName, success.VersionLogicalSHA))
	production = issue(b, success.SQLContent)
	choice = &matchChoice{IDs: []string{success.ID}, Basis: matchPreview().Basis, Mode: "auto"}
	must(h.prepareMatch(c, production, choice))
	must(db.CreateIssue(production))
	if production.ChangeEdit.Change.MatchRule != "ddl-v1/auto" {
		t.Fatal("missing audit")
	}
	must(db.SaveDDLEvent(store.DDLEvent{TenantID: ten.ID, TestID: "@match", Kind: "match_policy", Value: "recommend+required", Actor: "admin", Reason: "fixture"}))
	if h.prepareMatch(c, issue(b, sql), nil) == nil {
		t.Fatal("mandatory mode bypass")
	}
	must(h.prepareMatch(c, issue(a, sql), nil))
	partial := issue(a, "ALTER TABLE orders ADD COLUMN sal INT; ALTER TABLE orders ADD COLUMN tax INT;")
	must(db.CreateIssue(partial))
	production = issue(b, "ALTER TABLE orders ADD COLUMN sal INT;")
	choice = &matchChoice{IDs: []string{partial.ID}, Basis: matchPreview().Basis, Mode: "manual", Reason: "first only"}
	must(h.prepareMatch(c, production, choice))
	must(db.CreateIssue(production))
	must(db.InsertDBRevision(production, b.InstanceID, b.ID, b.DBName, production.VersionLogicalSHA))
	partialBoard, err := h.buildReleaseBoard(context.Background(), ten.ID, "", partial.ID)
	must(err)
	if len(partialBoard.Data) != 1 || partialBoard.Data[0].Auto != "部分发布" {
		t.Fatal("partial coverage", partialBoard.Data)
	}

}

func TestDDLChangePlanScope(t *testing.T) {
	r := releaseRow{ProdTickets: []prodTicket{{Status: store.StatusFailed}, {Status: store.StatusExecuted}}, ProdScope: 14, ProdDone: 10, PlannedDone: 1, Change: &store.DDLChange{Targets: []string{"a", "b"}}}
	if r.automaticStatus() != "部分执行" {
		t.Fatal(r)
	}
	r.PlannedDone = 2
	if r.automaticStatus() != "已上线" {
		t.Fatal(r)
	}
	r.Change.Remaining = "T1 第 2 条"
	if r.automaticStatus() != "部分发布" {
		t.Fatal(r)
	}
	r.Review = true
	if r.automaticStatus() != "待核实" {
		t.Fatal(r)
	}
}
