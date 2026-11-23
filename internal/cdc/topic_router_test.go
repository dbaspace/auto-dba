package cdc

import (
	"reflect"
	"testing"
)

func shardRouterCfg() map[string]string {
	cfg := map[string]string{
		"transforms":             "filter,unwrap",
		"transforms.filter.type": "io.debezium.transforms.Filter",
		"transforms.unwrap.type": "io.debezium.transforms.ExtractNewRecordState",
	}
	applyShardRouterTransforms(cfg, []ShardGroup{{LogicalName: "tbl_order_save_fail", Regex: shardTableRegexPart("tbl_order_save_fail")}})
	return cfg
}

func TestTopicRoutersFromConfig_ByLogicalTableRouter(t *testing.T) {
	routers := TopicRoutersFromConfig(shardRouterCfg())
	if len(routers) != 1 {
		t.Fatalf("routers=%d", len(routers))
	}
	got := RouteTopic("rt_bj_db_order_master.public.tbl_order_save_fail_14", routers)
	if got != "rt_bj_db_order_master.public.tbl_order_save_fail" {
		t.Fatalf("routed=%s", got)
	}
	if got := RouteTopic("rt_bj_db_order_master.public.tbl_order", routers); got != "rt_bj_db_order_master.public.tbl_order" {
		t.Fatalf("unrelated topic changed: %s", got)
	}
	if got := RouteTopic("rt.public.tbl_order_save_fail", routers); got != "rt.public.tbl_order_save_fail" {
		t.Fatalf("logical topic changed: %s", got)
	}
}

func TestTopicRoutersFromConfig_RegexRouter(t *testing.T) {
	cfg := map[string]string{
		"transforms":                   "route",
		"transforms.route.type":        kafkaRegexRouterType,
		"transforms.route.regex":       `(.*)\.public\.(t_a)_[0-9]+`,
		"transforms.route.replacement": "$1.public.$2",
	}
	got := RouteTopic("cdc.public.t_a_3", TopicRoutersFromConfig(cfg))
	if got != "cdc.public.t_a" {
		t.Fatalf("routed=%s", got)
	}
}

func TestResolveTaskKafkaTopics_SinglesRoutedToLogical(t *testing.T) {
	maps := []TableMapping{
		{SourceTables: []string{"tbl_order_save_fail_0"}, TargetTable: "tbl_order_save_fail_0"},
		{SourceTables: []string{"tbl_order_save_fail_1"}, TargetTable: "tbl_order_save_fail_1"},
		{SourceTables: []string{"tbl_plain"}, TargetTable: "tbl_plain"},
	}
	routers := TopicRoutersFromConfig(shardRouterCfg())
	got := ResolveTaskKafkaTopics("rt", "public", maps, nil, routers)
	want := []string{"rt.public.tbl_order_save_fail", "rt.public.tbl_plain"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got=%v want=%v", got, want)
	}
	// 无路由时与原逻辑一致
	plain := ResolveTaskKafkaTopics("rt", "public", maps, nil, nil)
	if !reflect.DeepEqual(plain, CollectTaskKafkaTopics("rt", "public", maps, nil)) {
		t.Fatalf("no-router result changed: %v", plain)
	}
	// mappings 为空回退物理表名时也会被路由改写
	fb := ResolveTaskKafkaTopics("rt", "public", nil, []string{"tbl_order_save_fail_7", "tbl_order_save_fail_8"}, routers)
	if !reflect.DeepEqual(fb, []string{"rt.public.tbl_order_save_fail"}) {
		t.Fatalf("fallback=%v", fb)
	}
}

func TestShardRoutersFromMappings(t *testing.T) {
	parent := []TableMapping{
		{SourceTables: []string{"tbl_x_0", "tbl_x_1"}, TargetTable: "tbl_x", IsShardGroup: true, ShardPattern: "tbl_x_*"},
		{SourceTables: []string{"tbl_y"}, TargetTable: "tbl_y"},
	}
	routers := ShardRoutersFromMappings(parent)
	if len(routers) != 1 {
		t.Fatalf("routers=%d", len(routers))
	}
	if got := RouteTopic("p.public.tbl_x_23", routers); got != "p.public.tbl_x" {
		t.Fatalf("routed=%s", got)
	}
}

func TestCanonicalizeAddTableMappings(t *testing.T) {
	routers := TopicRoutersFromConfig(shardRouterCfg())
	add := []TableMapping{
		{SourceTables: []string{"tbl_order_save_fail_23"}, TargetTable: "tbl_order_save_fail_23", SyncTableMode: "incremental"},
		{SourceTables: []string{"tbl_order_save_fail_24"}, TargetTable: "tbl_order_save_fail_24", SyncTableMode: "incremental"},
		{SourceTables: []string{"tbl_other"}, TargetTable: "tbl_other"},
	}
	out, merged := CanonicalizeAddTableMappings(add, routers, "rt", "public")
	if len(merged) != 2 {
		t.Fatalf("merged=%v", merged)
	}
	if len(out) != 2 {
		t.Fatalf("out=%+v", out)
	}
	if out[0].TargetTable != "tbl_other" || IsShardMapping(out[0]) {
		t.Fatalf("plain mapping changed: %+v", out[0])
	}
	g := out[1]
	if !g.IsShardGroup || g.TargetTable != "tbl_order_save_fail" || g.SyncTableMode != "incremental" {
		t.Fatalf("group=%+v", g)
	}
	if !reflect.DeepEqual(g.SourceTables, []string{"tbl_order_save_fail_23", "tbl_order_save_fail_24"}) {
		t.Fatalf("sources=%v", g.SourceTables)
	}
	// 合并后 Debezium 生成的路由与连接器现有路由一致，不会改写 regex
	cfg := shardRouterCfg()
	before := cfg["transforms.tbl_order_save_fail.topic.regex"]
	MergeAddTableConnectorConfig(cfg, "public", nil, out)
	if cfg["transforms.tbl_order_save_fail.topic.regex"] != before {
		t.Fatalf("router regex changed: %s -> %s", before, cfg["transforms.tbl_order_save_fail.topic.regex"])
	}
	if got := CollectTaskKafkaTopics("rt", "public", out, nil); !reflect.DeepEqual(got, []string{"rt.public.tbl_order_save_fail", "rt.public.tbl_other"}) {
		t.Fatalf("topics=%v", got)
	}
}

func TestCanonicalizeAddTableMappings_MergeIntoExistingGroup(t *testing.T) {
	routers := TopicRoutersFromConfig(shardRouterCfg())
	add := []TableMapping{
		{SourceTables: []string{"tbl_order_save_fail_9"}, TargetTable: "tbl_order_save_fail_9"},
		{SourceTables: []string{"tbl_order_save_fail_1", "tbl_order_save_fail_2"}, TargetTable: "tbl_order_save_fail", IsShardGroup: true},
	}
	out, merged := CanonicalizeAddTableMappings(add, routers, "rt", "public")
	if len(merged) != 1 || len(out) != 1 {
		t.Fatalf("out=%+v merged=%v", out, merged)
	}
	if len(out[0].SourceTables) != 3 {
		t.Fatalf("sources=%v", out[0].SourceTables)
	}
}

func TestCanonicalizeAddTableMappings_NoRouterKeepsSingles(t *testing.T) {
	add := []TableMapping{{SourceTables: []string{"tbl_a_1"}, TargetTable: "tbl_a_1"}}
	out, merged := CanonicalizeAddTableMappings(add, nil, "rt", "public")
	if len(merged) != 0 || !reflect.DeepEqual(out, add) {
		t.Fatalf("out=%+v", out)
	}
}
