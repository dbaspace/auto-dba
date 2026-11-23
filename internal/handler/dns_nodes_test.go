package handler

import (
	"testing"

	"auto-dba/internal/dbdeploy"
	"auto-dba/internal/dns"
	"auto-dba/internal/store"
)

func TestJoinNodesUsesHeartbeatIP(t *testing.T) {
	beats := []dns.Node{
		{IP: "10.0.0.5", Name: "dns-a", UpdatedTime: 1},
		{IP: "10.0.0.9", Name: "legacy", UpdatedTime: 1},
	}
	linked := []dbdeploy.DNSNode{
		{Host: "dns-a.example", HeartbeatIP: "10.0.0.5", ClusterName: "svc"},
		{Host: "10.0.0.7", ClusterName: "svc"},
	}
	got := joinNodes(beats, linked)
	if len(got) != 3 {
		t.Fatalf("len=%d %+v", len(got), got)
	}
	if !got[0].Deployed || got[0].ClusterName != "svc" || got[0].Host != "dns-a.example" {
		t.Fatalf("heartbeat ip not aligned: %+v", got[0])
	}
	if got[1].Deployed {
		t.Fatalf("unlinked beat marked linked: %+v", got[1])
	}
	if !got[2].Deployed || got[2].IP != "10.0.0.7" || got[2].UpdatedTime != 0 {
		t.Fatalf("linked node without beat: %+v", got[2])
	}
}

func TestJoinNodesFallsBackToHost(t *testing.T) {
	got := joinNodes([]dns.Node{{IP: "10.0.0.5", Name: "dns-a"}}, []dbdeploy.DNSNode{{Host: "dns-a", ClusterName: "svc"}})
	if len(got) != 1 || !got[0].Deployed {
		t.Fatalf("host match by name failed: %+v", got)
	}
}

func TestAdoptedOptionsSkipDBHost(t *testing.T) {
	if _, err := dns.ParseDeployOptions(`{"listen":"0.0.0.0:53","adopted":true}`); err != nil {
		t.Fatalf("adopted without upstream/db_host: %v", err)
	}
	if _, err := dns.ParseDeployOptions(`{"listen":"0.0.0.0:53","adopted":true,"upstream":"bad"}`); err == nil {
		t.Fatal("bad upstream must fail")
	}
	if _, err := dns.ParseDeployOptions(`{"listen":"0.0.0.0:53","upstream":"1.1.1.1:53"}`); err == nil {
		t.Fatal("deploy still requires db_host")
	}
}

func TestBuildServicesGroupsNodes(t *testing.T) {
	svcs := []dbdeploy.DNSService{
		{Cluster: store.DbDeployCluster{ID: "c1", Name: "deployed"}, Nodes: []store.DbDeployNode{{Host: "10.0.0.5"}}},
		{Cluster: store.DbDeployCluster{ID: "c2", Name: "legacy"}, Options: dns.DeployOptions{Adopted: true}, Nodes: []store.DbDeployNode{{Host: "10.0.0.8"}}},
	}
	views := []nodeView{
		{Node: dns.Node{IP: "10.0.0.5", UpdatedTime: 10, Online: true}, Deployed: true, ClusterID: "c1"},
		{Node: dns.Node{IP: "10.0.0.8"}, Deployed: true, Adopted: true, ClusterID: "c2"},
		{Node: dns.Node{IP: "10.0.0.9", UpdatedTime: 10}},
	}
	list, unmanaged := buildServices(svcs, views)
	if len(list) != 2 || list[0].Source != "deploy" || list[1].Source != "adopt" {
		t.Fatalf("list=%+v", list)
	}
	if list[0].OnlineCount != 1 || !list[0].DBConnected {
		t.Fatalf("deployed counts: %+v", list[0])
	}
	if list[1].DBConnected || len(list[1].Nodes) != 1 {
		t.Fatalf("adopted without beat: %+v", list[1])
	}
	if len(unmanaged) != 1 || unmanaged[0].IP != "10.0.0.9" {
		t.Fatalf("unmanaged=%+v", unmanaged)
	}
}

func TestDNSClusterLinked(t *testing.T) {
	cl := &store.DbDeployCluster{Status: store.DbDeployStatusFailed}
	if dbdeploy.DNSClusterLinked(cl, dns.DeployOptions{}) {
		t.Fatal("failed first deploy must not be linked")
	}
	if !dbdeploy.DNSClusterLinked(cl, dns.DeployOptions{Linked: true}) {
		t.Fatal("upgrade failure keeps link")
	}
	if !dbdeploy.DNSClusterLinked(&store.DbDeployCluster{Status: store.DbDeployStatusReady}, dns.DeployOptions{}) {
		t.Fatal("ready is linked")
	}
	if !dbdeploy.DNSClusterLinked(cl, dns.DeployOptions{Adopted: true}) {
		t.Fatal("adopted is linked")
	}
	if got := dns.MarkLinked(`{"listen":"0.0.0.0:53","upstream":"1.1.1.1:53","db_host":"h"}`); got == "" {
		t.Fatal("empty")
	} else if opt, err := dns.ParseDeployOptions(got); err != nil || !opt.Linked || opt.DBHost != "h" {
		t.Fatalf("mark linked: %v %+v", err, opt)
	}
}
