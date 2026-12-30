package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

func securityTicket(t *testing.T, title string) (*store.Issue, *store.ApprovalFlow) {
	t.Helper()
	stages, msg := assembleFlowStages([]string{"owner"},
		[]store.ApproverStage{{Title: "业务负责人", Approvers: []string{"lead"}}},
		[]store.ApproverStage{{Title: "DBA审批", Approvers: []string{"dba"}}, {Title: title, Approvers: []string{"sec", "private-candidate"}}},
		[]string{"owner", "dba", "sec", "lead"})
	if msg != "" {
		t.Fatal(msg)
	}
	f := &store.ApprovalFlow{Stages: stages, TemplateID: "private-template"}
	it := &store.Issue{
		ID: "i", TenantID: "A", TicketNo: "42", IssueType: store.IssueTypeDQL, Status: store.StatusPending,
		Submitter: "author", SQLContent: "private-sql", NeedRollback: "private-file", Description: "private-reason",
		AssigneeTransferHistory: "private-history", Exec: "private-result", RejectReason: "private-comment",
	}
	for _, actor := range []string{"owner", "admin"} {
		advanceSecurityTicket(t, it, f, actor)
	}
	return it, f
}

func advanceSecurityTicket(t *testing.T, it *store.Issue, f *store.ApprovalFlow, actor string) {
	t.Helper()
	more, _, _, next, err := advanceApprovalFlow(f, actor)
	if err != nil {
		t.Fatal(err)
	}
	if more {
		it.AssignedTo = next
	} else {
		it.Status = store.StatusApproved
	}
	it.ApprovalFlow, err = store.EncodeApprovalFlow(f)
	if err != nil {
		t.Fatal(err)
	}
}

func TestDQLSecurityFlowAfterApproval(t *testing.T) {
	c, _ := ticketReviewContext("", " Sec ", false)
	c.Set(middleware.CtxClientType, "browser")
	it, f := securityTicket(t, "安全审批")
	if dqlSecurityFlowDetail(c, it) != nil {
		t.Fatal("current assignee takes the normal approval path")
	}
	advanceSecurityTicket(t, it, f, "sec")
	before := it.ApprovalFlow
	view := dqlSecurityFlowDetail(c, it)
	data, ok := view["data"].(gin.H)
	if !ok || data["approval_flow_only"] != true || data["assigned_to"] != "lead" || data["status"] != "pending" ||
		view["can_approve"] != false || view["can_transfer"] != false || view["can_stop"] != false {
		t.Fatalf("unexpected permissions: %v", view)
	}
	for key := range data {
		switch key {
		case "id", "ticket_no", "issue_type", "type", "submitter_name", "status", "assigned_to", "created_at", "updated_at", "approval_flow_only", "approval_flow":
		default:
			t.Fatalf("extra detail field %q", key)
		}
	}
	raw, err := json.Marshal(view)
	if err != nil || len(view) != 4 || strings.Contains(string(raw), "private") || strings.Contains(string(raw), "approvers") {
		t.Fatalf("unsafe payload %s: %v", raw, err)
	}
	flow := store.ParseApprovalFlow(data["approval_flow"].(string))
	if flow == nil || flow.Current != 3 || len(flow.Stages) != 4 || flow.Stages[1].ApprovedBy != "admin" ||
		flow.Stages[2].Assignee != "sec" || flow.Stages[2].ApprovedBy != "sec" || it.ApprovalFlow != before {
		t.Fatal("snapshot or proxy information changed")
	}
	advanceSecurityTicket(t, it, f, "lead")
	for _, status := range []string{store.StatusApproved, store.StatusRunning, store.StatusExecuted, store.StatusFailed, store.StatusStopped} {
		it.Status = status
		if dqlSecurityFlowDetail(c, it) == nil {
			t.Errorf("lost access at %s", status)
		}
	}
}

func TestDQLSecurityFlowDesignation(t *testing.T) {
	for _, tc := range []struct {
		title         string
		dba, security bool
	}{
		{"安全复核", false, true}, {"DBA 与安全", false, false}, {"DbA 复核", true, false}, {"业务审批", false, false},
	} {
		dba, sec := compliancePresent([]store.ApproverStage{{Title: tc.title}})
		if dba != tc.dba || sec != tc.security {
			t.Fatal(tc)
		}
		it, f := securityTicket(t, tc.title)
		if _, msg := flowTransfer(f, "private-candidate"); msg != "" {
			t.Fatal(msg)
		}
		advanceSecurityTicket(t, it, f, "proxy")
		for _, name := range []string{"sec", "private-candidate", "proxy", "dba", "owner", "private", "other"} {
			c, _ := ticketReviewContext("", name, false)
			if (dqlSecurityFlowDetail(c, it) != nil) != (tc.security && name == "private-candidate") {
				t.Error(tc.title, name)
			}
		}
	}
}

func TestDQLSecurityFlowLaterRejectionOrCancel(t *testing.T) {
	c, _ := ticketReviewContext("", "sec", false)
	it, f := securityTicket(t, "安全审批")
	advanceSecurityTicket(t, it, f, "sec")
	it.Status = store.StatusCanceled
	if dqlSecurityFlowDetail(c, it) == nil {
		t.Fatal("canceled after security approval")
	}
	it.Status = store.StatusRejected
	markApprovalFlowRejected(f, "lead")
	it.ApprovalFlow, _ = store.EncodeApprovalFlow(f)
	data := dqlSecurityFlowDetail(c, it)["data"].(gin.H)
	got := store.ParseApprovalFlow(data["approval_flow"].(string))
	if got.RejectedBy != "lead" || got.RejectedTitle != "业务负责人" {
		t.Fatal(got)
	}
	// 重提时同一个工单 ID 换了快照，即使仍被指定也不能沿用上一版的已审身份。
	it.Status, it.AssignedTo, it.AssigneeTransferHistory = store.StatusPending, "owner", "安全审批已通过 by=sec"
	f.Current = 0
	f.RejectedTitle, f.RejectedBy = "", ""
	for i := range f.Stages {
		f.Stages[i].ApprovedBy = ""
	}
	it.ApprovalFlow, _ = store.EncodeApprovalFlow(f)
	if dqlSecurityFlowDetail(c, it) != nil {
		t.Fatal("old revision still authorized")
	}
}

func TestDQLSecurityFlowDenied(t *testing.T) {
	it, f := securityTicket(t, "安全审批")
	advanceSecurityTicket(t, it, f, "sec")
	for key, value := range map[string]any{
		middleware.CtxUserID: " ", middleware.CtxUsername: " ", middleware.CtxTenantID: "",
		middleware.CtxAuthKind: "pat", middleware.CtxClientType: "cli", middleware.CtxImpersonate: true,
		"client_ticket_review_only": true,
	} {
		c, _ := ticketReviewContext("", "sec", false)
		c.Set(key, value)
		if dqlSecurityFlowDetail(c, it) != nil {
			t.Error(key)
		}
	}
	c, _ := ticketReviewContext("", "sec", false)
	for name, change := range map[string]func(*store.Issue){
		"same tenant":       func(i *store.Issue) { i.TenantID = "B" },
		"no tenant":         func(i *store.Issue) { i.TenantID = "" },
		"other type":        func(i *store.Issue) { i.IssueType = "ddl" },
		"no snapshot":       func(i *store.Issue) { i.ApprovalFlow = ""; i.NeedRollback = `{"security_assigned_to":"sec"}` },
		"invalid":           func(i *store.Issue) { i.ApprovalFlow += "!" },
		"mismatch":          func(i *store.Issue) { i.AssignedTo = "other" },
		"status conflict":   func(i *store.Issue) { i.Status = store.StatusApproved },
		"missing rejection": func(i *store.Issue) { i.Status = store.StatusRejected },
		"candidate conflict": func(i *store.Issue) {
			i.ApprovalFlow = strings.Replace(i.ApprovalFlow, `["sec","private-candidate"]`, `["other"]`, 1)
		},
		"overflow": func(i *store.Issue) {
			i.ApprovalFlow = strings.Replace(i.ApprovalFlow, `"current":3`, `"current":4`, 1)
		},
		"missing approval": func(i *store.Issue) {
			i.ApprovalFlow = strings.Replace(i.ApprovalFlow, `"approved_by":"sec"`, `"approved_by":""`, 1)
		},
	} {
		row := *it
		change(&row)
		if dqlSecurityFlowDetail(c, &row) != nil {
			t.Error(name)
		}
	}
	f.Stages[2].Approvers = nil
	it.ApprovalFlow, _ = store.EncodeApprovalFlow(f)
	if dqlSecurityFlowDetail(c, it) == nil {
		t.Fatal("legacy snapshot with designated reviewer")
	}
}
