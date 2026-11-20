package handler

import (
	"testing"

	"auto-dba/internal/cdc"
)

func TestSchemaDiffTargetsItems(t *testing.T) {
	maps := []cdc.TableMapping{{TargetTable: "saved", SourceTables: []string{"src_saved"}}}
	got := schemaDiffTargets("", nil, []schemaDiffReqItem{
		{TargetTable: "tbl_inout", SourceTables: []string{"tbl_inout"}},
		{TargetTable: "  "},
		{TargetTable: "from_map"},
	}, append(maps, cdc.TableMapping{TargetTable: "from_map", SourceTables: []string{"pg_from"}}), "")
	if len(got) != 2 {
		t.Fatalf("len=%d", len(got))
	}
	if got[0].target != "tbl_inout" || len(got[0].sources) != 1 || got[0].sources[0] != "tbl_inout" {
		t.Fatalf("first=%+v", got[0])
	}
	if got[1].target != "from_map" || got[1].sources[0] != "pg_from" {
		t.Fatalf("second=%+v", got[1])
	}
	legacy := schemaDiffTargets("only_one", []string{"s1"}, nil, nil, "")
	if len(legacy) != 1 || legacy[0].target != "only_one" || legacy[0].sources[0] != "s1" {
		t.Fatalf("legacy=%+v", legacy)
	}
}
