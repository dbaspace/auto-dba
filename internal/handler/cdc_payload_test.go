package handler

import (
	"testing"

	"auto-dba/internal/store"
)

func TestHydrateCDCFromMapFlatFields(t *testing.T) {
	t.Parallel()
	raw := map[string]any{
		"task_name":          "demo",
		"task_type":          "add_table",
		"parent_task_id":     "p1",
		"source_instance_id": "src",
		"source_db_name":     "appdb",
		"target_db_name":     "sr",
		"description":        "用户备注",
		"debezium_mode":      "after_only",
		"mappings": []any{
			map[string]any{
				"source_tables":   []any{"orders"},
				"target_table":    "orders",
				"sync_table_mode": "initialization",
			},
		},
	}
	got := hydrateCDCFromMap(raw)
	if got.Name != "demo" || got.TaskType != "add_table" || got.ParentID != "p1" {
		t.Fatalf("%+v", got)
	}
	if got.SourceDB != "appdb" || got.TargetDB != "sr" {
		t.Fatalf("db %+v", got)
	}
	if extra := parseCDCExtraMap(got.Description); extra == nil {
		t.Fatal("extra missing")
	} else if extra["debezium_mode"] != "after_only" {
		t.Fatalf("extra=%v", extra)
	} else if maps := cdcMappingsFromAny(extra["mappings"]); len(maps) != 1 || maps[0].SyncTableMode != "initialization" {
		t.Fatalf("mappings=%+v", extra["mappings"])
	}
}

func TestHydrateCDCFromMapHubTablesAlias(t *testing.T) {
	raw := map[string]any{
		"name":               "t",
		"source_instance_id": "s",
		"tables": []any{
			map[string]any{"source_tables": []any{"a"}, "target_table": "a", "sync_mode": "initial"},
		},
	}
	got := hydrateCDCFromMap(raw)
	extra := parseCDCExtraMap(got.Description)
	maps := cdcMappingsFromAny(extra["mappings"])
	if len(maps) != 1 || maps[0].TargetTable != "a" || maps[0].SyncTableMode != "initialization" {
		t.Fatalf("%+v", maps)
	}
}

func TestNormalizeCDCDescriptionCoercesStringArrays(t *testing.T) {
	t.Parallel()
	desc := `备注
-- auto-dba-cdc:{"tables":"a,b","source_db_names":"db1，db2","mappings":"[{\"target_table\":\"t1\"}]"}`
	got := normalizeCDCDescription(desc)
	extra := parseCDCExtraMap(got)
	if extra == nil {
		t.Fatal("extra missing")
	}
	if tables, ok := extra["tables"].([]any); !ok || len(tables) != 2 || tables[0] != "a" || tables[1] != "b" {
		t.Fatalf("tables=%#v", extra["tables"])
	}
	if names, ok := extra["source_db_names"].([]any); !ok || len(names) != 2 || names[0] != "db1" || names[1] != "db2" {
		t.Fatalf("source_db_names=%#v", extra["source_db_names"])
	}
	maps := extra["mappings"]
	arr, ok := maps.([]any)
	if !ok || len(arr) != 1 {
		t.Fatalf("mappings=%#v", maps)
	}
	m, ok := arr[0].(map[string]any)
	if !ok || m["target_table"] != "t1" {
		t.Fatalf("mapping item=%#v", arr[0])
	}
	if normalizeCDCDescription(got) != got {
		t.Fatal("second normalize should be idempotent")
	}
}

func TestHydrateCDCFromMapCopiesSourceHost(t *testing.T) {
	t.Parallel()
	raw := map[string]any{
		"name":               "init",
		"task_type":          "init",
		"source_instance_id": "inst-b",
		"source_db":          "db_data_front",
		"source_host":        "pg.test.restosuite.ai",
		"source_port":        5432,
	}
	got := hydrateCDCFromMap(raw)
	extra := parseCDCExtraMap(got.Description)
	if extra["source_host"] != "pg.test.restosuite.ai" {
		t.Fatalf("source_host=%v", extra["source_host"])
	}
	switch p := extra["source_port"].(type) {
	case float64:
		if int(p) != 5432 {
			t.Fatalf("source_port=%v", p)
		}
	case int:
		if p != 5432 {
			t.Fatalf("source_port=%v", p)
		}
	default:
		t.Fatalf("source_port type %T value %v", extra["source_port"], extra["source_port"])
	}
	plain := map[string]any{
		"name":               "own",
		"source_instance_id": "inst-c",
		"source_host":        "",
	}
	own := hydrateCDCFromMap(plain)
	if _, ok := parseCDCExtraMap(own.Description)["source_host"]; ok {
		t.Fatal("empty source_host should stay unset")
	}
}

func TestCDCDomainMatchesEnv(t *testing.T) {
	t.Parallel()
	if !cdcDomainMatchesEnv("test", "") || !cdcDomainMatchesEnv("", "test") || !cdcDomainMatchesEnv("test", "test") {
		t.Fatal("expected match")
	}
	if cdcDomainMatchesEnv("prod", "test") {
		t.Fatal("prod domain should not match test")
	}
}

func TestAppendDatabasesByIDKeepsFirst(t *testing.T) {
	t.Parallel()
	list := appendDatabasesByID(
		[]store.Database{{ID: "a", DBName: "db_a"}},
		[]store.Database{{ID: "a", DBName: "dup"}, {ID: "b", DBName: "db_data_front"}},
	)
	if len(list) != 2 || list[0].DBName != "db_a" || list[1].DBName != "db_data_front" {
		t.Fatalf("%+v", list)
	}
}

func TestNormalizeCDCDescriptionKeepsPlainText(t *testing.T) {
	t.Parallel()
	if got := normalizeCDCDescription("plain"); got != "plain" {
		t.Fatalf("got %q", got)
	}
}

func TestSlimCDCDescriptionForList(t *testing.T) {
	t.Parallel()
	desc := `-- auto-dba-cdc:{"env":"beijing","debezium_mode":"before_after","tables":["a","b","c"],"mappings":[{"target_table":"t1","source_tables":["a"],"is_shard_group":false},{"target_table":"t2","source_tables":["b0","b1"],"is_shard_group":true}],"sql_overrides":{"t1":{"create":"x"}}}`
	got := slimCDCDescriptionForList(normalizeCDCDescription(desc))
	extra := parseCDCExtraMap(got)
	if extra == nil {
		t.Fatal("extra missing")
	}
	if _, ok := extra["mappings"]; ok {
		t.Fatal("mappings should be stripped")
	}
	if _, ok := extra["tables"]; ok {
		t.Fatal("tables should be stripped")
	}
	if _, ok := extra["sql_overrides"]; ok {
		t.Fatal("sql_overrides should be stripped")
	}
	if extra["env"] != "beijing" || extra["debezium_mode"] != "before_after" {
		t.Fatalf("kept fields %#v", extra)
	}
	counts, ok := extra["list_table_counts"].(map[string]any)
	if !ok {
		t.Fatalf("list_table_counts=%#v", extra["list_table_counts"])
	}
	// tables len=3 → source=3; mappings len=2 → target=2; one shard group → shard=1
	if int(counts["source"].(float64)) != 3 || int(counts["target"].(float64)) != 2 || int(counts["shard"].(float64)) != 1 {
		t.Fatalf("counts=%#v", counts)
	}
}

func TestSlimCDCDescriptionForListSkipsNormalize(t *testing.T) {
	t.Parallel()
	for _, desc := range []string{
		"plain",
		"note\n-- auto-dba-cdc:{\"env\":\"test\",\"tables\":\"[\\\"a\\\",\\\"b\\\"]\",\"source_db_names\":\"[\\\"d1\\\"]\",\"mappings\":\"[{\\\"target_table\\\":\\\"t\\\",\\\"source_tables\\\":[\\\"a\\\",\\\"b\\\"]}]\"}",
		`-- auto-dba-cdc:{"env":"beijing","tables":["a"],"mappings":[{"target_table":"t1","source_tables":["a"]}]}`,
	} {
		if a, b := slimCDCDescriptionForList(normalizeCDCDescription(desc)), slimCDCDescriptionForList(desc); a != b {
			t.Fatalf("desc=%q\nwith normalize=%q\nwithout=%q", desc, a, b)
		}
	}
}

func TestCDCSlimCacheDigest(t *testing.T) {
	t.Parallel()
	c := &cdcSlimCache{entries: map[string]cdcSlimEntry{}}
	c.put("id1", "d1", "slim1")
	if got, ok := c.get("id1", "d1"); !ok || got != "slim1" {
		t.Fatalf("hit got=%q ok=%v", got, ok)
	}
	if _, ok := c.get("id1", "d2"); ok {
		t.Fatal("digest change should miss")
	}
	if _, ok := c.get("id2", "d1"); ok {
		t.Fatal("unknown id should miss")
	}
}

func TestAlterSchemaForParent(t *testing.T) {
	t.Parallel()
	desc := `-- auto-dba-cdc:{"alter_schema_tables":[{"target_table":"t"}],"alter_schema_tables_by_parent":{"p1":[{"target_table":"t","columns":[{"name":"a"}]}],"p2":[]},"alter_schema_sql_overrides":{"p1":"ALTER TABLE t ADD COLUMN a INT;"}}`
	extra := parseCDCExtraMap(alterSchemaForParent(desc, "p1"))
	if extra["alter_schema_sql_override"] != "ALTER TABLE t ADD COLUMN a INT;" {
		t.Fatalf("override %#v", extra)
	}
	if _, ok := extra["alter_schema_tables_by_parent"]; ok {
		t.Fatal("by_parent should be removed")
	}
	if _, ok := extra["alter_schema_sql_overrides"]; ok {
		t.Fatal("overrides should be removed")
	}
	if n := len(jsonAnySlice(extra["alter_schema_tables"])); n != 1 {
		t.Fatalf("tables %#v", extra["alter_schema_tables"])
	}
	p2 := parseCDCExtraMap(alterSchemaForParent(desc, "p2"))
	if _, ok := p2["alter_schema_sql_override"]; ok {
		t.Fatal("p2 should have no override")
	}
	if got := alterSchemaForParent("plain", "p1"); got != "plain" {
		t.Fatalf("plain %q", got)
	}
	raw := map[string]any{"alter_schema_tables_by_parent": map[string]any{"p1": []any{map[string]any{"columns": []any{map[string]any{"name": "a"}}}}, "p2": []any{}}}
	if !alterSchemaParentHasColumns(raw, "p1") || alterSchemaParentHasColumns(raw, "p2") || !alterSchemaParentHasColumns(map[string]any{}, "p3") {
		t.Fatal("has columns")
	}
}

func TestGroupAlterParentsByTarget(t *testing.T) {
	t.Parallel()
	p1 := &store.CDCTask{ID: "p1", SourceDB: "inv_1", TargetID: "sr", TargetDB: "db_supply"}
	p0 := &store.CDCTask{ID: "p0", SourceDB: "inv_0", TargetID: "SR", TargetDB: "DB_SUPPLY"}
	p2 := &store.CDCTask{ID: "p2", SourceDB: "other", TargetID: "sr2", TargetDB: "db_supply"}
	p3 := &store.CDCTask{ID: "p3", SourceDB: "noinfo"}
	raw := map[string]any{"alter_schema_tables_by_parent": map[string]any{
		"p1": []any{map[string]any{"target_table": "tbl_inout", "source_tables": []any{"tbl_inout"}, "columns": []any{map[string]any{"name": "a"}}}},
		"p0": []any{map[string]any{"target_table": "tbl_inout", "source_tables": []any{"tbl_inout"}, "columns": []any{map[string]any{"name": "a"}, map[string]any{"name": "b"}}}},
		"p2": []any{map[string]any{"target_table": "tbl_inout", "columns": []any{map[string]any{"name": "a"}}}},
		"p3": []any{map[string]any{"target_table": "tbl_inout", "columns": []any{map[string]any{"name": "a"}}}},
	}}
	groups := groupAlterParentsByTarget([]*store.CDCTask{p1, p0, p2, p3}, func(p *store.CDCTask) []string {
		return alterParentTargetTables(raw, p.ID, nil)
	})
	if len(groups) != 3 || groups[0].Primary.ID != "p1" || len(groups[0].Members) != 1 || groups[0].Members[0].ID != "p0" {
		t.Fatalf("groups %#v", groups)
	}

	desc := encodeCDCExtraJSON("", map[string]any{"alter_schema_tables_by_parent": raw["alter_schema_tables_by_parent"]})
	extra := parseCDCExtraMap(alterSchemaForParent(mergeAlterShardDesc(desc, "p1", groups[0].Members), "p1"))
	tables := jsonAnySlice(extra["alter_schema_tables"])
	if len(tables) != 1 {
		t.Fatalf("tables %#v", extra["alter_schema_tables"])
	}
	cols := jsonAnySlice(tables[0].(map[string]any)["columns"])
	if len(cols) != 2 {
		t.Fatalf("merged columns %#v", cols)
	}
	shards := jsonAnySlice(extra["alter_schema_shard_parents"])
	if len(shards) != 1 || shards[0].(map[string]any)["parent_id"] != "p0" {
		t.Fatalf("shards %#v", shards)
	}
	if got := mergeAlterShardDesc("plain", "p1", nil); got != "plain" {
		t.Fatalf("no members %q", got)
	}
}
