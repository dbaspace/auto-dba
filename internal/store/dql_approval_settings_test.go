package store

import "testing"

func TestDQLReviewPhase(t *testing.T) {
	raw := `{"dba_assigned_to":"dba1","security_assigned_to":"sec1","dql_approval_phase":"dba"}`
	if got := DQLReviewPhase(raw, "dba1", StatusPending); got != "dba" {
		t.Fatalf("phase=%s", got)
	}
	raw = `{"dba_assigned_to":"dba1","security_assigned_to":"sec1","dql_approval_phase":"security"}`
	if got := DQLReviewPhase(raw, "other", StatusPending); got != "security" {
		t.Fatalf("phase=%s", got)
	}
	legacy := `{"dba_assigned_to":"dba1","security_assigned_to":"sec1"}`
	if got := DQLReviewPhase(legacy, "sec1", StatusPending); got != "security" {
		t.Fatalf("legacy phase=%s", got)
	}
	if got := DQLReviewPhase(legacy, "owner", StatusPending); got != "assignee" {
		t.Fatalf("assignee phase=%s", got)
	}
	if got := DQLReviewPhase(raw, "sec1", StatusApproved); got != "done" {
		t.Fatalf("closed phase=%s", got)
	}
}

func TestUserOnDQLReviewListIgnoresTenant(t *testing.T) {
	dba := []string{"DingYi", "wang"}
	sec := []string{"sec1"}
	if !UserOnDQLReviewList("dba", "dingyi", dba, sec) {
		t.Fatal("dba list member should match case-insensitively")
	}
	if UserOnDQLReviewList("dba", "sec1", dba, sec) {
		t.Fatal("security member is not a dba reviewer")
	}
	if UserOnDQLReviewList("security", "sec1", dba, sec) == false {
		t.Fatal("security member should review security phase")
	}
	if UserOnDQLReviewList("assignee", "DingYi", dba, sec) {
		t.Fatal("assignee phase stays on the existing approver rules")
	}
}

func TestUserCanReviewDQLWithUsesGivenLists(t *testing.T) {
	raw := `{"dba_assigned_to":"dba1","security_assigned_to":"sec1","dql_approval_phase":"dba"}`
	it := &Issue{IssueType: IssueTypeDQL, Status: StatusPending, NeedRollback: raw, AssignedTo: "dba1"}
	if !UserCanReviewDQLWith(it, "dingyi", []string{"DingYi"}, []string{"sec1"}) {
		t.Fatal("dba list member should pass without another lookup")
	}
	if UserCanReviewDQLWith(it, "other", []string{"DingYi"}, []string{"sec1"}) {
		t.Fatal("name outside the list should fail")
	}
	it.Status = StatusCanceled
	if UserCanReviewDQLWith(it, "dingyi", []string{"DingYi"}, []string{"sec1"}) {
		t.Fatal("closed ticket should fail")
	}
}

func TestParseDQLApproverNames(t *testing.T) {
	got := parseDQLApproverNames(`["dingyi","wangxiaotai","dingyi"]`)
	if len(got) != 2 || got[0] != "dingyi" || got[1] != "wangxiaotai" {
		t.Fatalf("json names: %#v", got)
	}
	got = parseDQLApproverNames("dingyi, wangxiaotai")
	if len(got) != 2 {
		t.Fatalf("csv names: %#v", got)
	}
}
