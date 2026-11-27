package handler

import (
	"strings"
	"testing"

	"auto-dba/internal/store"
)

func TestAdvanceDQLApproval_ThreeSteps(t *testing.T) {
	extra, err := buildDQLSubmitExtra(&ticketSubmitReq{
		NeedSensitive: true,
		DBAAssigned:   "dba1",
		SecAssigned:   "sec1",
		RowCount:      1000,
	}, "owner1")
	if err != nil {
		t.Fatal(err)
	}
	it := &store.Issue{
		IssueType:    store.IssueTypeDQL,
		Status:       store.StatusPending,
		AssignedTo:   "owner1",
		NeedRollback: extra,
	}

	advanced, err := advanceDQLApproval(it, "owner1")
	if err != nil || !advanced {
		t.Fatalf("step1 advanced=%v err=%v", advanced, err)
	}
	if it.AssignedTo != "dba1" {
		t.Fatalf("want dba1 got %s", it.AssignedTo)
	}
	ex, _ := parseDQLApprovalExtra(it.NeedRollback)
	if ex.Phase != dqlPhaseDBA || ex.AssigneeApprovedBy != "owner1" {
		t.Fatalf("phase=%s by=%s", ex.Phase, ex.AssigneeApprovedBy)
	}

	advanced, err = advanceDQLApproval(it, "dba1")
	if err != nil || !advanced {
		t.Fatalf("step2 advanced=%v err=%v", advanced, err)
	}
	if it.AssignedTo != "sec1" {
		t.Fatalf("want sec1 got %s", it.AssignedTo)
	}

	advanced, err = advanceDQLApproval(it, "sec1")
	if err != nil || advanced {
		t.Fatalf("step3 should finalize advanced=%v err=%v", advanced, err)
	}
	ex, _ = parseDQLApprovalExtra(it.NeedRollback)
	if ex.Phase != dqlPhaseDone || ex.SecApprovedBy != "sec1" {
		t.Fatalf("final phase=%s by=%s", ex.Phase, ex.SecApprovedBy)
	}
}

func TestAdvanceDQLApproval_SimpleNoExtraApprovers(t *testing.T) {
	extra, err := buildDQLSubmitExtra(&ticketSubmitReq{RowCount: 10}, "owner1")
	if err != nil {
		t.Fatal(err)
	}
	it := &store.Issue{
		IssueType:    store.IssueTypeDQL,
		Status:       store.StatusPending,
		AssignedTo:   "owner1",
		NeedRollback: extra,
	}
	advanced, err := advanceDQLApproval(it, "owner1")
	if err != nil || advanced {
		t.Fatalf("simple dql should finalize in one step advanced=%v err=%v", advanced, err)
	}
}

func TestAdvanceDQLApproval_LegacyInferPhase(t *testing.T) {
	it := &store.Issue{
		IssueType:    store.IssueTypeDQL,
		Status:       store.StatusPending,
		AssignedTo:   "owner1",
		NeedRollback: `{"dba_assigned_to":"dba1","security_assigned_to":"sec1","row_count":600}`,
	}
	advanced, err := advanceDQLApproval(it, "owner1")
	if err != nil || !advanced {
		t.Fatalf("legacy step1 advanced=%v err=%v", advanced, err)
	}
	if it.AssignedTo != "dba1" {
		t.Fatalf("want dba1 got %s", it.AssignedTo)
	}
}

func TestDecideDQLSensitiveExport(t *testing.T) {
	encrypt, need, err := decideDQLSensitiveExport(500, true, true, "", "")
	if err != nil || !encrypt || need {
		t.Fatalf("encrypt on: encrypt=%v need=%v err=%v", encrypt, need, err)
	}
	_, _, err = decideDQLSensitiveExport(500, true, false, "", "")
	if err == nil || !strings.Contains(err.Error(), "关闭加密导出") {
		t.Fatalf("plain sensitive should require approvers: %v", err)
	}
	encrypt, need, err = decideDQLSensitiveExport(500, true, false, "dba", "sec")
	if err != nil || encrypt || !need {
		t.Fatalf("plain sensitive: encrypt=%v need=%v err=%v", encrypt, need, err)
	}
	encrypt, need, err = decideDQLSensitiveExport(501, true, true, "dba", "sec")
	if err != nil || !encrypt || need {
		t.Fatalf("over 500 still encrypts: encrypt=%v need=%v err=%v", encrypt, need, err)
	}
	_, _, err = decideDQLSensitiveExport(501, true, true, "", "")
	if err == nil || !strings.Contains(err.Error(), "超过500") {
		t.Fatalf("over 500 encrypt still needs approvers: %v", err)
	}
	_, _, err = decideDQLSensitiveExport(501, false, false, "", "")
	if err == nil || !strings.Contains(err.Error(), "超过500") {
		t.Fatalf("over 500 without hit: %v", err)
	}
	encrypt, need, err = decideDQLSensitiveExport(100, false, true, "", "")
	if err != nil || encrypt || need {
		t.Fatalf("no hit ignores switch: encrypt=%v need=%v err=%v", encrypt, need, err)
	}
}

func TestDQLExportWantsMaskOnlyWhenSet(t *testing.T) {
	old, err := parseDQLApprovalExtra(`{"need_sensitive_data":false,"row_count":10}`)
	if err != nil {
		t.Fatal(err)
	}
	if dqlExportWantsMask(old) {
		t.Fatal("old ticket must not mask")
	}
	raw, err := buildDQLSubmitExtra(&ticketSubmitReq{EncryptExport: true, RowCount: 10}, "owner")
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseDQLApprovalExtra(raw)
	if err != nil || !dqlExportWantsMask(got) {
		t.Fatalf("new encrypt ticket: %+v err=%v", got, err)
	}
	if !strings.Contains(raw, `"encrypt_export":true`) {
		t.Fatalf("missing flag: %s", raw)
	}
}

func TestDQLNamedApproverError(t *testing.T) {
	err := dqlNamedApproverError("DBA审批人", nil, "dingyi")
	if err == nil || !strings.Contains(err.Error(), "未配置DBA审批人") || !strings.Contains(err.Error(), "敏感数据脱敏") {
		t.Fatalf("empty list: %v", err)
	}
	err = dqlNamedApproverError("安全审批人", []string{"sec1"}, "other")
	if err == nil || !strings.Contains(err.Error(), "不在导出审批人名单中") {
		t.Fatalf("outsider: %v", err)
	}
	if err := dqlNamedApproverError("DBA审批人", []string{"DingYi"}, "dingyi"); err != nil {
		t.Fatal(err)
	}
}

func TestMarkDQLRejected_KeepsAssigneePhase(t *testing.T) {
	extra, err := buildDQLSubmitExtra(&ticketSubmitReq{
		DBAAssigned: "dba1",
		SecAssigned: "sec1",
		RowCount:    1000,
	}, "owner1")
	if err != nil {
		t.Fatal(err)
	}
	it := &store.Issue{
		IssueType:    store.IssueTypeDQL,
		Status:       store.StatusPending,
		AssignedTo:   "owner1",
		NeedRollback: extra,
	}
	if err := markDQLRejected(it, "owner1"); err != nil {
		t.Fatal(err)
	}
	ex, _ := parseDQLApprovalExtra(it.NeedRollback)
	if ex.RejectedPhase != dqlPhaseAssignee || ex.RejectedBy != "owner1" {
		t.Fatalf("rejected_phase=%s by=%s", ex.RejectedPhase, ex.RejectedBy)
	}
	if ex.Phase != dqlPhaseAssignee {
		t.Fatalf("phase should stay assignee, got %s", ex.Phase)
	}
}
