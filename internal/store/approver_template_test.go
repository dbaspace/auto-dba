package store

import "testing"

func TestValidateApproverStagesRejectsFixedAndEmpty(t *testing.T) {
	var db *DB
	cases := []struct {
		title string
		names []string
	}{
		{title: "", names: []string{"a"}},
		{title: "库审批", names: []string{"a"}},
		{title: "产品经理", names: nil},
	}
	for _, tc := range cases {
		_, err := db.ValidateApproverStages([]ApproverStage{{Title: tc.title, Approvers: tc.names}})
		if err == nil {
			t.Fatalf("stage %q should be rejected", tc.title)
		}
	}
}
