package handler

import (
	"encoding/json"
	"strings"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

// 只供跨租户详情回看。授权依据是本版快照中的指定人，代审人和候选人不继承。
func dqlSecurityFlowDetail(c *gin.Context, it *store.Issue) gin.H {
	if it == nil || it.IssueType != store.IssueTypeDQL || middleware.AuthKind(c) != "jwt" ||
		middleware.IsImpersonating(c) || middleware.ClientReviewOnly(c) {
		return nil
	}
	if client := middleware.ClientType(c); client != "" && client != "browser" {
		return nil
	}
	user := strings.TrimSpace(middleware.Username(c))
	tenant, owner := middleware.TenantID(c), strings.TrimSpace(it.TenantID)
	if user == "" || strings.TrimSpace(middleware.UserID(c)) == "" || tenant == "" || owner == "" || tenant == owner {
		return nil
	}
	f := store.ParseApprovalFlow(it.ApprovalFlow)
	if !completedSecurityAssignee(it, f, user) {
		return nil
	}
	return securityFlowResponse(it, f)
}

func completedSecurityAssignee(it *store.Issue, f *store.ApprovalFlow, user string) bool {
	if f == nil || f.Current <= 0 || f.Current >= len(f.Stages) ||
		!strings.EqualFold(strings.TrimSpace(it.AssignedTo), strings.TrimSpace(f.Stages[f.Current].Assignee)) {
		return false
	}
	if it.Status != store.StatusRejected && (f.RejectedTitle != "" || f.RejectedBy != "") {
		return false
	}
	switch it.Status {
	case store.StatusPending, store.StatusCanceled:
	case store.StatusRejected:
		if f.RejectedTitle != f.Stages[f.Current].Title || strings.TrimSpace(f.RejectedBy) == "" {
			return false
		}
	case store.StatusApproved, store.StatusRunning, store.StatusExecuted, store.StatusFailed, store.StatusStopped:
		if f.Current != len(f.Stages)-1 || strings.TrimSpace(f.Stages[f.Current].ApprovedBy) == "" {
			return false
		}
	default:
		return false
	}
	designated := false
	for i, stage := range f.Stages {
		if strings.TrimSpace(stage.Assignee) == "" || strings.TrimSpace(stage.Title) == "" {
			return false
		}
		if i > f.Current && stage.ApprovedBy != "" {
			return false
		}
		if i < f.Current && strings.TrimSpace(stage.ApprovedBy) == "" {
			return false
		}
		if i >= f.Current || !strings.EqualFold(strings.TrimSpace(stage.Assignee), user) {
			continue
		}
		// 只核对当时保存的候选人，历史快照未存候选人时仍认指定人。
		if len(stage.Approvers) > 0 && !usernameInList(user, stage.Approvers) {
			return false
		}
		if _, security := complianceStage(stage.Title); security {
			designated = true
		}
	}
	return designated
}

func securityFlowResponse(it *store.Issue, f *store.ApprovalFlow) gin.H {
	// 只列出展示所需字段，避免将模板候选、SQL、导出元数据和通知审计带入回包。
	stages := make([]gin.H, 0, len(f.Stages))
	for _, stage := range f.Stages {
		stages = append(stages, gin.H{
			"title": stage.Title, "assignee": stage.Assignee, "approved_by": stage.ApprovedBy,
		})
	}
	snapshot, err := json.Marshal(gin.H{
		"current": f.Current, "stages": stages,
		"rejected_title": f.RejectedTitle, "rejected_by": f.RejectedBy,
	})
	if err != nil {
		return nil
	}
	return gin.H{
		"data": gin.H{
			"id": it.ID, "ticket_no": it.TicketNo, "issue_type": it.IssueType, "type": it.IssueType,
			"status": it.Status, "submitter_name": it.Submitter, "assigned_to": it.AssignedTo,
			"created_at": it.CreatedAt, "updated_at": it.UpdatedAt,
			"approval_flow": string(snapshot), "approval_flow_only": true,
		},
		"can_approve": false, "can_transfer": false, "can_stop": false,
	}
}
