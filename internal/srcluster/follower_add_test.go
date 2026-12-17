package srcluster

import (
	"strings"
	"testing"

	"auto-dba/internal/nodecheck"
	"auto-dba/internal/store"
)

func TestFollowerAddChecks(t *testing.T) {
	n := &store.SrNode{Component: "fe", Host: "c", FeRole: "follower", EditPort: 9010}
	for _, tc := range []struct {
		name    string
		edit    func([]procVersionRow)
		blocked string
	}{
		{"lag", func(r []procVersionRow) { r[1].ReplayedJournalID = "30" }, ""},
		{"missing follower log", func(r []procVersionRow) { r[1].ReplayedJournalID = "" }, ""},
		{"missing leader log", func(r []procVersionRow) { r[0].ReplayedJournalID = "-" }, ""},
		{"offline follower", func(r []procVersionRow) { r[1].Alive = "false" }, "fe_quorum"},
		{"unjoined follower", func(r []procVersionRow) { r[1].Join = "false" }, "fe_quorum"},
		{"offline leader", func(r []procVersionRow) { r[0].Alive = "false" }, "fe_leader"},
		{"two leaders", func(r []procVersionRow) { r[1].Role = "LEADER" }, "fe_leader"},
		{"no leader", func(r []procVersionRow) { r[0].Role = "FOLLOWER" }, "fe_leader"},
		{"duplicate", func(r []procVersionRow) { r[1].Host = "c" }, "fe_topology"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := healthyFE()[:2]
			tc.edit(rows)
			for _, stage := range []feStage{feStandard, feSubmit} {
				p, err := evaluateFEPolicy(rows, n, "add_node", stage)
				result := nodecheck.NewResult()
				reportFollowerChecks(result, p, err)
				if tc.blocked != "" {
					if result.OK || result.Failed(tc.blocked) == nil {
						t.Fatalf("%+v", result)
					}
				} else {
					if !result.OK || result.Get("fe_journal") == nil || result.Get("fe_journal").Level != "warn" || p.After != 3 {
						t.Fatalf("%+v %v", result, err)
					}
					obs := &store.SrNode{Host: "o", FeRole: "observer"}
					if _, err = evaluateFE(rows, obs, "add_node"); err == nil {
						t.Fatal("observer check relaxed")
					}
				}
			}
		})
	}
	if _, err := evaluateFE(healthyFE(), &store.SrNode{Host: "d"}, "add_node"); err == nil {
		t.Fatal("3 -> 4 allowed")
	}
}

func TestAddedFollowerVerification(t *testing.T) {
	n := &store.SrNode{Host: "c", EditPort: 9010}
	rows := healthyFE()
	rows[2].Join = "true"
	rows[1].ReplayedJournalID = "30"
	rows[2].ReplayedJournalID = ""
	if p, err := verifyAddedFollower(rows, n); err != nil || p.Online != 3 || !strings.Contains(p.Journal, "未知") {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := verifyAddedFollower(rows[:2], n); err == nil {
		t.Fatal("absent target")
	}
	minority := append([]procVersionRow{}, rows...)
	minority[1].Alive = "false"
	minority = append(minority, procVersionRow{Host: "d", Role: "FOLLOWER", Alive: "false"})
	if _, err := verifyAddedFollower(minority, n); err == nil {
		t.Fatal("lost quorum")
	}
	for name, edit := range map[string]func([]procVersionRow){
		"not joined":   func(r []procVersionRow) { r[2].Join = "false" },
		"unknown join": func(r []procVersionRow) { r[2].Join = "" },
		"offline":      func(r []procVersionRow) { r[2].Alive = "false" },
		"wrong role":   func(r []procVersionRow) { r[2].Role = "OBSERVER" },
		"wrong port":   func(r []procVersionRow) { r[2].EditPort = "9011" },
		"lost leader":  func(r []procVersionRow) { r[0].Alive = "false" },
	} {
		t.Run(name, func(t *testing.T) {
			r := append([]procVersionRow{}, rows...)
			edit(r)
			if _, err := verifyAddedFollower(r, n); err == nil {
				t.Fatal("unsafe completion")
			}
		})
	}
}
