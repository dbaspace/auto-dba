package handler

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"auto-dba/internal/ticketver"
	"github.com/gin-gonic/gin"
)

const schedulerDDL = `CREATE TABLE IF NOT EXISTS tbl_schedule_position_presets (
    company_id bigint NOT NULL,
    user_id bigint NOT NULL,
    revision bigint NOT NULL,
    preferences jsonb NOT NULL,
    PRIMARY KEY (company_id, user_id)
);
COMMENT ON TABLE tbl_schedule_position_presets IS 'Private scheduling display preferences for a tenant user';
COMMENT ON COLUMN tbl_schedule_position_presets.company_id IS 'Authenticated company owning the positions';
COMMENT ON COLUMN tbl_schedule_position_presets.user_id IS 'Authenticated user owning the personal presets';
COMMENT ON COLUMN tbl_schedule_position_presets.revision IS 'Optimistic concurrency version, starting at one';
COMMENT ON COLUMN tbl_schedule_position_presets.preferences IS 'Named position ID orders and active personal selection';`

func TestOfflineDDLOrderedHistory(t *testing.T) {
	raw := schedulerDDL
	lines := strings.Split(raw, ";\n")
	swapped := slices.Clone(lines)
	swapped[1], swapped[2] = swapped[2], swapped[1]
	if compareHistorySQL(raw, raw) != "逐句一致 6/6" {
		t.Fatal(compareHistorySQL(raw, raw))
	}
	spaced := strings.Replace(raw, "company_id bigint", "company_id   bigint", 1)
	if sameDDLText(raw, spaced) || compareHistorySQL(raw, spaced) != "逐句一致 6/6" {
		t.Fatal("format comparison")
	}
	for _, other := range []string{strings.Replace(raw, "Private", "private", 1), strings.Join(swapped, ";\n"), strings.Join(lines[:5], ";\n"), raw + lines[1] + ";", strings.Replace(raw, "company_id", "company_ID", 1), "$$"} {
		if compareHistorySQL(raw, other) == "逐句一致 6/6" {
			t.Fatal(other)
		}
	}
	b, r := historyFixture()
	b.Data = b.Data[:4]
	r.members[0].BizServiceID = "old"
	r.members[0].Correction = &store.ServiceBasis{IDs: "scheduler-ai"}
	p := &b.Data[2]
	p.ProdDone = 1
	p.members[0].BizServiceID = "scheduler-ai"
	p.independent = true
	p.ProdTickets = []prodTicket{{TicketID: p.TestTicketID, TicketNo: p.members[0].TicketNo}}
	r.unlinked = map[string]bool{p.TestTicketID: true}
	items, _, _ := b.historyCandidates(r, historyQuery{}, nil)
	if items[0].ID != p.TestTicketID || len(items[0].Notes) != 3 {
		t.Fatal(items)
	}
	r.leads = []string{p.TestTicketID}
	b.Data[0] = r
	visible := b.forViewer()
	visible.describeHistory(true)
	if len(visible.Data[0].HistoryMatches) != 1 || len(r.HistoryMatches) != 0 {
		t.Fatal("viewer projection")
	}
	b.instanceOwners["prodA"] = "shared"
	_, _, why := b.historyCandidates(r, historyQuery{No: "Plast"}, nil)
	if !strings.Contains(why, "共享实例") {
		t.Fatal(why)
	}
	p.Restricted = true
	b.describeHistory(true)
	_, _, hidden := b.historyCandidates(r, historyQuery{No: "Plast"}, nil)
	_, _, missing := b.historyCandidates(r, historyQuery{No: "absent"}, nil)
	if hidden != missing || len(b.Data[0].HistoryMatches) != 0 {
		t.Fatal("hidden ticket disclosure")
	}
}

func schedulerSide(id, group, svc string) releaseSide {
	t := store.ReleaseDDL{TenantID: "schema", ID: id, TicketNo: id, InstanceID: id, DatabaseID: id, DBName: "db_scheduler", Status: store.StatusExecuted, CurrentVersionNo: 1, Submitter: "testmh", BizServiceID: svc}
	return releaseSide{issue: t, engine: "postgres", group: group, sha: ticketver.LogicalSHA("ddl", schedulerDDL, ""), textKey: boardTextKey(schedulerDDL)}
}

func TestOfflineDDLRepairAndIsolation(t *testing.T) {
	test := schedulerSide("T55425a7bbc43", ticketenv.CodeTest, "old")
	prod := schedulerSide("Ta8dacac9f151", ticketenv.CodeProd, "scheduler-ai")
	rows := []releaseSide{test, prod}
	targets := []releaseTarget{{ID: prod.issue.ID, Tenant: "schema", Engine: "postgres", Instance: prod.issue.ID, DB: "db_scheduler", Env: "singapore", Name: "sg-prod-common"}}
	link := store.DDLEvent{TestID: test.issue.ID, TenantID: "schema", ProdID: prod.issue.ID, Kind: "link", HistoryActorID: "admin-id"}
	idx := newBoardIndex(rows, targets, nil)
	if len(idx.allGroups(rows)) != 2 {
		t.Fatal("a display-only service correction must not merge rows")
	}
	idx = newBoardIndex(rows, targets, []store.DDLEvent{link})
	groups := idx.allGroups(rows)
	if len(groups) != 1 || len(groups[0].prods) != 1 {
		t.Fatal(groups)
	}
	g := groups[0]
	scope, problem := idx.scope(test, g.prods)
	if problem != "" {
		t.Fatal(problem)
	}
	for _, landed := range []bool{true, false} {
		evidence := boardEvidence{revisions: map[[4]string]bool{{prod.issue.ID, prod.issue.ID, "db_scheduler", prod.sha}: landed}}
		r := evidence.releaseRowFromGroup(g.releaseGroup, scope)
		r.Kind = "test"
		r.TestTickets[0].Status = store.StatusExecuted
		r.ProdTickets[0].Status = store.StatusExecuted
		r.resolveStatus(g)
		r.resolveCompleteness()
		if r.ProdScope != 1 || (r.ProdDone == 1) != landed || (r.status() == "已上线") != landed || r.Completeness != "完整" {
			t.Fatal(r)
		}
	}
	link.Kind = "unlink"
	if len(newBoardIndex(rows, targets, []store.DDLEvent{link}).allGroups(rows)) != 2 {
		t.Fatal("unlink")
	}
	test.issue.BizServiceID = prod.issue.BizServiceID
	good := test
	good.issue.ID = "good"
	rows = []releaseSide{test, good, prod}
	remove := store.DDLEvent{TenantID: "schema", TestID: test.issue.ID, Kind: "intent", Value: "已废弃", Handling: &store.DDLHandling{Action: "remove", Original: "schema"}}
	idx = newBoardIndex(rows, targets, []store.DDLEvent{remove})
	normal, isolated := separateRemoved(rows, idx.currentHandling())
	groups = idx.allGroups(normal)
	if len(isolated) != 1 || len(groups) != 1 || groups[0].tests[0].issue.ID != "good" || len(groups[0].prods) != 1 {
		t.Fatal("removed row swallowed a valid match", groups)
	}
	restore := remove
	restore.Handling = &store.DDLHandling{Action: "restore", Original: "schema"}
	normal, isolated = separateRemoved(rows, newBoardIndex(rows, targets, []store.DDLEvent{remove, restore}).currentHandling())
	if len(isolated) != 0 || len(normal) != 3 {
		t.Fatal("restore")
	}
	remove.Handling = nil
	idx = newBoardIndex([]releaseSide{test, prod}, targets, []store.DDLEvent{remove})
	normal, isolated = separateRemoved([]releaseSide{test, prod}, idx.currentHandling())
	if len(isolated) > 0 || len(idx.allGroups(normal)) != 1 {
		t.Fatal("ordinary discard must retain previous grouping")
	}
}

func TestOfflineDDLTrackingAndRecovery(t *testing.T) {
	b, _ := forceFixture(true)
	r := b.Data[0]
	r.ProdScope = 0
	r.Databases = nil
	r.members[0].CurrentVersionNo = 1
	r.TestTicketNo = "Td559dd51faed"
	o := store.DDLOwnership{Recipient: "B", Targets: []store.DDLRegistration{{ID: "X", Owner: "B", AuditID: "secret"}}}
	a := store.TicketReviewActor{Username: "admin", UserID: "admin-id", TenantID: "B"}
	req := caseRequest{Action: "verify", Reason: "核对记录", Confirmed: true, AllTargets: true, Request: strings.Repeat("1", 32), Basis: strings.Repeat("a", 64)}
	if !req.valid() {
		t.Fatal("invalid request")
	}
	for _, w := range []string{"A", "C"} {
		if actions, _ := b.caseActions(r, w, o, false); len(actions) != 0 {
			t.Fatal(w)
		}
	}
	if actions, _ := b.caseActions(r, "B", o, false); !slices.Contains(actions, "verify") {
		t.Fatal(actions)
	}
	e := r.handlingEvent(a, req, o)
	current := r
	current.applyHandling(e.Handling, true)
	if current.status() != "待核实" || current.Closed || current.Tracking != verifiedLabel {
		t.Fatal(current)
	}
	req.Action = "close"
	if req.valid() {
		t.Fatal("accepted missing handoff")
	}
	req.EndConfirmed = true
	req.Difference = "差异已确认"
	req.Handoff = "已交接"
	if !req.valid() {
		t.Fatal("valid handoff rejected")
	}
	e = r.handlingEvent(a, req, o)
	current = r
	current.applyHandling(e.Handling, true)
	current.addBoardEvent(e)
	raw, _ := json.Marshal(current)
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "admin-id") || current.status() != transferredLabel || current.Auto != "待核实" || !current.Review || current.ProdDone != 0 {
		t.Fatal(string(raw))
	}
	if actions, _ := b.caseActions(current, "B", o, false); !slices.Equal(actions, []string{"undo"}) {
		t.Fatal(actions)
	}
	for _, live := range []bool{false, true} {
		stale := r
		if live {
			stale.leads = []string{"later"}
		}
		stale.applyHandling(e.Handling, live)
		if stale.Closed || stale.status() != "待核实" {
			t.Fatal("stale decision")
		}
		if actions, _ := b.caseActions(stale, "B", o, false); live && slices.Contains(actions, "close") {
			t.Fatal("production conflict")
		}
	}
	o.Recipient = ""
	o.Targets[0].Owner = "A"
	o.Targets[0].InstanceOwner = "A"
	if actions, _ := b.caseActions(r, "B", o, false); len(actions) > 0 {
		t.Fatal("switch alone")
	}
	for _, intent := range []string{"", "已废弃"} {
		r.Intent = intent
		if actions, _ := b.caseActions(r, "A", o, false); !slices.Contains(actions, "remove") {
			t.Fatal(actions)
		}
		if actions, _ := b.caseActions(r, "A", o, true); len(actions) > 0 {
			t.Fatal("foreign reference")
		}
		req.Action = "remove"
		a.TenantID = "A"
		e = r.handlingEvent(a, req, o)
		current = r
		current.applyHandling(e.Handling, false)
		current.Intent = e.Value
		req.Action = "restore"
		if actions, _ := b.caseActions(current, "A", o, false); !slices.Equal(actions, []string{"restore"}) || current.handlingEvent(a, req, o).Value != intent {
			t.Fatal("lost prior intent")
		}
	}
}

func TestOfflineDDLRemovedCounts(t *testing.T) {
	b, _ := forceFixture(false)
	r := b.Data[0]
	r.TestTicketNo = "T4d1be044ef07"
	r.TestTickets[0].TicketNo = r.TestTicketNo
	b.Data[0] = r
	for i := 1; i < 8; i++ {
		b.Data = append(b.Data, releaseRow{Kind: "test", Auto: awaitingProdTicket, Completeness: "不完整", TestTickets: []prodTicket{{TicketNo: "Tother"}}})
	}
	page := func(admin bool, tid, ticket string) *releaseBoard {
		v := b.forViewer()
		v.filterRemoved(tid, ticket, admin)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/?ticket="+ticket, nil)
		v.paginate(c)
		return v
	}
	if page(false, "A", "").Total != 8 {
		t.Fatal("before")
	}
	b.Data[0].applyHandling(&store.DDLHandling{Action: "remove"}, false)
	for _, tc := range []struct {
		admin       bool
		tid, ticket string
		count       int
	}{
		{true, "A", "", 7}, {false, "A", r.TestTicketNo, 0}, {true, "B", r.TestTicketNo, 0}, {true, "A", "T4d1", 0}, {true, "A", r.TestTicketNo, 1},
	} {
		v := page(tc.admin, tc.tid, tc.ticket)
		if v.Total != tc.count || tc.ticket == "" && (v.Counts[awaitingProdTicket] != 7 || v.CompletenessCounts["不完整"] != 7) {
			t.Fatal(tc, v.Total, v.Counts)
		}
	}
	b.Data[0] = r
	if page(true, "A", "").Counts[awaitingProdTicket] != 8 {
		t.Fatal("after")
	}
}

func TestOfflineDDLDiscardCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		intents              []string
		review, landed       bool
		status, completeness string
		eligible             bool
	}{
		{"normal", nil, false, false, awaitingProdTicket, "不完整", true},
		{"discarded", []string{"已废弃"}, false, false, "已废弃", "完整", false},
		{"reset", []string{"已废弃", ""}, false, false, awaitingProdTicket, "不完整", true},
		{"review", []string{"已废弃"}, true, false, "待核实", "完整", false},
		{"production proof", []string{"已废弃"}, false, true, "已上线", "完整", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, r := historyFixture()
			for _, intent := range tc.intents {
				r.Intent = intent
				r.addBoardEvent(store.DDLEvent{TestID: r.TestTicketID, TenantID: r.TenantID, Kind: "intent", Value: intent})
			}
			r.Review = tc.review
			if tc.landed {
				r.ProdTickets = []prodTicket{{TicketID: "P", Status: store.StatusExecuted}}
				r.ProdDone = 1
			}
			r.resolveStatus(boardGroup{})
			r.resolveCompleteness()
			if r.Removed || r.ProdScope != 1 || (r.ProdDone == 1) != tc.landed || r.status() != tc.status || r.Completeness != tc.completeness || r.historyEligible() != tc.eligible {
				t.Fatal(r)
			}
		})
	}
}

func TestOfflineDDLTransferCounts(t *testing.T) {
	for _, review := range []bool{true, false} {
		b, _ := forceFixture(review)
		r := b.Data[0]
		r.members[0].CurrentVersionNo = 1
		o := store.DDLOwnership{Recipient: "B", Targets: []store.DDLRegistration{{ID: "prod", Owner: "B", AuditID: "confirmed", Production: true}}}
		actor := store.TicketReviewActor{Username: "admin", UserID: "id", TenantID: "B"}
		var history []store.DDLEvent
		for _, action := range []string{"verify", "close", "undo"} {
			history = append(history, r.handlingEvent(actor, caseRequest{Action: action, Handoff: "已交接", Difference: "已核对"}, o))
			idx := newBoardIndex([]releaseSide{{issue: r.members[0], group: ticketenv.CodeTest}}, nil, history)
			current := r
			current.applyHandling(idx.currentHandling()[r.TestTicketID], true)
			view := releaseBoard{Data: []releaseRow{current}}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("GET", "/", nil)
			view.paginate(c)
			if view.Total != 1 || len(view.Data) != 1 || view.Data[0].TenantID != r.TenantID || view.Data[0].ProdDone != r.ProdDone || view.Data[0].ProdScope != r.ProdScope || view.CompletenessCounts[r.Completeness] != 1 {
				t.Fatal(action, view)
			}
			if (view.Counts[r.Auto] == 0) != (action == "close") || (view.Counts[transferredLabel] == 1) != (action == "close") {
				t.Fatal(action, view.Counts)
			}
		}
		r.forceBlocked = true
		r.Reasons = []string{invalidProductionMapping}
		if actions, _ := b.caseActions(r, "B", o, false); !slices.Contains(actions, "close") {
			t.Fatal(actions)
		}
		r.Reasons = append(r.Reasons, "其他冲突")
		if actions, _ := b.caseActions(r, "B", o, false); slices.Contains(actions, "close") {
			t.Fatal(actions)
		}
	}
}
