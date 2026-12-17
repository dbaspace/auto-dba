package handler

import (
	"auto-dba/internal/srcluster"
	"auto-dba/internal/store"
	"testing"
)

func TestSrTwoVoterInput(t *testing.T) {
	p := &srcluster.TwoVoterPlan{Version: "v"}
	input := map[string]any{"risk_confirmed": true, "traffic_confirmed": true, "confirmed_cluster": "prod", "confirmed_version": "v"}
	for key, value := range input {
		delete(input, key)
		if _, err := twoVoterInput(input, "cause", "prod", p); err == nil {
			t.Fatal(key)
		}
		input[key] = value
	}
	if _, err := twoVoterInput(input, " ", "prod", p); err == nil {
		t.Fatal("missing reason")
	}
	if _, err := twoVoterInput(input, "reason", "other", p); err == nil {
		t.Fatal("wrong cluster")
	}
	if _, err := twoVoterInput(input, "reason", "prod", p); err != nil {
		t.Fatal(err)
	}
}

func TestSrTwoVoterRetryRequiresApproval(t *testing.T) {
	h := &TicketHandler{Store: &store.DB{}}
	it := &store.Issue{IssueType: store.IssueTypeSrCluster, Status: store.StatusFailed, SQLContent: `{"action":"remove_node","two_voter_approval":{}}`}
	if err := h.beginAsyncAutoExec(it); err == nil {
		t.Fatal("failed special ticket retried directly")
	}
}
