package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"auto-dba/internal/ddlmatch"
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
	t.Run("own test ticket in production picker", func(t *testing.T) {
		// The picker loads before SQL is filled. No admin role, review assignment or explicit grant.
		for _, name := range []string{test.Submitter, "unrelated-user"} {
			w := httptest.NewRecorder()
			member, _ := gin.CreateTestContext(w)
			member.Set(middleware.CtxTenantID, ten.ID)
			member.Set(middleware.CtxUserID, uuid.NewString())
			member.Set(middleware.CtxUsername, name)
			member.Set(middleware.CtxRole, "member")
			raw, err := json.Marshal(gin.H{"instance_id": b.InstanceID, "database_id": b.ID, "db_name": b.DBName, "need_rollback": "{}"})
			if err != nil {
				t.Fatal(err)
			}
			member.Request = httptest.NewRequest("POST", "/tickets/ddl-match", strings.NewReader(string(raw)))
			h.PreviewPublication(member)
			var result struct {
				Items   []publicationCandidate
				Message string
			}
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 {
				t.Fatalf("picker response %d: %v", w.Code, err)
			}
			visible := slices.ContainsFunc(result.Items, func(item publicationCandidate) bool {
				return item.ID == test.ID && item.No == test.TicketNo
			})
			if visible != (name == test.Submitter) {
				t.Fatalf("user %q visibility %v: %s", name, visible, result.Message)
			}
		}
	})
	t.Run("publish", func(t *testing.T) {
		if _, err := h.publication(c, issue(a, sql), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := h.publication(c, issue(a, sql), []string{test.ID}); err == nil {
			t.Fatal("test accepted association")
		}
		other := issue(a, "ALTER TABLE orders ADD COLUMN flag int; COMMENT ON COLUMN orders.flag IS 'flag';")
		must(db.CreateIssue(other))
		must(db.MarkVersionLand(other.ID, 1))
		must(db.InsertDBRevision(other, a.InstanceID, a.ID, a.DBName, other.VersionLogicalSHA))
		_, err := db.Exec("UPDATE tbl_db_revisions SET created_at='2001-01-01T00:00:00Z' WHERE issue_id=?", test.ID)
		must(err)
		ids := []string{test.ID, other.ID}
		p := issue(b, sql+" ALTER TABLE orders ADD COLUMN flag int;")
		if _, err := h.publication(c, p, nil); err == nil {
			t.Fatal("missing tests")
		}
		if _, err := h.publication(c, p, ids[:1]); err == nil {
			t.Fatal("extra SQL")
		}
		preview := gin.H{}
		_, e := h.analyzePublication(c, p, ids[:1], "", preview)
		must(e)
		token := preview["confirmation"].(string)
		_, e = h.analyzePublication(c, p, ids[:1], token, nil)
		must(e)
		if _, e = h.analyzePublication(c, issue(b, p.SQLContent+" DROP TABLE users;"), ids[:1], token, nil); e == nil {
			t.Fatal("reused confirmation")
		}
		preview = gin.H{}
		_, e = h.analyzePublication(c, p, ids, "", preview)
		must(e)
		_, e = h.analyzePublication(c, p, ids, preview["confirmation"].(string), nil)
		must(e)
		p.Status = store.StatusPending
		must(db.CreateIssue(p))
		defer db.Exec("DELETE FROM tbl_ddl_release_events WHERE tenant_id=? AND payload::json->>'prod_id'=?", ten.ID, p.ID)
		defer db.Exec("UPDATE tbl_issues SET status='deleted' WHERE id IN (?,?)", p.ID, other.ID)
		got, e := db.GetIssue(p.ID)
		must(e)
		_, e = h.checkPublication(got)
		must(e)
		got.SQLContent += " DROP TABLE orders;"
		if _, e = h.checkPublication(got); e == nil {
			t.Fatal("changed SQL")
		}
		if _, e = h.publication(c, issue(b, sql), ids[:1]); e == nil {
			t.Fatal("duplicate")
		}
		if _, err = h.publication(c, issue(b, "COMMENT ON COLUMN orders.flag IS 'flag';"), ids[1:]); err == nil {
			t.Fatal("pending prerequisite")
		}
		_, err = db.Exec("UPDATE tbl_issues SET status='failed' WHERE id=?", p.ID)
		must(err)
		_, err = h.publication(c, issue(b, sql), ids[:1])
		must(err)
		_, err = db.Exec("UPDATE tbl_issues SET status='executed' WHERE id=?", p.ID)
		must(err)
		must(db.InsertDBRevision(p, b.InstanceID, b.ID, b.DBName, p.VersionLogicalSHA))
		board, err := h.buildReleaseBoard(context.Background(), ten.ID, "", other.ID)
		must(err)
		if len(board.Data) != 1 || board.Data[0].Auto != "部分发布" || board.Data[0].ProdDone != 0 {
			t.Fatalf("wrong progress %+v", board.Data)
		}
		last := issue(b, "COMMENT ON COLUMN orders.flag IS 'flag';")
		_, e = h.publication(c, last, ids[1:])
		must(e)
		must(db.CreateIssue(last))
		defer db.Exec("DELETE FROM tbl_ddl_release_events WHERE tenant_id=? AND payload::json->>'prod_id'=?", ten.ID, last.ID)
		defer db.Exec("UPDATE tbl_issues SET status='deleted' WHERE id=?", last.ID)
		must(db.InsertDBRevision(last, b.InstanceID, b.ID, b.DBName, last.VersionLogicalSHA))
		board, err = h.buildReleaseBoard(context.Background(), ten.ID, "", other.ID)
		must(err)
		if len(board.Data) != 1 || board.Data[0].Auto != "已上线" || board.Data[0].StatementDone != 2 {
			t.Fatalf("wrong final progress %+v", board.Data)
		}
		if _, err = h.publication(c, issue(b, last.SQLContent), ids[1:]); err == nil {
			t.Fatal("duplicate after complete")
		}
	})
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

	t.Run("numeric shard fallback respects manual mapping", func(t *testing.T) {
		src := store.Database{TenantID: ten.ID, InstanceID: a.InstanceID, DBName: "db_member_00"}
		dst := store.Database{TenantID: ten.ID, InstanceID: b.InstanceID, DBName: "db_member_63"}
		must(db.CreateDatabase(&src))
		must(db.CreateDatabase(&dst))
		targets := []store.Database{dst}
		allowed, basis, err := h.publicationSources(ten.ID, "mysql", targets, nil, "")
		must(err)
		if allowed[src.ID].ID != src.ID || basis[src.ID] != historyShardBasis {
			t.Fatal("missing historical shard candidate", basis)
		}
		allowed, basis, err = h.publicationSources(ten.ID, "mysql", targets, nil, "db_member_")
		must(err)
		if allowed[src.ID].ID != src.ID || basis[src.ID] != "分库前缀" {
			t.Fatal(basis)
		}
		key := mapKey(releaseSide{engine: "mysql", issue: store.ReleaseDDL{TenantID: ten.ID, InstanceID: src.InstanceID, DBName: src.DBName}})
		allowed, _, err = h.publicationSources(ten.ID, "mysql", targets, []store.DDLEvent{{Kind: "map", Source: key, Targets: []string{b.ID}}}, "db_member_")
		must(err)
		if _, ok := allowed[src.ID]; ok {
			t.Fatal("overrode manual mapping")
		}
	})
	t.Run("cross shard history keeps production targets", func(t *testing.T) {
		instance := func(env *store.Database, suffix string) string {
			base, err := db.GetInstance(env.InstanceID)
			must(err)
			inst := &store.Instance{TenantID: ten.ID, DBType: "postgres", Name: key + suffix, DomainName: key + suffix, EnvID: base.EnvID, IDC: base.IDC, Port: 5432}
			must(db.CreateInstance(inst))
			return inst.ID
		}
		register := func(inst, name string) *store.Database {
			d := &store.Database{TenantID: ten.ID, InstanceID: inst, DBName: name}
			must(db.CreateDatabase(d))
			return d
		}
		testInst, prodA, prodB := instance(a, "-test"), instance(b, "-prod-a"), instance(b, "-prod-b")
		const selected, sibling = "db_sc_platform_0", "db_sc_platform_1"
		dst, dstB := register(prodA, selected), register(prodB, selected)
		register(prodA, sibling)
		register(prodB, sibling)
		const create = "CREATE TABLE tbl_agent_invocation(id BIGINT, org_id BIGINT);"
		const indexes = "CREATE INDEX idx_id ON tbl_agent_invocation(id); CREATE INDEX idx_org ON tbl_agent_invocation(org_id);"
		land := func(name, sql string) *store.Issue {
			d := register(testInst, name)
			hist := issue(d, sql)
			must(db.CreateIssue(hist))
			must(db.MarkVersionLand(hist.ID, 1))
			must(db.InsertDBRevision(hist, d.InstanceID, d.ID, d.DBName, hist.VersionLogicalSHA))
			return hist
		}
		table, index := land(sibling, create), land(selected, indexes)
		unrelated := land("db_other_1", create)
		_, err := db.Exec("UPDATE tbl_db_revisions SET created_at='2001-01-01T00:00:00Z' WHERE issue_id=?", table.ID)
		must(err)
		member, _ := gin.CreateTestContext(httptest.NewRecorder())
		member.Set(middleware.CtxTenantID, ten.ID)
		member.Set(middleware.CtxUserID, uuid.NewString())
		member.Set(middleware.CtxUsername, table.Submitter)
		member.Set(middleware.CtxRole, "member")
		member.Request = httptest.NewRequest("POST", "/tickets/ddl-match?ticket_no="+strings.ToLower(unrelated.TicketNo), nil)
		prod := issue(dst, create+indexes)
		prod.NeedRollback = fmt.Sprintf(`{"data_source_ids":["%s","%s"],"shard_db":false}`, prodA, prodB)
		prod.VersionLogicalSHA = ticketver.LogicalSHA(prod.IssueType, prod.SQLContent, prod.NeedRollback)
		prod.Status = store.StatusPending
		view := gin.H{}
		items, err := h.analyzePublication(member, prod, []string{index.ID}, "", view)
		must(err)
		if len(items) != 2 || items[0].ID != table.ID || items[0].Basis != historyShardBasis || items[1].ID != index.ID || items[1].Basis != "同名库" {
			t.Fatal("expected both test tickets in execution order", items)
		}
		if items[1].Score != 100 || items[1].Matched != 2 || items[1].Production != 3 {
			t.Fatal("index score must not imply complete production coverage", items[1])
		}
		if a := view["analysis"].(ddlmatch.Analysis); len(a.Extra) != 1 || !strings.Contains(a.Extra[0], create) {
			t.Fatal(a)
		}
		if blocked := view["excluded"].([]publicationCandidate); len(blocked) != 1 || blocked[0].ID != unrelated.ID || blocked[0].Reason == "" || len(blocked[0].Parts) != 0 {
			t.Fatal("exact ticket lookup must explain mismatches without returning SQL", blocked)
		}
		member.Set(middleware.CtxUsername, "other")
		items, _ = h.analyzePublication(member, prod, nil, "", view)
		if len(items) != 0 || len(view["excluded"].([]publicationCandidate)) != 0 {
			t.Fatal("lookup bypassed ticket visibility")
		}
		member.Set(middleware.CtxUsername, table.Submitter)
		member.Request = httptest.NewRequest("POST", "/tickets/ddl-match", nil)
		ids := []string{index.ID, table.ID}
		view = gin.H{}
		_, err = h.analyzePublication(member, prod, ids, "", view)
		must(err)
		token, _ := view["confirmation"].(string)
		if a := view["analysis"].(ddlmatch.Analysis); token == "" || a.Matched != 3 || len(a.Extra) != 0 || !strings.Contains(strings.Join(a.Warnings, " "), sibling) {
			t.Fatal("expected explicit cross-shard confirmation", a)
		}
		if _, err = h.publication(member, prod, ids); err == nil {
			t.Fatal("unconfirmed cross-shard submission")
		}
		if _, err = h.analyzePublication(member, issue(dst, indexes), ids, token, gin.H{}); err == nil {
			t.Fatal("accepted unrelated table ticket")
		}
		_, err = h.analyzePublication(member, prod, ids, token, nil)
		must(err)
		must(db.CreateIssue(prod))
		saved, err := db.GetIssue(prod.ID)
		must(err)
		frozen, err := h.checkPublication(saved)
		must(err)
		if len(frozen) != 2 || !frozen[prodA+"\x00"+selected] || !frozen[prodB+"\x00"+selected] {
			t.Fatal("production targets changed", frozen)
		}
		source := mapKey(releaseSide{engine: "postgres", issue: store.ReleaseDDL{TenantID: ten.ID, InstanceID: testInst, DBName: sibling}})
		must(db.SaveDDLEvent(store.DDLEvent{TenantID: ten.ID, Kind: "map", TestID: table.ID, Source: source, Targets: []string{dstB.ID}}))
		if _, err = h.checkPublication(saved); err == nil {
			t.Fatal("incomplete new mapping bypassed execution recheck")
		}
		view = gin.H{}
		_, _ = h.analyzePublication(member, prod, nil, "", view)
		if !slices.ContainsFunc(view["excluded"].([]publicationCandidate), func(x publicationCandidate) bool {
			return x.ID == table.ID && strings.Contains(x.Reason, "映射")
		}) {
			t.Fatal("missing cross-shard mapping diagnostic")
		}
	})
	t.Run("same name without mapping and missing revision", func(t *testing.T) {
		register := func(instance string) *store.Database {
			d := &store.Database{TenantID: ten.ID, InstanceID: instance, DBName: "db_autosql"}
			must(db.CreateDatabase(d))
			return d
		}
		src, dst := register(a.InstanceID), register(b.InstanceID)
		raw := "ALTER TABLE tbl_sr_clusters ADD COLUMN IF NOT EXISTS sr_identity TEXT NOT NULL DEFAULT '';"
		hist := issue(src, raw)
		hist.BizServiceID = service
		must(db.CreateIssue(hist))
		must(db.MarkVersionLand(hist.ID, 1))
		trace := fmt.Sprintf(`{"success":true,"ended_at":"2026-12-18T09:12:16Z","records":[{"instance_id":"%s","db":"db_autosql","sql":"%s","status":"success"}]}`, src.InstanceID, raw)
		must(db.UpdateIssueExec(hist.ID, store.StatusExecuted, trace))
		prod := issue(dst, raw)
		ids := []string{hist.ID}
		if _, err := h.analyzePublication(c, prod, ids, "", gin.H{}); err == nil {
			t.Fatal("strict service mismatch accepted")
		}
		must(db.SaveLogicalDatabase(store.LogicalDatabase{Tenant: ten.ID}, "policy", "admin", false))
		preview := gin.H{}
		items, err := h.analyzePublication(c, prod, ids, "", preview)
		must(err)
		if len(items) != 1 || items[0].Basis != "同名库 · 逐条明细核验" {
			t.Fatal(items)
		}
		if _, err = h.publication(c, prod, ids); err == nil {
			t.Fatal("missing service difference confirmation")
		}
		_, err = h.analyzePublication(c, prod, ids, preview["confirmation"].(string), nil)
		must(err)
		prod.Status = store.StatusPending
		must(db.CreateIssue(prod))
		saved, err := db.GetIssue(prod.ID)
		must(err)
		_, err = h.checkPublication(saved)
		must(err)
		must(db.UpdateIssueExec(hist.ID, store.StatusExecuted, strings.Replace(trace, "sr_identity", "other_field", 1)))
		if _, err = h.checkPublication(saved); err == nil {
			t.Fatal("changed trace accepted")
		}
		preview = gin.H{}
		items, _ = h.analyzePublication(c, issue(dst, raw), nil, "", preview)
		if len(items) != 0 || !slices.ContainsFunc(preview["excluded"].([]publicationCandidate), func(x publicationCandidate) bool { return x.ID == hist.ID && strings.Contains(x.Reason, "明细") }) {
			t.Fatal("missing diagnostic")
		}
	})
	t.Run("shard expansion and frozen threshold", func(t *testing.T) {
		shards := func(n int) string {
			var sql strings.Builder
			for i := 0; i < n; i++ {
				fmt.Fprintf(&sql, "ALTER TABLE orders_%02d ADD COLUMN marker INT;", i)
			}
			return sql.String()
		}
		history := issue(a, shards(8)+"ALTER TABLE orders ADD COLUMN deferred_flag INT;")
		must(db.CreateIssue(history))
		must(db.MarkVersionLand(history.ID, 1))
		must(db.InsertDBRevision(history, a.InstanceID, a.ID, a.DBName, history.VersionLogicalSHA))
		p := issue(b, shards(64))
		p.NeedRollback = `{"shard_table":true,"shard_table_prefix":"orders_"}`
		p.VersionLogicalSHA = ticketver.LogicalSHA(p.IssueType, p.SQLContent, p.NeedRollback)
		p.Status = store.StatusPending
		ids := []string{history.ID}
		preview := gin.H{}
		_, err := h.analyzePublication(c, p, ids, "", preview)
		must(err)
		token, ok := preview["confirmation"].(string)
		if !ok || token == "" {
			t.Fatal("expected explicit confirmation for shard expansion")
		}
		_, err = h.analyzePublication(c, p, ids, token, nil)
		must(err)
		if len(p.Publications) != 1 || len(p.Publications[0].Publication.Production) != 64 {
			t.Fatal("incomplete shard mapping")
		}
		must(db.CreateIssue(p))
		must(db.SaveDDLEvent(store.DDLEvent{TenantID: ten.ID, TestID: "@publication", Kind: "publication_minimum", Value: "75", Actor: "admin", Reason: "fixture"}))
		saved, err := db.GetIssue(p.ID)
		must(err)
		_, err = h.checkPublication(saved)
		must(err)
		saved.NeedRollback = "{}"
		if _, err = h.checkPublication(saved); err == nil {
			t.Fatal("changed shard configuration accepted")
		}
	})
}

func TestPublicationSourceBasis(t *testing.T) {
	targets := []store.Database{{ID: "a", DBName: "db_sc_platform_0"}, {ID: "b", DBName: "db_sc_platform_0"}}
	const sibling = "db_sc_platform_01"
	for _, tc := range []struct {
		name, db, prefix, want string
		mapped                 []string
		groups                 map[string]string
	}{
		{name: "same database", db: "db_sc_platform_0", want: "同名库"},
		{name: "sibling", db: sibling, want: historyShardBasis},
		{name: "explicit batch", db: sibling, prefix: "db_sc_platform_", want: "分库前缀"},
		{name: "different batch", db: sibling, prefix: "unrelated_"},
		{name: "other family", db: "db_sc_order_1"},
		{name: "non-numeric", db: "db_sc_platform_log"},
		{name: "other separator", db: "db_sc_platform1"},
		{name: "date", db: "db_sc_platform_20261221"},
		{name: "partial map", db: sibling, mapped: []string{"a"}},
		{name: "manual", db: sibling, mapped: []string{"a", "b"}, want: "人工映射"},
		{name: "source mapped", db: sibling, groups: map[string]string{"test": "g"}},
		{name: "target mapped", db: sibling, groups: map[string]string{"b": "g"}},
		{name: "conflict", db: sibling, groups: map[string]string{"test": "g", "a": "g", "b": "other"}},
		{name: "logical", db: sibling, groups: map[string]string{"test": "g", "a": "g", "b": "g"}, want: "逻辑库"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := store.Database{ID: "test", DBName: tc.db}
			got, ok := publicationSourceBasis(src, targets, tc.groups, tc.mapped, tc.prefix)
			if ok != (tc.want != "") || ok && got != tc.want {
				t.Fatalf("got %q, allowed=%v, want %q", got, ok, tc.want)
			}
		})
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

func TestSafeDDLLegacyProof(t *testing.T) {
	sql := "ALTER TABLE t ADD COLUMN k INT"
	result := `{"success":true,"ended_at":"2026-01-01T00:00:00Z","records":[{"instance_id":"i","db":"d","sql":"ALTER TABLE t ADD COLUMN k INT","status":"success"}]}`
	if legacyDDLTime("i", "d", sql, result) == "" || legacyDDLTime("i", "x", sql, result) != "" || legacyDDLTime("i", "d", sql+";DROP TABLE orders", result) != "" || legacyDDLTime("i", "d", sql, `{"success":true}`) != "" {
		t.Fatal("invalid legacy evidence")
	}
}
