package cdc

import (
	"fmt"
	"strings"
	"testing"
)

func TestRoutineLoadNameFor_prefixRl(t *testing.T) {
	if got := GenerateRoutineLoadName("test", "order_db", "tbl_order"); got != "rl_test_order_db_tbl_order" {
		t.Fatalf("GenerateRoutineLoadName: %s", got)
	}
	// 自定义 topic_prefix 与默认不同 → rl_{topic_prefix}_{target}
	if got := RoutineLoadNameFor("test", "order_db", "rt_test_db_order_master", "tbl_order"); got != "rl_rt_test_db_order_master_tbl_order" {
		t.Fatalf("custom prefix: %s", got)
	}
	// 默认前缀与 {env}_{db} 相同 → 与 GenerateRoutineLoadName 一致
	if got := RoutineLoadNameFor("test", "order_db", "test_order_db", "tbl_order"); got != "rl_test_order_db_tbl_order" {
		t.Fatalf("default prefix: %s", got)
	}
	if got := AddTableRoutineLoadName("tbl_authorization"); got != "rl_tbl_authorization" {
		t.Fatalf("add table name: %s", got)
	}
	if got := RoutineLoadNameForTask("add_table", "beijing", "db_member_profile", "rt_bj_db_member_profile", "tbl_authorization"); got != "rl_tbl_authorization" {
		t.Fatalf("add table task: %s", got)
	}
	if got := RoutineLoadNameForTask("init", "test", "order_db", "rt_test_db_order_master", "tbl_order"); got != "rl_rt_test_db_order_master_tbl_order" {
		t.Fatalf("init keeps prefix: %s", got)
	}
}

func TestResolveInitNaming_defaults(t *testing.T) {
	n := ResolveInitNaming(InitNamingInput{Env: "test", SourceDB: "db_ai"})
	if n.PublicationName != "rt_test_db_ai" || n.ConnectorName != "rt_test_db_ai" || n.TopicPrefix != "rt_test_db_ai" {
		t.Fatalf("naming=%+v", n)
	}
	if !strings.HasPrefix(n.SlotName, "slot_test_db_ai_") {
		t.Fatalf("slot=%s", n.SlotName)
	}
	suffix := strings.TrimPrefix(n.SlotName, "slot_test_db_ai_")
	if len(suffix) != 6 {
		t.Fatalf("slot suffix want 6 hex, got %q", suffix)
	}
}

func TestResolveInitNaming_publicationCascade(t *testing.T) {
	n := ResolveInitNaming(InitNamingInput{
		Env:             "test",
		SourceDB:        "db_dba_000",
		PublicationName: "test_db_dba",
	})
	if n.PublicationName != "test_db_dba" || n.ConnectorName != "test_db_dba" || n.TopicPrefix != "test_db_dba" {
		t.Fatalf("cascade=%+v", n)
	}
	if !strings.HasPrefix(n.SlotName, "slot_test_db_dba_000_") {
		t.Fatalf("slot=%s", n.SlotName)
	}
}

func TestResolveInitNaming_explicitSlotKept(t *testing.T) {
	n := ResolveInitNaming(InitNamingInput{
		Env:      "test",
		SourceDB: "db_ai",
		SlotName: "slot_custom",
	})
	if n.SlotName != "slot_custom" {
		t.Fatalf("slot=%s", n.SlotName)
	}
	if n.PublicationName != "rt_test_db_ai" || n.ConnectorName != "rt_test_db_ai" {
		t.Fatalf("pub=%s connector=%s", n.PublicationName, n.ConnectorName)
	}
}

func TestResolveInitNaming_connectorFollowsPublication(t *testing.T) {
	n := ResolveInitNaming(InitNamingInput{
		Env:             "test",
		SourceDB:        "db_ai",
		PublicationName: "srt_test_db_ai",
		ConnectorName:   "other_conn",
		TopicPrefix:     "keep_topic",
	})
	if n.PublicationName != "srt_test_db_ai" || n.ConnectorName != "srt_test_db_ai" {
		t.Fatalf("names=%+v", n)
	}
	if n.TopicPrefix != "keep_topic" {
		t.Fatalf("topic=%s", n.TopicPrefix)
	}
	if !strings.HasPrefix(n.SlotName, "slot_test_db_ai_") {
		t.Fatalf("slot=%s", n.SlotName)
	}
}

func TestRoutineLoadProbeNamesLegacyFallback(t *testing.T) {
	got := routineLoadProbeNames("init", "test", "db_sc_inventory", "", "tbl_batch_adjust", false)
	if len(got) != 2 || got[0] != "rl_test_db_sc_inventory_tbl_batch_adjust" || got[1] != "rl_tbl_batch_adjust" {
		t.Fatalf("probe=%v", got)
	}
	add := routineLoadProbeNames("add_table", "test", "db_sc_inventory", "", "tbl_batch_adjust", false)
	if len(add) != 1 || add[0] != "rl_tbl_batch_adjust" {
		t.Fatalf("add=%v", add)
	}
}

func TestRoutineLoadMissingNoJobFallsBack(t *testing.T) {
	err := fmt.Errorf("Error 1064: Getting analyzing error. Detail message: There is no job named rl_test_db_sc_inventory_tbl_batch_adjust")
	if !routineLoadMissing(err) {
		t.Fatal("no job should be missing")
	}
	names := routineLoadProbeNames("init", "test", "db_sc_inventory", "", "tbl_batch_adjust", false)
	if len(names) != 2 || names[1] != "rl_tbl_batch_adjust" {
		t.Fatalf("fallback=%v", names)
	}
	if routineLoadMissing(fmt.Errorf("connection refused")) {
		t.Fatal("connection error is not a missing job")
	}
}

func TestRoutineLoadNameForExtra_fanoutUsesSharedPrefix(t *testing.T) {
	extra := map[string]string{"env": "test", "topic_prefix": "rt_test_shop_000", "cdc_fanout_from": "parent"}
	if got := RoutineLoadNameForExtra("init", extra, "shop_001", "tbl_order"); got != "rl_rt_test_shop_000_tbl_order" {
		t.Fatalf("fanout rl=%s", got)
	}
}
