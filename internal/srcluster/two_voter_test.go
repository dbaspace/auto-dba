package srcluster

import (
	"auto-dba/internal/store"
	"testing"
)

func TestTwoVoterPolicy(t *testing.T) {
	n := &store.SrNode{Host: "c", EditPort: 9010}
	voters := healthyFE()
	for i := range voters {
		voters[i].Version = "v"
		voters[i].EditPort = "9010"
	}
	special := func(r []procVersionRow) (FECheck, error) { return evaluateFEPolicy(r, n, "remove_node", feApproved) }
	p, err := special(voters)
	if err != nil || p.TwoVoter == nil || p.After != 2 || p.Quorum != 2 || p.Online != 2 {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err = evaluateFE(voters, n, "remove_node"); err == nil {
		t.Fatal("unapproved change")
	}
	if err = verifyTwoVoters(voters[:2], n, *p.TwoVoter); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func([]procVersionRow){
		"offline target":  func(r []procVersionRow) { r[2].Alive = "false" },
		"leader":          func(r []procVersionRow) { r[0].Role, r[2].Role = "FOLLOWER", "LEADER" },
		"mixed versions":  func(r []procVersionRow) { r[2].Version = "wrong" },
		"unknown version": func(r []procVersionRow) { r[1].Version = "" },
		"offline voter":   func(r []procVersionRow) { r[0].Alive = "false" },
	} {
		t.Run(name, func(t *testing.T) {
			rows := append([]procVersionRow{}, voters...)
			edit(rows)
			if _, err := special(rows); err == nil {
				t.Fatal("unsafe approval")
			}
		})
	}
	two := []procVersionRow{voters[0], voters[2]}
	for _, action := range []string{"remove_node", "restart", store.SrMaintenanceEnter} {
		if _, err = evaluateFEPolicy(two, n, action, feApproved); err == nil {
			t.Fatal(action)
		}
	}
	if err = verifyTwoVoters(two, n, *p.TwoVoter); err == nil {
		t.Fatal("target still present")
	}
	if err = verifyTwoVoters(voters[:1], n, *p.TwoVoter); err == nil {
		t.Fatal("missing retained member")
	}
	if p, err = special(append(voters, procVersionRow{Host: "o", Role: "OBSERVER"})); err != nil || p.Voters != 3 {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestTwoVoterSubmission(t *testing.T) {
	n := &store.SrNode{Host: "c", EditPort: 9010}
	for _, tc := range []struct {
		name            string
		change          func([]procVersionRow)
		submit, execute bool
	}{
		{"lag", func(r []procVersionRow) { r[1].ReplayedJournalID = "1" }, true, true},
		{"unknown journals", func(r []procVersionRow) { r[0].ReplayedJournalID = ""; r[1].ReplayedJournalID = "-" }, true, true},
		{"offline target", func(r []procVersionRow) { r[2].Alive = "false" }, true, false},
		{"offline retained", func(r []procVersionRow) { r[1].Alive = "false" }, true, false},
		{"unknown version", func(r []procVersionRow) { r[2].Version = "" }, true, false},
		{"offline leader", func(r []procVersionRow) { r[0].Alive = "false" }, false, false},
		{"two leaders", func(r []procVersionRow) { r[1].Role = "LEADER" }, false, false},
		{"target leader", func(r []procVersionRow) { r[0].Role, r[2].Role = "FOLLOWER", "LEADER" }, false, false},
		{"no leader", func(r []procVersionRow) { r[0].Role = "FOLLOWER" }, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := healthyFE()
			for i := range rows {
				rows[i].Version = "v"
				rows[i].EditPort = "9010"
			}
			tc.change(rows)
			p, err := evaluateFEPolicy(rows, n, "remove_node", feSubmit)
			if (err == nil) != tc.submit || tc.submit && (p.TwoVoter == nil || p.Journal == "" || !tc.execute && len(p.Warnings) == 0) {
				t.Fatalf("preview %+v %v", p, err)
			}
			if _, err = evaluateFEPolicy(rows, n, "remove_node", feApproved); (err == nil) != tc.execute {
				t.Fatalf("execution %v", err)
			}
			if tc.execute {
				if err = verifyTwoVoters(rows[:2], n, *p.TwoVoter); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestTwoVoterStepsSingleTarget(t *testing.T) {
	steps := []store.SrChangeStep{}
	for _, key := range []string{"drop_follower_c", "stop_node_c", "verify_frontends", "finalize"} {
		steps = append(steps, store.SrChangeStep{NodeID: "c", StepKey: key})
	}
	if !validTwoVoterSteps(steps) {
		t.Fatal("valid sequence rejected")
	}
	for i := range steps {
		steps[i].NodeID = "b"
		if validTwoVoterSteps(steps) {
			t.Fatalf("accepted other node at step %d", i)
		}
		steps[i].NodeID = "c"
	}
	steps[1].StepKey = "stop_node_b"
	if validTwoVoterSteps(steps) {
		t.Fatal("accepted other service")
	}
}
