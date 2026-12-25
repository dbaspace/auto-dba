package handler

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"github.com/gin-gonic/gin"
)

func historyFixture() (*releaseBoard, releaseRow) {
	src := store.ReleaseDDL{TenantID: "A", ID: "test", TicketNo: "T00", CreatedAt: "2026-10-31T16:00:00Z", Submitter: "a", DBName: "shop", DatabaseID: "X", InstanceID: "testA", Status: store.StatusExecuted}
	test := releaseRow{Kind: "test", TenantID: "A", TestTicketID: "test", TestCreatedAt: src.CreatedAt, TestTickets: []prodTicket{{Status: src.Status, TicketID: src.ID}}, members: []store.ReleaseDDL{src}, Engine: "pg", sqlKey: "same", LogicalSHA: "sha", Auto: awaitingProdTicket, Completeness: "不完整", ProdScope: 1, Databases: []releaseDB{{InstanceID: "prodA", DBName: "shop", RegisteredID: "Y"}}}
	b := &releaseBoard{Data: []releaseRow{test}, owners: map[string]string{"testA\x00shop": "A", "prodA\x00shop": "A"}, instanceOwners: map[string]string{"testA": "A", "prodA": "A"}, registered: map[string]string{"testA\x00shop": "X", "prodA\x00shop": "Y"}, Targets: []releaseTarget{{ID: "Y", Tenant: "A", Engine: "pg", Instance: "prodA", DB: "shop", Env: "production"}}}
	add := func(id, at, tenant, user string) {
		p := store.ReleaseDDL{ID: id, TenantID: tenant, InstanceID: "prodA", DBName: "shop", DatabaseID: "Y", TicketNo: "P" + id, CreatedAt: at, Submitter: user}
		b.Data = append(b.Data, releaseRow{Kind: "prod", TestTicketID: id, TenantID: tenant, Engine: "pg", sqlKey: "same", LogicalSHA: "sha", members: []store.ReleaseDDL{p}})
	}
	add("first", src.CreatedAt, "A", "a")
	add("last", "2026-11-01T15:59:59Z", "A", "a")
	add("next", "2026-11-01T16:00:00Z", "A", "b")
	add("foreign", src.CreatedAt, "B", "a")
	add("old", "2024-01-01T00:00:00Z", "A", "b")
	for i := range 1001 {
		add(fmt.Sprint(i), "2026-12-03T12:00:00Z", "A", "b")
	}
	return b, test
}

func TestOfflineDDLHistorySearch(t *testing.T) {
	b, test := historyFixture()
	date, err := historyDate("2026-11-01")
	if err != nil {
		t.Fatal(err)
	}
	items, total, _ := b.historyCandidates(test, historyQuery{Page: 1, Start: date, End: date.AddDate(0, 0, 1)}, nil)
	if total != 2 || items[0].ID != "first" || items[1].ID != "last" {
		t.Fatalf("date boundary %+v", items)
	}
	items, total, _ = b.historyCandidates(test, historyQuery{Page: 101}, nil)
	if total != 1005 || len(items) != 5 || items[4].ID != "old" {
		t.Fatalf("lost historic ticket %v %v", total, items)
	}
	for _, id := range []string{"old", "first", "last", "next"} {
		items, total, _ = b.historyCandidates(test, historyQuery{No: "P" + id, User: "unknown", Start: time.Now()}, nil)
		if total != 1 || items[0].ID != id {
			t.Fatal("exact lookup", id)
		}
	}
	_, total, _ = b.historyCandidates(test, historyQuery{User: "a"}, nil)
	if total != 2 {
		t.Fatal("moved user", total)
	}
	_, total, _ = b.historyCandidates(test, historyQuery{}, []string{"first", "next", "foreign"})
	if total != 2 {
		t.Fatal("cross-tenant or hidden ticket", total)
	}
	b.blockedHistory = historyBlocks([]store.DDLEvent{{Kind: store.PublicationKind, ProdID: "next"}}, []store.DDLChange{{Prods: []string{"first"}}})
	_, total, _ = b.historyCandidates(test, historyQuery{}, []string{"first", "next", "foreign"})
	if total != 0 {
		t.Fatal("occupied ticket")
	}
	b.instanceOwners["prodA"] = "B"
	if _, total, _ = b.historyCandidates(test, historyQuery{}, nil); total != 0 {
		t.Fatal("moved instance")
	}
}

type historyAuthorityStub struct {
	reviewRoleStub
	platform bool
}

func (s historyAuthorityStub) UserIsPlatformAdmin(string) (bool, error) { return s.platform, nil }

func TestOfflineDDLHistoryAuthority(t *testing.T) {
	for _, imp := range []bool{false, true} {
		for _, tc := range []struct {
			name           string
			role           store.TicketReviewRole
			platform, want bool
		}{
			{"admin", store.ReviewBuiltinAdmin, true, true},
			{"admin", store.ReviewBuiltinAdmin, false, false},
			{"admin", "", true, false},
			{"admin", store.ReviewDBA, true, false},
			{"admin", store.ReviewWhitelist, true, false},
			{"other", store.ReviewBuiltinAdmin, true, false},
		} {
			c, _ := ticketReviewContext(tc.role, tc.name, imp)
			db := historyAuthorityStub{reviewRoleStub{tc.role}, tc.platform}
			if historyAdmin(c, db) != tc.want {
				t.Fatal(tc, imp)
			}
			c.Set(middleware.CtxClientType, "cli")
			if historyAdmin(c, db) {
				t.Fatal("accepted non-browser")
			}
			c.Set(middleware.CtxClientType, "browser")
			c.Set(middleware.CtxTenantID, "")
			if historyAdmin(c, db) {
				t.Fatal("accepted empty tenant")
			}
		}
	}
}
func TestOfflineDDLHistoryAccess(t *testing.T) {
	b, r := historyFixture()
	for _, name := range []string{"member", "admin"} {
		for _, method := range []string{"GET", "POST"} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(method, "/tickets/test/ddl-history-link", nil)
			c.Set(middleware.CtxUsername, name)
			c.Set(middleware.CtxAuthKind, "pat")
			(&TicketHandler{}).DDLHistoryLink(c)
			if w.Code != 403 {
				t.Fatal("token accepted")
			}
		}
	}
	r.setHistoryActions("A", "admin-id")
	if !r.HistoryLink || r.Writable || r.CanCreate {
		t.Fatal("unexpected capability expansion")
	}
	r.setHistoryActions("B", "admin-id")
	if r.HistoryLink || !r.HistorySwitch {
		t.Fatal("missing switch")
	}
	for _, edit := range []func(*releaseRow){
		func(r *releaseRow) { r.Intent = "仅测试" }, func(r *releaseRow) { r.Override = "已上线" }, func(r *releaseRow) { r.ProdScope = 0 }, func(r *releaseRow) { r.Restricted = true },
		func(r *releaseRow) { r.Change = &store.DDLChange{} }, func(r *releaseRow) { r.StatementTotal = 1 }, func(r *releaseRow) { r.ProdTickets = []prodTicket{{}} }, func(r *releaseRow) { r.Review = true },
	} {
		x := r
		edit(&x)
		if x.historyEligible() {
			t.Fatal("ineligible row")
		}
	}
	req := historyRequest{Kind: "link", IDs: []string{"a", "a"}, Basis: strings.Repeat("x", 64), Reason: "repair"}
	if req.valid(true) {
		t.Fatal("duplicate ids")
	}
	req.IDs = []string{"a"}
	req.Reason = " "
	if req.valid(true) {
		t.Fatal("blank reason")
	}
	req.Kind = "unlink"
	r.ProdTickets = []prodTicket{{TicketID: "a"}}
	link := store.DDLEvent{TenantID: "A", TestID: "test", ProdID: "a", Kind: "link", Actor: "admin", HistoryActorID: "account", Basis: "verified", Reason: "repair"}
	if !activeHistoryPairs([]store.DDLEvent{link})[[2]string{"test", "a"}] {
		t.Fatal("active repair not reserved")
	}
	undone := link
	undone.Kind = "unlink"
	if len(activeHistoryPairs([]store.DDLEvent{link, undone})) != 0 {
		t.Fatal("undone pair still reserved")
	}
	r.addBoardEvent(link)
	b.Data[0] = r
	if _, _, ok := historySource(b, "test", "A", "wrong", req); ok {
		t.Fatal("wrong actor")
	}
	if _, _, ok := historySource(b, "test", "A", "account", req); !ok {
		t.Fatal("valid undo")
	}
	if !historyReplay([]store.DDLEvent{link}, store.TicketReviewActor{UserID: "account", TenantID: "A"}, "test", historyRequest{IDs: []string{"a"}, Kind: "link", Basis: "verified", Reason: "repair"}) {
		t.Fatal("replay")
	}
	b.Data[0].addBoardEvent(store.DDLEvent{Kind: "unlink", ProdID: "a"})
	if _, _, ok := historySource(b, "test", "A", "account", req); ok {
		t.Fatal("second undo accepted")
	}
}

func TestOfflineDDLHistoryProjection(t *testing.T) {
	test := releaseSideOf(ticketenv.CodeTest, "test", "ALTER TABLE t ADD x int", "2026-11-01", "a", "svc-A", "shop", "")
	test.issue.TenantID = "A"
	p := test
	p.issue.ID = "prod"
	p.issue.BizServiceID = "svc-B"
	p.issue.Submitter = "b"
	p.group = ticketenv.CodeProd
	q := p
	q.issue.ID = "second"
	links := []store.DDLEvent{{Kind: "link", TenantID: "A", TestID: "test", ProdID: "prod"}, {Kind: "link", TenantID: "A", TestID: "test", ProdID: "second"}}
	simulate := func() releaseRow {
		rows := []releaseSide{test, p, q}
		g := newBoardIndex(rows, nil, links).groups(rows)[0]
		r := (&boardEvidence{}).releaseRowFromGroup(g.releaseGroup, []prodDB{{InstanceID: "i", DBName: "shop"}})
		r.Kind = "test"
		r.Review = g.review
		r.resolveStatus(g)
		r.resolveCompleteness()
		return r
	}
	if r := simulate(); len(r.ProdTickets) != 2 || r.Completeness != "完整" || r.Auto != "历史已执行" || r.ProdDone != 0 {
		t.Fatalf("historical %+v", r)
	}
	links = append(links, store.DDLEvent{Kind: "unlink", TenantID: "A", TestID: "test", ProdID: "second"})
	if r := simulate(); len(r.ProdTickets) != 1 {
		t.Fatal("removed wrong relationship")
	}
	p.issue.CurrentVersionNo = 1
	if r := simulate(); r.Auto != "生产已执行" {
		t.Fatal("missing evidence", r.Auto)
	}
	for status, want := range map[string]string{store.StatusFailed: "执行失败", store.StatusPending: "待审批", store.StatusCanceled: "已取消", store.StatusRejected: "已拒绝"} {
		p.issue.Status = status
		if r := simulate(); r.Auto != want || r.Completeness != "完整" || r.ProdDone != 0 {
			t.Fatal(status, r.Auto)
		}
	}
	p.issue.SQLContent = "ALTER TABLE t ADD y int"
	if r := simulate(); r.Auto != "待核实" || r.Completeness != "待核实" {
		t.Fatal("SQL difference hidden")
	}
	links = append(links, store.DDLEvent{Kind: "unlink", TenantID: "A", TestID: "test", ProdID: "prod"})
	if r := simulate(); r.Auto != awaitingProdTicket {
		t.Fatal("undo", r.Auto)
	}
}
