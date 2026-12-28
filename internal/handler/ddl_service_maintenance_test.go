package handler

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

func TestOfflineDDLServiceEntry(t *testing.T) {
	for _, tc := range []struct {
		kind, client, method, body string
		code                       int
	}{
		{"jwt", "browser", "GET", "", 404},
		{"jwt", "", "GET", "", 404},
		{"jwt", "browser", "POST", `{"ticket_no":"T46ce81ccbe98","service_ids":[]}`, 400},
		{"jwt", "browser", "POST", `{"ticket_no":"invalid","service_ids":["s"]}`, 404},
		{"jwt", "cli", "POST", "", 403},
		{"pat", "browser", "GET", "", 403},
		{"", "browser", "GET", "", 403},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(tc.method, "/tickets/ddl-service-maintenance?ticket_no=T46ce", strings.NewReader(tc.body))
		c.Set(middleware.CtxAuthKind, tc.kind)
		c.Set(middleware.CtxClientType, tc.client)
		c.Set(middleware.CtxUserID, "U")
		c.Set(middleware.CtxUsername, "keeplus")
		c.Set(middleware.CtxTenantID, "A")
		(&TicketHandler{}).DDLServiceMaintenance(c)
		if w.Code != tc.code || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") || strings.Contains(w.Body.String(), "T46ce") {
			t.Fatal(tc, w.Code, w.Body.String())
		}
	}
}

func TestOfflineDDLServiceAuditRedaction(t *testing.T) {
	row := releaseRow{members: []store.ReleaseDDL{{ID: "issue", TicketNo: "T46ce81ccbe98"}}}
	e := store.DDLEvent{Kind: store.ServiceEditKind, TestID: "issue", Actor: "keeplus", Reason: "调整", Basis: "secret",
		Previous: "old-id", Value: "new-id", Services: map[string]string{"new-id": "新服务"},
		Edit: &store.ServiceEdit{ActorID: "private-id", RequestID: "request-id", Before: map[string]string{"old-id": "旧服务"}}}
	row.addBoardEvent(e)
	p := &store.Publication{ServiceBasis: &store.ServiceBasis{Rule: store.ServiceBasisRule, IDs: "private-id", Seq: 2}}
	row.addBoardEvent(store.DDLEvent{Kind: store.PublicationKind, Publication: p})
	data, err := json.Marshal(row.Events)
	if err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{"secret", "private-id", "new-id", "old-id", "request-id", "service_basis"} {
		if strings.Contains(string(data), word) {
			t.Fatal("leak", word)
		}
	}
	for _, word := range []string{"旧服务", "新服务", "T46ce81ccbe98", "keeplus", "调整"} {
		if !strings.Contains(string(data), word) {
			t.Fatal("missing", word)
		}
	}
	if e.Edit.ActorID == "" || p.ServiceBasis == nil {
		t.Fatal("modified stored evidence")
	}
	b := releaseBoard{Data: []releaseRow{{TestTickets: []prodTicket{{TicketID: "issue"}}, ProdTickets: []prodTicket{{TicketID: "prod"}}}}}
	mine := b.forViewer()
	mine.Data[0].TestTickets[0].CanEditService = true
	mine.Data[0].ProdTickets[0].CanEditService = true
	other := b.forViewer().Data[0]
	if other.TestTickets[0].CanEditService || other.ProdTickets[0].CanEditService {
		t.Fatal("cached viewer permissions")
	}
}

func TestOfflineDDLMatchDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		stage, category string
		result          gin.H
	}{
		{"match", "parse", gin.H{"comparison": "invalid"}},
		{"match", "query", gin.H{"reference_incomplete": true}},
		{"evidence", "query", gin.H{}},
		{"service", "validation", gin.H{}},
		{"targets", "validation", gin.H{}},
		{"match", "occupied", gin.H{"matched_statuses": []publicationStatus{{No: "private"}}}},
	} {
		if got := publicationDiagnostic(tc.stage, tc.result, nil); got != tc.category {
			t.Fatal(tc.stage, got)
		}
	}
}
