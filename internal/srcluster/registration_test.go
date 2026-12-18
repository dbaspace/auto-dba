package srcluster

import (
	"context"
	"os"
	"testing"

	"auto-dba/internal/store"
	"github.com/google/uuid"
)

func TestRegistrationArchiveRestore(t *testing.T) {
	dsn := os.Getenv("AUTO_DBA_SR_TEST_DSN")
	if dsn == "" {
		t.Skip("requires isolated postgres")
	}
	db, err := store.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	c := store.SrCluster{TenantID: store.DefaultTenantID, Name: uuid.NewString(), Environment: "prod", Source: store.SrSourceRegister, Status: store.SrClusterReady, Version: "3.2.10"}
	nodes := []store.SrNode{{Component: "fe", Host: "a", Status: "ready"}, {Component: "fe", Host: "b", Status: "ready"}, {Component: "fe", Host: "x", Status: "ready"}}
	key := uuid.NewString()
	if db.SaveSrRegistration(&c, append(nodes, nodes[0]), key, "") == nil {
		t.Fatal("duplicate not rejected")
	}
	if got, e := db.GetSrCluster(c.ID); e != nil || got != nil {
		t.Fatal("partial commit", got, e)
	}
	must(db.SaveSrRegistration(&c, nodes, key, ""))
	defer db.DeleteSrCluster(c.ID)
	id, a, x := c.ID, nodes[0].ID, nodes[2].ID
	change := store.SrChange{ClusterID: id, Type: store.SrChangeAddFE, Status: store.SrChangeRunning}
	must(db.CreateSrChange(&change))
	if db.ArchiveSrRegistration(&c, key, "operator") == nil {
		t.Fatal("active change")
	}
	must(db.UpdateSrChangeStatus(change.ID, store.SrChangeFailed, ""))
	must(db.ArchiveSrRegistration(&c, key, "operator"))
	if got, e := db.GetSrCluster(id); got != nil || e != nil {
		t.Fatal("archived cluster visible", got, e)
	}
	if got, e := db.ListSrNodes(id); len(got) > 0 || e != nil {
		t.Fatal("archived nodes visible", got, e)
	}
	match, err := db.SrArchiveMatch(&c, key)
	must(err)
	if match != id {
		t.Fatal(match)
	}
	if db.SaveSrRegistration(&c, nodes[:2], "wrong", id) == nil {
		t.Fatal("incorrect identity")
	}
	must(db.SaveSrRegistration(&c, nodes[:2], key, id))
	if got, e := db.ListSrNodes(id); len(got) != 2 || e != nil || nodes[0].ID != a {
		t.Fatal("wrong restored nodes", got, e)
	}
	if got, e := db.GetSrNode(x); got != nil || e != nil {
		t.Fatal("stale node restored", got, e)
	}
	paths := LayoutProbeResult{FENodes: []LayoutFENode{{Host: "a", Verified: true, SoftwareBase: "/opt/expected"}, {Host: "b", Verified: true, SoftwareBase: "/opt/b"}}}
	eng := New(db, "", Config{})
	list, e := db.ListSrNodes(id)
	must(e)
	selected := map[string]string{a: "| → /opt/expected/fe|"}
	must(eng.ApplySelectedPaths(context.Background(), &c, list, &paths, selected, "test"))
	gotA, e := db.GetSrNode(a)
	must(e)
	gotB, e := db.GetSrNode(nodes[1].ID)
	must(e)
	if gotA.SoftwarePath != "/opt/expected/fe" || gotB.SoftwarePath != "" {
		t.Fatal("unselected path changed")
	}
	if got, e := db.GetSrChange(change.ID); got == nil || e != nil {
		t.Fatal("missing history", e)
	}
}
func TestJDKFixedSelection(t *testing.T) {
	objects := []OSSObject{{Key: "jdk-21.tar.gz"}, {Key: "jdk-11.tar.gz"}, {Key: "jdk-17.tar.gz"}}
	if pickOSSJDK(objects, "", 11, 11).Major != 11 || pickOSSJDK(objects, "", 11, 0).Major != 21 || pickOSSJDK(objects[:1], "", 11, 11) != nil {
		t.Fatal("OSS selection")
	}
	chk := &JavaCheckResp{Major: 21, SystemMajor: 21, SystemChecked: true, Candidates: []JavaCandidate{{Home: "/home/jdk", Preferred: true, Major: 21}, {Home: "/opt/11", Major: 11}}}
	if d := decideJDK("fe", "3.2.10", chk, 11, 11, nil, ""); d.JavaHome != "/opt/11" || d.Status != jdkInstall {
		t.Fatal(d)
	}
	chk.Candidates = nil
	if d := decideJDK("fe", "3.2.10", chk, 11, 11, nil, ""); d.Status != jdkFail {
		t.Fatal(d)
	}
}
