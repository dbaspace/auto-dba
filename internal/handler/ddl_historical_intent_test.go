package handler

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"github.com/gin-gonic/gin"
)

func reportIntentFixture() (*releaseBoard, releaseRow, store.DDLOwnership) {
	b, _ := forceFixture(true)
	r := b.Data[0]
	r.ProdScope, r.Databases = 0, nil
	r.TestTickets[0].TicketNo = "Td559dd51faed"
	r.TestTicketNo = r.TestTickets[0].TicketNo
	r.TestDB, r.Engine = "db_report", "postgres"
	r.members[0].DBName, r.members[0].TicketNo = r.TestDB, r.TestTicketNo
	r.members[0].Submitter = "admin"
	r.resolveStatus(boardGroup{})
	r.resolveCompleteness()
	o := store.DDLOwnership{Recipient: "B", LegacyProof: "legacy", Executed: "2026-10-26T05:35:05Z", Targets: []store.DDLRegistration{{
		ID: "X", Instance: "testA", Name: r.TestDB, InstanceOwner: "A", Owner: "B", AuditID: "audit", Env: "test", Engine: r.Engine,
	}}}
	return b, r, o
}

func TestOfflineDDLReportIntent(t *testing.T) {
	b, r, o := reportIntentFixture()
	inst := &store.Instance{TenantID: "A"}
	db := &store.Database{TenantID: "B"}
	owner, why := intentTargetOwner(inst, db, ticketenv.CodeTest)
	if why != "" || owner != "B" || owner == r.TenantID {
		t.Fatal("expected original ownership check to reject", owner, why)
	}
	for _, db := range []*store.Database{nil, {TenantID: "A"}, {}} {
		if id, why := intentTargetOwner(inst, db, ticketenv.CodeTest); id != "A" || why != "" {
			t.Fatal(id, why)
		}
	}
	if _, why := intentTargetOwner(nil, db, ticketenv.CodeTest); !strings.Contains(why, "实例") {
		t.Fatal(why)
	}
	if _, why := intentTargetOwner(inst, db, ticketenv.CodeProd); !strings.Contains(why, "测试环境") {
		t.Fatal(why)
	}
	p := b.historicalIntentPolicy(r, o, false)
	if !slices.Equal(p.Values, []string{"已废弃", "仅测试", "暂缓"}) || !strings.Contains(p.Notice, "无版本号") {
		t.Fatal(p)
	}
	if actions, _ := b.caseActions(r, "B", o, false); len(actions) > 0 {
		t.Fatal("legacy proof leaked into transfer", actions)
	}
	for _, intent := range []string{"仅测试", "已废弃", "暂缓"} {
		r.Intent = intent
		p = b.historicalIntentPolicy(r, o, false)
		if !slices.Contains(p.Values, "") || slices.Contains(p.Values, intent) || slices.Contains(p.Values, "已替代") {
			t.Fatal(p)
		}
	}
	r.Intent = ""
	o.LegacyProof = ""
	if len(b.historicalIntentPolicy(r, o, false).Values) > 0 {
		t.Fatal("accepted missing legacy proof")
	}
	r.members[0].CurrentVersionNo = 2
	if len(b.historicalIntentPolicy(r, o, false).Values) == 0 {
		t.Fatal("versioned test rejected")
	}
	o.Targets[0].InstanceOwner = "B"
	if len(b.historicalIntentPolicy(r, o, false).Values) == 0 {
		t.Fatal("full instance transfer rejected")
	}
	o.Targets[0].Production = true
	if len(b.historicalIntentPolicy(r, o, false).Values) > 0 {
		t.Fatal("accepted production-only transfer")
	}
	o.Targets = nil
	if len(b.historicalIntentPolicy(r, o, false).Values) > 0 {
		t.Fatal("accepted missing original targets")
	}
}

func TestOfflineDDLIntentAuthority(t *testing.T) {
	for _, tc := range []struct {
		name, tenant string
		role         store.TicketReviewRole
		imp, want    bool
	}{
		{"admin", "A", store.ReviewBuiltinAdmin, false, true},
		{"admin", "A", store.ReviewBuiltinAdmin, true, false},
		{"admin", "B", store.ReviewBuiltinAdmin, false, false},
		{"other", "A", store.ReviewBuiltinAdmin, false, false},
		{"admin", "A", store.ReviewDBA, false, false},
		{"admin", "A", store.ReviewWhitelist, false, false},
		{"member", "A", "", false, false},
	} {
		c, _ := ticketReviewContext(tc.role, tc.name, tc.imp)
		c.Set(middleware.CtxTenantID, tc.tenant)
		db := historyAuthorityStub{reviewRoleStub{tc.role}, true}
		if historicalIntentAccess(c, db, "A") != tc.want {
			t.Fatal(tc)
		}
		c.Set(middleware.CtxClientType, "cli")
		if historicalIntentAccess(c, db, "A") {
			t.Fatal("accepted cli")
		}
	}
}

func TestOfflineDDLIntentConflicts(t *testing.T) {
	b, r, o := reportIntentFixture()
	check := func(r releaseRow, used bool) {
		t.Helper()
		if p := b.historicalIntentPolicy(r, o, used); len(p.Values) != 0 || p.Notice == "" || p.Basis != "" {
			t.Fatal(p)
		}
	}
	check(r, true)
	for _, change := range []func(*releaseRow){
		func(x *releaseRow) { x.activeLink = true },
		func(x *releaseRow) { x.StatementTotal = 1 },
		func(x *releaseRow) { x.Plan = &publicationProgressSummary{} },
		func(x *releaseRow) { x.Snapshot = &store.DDLEvent{Kind: "scope_snapshot"} },
		func(x *releaseRow) { x.ProdDone = 1 },
		func(x *releaseRow) { x.leads = []string{"potential"} },
		func(x *releaseRow) { x.forceBlocked = true },
		func(x *releaseRow) { x.Override = "已上线" },
		func(x *releaseRow) { x.Restricted = true },
		func(x *releaseRow) { x.Referenced = true },
		func(x *releaseRow) { x.Removed = true },
		func(x *releaseRow) { x.Closed = true },
		func(x *releaseRow) { x.ProdTickets = []prodTicket{{Status: store.StatusPending}} },
		func(x *releaseRow) { x.serviceTenantActive = false },
		func(x *releaseRow) { x.TestTickets = []prodTicket{{Status: store.StatusFailed}} },
	} {
		x := r
		change(&x)
		check(x, false)
	}
	o.Problem = "登记库 ID 不符"
	if p := b.historicalIntentPolicy(r, o, false); p.Notice != o.Problem || len(p.Values) != 0 {
		t.Fatal(p)
	}
}

func TestOfflineDDLIntentPreviewAndAudit(t *testing.T) {
	b, r, o := reportIntentFixture()
	a := store.TicketReviewActor{UserID: "admin-id", Username: "admin", TenantID: "A"}
	p := b.historicalIntentPolicy(r, o, false)
	p.bind(a, r, o, "revision")
	q := caseRequest{Action: store.HistoricalIntent, Intent: "已废弃", Reason: "不再发布", Basis: p.Basis, Request: "test-request-id", Confirmed: true, AllTargets: true}
	if q.valid() || !p.accepts(q) {
		t.Fatal("must use intent route only")
	}
	req := releaseEditRequest{Kind: "intent", Value: q.Intent, Reason: q.Reason}
	if req.validIntentPreview() {
		t.Fatal("accepted old request")
	}
	req.Basis, req.RequestID = q.Basis, q.Request
	if !req.validIntentPreview() {
		t.Fatal("missing preview")
	}
	req.Kind = "version"
	if req.validIntentPreview() {
		t.Fatal("unexpected event type")
	}
	e := r.handlingEvent(a, q, o)
	if e.Kind != "intent" || e.Previous != "" || e.Value != "已废弃" || e.Handling.Evidence != r.intentEvidence() {
		t.Fatal(e)
	}
	q.Intent = "已替代"
	if p.accepts(q) || r.handlingEvent(a, q, o).Handling.Digest == e.Handling.Digest {
		t.Fatal("changed intent")
	}
	q.Intent = "已废弃"
	p.bind(a, r, o, "new")
	if p.accepts(q) {
		t.Fatal("accepted stale revision")
	}
	a.UserID = "other"
	p.bind(a, r, o, "revision")
	if p.accepts(q) {
		t.Fatal("accepted another actor")
	}
	r.addBoardEvent(e)
	out, _ := json.Marshal(r.Events)
	if strings.Contains(string(out), "admin-id") || strings.Contains(string(out), "legacy") || strings.Contains(string(out), q.Request) || !strings.Contains(string(out), "正常") {
		t.Fatal(string(out))
	}
}

func TestOfflineDDLHistoricalIntentStatus(t *testing.T) {
	b, r, o := reportIntentFixture()
	a := store.TicketReviewActor{UserID: "admin-id", Username: "admin", TenantID: "A"}
	q := caseRequest{Action: store.HistoricalIntent, Intent: "已废弃"}
	e := r.handlingEvent(a, q, o)
	idx := func(events ...store.DDLEvent) *boardIndex {
		return newBoardIndex([]releaseSide{{issue: r.members[0], group: ticketenv.CodeTest}}, nil, events)
	}
	if len(idx(e).currentHandling()) != 0 {
		t.Fatal("unexpected isolation")
	}
	project := func(want, complete string, live bool, events ...store.DDLEvent) {
		t.Helper()
		x := r
		for _, event := range events {
			x.Intent = event.Value
			x.addBoardEvent(event)
		}
		x.resolveStatus(boardGroup{})
		x.resolveCompleteness()
		x.applyHistoricalIntent(idx(events...).historicalIntents()[r.TestTicketID], live)
		b.Data = []releaseRow{x}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/?status="+want, nil)
		b.paginate(c)
		if x.status() != want || x.Completeness != complete || b.Total != 1 || b.Scanned != 1 || b.Counts[want] != 1 || b.CompletenessCounts[complete] != 1 || (want != "待核实" && b.Counts["待核实"] != 0) || x.ProdScope != 0 || x.ProdDone != 0 || !x.Review || !strings.Contains(x.Reasons[0], "SQL") || x.Auto != "待核实" {
			t.Fatal(want, x.status(), x.Auto, x.Completeness, b.Counts, b.CompletenessCounts)
		}
	}
	project("待核实", "待核实", true)
	project("已废弃", "完整", true, e)
	project("待核实", "待核实", false, e)
	restore := e
	restore.Value = ""
	project("待核实", "待核实", true, e, restore)
	ordinary := e
	ordinary.Handling = nil
	project("待核实", "完整", true, e, ordinary)
	for _, intent := range []string{"仅测试", "暂缓"} {
		e.Value = intent
		expected := "完整"
		if intent == "暂缓" {
			expected = "待核实"
		}
		project(intent, expected, true, e)
	}
	r.Review = false
	r.Intent = "暂缓"
	r.resolveStatus(boardGroup{})
	r.resolveCompleteness()
	r.applyHistoricalIntent(e.Handling, true)
	if r.status() != "暂缓" || r.Completeness != "不完整" || r.Auto != testCompleted {
		t.Fatal("deferred test must remain open", r.status(), r.Completeness, r.Auto)
	}
	r.Intent, r.IntentStatus, r.ProdScope, r.ProdDone = "已废弃", "", 1, 1
	r.ProdTickets = []prodTicket{{Status: store.StatusExecuted}}
	r.resolveStatus(boardGroup{})
	r.resolveCompleteness()
	r.applyHistoricalIntent(e.Handling, true)
	if r.status() != "已上线" || r.IntentStatus != "" || r.ProdDone != 1 {
		t.Fatal("covered production hidden")
	}
}
