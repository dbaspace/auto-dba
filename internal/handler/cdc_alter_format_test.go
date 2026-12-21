package handler

import (
	"strings"
	"testing"

	"auto-dba/internal/cdc"
	"auto-dba/internal/store"
)

func TestSchemaMigrateHistoricalAfterOnly(t *testing.T) {
	for _, schema := range []string{"", `,"message_schema_mode":"with_schema"`} {
		for _, filter := range []string{"true", "false"} {
			parent := &store.CDCTask{ID: "00", SourceDB: "db_sc_inventory_0", Description: `-- auto-dba-cdc:{"connector_id":9,"debezium_mode":"after_only","filter_delete_events":` + filter + schema + "}"}
			source := newMigrateRLSource(nil, parent)
			input := source.input("tbl_inout", nil)
			sql, err := cdc.BuildAlterRoutineLoadSQL("db_supply", "rl_tbl_inout", `COLUMNS(payload, id=get_json_string(payload,'$.id')) PROPERTIES ("jsonpaths"="["$.payload"]")`, input, []cdc.SchemaDiffColumn{{Name: "new_column", PGType: "text", Selected: true}})
			if err != nil || !strings.Contains(sql, "'$.new_column'") || strings.Contains(sql, "$.after.") || strings.Contains(sql, "__deleted") {
				t.Fatal(sql, err)
			}
		}
	}
}
