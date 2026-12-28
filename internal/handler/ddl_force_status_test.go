package handler

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"github.com/gin-gonic/gin"
)

func forceFixture(review bool, events ...store.DDLEvent) (*releaseBoard, releaseEditRequest) {
	b, r := historyFixture()
	r.serviceTenantActive = true
	r.ProdScope = 5
	r.Databases = nil
	for i := 0; i < 5; i++ {
		r.Databases = append(r.Databases, releaseDB{Env: fmt.Sprint(i), RegisteredID: fmt.Sprint(i), DBName: "db_sc_knowledge"})
	}
	r.TestTickets[0].TicketNo = "Tfbb778911e14"
	if review {
		r.Review = true
		r.Reasons = []string{"测试与生产 SQL 或分库规则不一致，请对比工单"}
		r.TestTickets[0].TicketNo = "T3493efd964de"
	}
	for _, e := range events {
		r.addBoardEvent(e)
	}
	r.resolveStatus(boardGroup{})
	r.resolveCompleteness()
	b.Data = []releaseRow{r}
	return b, releaseEditRequest{Kind: "force_status", Tenant: "A", Test: "test", Basis: r.Basis, Confirmed: true, Reason: "  历史发布核查 ", Value: "已上线", Evidence: "发布记录 A1", RequestID: strings.Repeat("a", 32)}
}

func TestOfflineDDLForceLifecycle(t *testing.T) {
	a := store.TicketReviewActor{TenantID: "A", Username: "admin", UserID: "admin-id", Impersonating: true}
	for _, review := range []bool{false, true} {
		b, req := forceFixture(review)
		auto, complete := awaitingProdTicket, "不完整"
		if review {
			auto, complete = "待核实", "待核实"
		}
		req.Batch = true
		if !req.validForce() || !b.Data[0].statusProtected() || b.Data[0].status() != auto {
			t.Fatal(req)
		}
		e, seq, ok := req.forceEvent(a, b)
		if !ok || seq != 0 || e.Kind != "status_override" || e.Previous != auto || e.Reason != "历史发布核查" || len(e.Scope) != 5 || e.ForceStatus.Version != 0 || !e.ForceStatus.Batch {
			t.Fatal(e)
		}
		e.Seq = 11
		b, next := forceFixture(review, e)
		r := b.Data[0]
		b.setForceRights(&r, "A", true, false)
		if !r.CanForceStatus || !r.CanResetForceStatus || r.status() != "已上线" || r.Auto != auto || r.Completeness != complete || r.ProdDone != 0 || r.ProdScope != 5 || len(r.ProdTickets) > 0 || r.historyEligible() || r.TestTickets[0].Status != store.StatusExecuted || review != r.Review || review != (len(r.Reasons) > 0) {
			t.Fatal(r)
		}
		data, _ := json.Marshal(r.Events)
		if strings.Contains(string(data), "admin-id") || strings.Contains(string(data), "request_id") || strings.Contains(string(data), "digest") || !strings.Contains(string(data), "发布记录 A1") || e.ForceStatus.ActorID != "admin-id" {
			t.Fatal(string(data))
		}
		if _, _, ok := req.forceEvent(a, b); ok {
			t.Fatal("accepted stale basis")
		}
		if _, _, ok := next.forceEvent(a, b); ok {
			t.Fatal("duplicate conclusion")
		}
		next.Value = "部分执行"
		if next.validForce() {
			t.Fatal("missing scope")
		}
		next.Completed = "北京"
		next.Batch = true
		if _, _, ok := next.forceEvent(a, b); ok {
			t.Fatal("batch overwrote override")
		}
		next.Batch = false
		if _, _, ok := next.forceEvent(a, b); !ok || !next.validForce() {
			t.Fatal("readjust")
		}
		next.Kind, next.Value, next.Completed, next.Evidence = "force_status_reset", "", "", ""
		reset, seq, ok := next.forceEvent(a, b)
		if !ok || !next.validForce() || seq != 11 || reset.Kind != "status_reset" || reset.Previous != "已上线" || reset.Value != auto {
			t.Fatal(reset)
		}
		reset.Seq = 12
		b, _ = forceFixture(review, e, reset)
		r = b.Data[0]
		if r.status() != auto || r.lastForced || r.lastOverride || r.Completeness != complete || r.historyEligible() == review {
			t.Fatal("restore", r)
		}
		e.ForceStatus.StableBasis = "outdated"
		b, next = forceFixture(review, e)
		r = b.Data[0]
		b.setForceRights(&r, "A", true, false)
		if r.status() != "待核实" || r.ResetAuto != auto || !r.CanResetForceStatus || !r.statusProtected() || !strings.Contains(strings.Join(r.Reasons, ""), "已变化") {
			t.Fatal("stale evidence", r)
		}
		next.Kind, next.Value, next.Evidence = "force_status_reset", "", ""
		if reset, _, ok := next.forceEvent(a, b); !ok || reset.Value != auto {
			t.Fatal("latest auto after reset", reset)
		}
	}
}

func TestOfflineDDLForceBoundaries(t *testing.T) {
	for _, mode := range []string{"foreign", "unknown", "moved", "restricted", "published", "linked", "production", "change", "intent", "referenced", "blocked", "nonexecuted", "notest", "noscope", "nonadmin", "disabled", "notregistered", "inprogress"} {
		b, _ := forceFixture(true)
		r := &b.Data[0]
		tid := "A"
		switch mode {
		case "foreign":
			tid = "B"
		case "unknown":
			tid = ""
		case "moved":
			b.instanceOwners["testA"] = "B"
		case "restricted":
			r.Restricted = true
		case "linked":
			r.ProdTickets = []prodTicket{{TicketID: "p"}}
		case "production":
			r.Kind = "prod"
		case "change":
			r.Change = &store.DDLChange{}
		case "intent":
			r.Intent = "仅测试"
		case "referenced":
			r.Referenced = true
		case "blocked":
			b.blockedHistory = map[string]bool{"test": true}
		case "nonexecuted":
			r.TestTickets[0].Status = store.StatusFailed
		case "notest":
			r.TestTickets = nil
		case "noscope":
			r.ProdScope = 0
		case "disabled":
			r.serviceTenantActive = false
		case "notregistered":
			r.members[0].DatabaseID = "missing"
		case "inprogress":
			r.forceBlocked = true
		}
		b.setForceRights(r, tid, mode != "nonadmin", mode == "published")
		if r.CanForceStatus || r.CanResetForceStatus || r.ForceSwitch != (mode == "foreign") {
			t.Fatal(mode)
		}
		if (mode == "linked" || mode == "production" || mode == "change" || mode == "intent" || mode == "noscope") && r.statusProtected() {
			t.Fatal("ordinary correction lost", mode)
		}
	}
	b, _ := forceFixture(false)
	user := b.forViewer()
	b.setForceRights(&user.Data[0], "A", true, false)
	if b.Data[0].CanForceStatus || !user.Data[0].CanForceStatus || user.Data[0].Writable || user.Correct || user.Manage {
		t.Fatal("cache/privilege expansion")
	}
	for _, imp := range []bool{false, true} {
		c, _ := ticketReviewContext(store.ReviewBuiltinAdmin, "admin", imp)
		if !forceSession(c, historyAdmin(c, historyAuthorityStub{reviewRoleStub{store.ReviewBuiltinAdmin}, true})) {
			t.Fatal(imp)
		}
	}
	for _, kind := range []string{"force_status", "force_status_reset"} {
		for _, name := range []string{"member", "admin"} {
			c, w := ticketReviewContext("", name, true)
			if name == "admin" {
				c.Set(middleware.CtxAuthKind, "pat")
			}
			c.Request = httptest.NewRequest("POST", "/tickets/ddl-release-events", strings.NewReader(`{"kind":"`+kind+`","reason":"r","tenant_id":"B","admin":true}`))
			(&TicketHandler{}).EditDDLRelease(c)
			if w.Code != 403 {
				t.Fatal(kind, w.Code)
			}
		}
	}
}

func TestOfflineDDLForceValidation(t *testing.T) {
	for _, edit := range []func(*releaseEditRequest){
		func(x *releaseEditRequest) { x.Reason = "   " }, func(x *releaseEditRequest) { x.Confirmed = false },
		func(x *releaseEditRequest) { x.Value = "审批通过" }, func(x *releaseEditRequest) { x.Value = "执行成功" },
		func(x *releaseEditRequest) { x.Evidence = " " }, func(x *releaseEditRequest) { x.RequestID = "replay" },
		func(x *releaseEditRequest) { x.Evidence = "a\x00b" }, func(x *releaseEditRequest) { x.Targets = []string{"x"} },
		func(x *releaseEditRequest) {
			x.Kind = "force_status_reset"
			x.Batch = true
			x.Value = ""
			x.Evidence = ""
		},
	} {
		_, r := forceFixture(true)
		edit(&r)
		if r.validForce() {
			t.Fatal(r)
		}
	}
	for _, v := range []string{"待核实", "未上线"} {
		_, r := forceFixture(false)
		r.Value, r.Evidence = v, ""
		if !r.validForce() {
			t.Fatal(v)
		}
	}
}

func TestOfflineDDLForcePages(t *testing.T) {
	b, _ := forceFixture(false)
	sample := b.Data[0]
	b.Data = nil
	for i := 0; i < 118; i++ {
		r := sample
		if i < 8 {
			r.Override = "已上线"
		}
		b.Data = append(b.Data, r)
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/?status=待提交生产单&page=7", nil)
	b.paginate(c)
	if b.Page != 6 || len(b.Data) != 10 || b.Counts[awaitingProdTicket] != 110 || b.Counts["已上线"] != 8 || b.CompletenessCounts["不完整"] != 110 {
		t.Fatal(b.Page, b.Counts, b.CompletenessCounts)
	}
}

func TestOfflineDDLForceOrdinaryGuard(t *testing.T) {
	for _, review := range []bool{false, true} {
		b, req := forceFixture(review)
		r := b.Data[0]
		for _, kind := range []string{"status_override", "status_reset"} {
			req.Kind = kind
			var event store.DDLEvent
			if code, _ := prepareOrdinaryCorrection(&r, req, &event); code != 403 || event.Value != "" {
				t.Fatal("legacy bypass", kind, code)
			}
			ordinary := r
			ordinary.ProdTickets = []prodTicket{{TicketID: "prod", Status: store.StatusExecuted}}
			if code, _ := prepareOrdinaryCorrection(&ordinary, req, &event); code != 0 || event.Basis != r.evidenceKey || event.ForceStatus != nil {
				t.Fatal("ordinary correction", kind, code)
			}
			ordinary.lastForced = true
			if code, _ := prepareOrdinaryCorrection(&ordinary, req, &event); code != 403 {
				t.Fatal("previous force", kind, code)
			}
			ordinary.lastForced = false
			ordinary.Basis = "new"
			if code, _ := prepareOrdinaryCorrection(&ordinary, req, &event); code != 409 {
				t.Fatal("stale ordinary", code)
			}
		}
	}
}

func TestOfflineDDLForceEvidence(t *testing.T) {
	b, req := forceFixture(false)
	actor := store.TicketReviewActor{TenantID: "A", Username: "admin", UserID: "admin-id"}
	e, _, ok := req.forceEvent(actor, b)
	if !ok {
		t.Fatal("initial preview")
	}
	e.Seq = 1
	renamed, _ := forceFixture(false)
	r := &renamed.Data[0]
	r.Databases[0].InstanceName = "new display label"
	r.addBoardEvent(e)
	r.resolveStatus(boardGroup{})
	if r.Override != "已上线" || r.ProdDone != 0 {
		t.Fatal("display name invalidated evidence", r)
	}
	for _, mode := range []string{"version", "target", "production", "pending"} {
		b, _ = forceFixture(false)
		r := &b.Data[0]
		switch mode {
		case "version":
			r.members[0].CurrentVersionNo++
		case "target":
			r.Databases[0].RegisteredID = "new-db"
		case "production":
			r.ProdTickets = []prodTicket{{TicketID: "new-prod", Status: store.StatusRunning}}
		case "pending":
			r.forceBlocked = true
		}
		r.resolveStatus(boardGroup{})
		if _, _, ok := req.forceEvent(actor, b); ok {
			t.Fatal(mode, "stale preview")
		}
		r.addBoardEvent(e)
		r.resolveStatus(boardGroup{})
		b.setForceRights(r, "A", true, false)
		if r.Override != "" || r.status() != "待核实" || !r.CanResetForceStatus {
			t.Fatal(mode, r)
		}
		if mode == "production" && (r.ResetAuto != "执行中" || r.CanForceStatus) {
			t.Fatal("new production must only permit restore", r)
		}
	}
}

func TestOfflineDDLForceMismatch(t *testing.T) {
	test := releaseSideOf(ticketenv.CodeTest, "test", "SELECT 'A'", "1", "user", "", "db_sc_knowledge", "")
	test.issue.TenantID = "A"
	prod := test
	prod.issue.ID, prod.group, prod.issue.SQLContent = "prod", ticketenv.CodeProd, "SELECT 'a'"
	for _, status := range []string{store.StatusExecuted, store.StatusPending, store.StatusScheduled, store.StatusRunning} {
		prod.issue.Status = status
		rows := []releaseSide{test, prod}
		gs := newBoardIndex(rows, nil, nil).groups(rows)
		if len(gs) != 1 || len(gs[0].prods) != 0 || !gs[0].review || gs[0].pendingMismatch != (status != store.StatusExecuted) {
			t.Fatal(status, gs)
		}
	}
}
