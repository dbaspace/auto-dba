package notify

import (
	"strings"
	"testing"

	"auto-dba/internal/store"
)

func TestCollectApproverUsernamesSplitsComma(t *testing.T) {
	issue := &store.Issue{
		IssueType:    store.IssueTypeDML,
		AssignedTo:   "a,b",
		NeedRollback: `{"dba_assigned_to":"c,a","security_assigned_to":"d"}`,
	}
	got := collectApproverUsernames(issue)
	want := []string{"a", "b", "c", "d"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v want %v", got, want)
	}

	dql := &store.Issue{
		IssueType:    store.IssueTypeDQL,
		AssignedTo:   "A,a",
		NeedRollback: `{"dba_assigned_to":"c"}`,
	}
	got = collectApproverUsernames(dql)
	if len(got) != 1 || got[0] != "A" {
		t.Fatalf("dql got %v", got)
	}

	flow, err := store.EncodeApprovalFlow(&store.ApprovalFlow{
		Current: 1,
		Stages: []store.ApprovalFlowStage{
			{Title: "库审批", Assignee: "a"},
			{Title: "产品经理", Assignee: "pm"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	withFlow := &store.Issue{
		IssueType:    store.IssueTypeDDL,
		AssignedTo:   "pm",
		ApprovalFlow: flow,
		NeedRollback: `{"dba_assigned_to":"c","security_assigned_to":"d"}`,
	}
	got = collectApproverUsernames(withFlow)
	if len(got) != 1 || got[0] != "pm" {
		t.Fatalf("flow recipients got %v", got)
	}
}

func TestFormatApproverNotice(t *testing.T) {
	flow, err := store.EncodeApprovalFlow(&store.ApprovalFlow{
		Current: 0,
		Stages:  []store.ApprovalFlowStage{{Title: "库审批", Assignee: "owner"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	created := &store.Issue{TicketNo: "T1", ApprovalFlow: flow}
	_, intro, extra := formatApproverNotice(created, approverNotice{Kind: noticeCreate})
	if intro != "有新的工单待您审批" || !strings.Contains(extra, "当前级别：库审批") {
		t.Fatalf("create intro=%q extra=%q", intro, extra)
	}
	plain := &store.Issue{TicketNo: "T2"}
	_, intro, extra = formatApproverNotice(plain, approverNotice{Kind: noticeCreate})
	if intro != "有新的工单待您审批" || extra != "" {
		t.Fatalf("plain create intro=%q extra=%q", intro, extra)
	}
	_, intro, _ = formatApproverNotice(plain, approverNotice{Kind: noticeTransfer})
	if intro != "有工单的审核人已更换为您，请尽快审批" {
		t.Fatalf("transfer intro=%q", intro)
	}
	subject, intro, _ := formatApproverNotice(plain, approverNotice{Kind: noticeStage, PassedTitle: "库审批", NextTitle: "产品经理"})
	if intro != "库审批已通过，请你进行产品经理" || !strings.Contains(subject, "库审批已通过") {
		t.Fatalf("stage subject=%q intro=%q", subject, intro)
	}
	_, intro, extra = formatApproverNotice(&store.Issue{TicketNo: "T3", Submitter: "alice"}, approverNotice{Kind: noticeReject, PassedTitle: "库审批", Reason: "不合规"})
	if intro != "您提交的工单在「库审批」被驳回" || !strings.Contains(extra, "原因：不合规") {
		t.Fatalf("reject intro=%q extra=%q", intro, extra)
	}
	got := noticeRecipients(&store.Issue{Submitter: "alice", AssignedTo: "bob"}, approverNotice{Kind: noticeReject})
	if len(got) != 1 || got[0] != "alice" {
		t.Fatalf("reject recipients %v", got)
	}
}

func TestTicketLinkIsLocal(t *testing.T) {
	if !ticketLinkIsLocal("http://127.0.0.1:5174/#/ops/tickets/1") {
		t.Fatal("127.0.0.1 should be local")
	}
	if !ticketLinkIsLocal("http://localhost:8800/#/ops/tickets/1") {
		t.Fatal("localhost should be local")
	}
	if ticketLinkIsLocal("https://dba.example.com/#/ops/tickets/1") {
		t.Fatal("production host should not be local")
	}
}
