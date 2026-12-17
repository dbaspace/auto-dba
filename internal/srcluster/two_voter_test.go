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
	special := func(r []procVersionRow) (FECheck, error) { return evaluateFEPolicy(r, n, "remove_node", true) }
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
		"lag":             func(r []procVersionRow) { r[1].ReplayedJournalID = "1" },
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
		if _, err = evaluateFEPolicy(two, n, action, true); err == nil {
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
