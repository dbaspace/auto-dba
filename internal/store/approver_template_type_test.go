package store

import "testing"

func TestCloudApplyTemplateTypeStaysSeparate(t *testing.T) {
	got, err := NormalizeApproverIssueType("cloud_apply")
	if err != nil || got != IssueTypeCloudApply {
		t.Fatalf("normalize cloud_apply: %q %v", got, err)
	}
	if _, err := NormalizeApproverIssueType("cloud_pg"); err == nil {
		t.Fatal("cloud_pg is a ticket type, not a template type")
	}
	if TemplateAppliesTo("", IssueTypeCloudApply) {
		t.Fatal("untyped templates must not cover cloud apply")
	}
	if !TemplateAppliesTo(IssueTypeCloudApply, IssueTypeCloudApply) {
		t.Fatal("typed cloud apply template should match")
	}
	if !TemplateAppliesTo("", IssueTypeDDL) {
		t.Fatal("untyped templates still cover DDL")
	}
}

func TestCloudApplyFlowUsesCustomStagesOnly(t *testing.T) {
	tpl := &ApproverTemplate{
		ID: "tpl-1", Name: "云申请",
		Stages: []ApproverStage{
			{Title: "业务负责人", Approvers: []string{"zhanghui", "gone"}},
			{Title: "平台负责人", Approvers: []string{"daiyong"}},
		},
	}
	flow, err := CloudApplyFlowFromTemplate(tpl, []string{"zhanghui", "daiyong"}, []string{"zhanghui", "daiyong"})
	if err != nil {
		t.Fatal(err)
	}
	if len(flow.Stages) != 2 || flow.Stages[0].Title != "业务负责人" || flow.Stages[0].Title == "库审批" {
		t.Fatalf("stages = %+v", flow.Stages)
	}
	if flow.Stages[0].Assignee != "zhanghui" || flow.Stages[1].Assignee != "daiyong" {
		t.Fatalf("assignees = %+v", flow.Stages)
	}
	if _, err := CloudApplyFlowFromTemplate(tpl, []string{"daiyong"}, []string{"daiyong"}); err == nil {
		t.Fatal("a stage with no active user should fail")
	}
}
