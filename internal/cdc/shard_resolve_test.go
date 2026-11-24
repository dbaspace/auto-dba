package cdc

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestResolveMappingSourceTables(t *testing.T) {
	live := []string{"tbl_doc_material_pricing_1", "tbl_doc_material_pricing_2", "tbl_delivery_note_direct"}
	single := ResolveMappingSourceTables(live, TableMapping{SourceTables: []string{"tbl_delivery_note_direct"}, TargetTable: "tbl_delivery_note_direct"})
	if len(single) != 1 || single[0] != "tbl_delivery_note_direct" {
		t.Fatalf("single=%v", single)
	}
	shard := ResolveMappingSourceTables(live, TableMapping{
		SourceTables: []string{"tbl_doc_material_pricing_1", "tbl_doc_material_pricing_9"},
		TargetTable:  "tbl_doc_material_pricing",
		IsShardGroup: true,
		ShardPattern: "tbl_doc_material_pricing_*",
	})
	if len(shard) != 1 || shard[0] != "tbl_doc_material_pricing_1" {
		t.Fatalf("shard=%v", shard)
	}
	fallback := ResolveMappingSourceTables(nil, TableMapping{
		SourceTables: []string{"tbl_delivery_note_direct"},
		TargetTable:  "tbl_delivery_note_direct",
		ShardPattern: "tbl_delivery_note_direct_*",
	})
	if len(fallback) != 1 || fallback[0] != "tbl_delivery_note_direct" {
		t.Fatalf("fallback=%v", fallback)
	}
}

func TestMappingsResolvedForDBKeepsSingleTable(t *testing.T) {
	live := []string{"tbl_delivery_note_direct", "tbl_doc_material_pricing_1"}
	maps := []TableMapping{
		{SourceTables: []string{"tbl_delivery_note_direct"}, TargetTable: "tbl_delivery_note_direct"},
		{SourceTables: []string{"tbl_only_shop_001"}, TargetTable: "tbl_only_shop_001", SourceDbScope: "explicit", SourceDbNames: []string{"shop_001"}},
	}
	kept, tables := MappingsResolvedForDB(live, maps, "shop_000")
	if len(kept) != 1 || kept[0].TargetTable != "tbl_delivery_note_direct" {
		t.Fatalf("kept=%+v", kept)
	}
	if len(tables) != 1 || tables[0] != "tbl_delivery_note_direct" {
		t.Fatalf("tables=%v", tables)
	}
}

func TestResolveSubmittedForDBUsesLivePattern(t *testing.T) {
	live := []string{"tbl_doc_material_pricing_0", "tbl_doc_material_pricing_1", "tbl_delivery_note_direct", "tbl_other"}
	maps := []TableMapping{
		{
			TargetTable:  "tbl_doc_material_pricing",
			IsShardGroup: true,
			ShardPattern: "tbl_doc_material_pricing_*",
		},
		{
			TargetTable:  "tbl_delivery_note_direct",
			SourceTables: []string{"tbl_delivery_note_direct"},
		},
		{
			TargetTable:   "tbl_only_other_db",
			SourceTables:  []string{"tbl_only_other_db"},
			SourceDbScope: "explicit",
			SourceDbNames: []string{"shop_001"},
		},
	}
	kept, tables := resolveSubmittedForDB(live, true, maps, nil, "shop_000")
	if len(kept) != 2 {
		t.Fatalf("kept=%+v", kept)
	}
	if len(kept[0].SourceTables) != 2 || kept[0].SourceTables[0] != "tbl_doc_material_pricing_0" || kept[0].SourceTables[1] != "tbl_doc_material_pricing_1" {
		t.Fatalf("pattern sources=%v", kept[0].SourceTables)
	}
	if kept[1].SourceTables[0] != "tbl_delivery_note_direct" {
		t.Fatalf("single=%v", kept[1].SourceTables)
	}
	joined := strings.Join(tables, ",")
	if strings.Contains(joined, "tbl_other") || strings.Contains(joined, "tbl_only_other_db") {
		t.Fatalf("tables=%v", tables)
	}
	collections := BuildSnapshotDataCollections("public", kept)
	if len(collections) != 3 {
		t.Fatalf("collections=%v", collections)
	}

	saved := []TableMapping{{
		TargetTable:  "tbl_doc_material_pricing",
		IsShardGroup: true,
		ShardPattern: "tbl_doc_material_pricing_*",
		SourceTables: []string{"tbl_doc_material_pricing_0", "tbl_doc_material_pricing_9"},
	}}
	_, narrowed := resolveSubmittedForDB(live, true, saved, nil, "shop_000")
	if len(narrowed) != 1 || narrowed[0] != "tbl_doc_material_pricing_0" {
		t.Fatalf("narrowed=%v", narrowed)
	}
	_, fallback := resolveSubmittedForDB(nil, false, saved, nil, "shop_000")
	if len(fallback) != 2 {
		t.Fatalf("fallback=%v", fallback)
	}
}

func TestMergeResolvedMappingsKeepsTopics(t *testing.T) {
	existing := []TableMapping{{
		TargetTable:     "tbl_delivery_note_direct",
		SourceTables:    []string{"tbl_old"},
		KafkaTopics:     []string{"topic_old"},
		RoutineLoadName: "rl_old",
	}}
	resolved := []TableMapping{{
		TargetTable:     "tbl_delivery_note_direct",
		SourceTables:    []string{"tbl_old", "tbl_delivery_note_direct"},
		KafkaTopics:     []string{"should_not_copy"},
		RoutineLoadName: "should_not_copy",
	}}
	merged, changed := MergeResolvedMappings(existing, resolved)
	if !changed || len(merged) != 1 {
		t.Fatalf("changed=%v merged=%+v", changed, merged)
	}
	if len(merged[0].SourceTables) != 2 || merged[0].SourceTables[1] != "tbl_delivery_note_direct" {
		t.Fatalf("sources=%v", merged[0].SourceTables)
	}
	if len(merged[0].KafkaTopics) != 1 || merged[0].KafkaTopics[0] != "topic_old" || merged[0].RoutineLoadName != "rl_old" {
		t.Fatalf("overwrite=%+v", merged[0])
	}
	raw, _ := json.Marshal(merged)
	if strings.Contains(string(raw), "should_not_copy") {
		t.Fatalf("copied new topic: %s", raw)
	}
}
