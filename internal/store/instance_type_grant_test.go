package store

import "testing"

func TestVisibleInstanceTypesKeepsAllUntilMenusExist(t *testing.T) {
	all := []InstanceTypeOption{{Value: "mysql", Label: "MySQL"}, {Value: "oracle", Label: "Oracle"}}
	got := VisibleInstanceTypes(all, nil, true)
	if len(got) != 2 {
		t.Fatalf("未授权菜单前应保留全部类型，得到 %d", len(got))
	}
}

func TestVisibleInstanceTypesHonorsGrant(t *testing.T) {
	all := []InstanceTypeOption{{Value: "MySQL", Label: "MySQL"}, {Value: "oracle", Label: "Oracle"}}
	got := VisibleInstanceTypes(all, map[string]bool{"mysql": true}, false)
	if len(got) != 1 || got[0].Value != "MySQL" {
		t.Fatalf("只应留下已授权类型，得到 %#v", got)
	}
}

func TestVisibleInstanceTypesEmptyWhenAllRevoked(t *testing.T) {
	all := []InstanceTypeOption{{Value: "mysql", Label: "MySQL"}}
	got := VisibleInstanceTypes(all, map[string]bool{}, false)
	if len(got) != 0 {
		t.Fatalf("全部收回后应为空，得到 %#v", got)
	}
}

func TestInstanceTypeMenuIdentity(t *testing.T) {
	if InstanceTypeURN("MySQL") != "um.action.instances.type.mysql" {
		t.Fatal(InstanceTypeURN("MySQL"))
	}
	if InstanceTypeMenuID("cockroachdb") != "m-act-inst-type-cockroachdb" {
		t.Fatal(InstanceTypeMenuID("cockroachdb"))
	}
}
