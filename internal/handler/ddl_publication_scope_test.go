package handler

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"github.com/gin-gonic/gin"
)

func TestOfflineDDLScopeInventoryAndPages(t *testing.T) {
	test, targets := scopeFixture()
	var dbs []store.Database
	instances := map[string]*store.Instance{}
	for _, d := range targets {
		for _, suffix := range []string{"", "2"} {
			inst := d.Instance + suffix
			instances[inst] = &store.Instance{ID: inst, IDC: d.Env, DBType: "mysql"}
			dbs = append(dbs, store.Database{ID: d.ID + suffix, InstanceID: inst, TenantID: "t", DBName: d.DB})
		}
	}
	dbs = append(dbs, store.Database{ID: "foreign", InstanceID: "iA", TenantID: "other", DBName: test.issue.DBName})
	inventory := buildReleaseInventory(dbs, instances, nil, func(*store.Instance) string { return ticketenv.CodeProd })
	b := newBoardIndex([]releaseSide{test}, inventory.targets, nil)
	matched, problem := b.scopeTargets(test, nil)
	if problem != "" || len(matched) != 10 {
		t.Fatal(matched, problem)
	}
	it := scopeIssue(test, matched[:4], 1)
	it.Publications[0].Publication.Total = 1
	it.NeedRollback = `{"data_sources":[{"instance_id":"iA","domain":"a"},{"instance_id":"iA","domain":"alias"},{"instance_id":"iA2"},{"instance_id":"iB"},{"instance_id":"iB2"}]}`
	if len(ddlDataSourceIDs(it.NeedRollback, it.InstanceID)) != 4 || !confirmFixture(t, b, it, nil).Required {
		t.Fatal("alias counted separately")
	}
	link, p := saveScopeFixture(t, it, "p")
	report := summarizeScope(link.Publication.ReleaseScope, link, nil)
	if report.Envs != 5 || report.Selected.Envs != 2 || report.Excluded.Count != 6 {
		t.Fatal(report)
	}
	r := scopeFixtureRow(t, test, matched, []store.DDLEvent{link}, p)
	if r.Auto != "已上线" || r.ProdDone != 4 || r.ProdScope != 10 || r.Plan.Total != 4 || r.Plan.Done != 4 || r.Plan.Envs != 2 {
		t.Fatal(r)
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/?status=已上线&completeness=完整", nil)
	page := (&releaseBoard{Data: []releaseRow{r}}).forViewer()
	page.paginate(c)
	if page.Total != 1 || page.Counts["已上线"] != 1 || page.CompletenessCounts["完整"] != 1 {
		t.Fatal(page.Counts, page.CompletenessCounts)
	}
}

func TestOfflineDDLScopeLegacyRetryAndConcurrency(t *testing.T) {
	test, targets := scopeFixture()
	a := scopeIssue(test, targets[:1], 1, 2, 3, 4, 5, 6)
	old, first := saveScopeFixture(t, a, "first")
	first.issue.Status = store.StatusFailed
	events := []store.DDLEvent{old}
	prior := map[string]releaseSide{"first": first}
	b := newBoardIndex([]releaseSide{test}, targets, events)
	it := scopeIssue(test, targets[1:2], 1, 2, 3, 4, 5, 6)
	preview := confirmFixture(t, b, it, prior)
	e, p := saveScopeFixture(t, it, "second")
	if !slices.Equal(e.Publication.ReleaseScope.Planned, []string{"dbA", "dbB"}) || !slices.Equal(e.Targets, []string{"dbB"}) {
		t.Fatal("dropped failed target or expanded execution")
	}
	events = append(events, e)
	prior["second"] = p
	r := scopeFixtureRow(t, test, targets, events, first, p)
	if r.Auto != "部分发布" || r.Plan.StatementDone != 6 || r.Plan.StatementTotal != 12 {
		t.Fatal(r)
	}
	b = newBoardIndex([]releaseSide{test}, targets, events)
	retry := scopeIssue(test, targets[:1], 1, 2, 3, 4, 5, 6)
	scopes, current, err := b.computeScopes(retry, "dev", prior)
	if err != nil || !errors.Is(applyScopeChoice(retry, scopes, current, &scopeChoice{Basis: preview.Basis, Confirmed: true}), errScopeChanged) {
		t.Fatal("stale preview accepted", err)
	}
	confirmFixture(t, b, retry, prior)
	last, p2 := saveScopeFixture(t, retry, "retry")
	r = scopeFixtureRow(t, test, targets, append(events, last), first, p, p2)
	if r.Auto != "已上线" || r.Plan.Total != 2 || r.Plan.Done != 2 || r.Plan.StatementDone != 12 {
		t.Fatal(r)
	}
}

func scopeFixture() (releaseSide, []releaseTarget) {
	test := releaseSide{engine: "mysql", group: ticketenv.CodeTest, sha: "test-sha", issue: store.ReleaseDDL{
		ID: "test", DatabaseID: "source", DBName: "db_report", InstanceID: "dev", TicketNo: "T001", TenantID: "t", Status: store.StatusExecuted, CurrentVersionNo: 1,
	}}
	test.fingerprint = changeKey(test)
	var targets []releaseTarget
	for _, env := range []string{"A", "B", "C", "D", "E"} {
		targets = append(targets, releaseTarget{ID: "db" + env, Env: env, Instance: "i" + env, Name: "prod" + env, DB: "db_report", Tenant: "t", Engine: "mysql"})
	}
	return test, targets
}

func scopeIssue(test releaseSide, targets []releaseTarget, ordinals ...int) *store.Issue {
	var keys, instances []string
	for _, d := range targets {
		keys = append(keys, d.ID)
		instances = append(instances, d.Instance)
	}
	extra, _ := json.Marshal(map[string]any{"data_source_ids": instances})
	return &store.Issue{TenantID: "t", InstanceID: targets[0].Instance, DatabaseID: targets[0].ID, DBName: targets[0].DB, NeedRollback: string(extra), SQLContent: "test sql",
		Publications: []store.DDLEvent{{TenantID: "t", TestID: test.issue.ID, Kind: store.PublicationKind, Targets: keys, Actor: "dev",
			Publication: &store.Publication{TestHash: test.fingerprint, TestVersion: 1, Total: 6, Ordinals: ordinals}}}}
}

// Simulate a cold read via the same JSON representation used in the audit event.
func saveScopeFixture(t *testing.T, it *store.Issue, id string) (store.DDLEvent, releaseSide) {
	t.Helper()
	e := it.Publications[0]
	e.ProdID = id
	e.At = "2026-12-24T00:00:00Z"
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var restored store.DDLEvent
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	restored.TenantID = it.TenantID
	restored.Seq = 1
	p := releaseSide{engine: "mysql", group: ticketenv.CodeProd, sha: "prod-sha", issue: store.ReleaseDDL{ID: id, TenantID: it.TenantID, InstanceID: it.InstanceID,
		DBName: it.DBName, NeedRollback: it.NeedRollback, SQLContent: it.SQLContent, CurrentVersionNo: 1, Status: store.StatusExecuted, TicketNo: id}}
	p.fingerprint = changeKey(p)
	return restored, p
}

func scopeFixtureRow(t *testing.T, test releaseSide, targets []releaseTarget, links []store.DDLEvent, prods ...releaseSide) releaseRow {
	t.Helper()
	b := newBoardIndex(append([]releaseSide{test}, prods...), targets, links)
	groups, _ := b.publicationGroups(nil, links)
	if len(groups) != 1 {
		t.Fatal(groups)
	}
	g := groups[0]
	r := releaseRow{Kind: "test", TenantID: "t", TestTicketID: test.issue.ID, ProdScope: len(targets), Review: g.review}
	for _, d := range targets {
		r.Databases = append(r.Databases, releaseDB{RegisteredID: d.ID, InstanceID: d.Instance, DBName: d.DB, Env: d.Env})
	}
	evidence := boardEvidence{revisions: map[[4]string]bool{}}
	for _, e := range links {
		r.addBoardEvent(e)
	}
	for _, p := range prods {
		r.ProdTickets = append(r.ProdTickets, prodTicket{Status: p.issue.Status, TicketID: p.issue.ID})
		if p.issue.Status == store.StatusExecuted {
			for _, id := range ddlDataSourceIDs(p.issue.NeedRollback, p.issue.InstanceID) {
				evidence.revisions[[4]string{p.issue.ID, id, p.issue.DBName, p.sha}] = true
			}
		}
	}
	r.publicationProgress(g, &evidence)
	r.resolveStatus(g)
	r.resolveCompleteness()
	return r
}

func confirmFixture(t *testing.T, b *boardIndex, it *store.Issue, prior map[string]releaseSide) scopePreview {
	t.Helper()
	scopes, preview, err := b.computeScopes(it, "dev", prior)
	if err != nil {
		t.Fatal(err)
	}
	if err = applyScopeChoice(it, scopes, preview, &scopeChoice{Basis: preview.Basis, Confirmed: preview.Required}); err != nil {
		t.Fatal(err)
	}
	return preview
}

func TestOfflineDDLScopeRestore(t *testing.T) {
	test, targets := scopeFixture()
	b := newBoardIndex([]releaseSide{test}, targets, nil)
	it := scopeIssue(test, targets[:1], 1, 2, 3, 4, 5, 6)
	preview := confirmFixture(t, b, it, nil)
	link, p := saveScopeFixture(t, it, "p")
	s := link.Publication.ReleaseScope
	if !preview.Required || s.Decision != scopeSubset || len(s.Matched) != 5 || !slices.Equal(s.Excluded, []string{"dbB", "dbC", "dbD", "dbE"}) ||
		!slices.Equal(link.Targets, []string{"dbA"}) || !slices.Equal(s.Planned, link.Targets) {
		t.Fatal(s)
	}
	links := []store.DDLEvent{link}
	for _, tc := range []struct{ state, want string }{
		{store.StatusPending, "待审批"}, {store.StatusFailed, "执行失败"}, {store.StatusStopped, "已停止"}, {store.StatusRejected, "已拒绝"},
		{store.StatusCanceled, "已取消"}, {store.StatusRunning, "执行中"}, {store.StatusExecuted, "已上线"},
	} {
		p.issue.Status = tc.state
		r := scopeFixtureRow(t, test, targets, links, p)
		if r.status() != tc.want || r.Completeness != "完整" || r.Plan == nil || r.Plan.StatementTotal != 6 || r.StatementTotal != 30 || r.Plan.Total != 1 || !r.Databases[1].OutsidePlan || r.Databases[0].OutsidePlan {
			t.Fatalf("%s %+v", tc.state, r)
		}
		if tc.state == store.StatusExecuted {
			if r.Plan.Done != 1 || r.Plan.StatementDone != 6 || r.ProdDone != 1 || r.ProdScope != 5 || r.Databases[1].Landed {
				t.Fatal(r)
			}
		} else if r.Plan.Done != 0 || r.Plan.StatementDone != 0 {
			t.Fatal("submission counted as execution")
		}
	}
	raw, _ := json.Marshal(scopeFixtureRow(t, test, targets, links, p))
	if strings.Contains(string(raw), s.Basis) || strings.Contains(string(raw), "confirmed_subset") || link.Publication.ReleaseScope == nil {
		t.Fatal("raw snapshot leaked or mutated")
	}
	old := *link.Publication
	old.ReleaseScope = nil
	legacy := link
	legacy.Publication = &old
	r := scopeFixtureRow(t, test, targets, []store.DDLEvent{legacy}, p)
	if r.Plan != nil || r.Auto != "部分发布" || r.StatementDone != 6 || r.StatementTotal != 30 {
		t.Fatal(r)
	}
	full := scopeIssue(test, targets, 1, 2, 3, 4, 5, 6)
	if confirmFixture(t, b, full, nil).Required {
		t.Fatal("full selection should not prompt")
	}
	whole, all := saveScopeFixture(t, full, "all")
	r = scopeFixtureRow(t, test, targets, []store.DDLEvent{whole}, all)
	if r.Plan != nil || r.Auto != "已上线" || r.StatementDone != 30 || whole.Publication.ReleaseScope.Decision != scopeFull {
		t.Fatal(r)
	}
}

func TestOfflineDDLScopeSupplement(t *testing.T) {
	test, targets := scopeFixture()
	var links []store.DDLEvent
	var prods []releaseSide
	prior := map[string]releaseSide{}
	add := func(id string, db int, ordinals ...int) releaseRow {
		b := newBoardIndex([]releaseSide{test}, targets, links)
		it := scopeIssue(test, targets[db:db+1], ordinals...)
		confirmFixture(t, b, it, prior)
		e, p := saveScopeFixture(t, it, id)
		links = append(links, e)
		prods = append(prods, p)
		prior[id] = p
		return scopeFixtureRow(t, test, targets, links, prods...)
	}
	r := add("a", 0, 1, 2, 3, 4)
	if r.Auto != "部分发布" || r.Plan.StatementDone != 4 || r.Plan.StatementTotal != 6 || r.Plan.Done != 0 {
		t.Fatal(r)
	}
	r = add("supplement", 0, 5, 6)
	if r.Auto != "已上线" || r.Plan.StatementDone != 6 {
		t.Fatal(r)
	}
	oldKey := r.snapshotKey
	r = add("b", 1, 1, 2, 3, 4, 5, 6)
	if r.Auto != "已上线" || r.Plan.Done != 2 || r.Plan.StatementDone != 12 || len(links[0].Publication.ReleaseScope.Planned) != 1 {
		t.Fatal(r)
	}
	prods[2].issue.Status = store.StatusPending
	r = scopeFixtureRow(t, test, targets, append(links, store.DDLEvent{Kind: "scope_snapshot", TestID: "test", Basis: oldKey, Value: "已上线", ScopeKeys: []string{"old"}}), prods...)
	if r.Auto != "部分发布" || r.Plan.StatementDone != 6 || r.Plan.StatementTotal != 12 || r.Snapshot != nil {
		t.Fatal(r)
	}
	prods[2].issue.Status = store.StatusExecuted
	f := releaseTarget{Tenant: "t", Engine: "mysql", ID: "dbF", Env: "F", Instance: "iF", DB: "db_report"}
	r = scopeFixtureRow(t, test, append(slices.Clone(targets), f), links, prods...)
	if r.Auto != "已上线" || r.Plan.Total != 2 || r.Plan.Added != 1 || r.ProdScope != 6 {
		t.Fatal(r)
	}
	for _, mutate := range []func([]releaseTarget){func(ds []releaseTarget) { ds[0].Env = "Z" }, func(ds []releaseTarget) { ds[0].ID = "new" }, func(ds []releaseTarget) { ds[1].Instance = "moved" }} {
		ds := slices.Clone(targets)
		mutate(ds)
		if r := scopeFixtureRow(t, test, ds, links, prods...); r.Auto != "待核实" {
			t.Fatal(r)
		}
	}
	if r := scopeFixtureRow(t, test, targets[1:], links, prods...); r.Auto != "待核实" {
		t.Fatal(r)
	}
	prods[0].fingerprint = "revised"
	if r := scopeFixtureRow(t, test, targets, links, prods...); r.Auto != "待核实" {
		t.Fatal(r)
	}
	prods[0] = prior["a"]
	links[2].Publication.ReleaseScope.Planned = []string{"dbB"}
	if r := scopeFixtureRow(t, test, targets, links, prods...); r.Auto != "待核实" {
		t.Fatal(r)
	}
}

func TestOfflineDDLScopeChoice(t *testing.T) {
	test, targets := scopeFixture()
	b := newBoardIndex([]releaseSide{test}, targets, nil)
	it := scopeIssue(test, targets[:2], 1)
	it.NeedRollback = `{"data_sources":[{"instance_id":"iA","domain":"a"},{"instance_id":"iB","domain":"b"}]}`
	scopes, preview, err := b.computeScopes(it, "dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, choice := range []*scopeChoice{nil, {Basis: preview.Basis}, {Confirmed: true, Basis: "other"}} {
		if !errors.Is(applyScopeChoice(it, scopes, preview, choice), errScopeChanged) || it.Publications[0].Publication.ReleaseScope != nil {
			t.Fatal("missing or stale choice accepted")
		}
	}
	for _, mutate := range []func(*store.Issue){
		func(p *store.Issue) { p.NeedRollback = strings.Replace(p.NeedRollback, `"b"`, `"new"`, 1) },
		func(p *store.Issue) { p.BizServiceID = "another" },
		func(p *store.Issue) { p.SQLContent += " revised" },
		func(p *store.Issue) { p.TenantID = "another" },
	} {
		other := *it
		mutate(&other)
		_, next, err := b.computeScopes(&other, "dev", nil)
		if err == nil && next.Basis == preview.Basis {
			t.Fatal("stale acceptance")
		}
	}
	it.NeedRollback = strings.Replace(it.NeedRollback, "{", `{"is_debug":"yes","env":"prod",`, 1)
	_, same, err := b.computeScopes(it, "dev", nil)
	if err != nil || same.Basis != preview.Basis {
		t.Fatal("form metadata must not invalidate choice")
	}
	b.targets = targets[:4]
	_, changed, err := b.computeScopes(it, "dev", nil)
	if err != nil || changed.Basis == preview.Basis {
		t.Fatal("inventory change ignored")
	}
	b.mappings[mapKey(test)] = []string{"dbA", "dbB"}
	if confirmFixture(t, b, it, nil).Required {
		t.Fatal("manual mapping ignored")
	}
	b.mappings[mapKey(test)] = []string{"dbA", "removed"}
	if _, _, err := b.computeScopes(it, "dev", nil); err == nil {
		t.Fatal("invalid mapping accepted")
	}
}

func TestOfflineDDLScopeMultipleTestsAndVisibility(t *testing.T) {
	test, targets := scopeFixture()
	targets[1].Env = targets[0].Env
	test2 := test
	test2.issue.ID = "test2"
	test2.issue.TicketNo = "T002"
	test2.issue.DBName = "logical"
	test2.fingerprint = changeKey(test2)
	b := newBoardIndex([]releaseSide{test, test2}, targets, nil)
	b.logical = map[string][]string{mapKey(test2): {"dbA", "dbB"}}
	it := scopeIssue(test, targets[:1], 1)
	it.Publications = append(it.Publications, scopeIssue(test2, targets[:1], 1).Publications...)
	confirmFixture(t, b, it, nil)
	if len(it.Publications[1].Publication.ReleaseScope.Matched) != 2 {
		t.Fatal("logical scope")
	}
	e := it.Publications[0]
	s := e.Publication.ReleaseScope
	visible := scopeAccess{"dbA": {InstanceID: "iA", DBName: "db_report", TenantID: "t"}, "dbB": {InstanceID: "iB", DBName: "db_report", TenantID: "foreign"}}
	out := summarizeScope(s, e, visible)
	raw, _ := json.Marshal(out)
	if out.Envs != 4 || out.Selected.Count != 1 || len(out.Selected.Items) != 1 || out.Excluded.Count != 4 || len(out.Excluded.Items) != 0 || strings.Contains(string(raw), "dbB") || strings.Contains(string(raw), "prodB") {
		t.Fatal(string(raw))
	}
	if got := summarizeScope(s, e, nil); len(got.Selected.Items) != 0 {
		t.Fatal("viewer leaked from cache")
	}
}
