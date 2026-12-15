package bizservice

import (
	"errors"
	"testing"
)

func TestApplyKeepsRenamedService(t *testing.T) {
	services := []Service{{
		ID: "s1", TenantID: "t", Name: "订单", Status: StatusRetired,
		Code: "order", Owner: "alice", Description: "人工说明",
	}}
	runtimes := []Runtime{{
		ID: "r1", ServiceID: "s1", TenantID: "t", ClusterID: "c1",
		Namespace: "app", Kind: KindDeployment, Name: "order", Missing: true,
	}}
	objects := []Object{{Namespace: "app", Kind: KindDeployment, Name: "order"}}
	outS, outR, res, _ := Apply(services, runtimes, objects, Scope{
		TenantID: "t", ClusterID: "c1", EnvID: "test",
	}, "now", nil)
	if res.Created != 0 || res.Merged != 0 || res.Existing != 1 || res.Missing != 0 {
		t.Fatalf("result %+v", res)
	}
	if outS[0].Name != "订单" || outS[0].Status != StatusRetired || outS[0].Code != "order" || outS[0].Owner != "alice" || outS[0].Description != "人工说明" {
		t.Fatalf("edited service changed: %+v", outS[0])
	}
	if len(outS) != 1 || len(outR) != 1 || outR[0].Missing || outR[0].LastSyncedAt != "now" || outR[0].Name != "order" {
		t.Fatalf("runtime changed: %+v %+v", outS, outR)
	}
}

func TestApplyMergesDeploymentAndServiceOntoSameName(t *testing.T) {
	services := []Service{{ID: "s1", TenantID: "t", Name: "order", Status: StatusActive}}
	objects := []Object{
		{Namespace: "app", Kind: KindDeployment, Name: "order"},
		{Namespace: "app", Kind: KindService, Name: "order"},
		{Namespace: "other", Kind: KindDeployment, Name: "order"},
	}
	outS, outR, res, _ := Apply(services, nil, objects, Scope{
		TenantID: "t", ClusterID: "c1", EnvID: "test",
	}, "now", nil)
	if res.Created != 0 || res.Merged != 3 || res.Existing != 0 {
		t.Fatalf("result %+v", res)
	}
	if len(outS) != 1 || outS[0].Name != "order" || len(outR) != 3 {
		t.Fatalf("services=%+v runtimes=%+v", outS, outR)
	}
	for _, rt := range outR {
		if rt.ServiceID != "s1" || rt.EnvID != "test" || rt.Name != "order" {
			t.Fatalf("runtime: %+v", rt)
		}
	}
}

func TestApplyMissingStaysInsideScope(t *testing.T) {
	runtimes := []Runtime{
		{ID: "a", ServiceID: "s", TenantID: "t", ClusterID: "c1", Namespace: "app", Kind: KindDeployment, Name: "gone"},
		{ID: "b", ServiceID: "s", TenantID: "t", ClusterID: "c2", Namespace: "app", Kind: KindDeployment, Name: "other-cluster"},
		{ID: "c", ServiceID: "s", TenantID: "t", ClusterID: "c1", Namespace: "keep", Kind: KindDeployment, Name: "stay"},
		{ID: "d", ServiceID: "s", TenantID: "t", ClusterID: "c1", Namespace: "kube-system", Kind: KindService, Name: "coredns"},
		{ID: "e", ServiceID: "s", TenantID: "t", ClusterID: "", Namespace: "", Kind: "", Name: "手工"},
	}
	_, outR, res, _ := Apply(nil, runtimes, nil, Scope{
		TenantID: "t", ClusterID: "c1", Namespaces: []string{"app"},
	}, "now", nil)
	if res.Missing != 1 {
		t.Fatalf("missing %d %+v", res.Missing, outR)
	}
	if !outR[0].Missing || outR[1].Missing || outR[2].Missing || outR[3].Missing || outR[4].Missing {
		t.Fatalf("flags: %+v", outR)
	}
}

func TestApplySkipsSystemNamespaceUnlessSelected(t *testing.T) {
	objects := []Object{{Namespace: "kube-system", Kind: KindService, Name: "coredns"}}
	outS, _, res, _ := Apply(nil, nil, objects, Scope{TenantID: "t", ClusterID: "c1"}, "now", nil)
	if res.Created != 0 || len(outS) != 0 {
		t.Fatalf("system ns was imported: %+v %+v", res, outS)
	}
	outS, _, res, _ = Apply(nil, nil, objects, Scope{
		TenantID: "t", ClusterID: "c1", Namespaces: []string{"kube-system"},
	}, "now", nil)
	if res.Created != 1 || len(outS) != 1 || outS[0].Name != "coredns" {
		t.Fatalf("explicit system ns: %+v %+v", res, outS)
	}
}

func TestMergeSyncDoesNotMarkMissingWhenListFails(t *testing.T) {
	runtimes := []Runtime{{
		ID: "a", ServiceID: "s", ClusterID: "c1", Namespace: "app", Kind: KindDeployment, Name: "order",
	}}
	_, outR, res, _, err := MergeSync(errors.New("list deployments"), nil, runtimes, nil, Scope{
		TenantID: "t", ClusterID: "c1",
	}, "now", nil)
	if err == nil || res.Missing != 0 || outR[0].Missing {
		t.Fatalf("err=%v res=%+v rt=%+v", err, res, outR)
	}
}

func TestCollectPagesFollowsContinueAndStopsOnError(t *testing.T) {
	calls := 0
	all, err := CollectPages(func(cont string) (Page, error) {
		calls++
		if cont == "" {
			return Page{Items: []Object{{Name: "a"}}, Next: "p2"}, nil
		}
		if cont == "p2" {
			return Page{Items: []Object{{Name: "b"}}, Next: ""}, nil
		}
		t.Fatalf("unexpected continue %s", cont)
		return Page{}, nil
	})
	if err != nil || len(all) != 2 || all[0].Name != "a" || all[1].Name != "b" || calls != 2 {
		t.Fatalf("all=%+v err=%v calls=%d", all, err, calls)
	}
	_, err = CollectPages(func(cont string) (Page, error) {
		if cont == "" {
			return Page{Items: []Object{{Name: "a"}}, Next: "p2"}, nil
		}
		return Page{}, errors.New("page failed")
	})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestApplyCollapsesVersionSuffix(t *testing.T) {
	objects := []Object{
		{Namespace: "app", Kind: KindDeployment, Name: "ai-assistant"},
		{Namespace: "app", Kind: KindDeployment, Name: "ai-assistant-v1"},
		{Namespace: "app", Kind: KindService, Name: "ai-assistant-v2"},
		{Namespace: "app", Kind: KindDeployment, Name: "ai-assistant-v3"},
	}
	outS, outR, res, folds := Apply(nil, nil, objects, Scope{TenantID: "t", ClusterID: "c1"}, "now", nil)
	if res.Created != 2 || res.Merged != 1 || res.Skipped != 1 || len(folds) != 0 {
		t.Fatalf("result %+v folds %+v services %+v", res, folds, outS)
	}
	if len(outS) != 2 {
		t.Fatalf("services %+v", outS)
	}
	names := map[string]int{}
	for _, s := range outS {
		names[s.Name]++
	}
	if names["ai-assistant"] != 1 || names["ai-assistant-v3"] != 1 {
		t.Fatalf("names %+v", outS)
	}
	got := map[string]string{}
	for _, rt := range outR {
		got[rt.Name] = rt.ServiceID
	}
	if got["ai-assistant"] == "" || got["ai-assistant"] != got["ai-assistant-v1"] || got["ai-assistant-v2"] != "" {
		t.Fatalf("runtimes %+v", outR)
	}
	if got["ai-assistant-v3"] == got["ai-assistant"] {
		t.Fatalf("v3 was merged: %+v", outR)
	}
}

func TestApplyFoldsExistingVersionedRow(t *testing.T) {
	services := []Service{
		{ID: "keep", TenantID: "t", Name: "ai-assistant", Status: StatusActive, Code: "ai", Owner: "alice", Description: "人工"},
		{ID: "old", TenantID: "t", Name: "ai-assistant-v1", Status: StatusRetired, Code: "old", Owner: "bob"},
	}
	runtimes := []Runtime{{
		ID: "r1", ServiceID: "old", TenantID: "t", ClusterID: "c1", Namespace: "app", Kind: KindDeployment, Name: "ai-assistant-v1",
	}}
	outS, outR, _, folds := Apply(services, runtimes, []Object{{
		Namespace: "app", Kind: KindDeployment, Name: "ai-assistant-v1",
	}}, Scope{TenantID: "t", ClusterID: "c1"}, "now", nil)
	if len(outS) != 1 || outS[0].ID != "keep" || outS[0].Name != "ai-assistant" || outS[0].Owner != "alice" || outS[0].Code != "ai" || outS[0].Description != "人工" {
		t.Fatalf("keeper %+v", outS)
	}
	if len(folds) != 1 || folds[0].FromID != "old" || folds[0].ToID != "keep" {
		t.Fatalf("folds %+v", folds)
	}
	if len(outR) != 1 || outR[0].ServiceID != "keep" || outR[0].Name != "ai-assistant-v1" {
		t.Fatalf("runtime %+v", outR)
	}
}

func TestApplyRenamesLoneV1(t *testing.T) {
	services := []Service{{ID: "s1", TenantID: "t", Name: "ai-assistant-v1", Status: StatusRetired, Owner: "alice"}}
	outS, outR, _, folds := Apply(services, []Runtime{{
		ID: "r1", ServiceID: "s1", TenantID: "t", ClusterID: "c1", Namespace: "app", Kind: KindDeployment, Name: "ai-assistant-v1",
	}}, nil, Scope{TenantID: "t", ClusterID: "c1"}, "now", nil)
	if len(folds) != 0 || len(outS) != 1 || outS[0].Name != "ai-assistant" || outS[0].Owner != "alice" || len(outR) != 1 || outR[0].Name != "ai-assistant-v1" {
		t.Fatalf("services %+v runtimes %+v folds %+v", outS, outR, folds)
	}
}

func TestApplyDropsV2ServiceAndRuntime(t *testing.T) {
	services := []Service{
		{ID: "keep", TenantID: "t", Name: "ai-assistant", Status: StatusActive, Code: "ai", Owner: "alice", Description: "人工"},
		{ID: "v2", TenantID: "t", Name: "ai-assistant-v2", Status: StatusRetired, Owner: "bob"},
		{ID: "only", TenantID: "t", Name: "foo-v2", Status: StatusActive},
	}
	runtimes := []Runtime{
		{ID: "r-keep", ServiceID: "keep", TenantID: "t", ClusterID: "c1", Namespace: "app", Kind: KindDeployment, Name: "ai-assistant"},
		{ID: "r-v2", ServiceID: "keep", TenantID: "t", ClusterID: "c1", Namespace: "app", Kind: KindService, Name: "ai-assistant-v2"},
		{ID: "r-only", ServiceID: "only", TenantID: "t", ClusterID: "c1", Namespace: "app", Kind: KindDeployment, Name: "foo-v2"},
	}
	outS, outR, _, folds := Apply(services, runtimes, []Object{
		{Namespace: "app", Kind: KindDeployment, Name: "ai-assistant"},
		{Namespace: "app", Kind: KindService, Name: "ai-assistant-v2"},
		{Namespace: "app", Kind: KindDeployment, Name: "foo-v2"},
	}, Scope{TenantID: "t", ClusterID: "c1"}, "now", nil)
	if len(outS) != 1 || outS[0].ID != "keep" || outS[0].Name != "ai-assistant" || outS[0].Owner != "alice" || outS[0].Code != "ai" {
		t.Fatalf("services %+v", outS)
	}
	if len(outR) != 1 || outR[0].Name != "ai-assistant" || outR[0].ServiceID != "keep" {
		t.Fatalf("runtimes %+v", outR)
	}
	got := map[string]string{}
	for _, f := range folds {
		got[f.FromID] = f.ToID
	}
	if got["v2"] != "keep" || got["only"] != "" {
		t.Fatalf("folds %+v", folds)
	}
}

func TestApplyKeepsManualName(t *testing.T) {
	services := []Service{{ID: "s1", TenantID: "t", Name: "订单", Status: StatusActive}}
	runtimes := []Runtime{{
		ID: "r1", ServiceID: "s1", TenantID: "t", ClusterID: "c1", Namespace: "app", Kind: KindDeployment, Name: "ai-assistant-v1",
	}}
	outS, outR, res, folds := Apply(services, runtimes, []Object{{
		Namespace: "app", Kind: KindDeployment, Name: "ai-assistant-v1",
	}}, Scope{TenantID: "t", ClusterID: "c1"}, "now", nil)
	if len(folds) != 0 || len(outS) != 1 || outS[0].Name != "订单" || res.Created != 0 || res.Existing != 1 {
		t.Fatalf("services %+v res %+v", outS, res)
	}
	if outR[0].ServiceID != "s1" || outR[0].Name != "ai-assistant-v1" {
		t.Fatalf("runtime %+v", outR)
	}
}

func TestApplySkipsFrontendAndDoesNotMarkMissing(t *testing.T) {
	services := []Service{{ID: "fe", TenantID: "t", Name: "fe-admin", Status: StatusActive}}
	runtimes := []Runtime{{
		ID: "r1", ServiceID: "fe", TenantID: "t", ClusterID: "c1", Namespace: "app", Kind: KindDeployment, Name: "fe-admin", Missing: false,
	}}
	objects := []Object{
		{Namespace: "app", Kind: KindDeployment, Name: "fe-admin"},
		{Namespace: "app", Kind: KindDeployment, Name: "fe-admin-v1"},
		{Namespace: "app", Kind: KindService, Name: "ai-assistant-fe"},
		{Namespace: "app", Kind: KindDeployment, Name: "order-fe-v2"},
		{Namespace: "app", Kind: KindDeployment, Name: "frontend"},
		{Namespace: "app", Kind: KindDeployment, Name: "feature-api"},
		{Namespace: "app", Kind: KindDeployment, Name: "ai-assistant"},
	}
	outS, outR, res, _ := Apply(services, runtimes, objects, Scope{TenantID: "t", ClusterID: "c1"}, "now", nil)
	if res.Skipped != 4 || res.Created != 3 {
		t.Fatalf("result %+v services %+v", res, outS)
	}
	for _, s := range outS {
		if s.Name == "fe-admin-v1" || s.Name == "ai-assistant-fe" || s.Name == "order-fe" {
			t.Fatalf("frontend imported: %+v", outS)
		}
	}
	for _, rt := range outR {
		if rt.ID == "r1" && rt.Missing {
			t.Fatalf("frontend marked missing: %+v", rt)
		}
	}
}
