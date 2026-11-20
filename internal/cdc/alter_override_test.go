package cdc

import (
	"reflect"
	"testing"
)

func TestSplitSQLStatementsAlterOverride(t *testing.T) {
	t.Parallel()
	text := "-- 暂停\nPAUSE ROUTINE LOAD FOR `db`.`rl`;\nALTER TABLE `db`.`t` ADD COLUMN `a` STRING;\n" +
		"CREATE ROUTINE LOAD `db`.`rl` ON `t` COLUMNS(a) PROPERTIES (\"format\"=\"json\", \"jsonpaths\"=\"[\\\"$.a;b\\\"]\") FROM KAFKA ('x'='y;z')"
	got := SplitSQLStatements(text)
	want := []string{
		"PAUSE ROUTINE LOAD FOR `db`.`rl`",
		"ALTER TABLE `db`.`t` ADD COLUMN `a` STRING",
		"CREATE ROUTINE LOAD `db`.`rl` ON `t` COLUMNS(a) PROPERTIES (\"format\"=\"json\", \"jsonpaths\"=\"[\\\"$.a;b\\\"]\") FROM KAFKA ('x'='y;z')",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
	if m := alterTableNameRe.FindStringSubmatch(want[1]); len(m) != 2 || m[1] != "t" {
		t.Fatalf("table %#v", m)
	}
}

func TestDiffShardColumnsAlterOverride(t *testing.T) {
	t.Parallel()
	groups := [][]ColumnInfo{
		{{Name: "id", IsPrimaryKey: true}, {Name: "a", DataType: "int4"}, {Name: "b", DataType: "text"}},
		{{Name: "id", IsPrimaryKey: true}, {Name: "a", DataType: "int4"}},
	}
	out := DiffShardColumns([]string{"t_0", "t_1"}, groups, []string{"id"})
	if len(out) != 2 {
		t.Fatalf("out %#v", out)
	}
	if !out[0].Selected || out[0].ShardTotal != 0 {
		t.Fatalf("a %#v", out[0])
	}
	if out[1].Selected || out[1].ShardPresent != 1 || out[1].ShardTotal != 2 || !reflect.DeepEqual(out[1].ShardMissing, []string{"t_1"}) {
		t.Fatalf("b %#v", out[1])
	}
}

func TestMapPGColumnToSRAlterOverride(t *testing.T) {
	t.Parallel()
	c := ColumnInfo{DataType: "numeric"}
	c.applyTypmod((12<<16 | 2) + 4)
	if got := MapPGColumnToSR(c); got != "DECIMAL(12,2)" {
		t.Fatalf("numeric %s", got)
	}
	v := ColumnInfo{DataType: "varchar"}
	v.applyTypmod(64 + 4)
	if got := MapPGColumnToSR(v); got != "VARCHAR(192)" {
		t.Fatalf("varchar %s", got)
	}
	if got := MapPGColumnToSR(ColumnInfo{DataType: "varchar", CharMaxLen: 30000}); got != "VARCHAR(65533)" {
		t.Fatalf("varchar cap %s", got)
	}
	if got := MapPGColumnToSR(ColumnInfo{DataType: "bpchar", CharMaxLen: 10}); got != "VARCHAR(10)" {
		t.Fatalf("char %s", got)
	}
	if got := MapPGColumnToSR(ColumnInfo{DataType: "numeric"}); got != "DECIMAL(38,10)" {
		t.Fatalf("numeric default %s", got)
	}
}

func TestParseAlterShardParents(t *testing.T) {
	t.Parallel()
	desc := `-- auto-dba-cdc:{"alter_schema_shard_parents":[{"parent_id":"p0","source_db":"inv_0","tables":[{"target_table":"tbl_inout","source_tables":["tbl_inout"],"columns":[{"name":"a","sr_type":"INT","selected":true}]}]}]}`
	got := parseAlterShardParents(parseTaskExtra(desc))
	if len(got) != 1 || got[0].ParentID != "p0" || got[0].SourceDB != "inv_0" || len(got[0].Tables) != 1 || got[0].Tables[0].Columns[0].Name != "a" {
		t.Fatalf("got %#v", got)
	}
	if parseAlterShardParents(map[string]string{}) != nil {
		t.Fatal("empty should be nil")
	}
}
