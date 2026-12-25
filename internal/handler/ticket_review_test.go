package handler

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

type reviewRoleStub struct{ role store.TicketReviewRole }

func (s reviewRoleStub) TicketReviewRole(context.Context, store.TicketReviewActor) store.TicketReviewRole {
	return s.role
}

func ticketReviewContext(role store.TicketReviewRole, name string, imp bool) (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/api/v1/tickets/i", nil)
	c.Set(middleware.CtxUserID, name+"-id")
	c.Set(middleware.CtxUsername, name)
	c.Set(middleware.CtxTenantID, "B")
	c.Set(middleware.CtxImpersonate, imp)
	c.Set(middleware.CtxAuthKind, "jwt")
	middleware.TicketReviewRole(c, reviewRoleStub{role})
	return c, w
}

func TestTicketReviewClientDetail(t *testing.T) {
	for _, tc := range []struct {
		name           string
		role           store.TicketReviewRole
		owner, approve bool
	}{
		{"admin", store.ReviewBuiltinAdmin, true, true}, {"review", store.ReviewWhitelist, false, true}, {"ops", store.ReviewDBA, false, true},
		{"ops", store.ReviewDBA, true, false}, {"other", store.ReviewWhitelist, true, false}, {"member", "", false, false},
	} {
		for _, imp := range []bool{false, true} {
			c, w := ticketReviewContext(tc.role, tc.name, imp)
			owner := "applicant"
			if tc.owner {
				owner = tc.name
			}
			a := store.ClientApplication{Version: 1, UserID: owner + "-id", Days: 10, ReviewerIDs: []string{"assigned-id"}, ReviewedAt: []string{""}, Recipients: map[string]string{"email": "private-hash"}, Reviews: []store.ClientReviewAudit{{ActorID: "private-id"}}}
			b, _ := json.Marshal(a)
			flow, _ := store.EncodeApprovalFlow(&store.ApprovalFlow{Stages: []store.ApprovalFlowStage{{Title: "复核", Assignee: "assigned"}}})
			it := &store.Issue{TenantID: "A", IssueType: store.IssueTypeClientAccessApply, Submitter: owner, AssignedTo: "assigned", Status: store.StatusPending, SQLContent: string(b), ApprovalFlow: flow}
			h := &TicketHandler{}
			h.clientApplyDetail(c, it)
			var resp struct {
				CanApprove bool `json:"can_approve"`
				Data       struct {
					Exec struct {
						ReadOnly  bool `json:"read_only"`
						CanCancel bool `json:"can_cancel"`
					} `json:"exec"`
				} `json:"data"`
			}
			if json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.CanApprove != tc.approve || resp.Data.Exec.CanCancel != (tc.owner && !imp) || resp.Data.Exec.ReadOnly != (imp && !tc.approve) || strings.Contains(w.Body.String(), "private-") {
				t.Fatal(tc, w.Body.String())
			}
		}
	}
}

func TestTicketReviewAdminActions(t *testing.T) {
	for _, imp := range []bool{true, false} {
		c, _ := ticketReviewContext(store.ReviewBuiltinAdmin, "admin", imp)
		h := &TicketHandler{}
		for _, typ := range []string{store.IssueTypeDDL, store.IssueTypeDML, store.IssueTypeDQL, store.IssueTypeDCL, store.IssueTypeCreateDB, store.IssueTypeMigration, store.IssueTypeCDC, store.IssueTypeResourceApply, "cloud_pg"} {
			it := &store.Issue{IssueType: typ, Submitter: "admin", AssignedTo: "other", TenantID: "A", Status: store.StatusPending}
			if !h.canReviewTicket(c, it) {
				t.Fatal(typ)
			}
			it.Status = store.StatusExecuted
			if h.canReviewTicket(c, it) {
				t.Fatal("terminal ticket")
			}
		}
		m := &MigrationHandler{}
		task := &store.MigrationTask{Status: store.StatusInit, ApprovalStatus: store.StatusPending, CreatedBy: "admin", AssignedApprover: "other"}
		if !m.canReviewTask(c, task, false) || !m.canReviewTask(c, task, true) {
			t.Fatal("admin self migration")
		}
		task.Status = store.StatusCanceled
		if m.canReviewTask(c, task, true) {
			t.Fatal("terminal migration")
		}
		c.Set(middleware.CtxAuthKind, "pat")
		if h.canReviewTicket(c, &store.Issue{IssueType: store.IssueTypeDDL, Status: store.StatusPending}) {
			t.Fatal("PAT")
		}
	}
	for _, role := range []store.TicketReviewRole{store.ReviewDBA, store.ReviewWhitelist, ""} {
		c, _ := ticketReviewContext(role, "user", false)
		if (&MigrationHandler{}).canReviewTask(c, &store.MigrationTask{Status: store.StatusPending, ApprovalStatus: store.StatusPending, CreatedBy: "user"}, false) {
			t.Fatal("non-admin self approval")
		}
	}
}

type reviewEffects struct {
	starts, updates int
	status          string
}

func (r *reviewEffects) UpdateMigration(*store.MigrationTask) error { r.updates++; return nil }
func (*reviewEffects) AddMigrationLog(string, string, string) error { return nil }
func (r *reviewEffects) start(string) error                         { r.starts++; return nil }
func (r *reviewEffects) UpdateCDCStatus(_, status, _ string) error {
	r.status = status
	r.updates++
	return nil
}
func (*reviewEffects) InsertCDCLog(*store.CDCSyncLog) error           { return nil }
func (*reviewEffects) UpdateIssueStatus(string, string, string) error { return nil }
func (r *reviewEffects) Apply(context.Context, string, string) error  { r.starts++; return nil }
func (*reviewEffects) ApplyInBackground(string, time.Duration, func(error)) bool {
	panic("unexpected background work")
}

func TestTicketReviewLinkedTasks(t *testing.T) {
	for _, status := range []string{store.StatusApproved, store.StatusRejected, store.StatusCanceled} {
		for _, mode := range []string{"scheduled", "immediate"} {
			rec := new(reviewEffects)
			task := &store.MigrationTask{ID: "m", StartMode: mode, AssignedApprover: "original"}
			err := applyMigrationReview(rec, task, status, "admin", "original", rec.start)
			if err != nil || rec.updates != 1 || task.ApprovedBy != "admin" || task.AssignedApprover != "original" || task.ApprovalStatus != status || (rec.starts == 1) != (mode == "immediate" && status == store.StatusApproved) {
				t.Fatal(status, task, err)
			}
		}
		for _, kind := range []string{"init", "add_table"} {
			rec := new(reviewEffects)
			it := &store.Issue{ID: "i", IssueType: store.IssueTypeCDC, Status: status}
			err := applyCDCReview(rec, rec, func(id string, ids []string) {
				if id != "i" || len(ids) != 1 || ids[0] != "child" {
					t.Fatal("unexpected child")
				}
				rec.starts++
			}, it, []store.CDCTask{{ID: "child", Status: store.StatusPending, TaskType: kind}}, status)
			if err != nil || rec.updates != 1 || (rec.starts == 1) != (status == store.StatusApproved) || (it.Status == store.StatusExecuted) != (status == store.StatusApproved && kind == "init") {
				t.Fatal(kind, status, rec, err)
			}
		}
	}
}
