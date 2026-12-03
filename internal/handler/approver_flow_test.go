package handler

import (
	"strings"
	"testing"

	"auto-dba/internal/store"
)

func sampleFlow() *store.ApprovalFlow {
	return &store.ApprovalFlow{
		TemplateID:   "tpl-1",
		TemplateName: "导出",
		Current:      0,
		Stages: []store.ApprovalFlowStage{
			{Title: "库审批", Approvers: []string{"db-owner"}, Assignee: "db-owner"},
			{Title: "产品经理", Approvers: []string{"pm-out"}, Assignee: "pm-out"},
			{Title: "CEO", Approvers: []string{"ceo"}, Assignee: "ceo"},
		},
	}
}

func TestComplianceStagesSitAfterLibraryApproval(t *testing.T) {
	stages, msg := assembleFlowStages(
		[]string{"daiyong"},
		[]store.ApproverStage{{Title: "业务负责人", Approvers: []string{"zhanghui"}}},
		[]store.ApproverStage{
			{Title: "DBA审批", Approvers: []string{"dba1"}},
			{Title: "安全审批", Approvers: []string{"sec1"}},
		},
		[]string{"daiyong", "dba1", "sec1", "zhanghui"},
	)
	if msg != "" {
		t.Fatal(msg)
	}
	got := make([]string, 0, len(stages))
	for _, stage := range stages {
		got = append(got, stage.Title+":"+stage.Assignee)
	}
	want := []string{"库审批:daiyong", "DBA审批:dba1", "安全审批:sec1", "业务负责人:zhanghui"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v", got)
	}
}

func TestExistingComplianceStageStaysInPlace(t *testing.T) {
	stages, msg := assembleFlowStages(
		[]string{"daiyong"},
		[]store.ApproverStage{
			{Title: "业务负责人", Approvers: []string{"zhanghui"}},
			{Title: "DBA审批", Approvers: []string{"dba-in-template"}},
		},
		[]store.ApproverStage{{Title: "安全审批", Approvers: []string{"sec1"}}},
		[]string{"daiyong", "sec1", "zhanghui", "dba-in-template"},
	)
	if msg != "" {
		t.Fatal(msg)
	}
	got := make([]string, 0, len(stages))
	for _, stage := range stages {
		got = append(got, stage.Title)
	}
	want := []string{"库审批", "安全审批", "业务负责人", "DBA审批"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v", got)
	}
}

func TestAdvanceRejectAndTransfer(t *testing.T) {
	flow := sampleFlow()
	advanced, passed, nextTitle, nextAssignee, err := advanceApprovalFlow(flow, "admin")
	if err != nil || !advanced || passed != "库审批" || nextTitle != "产品经理" || nextAssignee != "pm-out" {
		t.Fatalf("first approve = %v %s %s %s %v", advanced, passed, nextTitle, nextAssignee, err)
	}
	if flow.Current != 1 || flow.Stages[0].ApprovedBy != "admin" {
		t.Fatalf("current stage = %+v", flow)
	}

	advanced, passed, _, _, err = advanceApprovalFlow(flow, "pm-out")
	if err != nil || !advanced || passed != "产品经理" || flow.Current != 2 || flow.Stages[2].Assignee != "ceo" {
		t.Fatalf("second approve = %v current=%d err=%v", advanced, flow.Current, err)
	}

	advanced, passed, nextTitle, nextAssignee, err = advanceApprovalFlow(flow, "ceo")
	if err != nil || advanced || passed != "CEO" || nextTitle != "" || nextAssignee != "" || flow.Current != 2 {
		t.Fatalf("last approve should stop at final stage: %+v %v %s", flow, advanced, nextTitle)
	}

	rejected := sampleFlow()
	title := markApprovalFlowRejected(rejected, "db-owner")
	if title != "库审批" || rejected.RejectedTitle != "库审批" || rejected.RejectedBy != "db-owner" || rejected.Current != 0 {
		t.Fatalf("reject = %+v", rejected)
	}

	needMember, msg := flowTransfer(sampleFlow(), "nobody")
	if msg == "" || needMember {
		t.Fatalf("outsider transfer = %v %s", needMember, msg)
	}
	level1 := sampleFlow()
	needMember, msg = flowTransfer(level1, "DB-OWNER")
	if msg != "" || !needMember || level1.Stages[0].Assignee != "db-owner" {
		t.Fatalf("level1 transfer = %v %s %+v", needMember, msg, level1.Stages[0])
	}
	level1.Current = 1
	needMember, msg = flowTransfer(level1, "pm-out")
	if msg != "" || needMember || level1.Stages[1].Assignee != "pm-out" {
		t.Fatalf("custom stage transfer should skip tenant membership: %v %s", needMember, msg)
	}
}

func TestApprovalFlowSnapshotAndScope(t *testing.T) {
	flow := sampleFlow()
	raw, err := store.EncodeApprovalFlow(flow)
	if err != nil {
		t.Fatal(err)
	}
	flow.TemplateName = "改过的模版"
	flow.Stages[1].Approvers = []string{"other"}
	parsed := store.ParseApprovalFlow(raw)
	if parsed == nil || parsed.TemplateName != "导出" || parsed.Stages[1].Approvers[0] != "pm-out" {
		t.Fatalf("snapshot changed with the live template: %s", raw)
	}
	if store.ParseApprovalFlow("") != nil || store.ParseApprovalFlow("{}") != nil {
		t.Fatal("empty flow must stay on the legacy path")
	}

	for _, issueType := range []string{
		store.IssueTypeRedis, store.IssueTypeMigration, store.IssueTypeCreateDB,
		store.IssueTypeCDC, store.IssueTypeCloudPg, store.IssueTypeArchive, "",
	} {
		if store.IssueTypeUsesApproverTemplate(issueType) {
			t.Fatalf("%s should not use approver templates", issueType)
		}
	}
	for _, issueType := range []string{store.IssueTypeDDL, store.IssueTypeDML, store.IssueTypeDQL, store.IssueTypeFlashback} {
		if !store.IssueTypeUsesApproverTemplate(issueType) {
			t.Fatalf("%s should use approver templates", issueType)
		}
	}
}

func TestOutsideAssigneeCanApproveCurrentStage(t *testing.T) {
	var db *store.DB
	it := &store.Issue{AssignedTo: "pm-out", Status: store.StatusPending, IssueType: store.IssueTypeDQL}
	if !db.CanApproveIssue(it, "PM-OUT", false) {
		t.Fatal("current assignee outside the resource tenant should approve")
	}
	if db.CanApproveIssue(it, "other", false) {
		t.Fatal("nil store must not treat an unrelated user as approver")
	}
}

func TestOnlyLibraryStageApprovesOnce(t *testing.T) {
	flow := &store.ApprovalFlow{
		TemplateID: "tpl-only",
		Current:    0,
		Stages: []store.ApprovalFlowStage{
			{Title: "库审批", Approvers: []string{"db-owner"}, Assignee: "db-owner"},
		},
	}
	advanced, passed, _, _, err := advanceApprovalFlow(flow, "db-owner")
	if err != nil || advanced || passed != "库审批" || flow.Current != 0 || flow.Stages[0].ApprovedBy != "db-owner" {
		t.Fatalf("single stage = advanced %v current %d err %v", advanced, flow.Current, err)
	}
	line := approvalFlowHistoryLine("库审批已通过 by=db-owner")
	if !strings.Contains(line, "库审批已通过") || !strings.Contains(line, "at=") {
		t.Fatal(line)
	}
}
