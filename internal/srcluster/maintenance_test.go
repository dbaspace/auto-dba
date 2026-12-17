package srcluster

import (
	"context"
	"strings"
	"testing"

	"auto-dba/internal/store"
)

func healthyFE() []procVersionRow {
	return []procVersionRow{
		{Host: "a", Role: "LEADER", Alive: "true", ReplayedJournalID: "101"},
		{Host: "b", Role: "FOLLOWER", Alive: "true", ReplayedJournalID: "101"},
		{Host: "c", Role: "FOLLOWER", Alive: "true", ReplayedJournalID: "101", EditPort: "9010"},
	}
}
func TestFESafety(t *testing.T) {
	rows := healthyFE()
	n := &store.SrNode{Component: "fe", Host: "c", EditPort: 9010}
	p, err := evaluateFE(rows, n, store.SrMaintenanceEnter)
	if err != nil || p.Online != 2 || p.Quorum != 2 || p.After != 3 {
		t.Fatalf("%+v %v", p, err)
	}
	if p, err = evaluateFE(rows, n, "remove_node"); err == nil || p.After != 2 || !strings.Contains(err.Error(), "临时维护") {
		t.Fatalf("%+v %v", p, err)
	}
	for _, tc := range []struct {
		name string
		edit func([]procVersionRow)
	}{
		{"offline", func(r []procVersionRow) { r[1].Alive = "false" }},
		{"unsynced", func(r []procVersionRow) { r[1].ReplayedJournalID = "100" }},
		{"no position", func(r []procVersionRow) { r[1].ReplayedJournalID = "" }},
		{"election", func(r []procVersionRow) { r[0].Role = "FOLLOWER"; r[2].Role = "LEADER" }},
		{"unknown", func(r []procVersionRow) { r[1].Role = "UNKNOWN" }},
		{"no leader", func(r []procVersionRow) { r[0].Role = "FOLLOWER" }},
		{"wrong port", func(r []procVersionRow) { r[2].EditPort = "9009" }},
		{"missing target", func(r []procVersionRow) { r[2].Host = "new" }},
		{"target down", func(r []procVersionRow) { r[2].Alive = "false" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := healthyFE()
			tc.edit(r)
			if _, x := evaluateFE(r, n, store.SrMaintenanceEnter); x == nil {
				t.Fatal("未阻断不安全操作")
			}
		})
	}
}
func TestFERecoveryAndSecondMaintenance(t *testing.T) {
	rows := healthyFE()
	n := &store.SrNode{Host: "c"}
	if verifyMaintenance(rows, n, true) == nil {
		t.Fatal("未离线")
	}
	rows[2].Alive = "false"
	if err := verifyMaintenance(rows, n, true); err != nil {
		t.Fatal(err)
	}
	if _, err := evaluateFE(rows, &store.SrNode{Host: "b"}, store.SrMaintenanceEnter); err == nil {
		t.Fatal("重复维护破坏多数派")
	}
	if verifyMaintenance(rows, n, false) == nil {
		t.Fatal("离线不能结束维护")
	}
	rows[2].Alive = "true"
	rows[2].ReplayedJournalID = "100"
	if verifyMaintenance(rows, n, false) == nil {
		t.Fatal("落后不能结束维护")
	}
	rows[2].ReplayedJournalID = "101"
	if err := verifyMaintenance(rows, n, false); err != nil {
		t.Fatal(err)
	}
}
func TestObserverMembership(t *testing.T) {
	n := &store.SrNode{Host: "o", FeRole: "observer", Component: "fe"}
	rows := healthyFE()
	if p, err := evaluateFE(rows, n, "add_node"); err != nil || p.After != 3 {
		t.Fatalf("%+v %v", p, err)
	}
	rows = append(rows, procVersionRow{Host: "o", Role: "OBSERVER", Alive: "true", ReplayedJournalID: "101"})
	for _, op := range []string{"remove_node", store.SrMaintenanceEnter} {
		p, err := evaluateFE(rows, n, op)
		if err != nil || p.Online != 3 || p.After != 3 || p.Quorum != 2 {
			t.Fatalf("%+v %v", p, err)
		}
	}
	e := &Engine{Cfg: Config{DryRun: true}}
	for _, role := range []string{"OBSERVER", "FOLLOWER"} {
		n.FeRole = strings.ToLower(role)
		for op, fn := range map[string]func(context.Context, *store.SrCluster, *store.SrNode, *store.SrChangeStep) error{"ADD": e.stepAddFollower, "DROP": e.stepDropFollower} {
			s := &store.SrChangeStep{}
			err := fn(context.Background(), &store.SrCluster{FeEditPort: 9010}, n, s)
			if err != nil || s.LogText != "dry-run: ALTER SYSTEM "+op+" "+role+" \"o:9010\"" {
				t.Fatalf("%s %v", s.LogText, err)
			}
		}
	}
}
func TestMaintenanceGuardLeavesBEAlone(t *testing.T) {
	e := &Engine{}
	for _, typ := range []string{store.SrChangeRemoveBE, store.SrChangeDecommissionBE, store.SrChangeRestart, store.SrChangeStopNode, store.SrChangeAddBE} {
		unlock, err := e.guardFE(context.Background(), &store.SrChange{Type: typ, Steps: []store.SrChangeStep{{NodeID: "b"}}}, map[string]*store.SrNode{"b": {Component: "be"}})
		if err != nil {
			t.Fatal(err)
		}
		unlock()
	}
}
