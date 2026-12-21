package cdc

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"

	"auto-dba/internal/store"
)

func TestAlterFormatSource(t *testing.T) {
	extra := ParseTaskExtra(`-- auto-dba-cdc:{"debezium_mode":"after_only","connector_id":9}`)
	f := resolveTaskFormat(extra, func(id string) (string, error) {
		if id != "9" {
			t.Fatal(id)
		}
		return "with_schema", nil
	})
	if f.SchemaMode != "with_schema" || f.Source != "Connector 9" {
		t.Fatal(f)
	}
	child := map[string]string{"debezium_mode": "before_after", "message_schema_mode": "without_schema"}
	o := &Orchestrator{}
	in := o.alterRLInputFor(&store.CDCTask{ID: "00"}, f, "inventory", "tbl_inout", nil, child, true)
	if in.Mode != ModeAfterOnly || in.SchemaMode != "with_schema" {
		t.Fatal(in)
	}
	extra["message_schema_mode"] = "without_schema"
	f = resolveTaskFormat(extra, func(string) (string, error) { t.Fatal("should use explicit parent format"); return "", nil })
	if f.SchemaMode != "without_schema" || f.Source != "任务配置" {
		t.Fatal(f)
	}
}

func TestAlterFormatMappings(t *testing.T) {
	const payload = `COLUMNS(payload, id=get_json_string(payload,'$.id')) PROPERTIES ("jsonpaths"="[\"$.payload\"]")`
	const envelope = `COLUMNS(payload,source_data,id=get_json_string(payload,'$.id')) PROPERTIES ("jsonpaths"="["$.after", "$.source"]")`
	for _, tc := range []struct{ name, mode, schema, create, want, problem string }{
		{"after schema", ModeAfterOnly, "with_schema", payload, "'$.new_col'", ""},
		{"before schema", ModeBeforeAfter, "with_schema", strings.Replace(payload, "$.id", "$.after.id", 1), "'$.after.new_col'", ""},
		{"before raw", ModeBeforeAfter, "without_schema", envelope, "'$.new_col'", ""},
		{"after raw no delete flag", ModeAfterOnly, "without_schema", "COLUMNS(id, x=abs(id))", "id, new_col, x=abs(id)", ""},
		{"infer schema", ModeAfterOnly, "", payload, "'$.new_col'", ""},
		{"infer envelope", ModeBeforeAfter, "", envelope, "'$.new_col'", ""},
		{"infer flat", ModeAfterOnly, "", "COLUMNS(id,__source_db,__source_table)", "new_col", ""},
		{"ambiguous flat", ModeAfterOnly, "", "COLUMNS(id)", "", "缺少消息格式"},
		{"ambiguous mode", "", "", payload, "", "无法区分"},
		{"explicit conflict", ModeAfterOnly, "without_schema", payload, "", "预期 jsonpaths=空"},
		{"missing payload", ModeAfterOnly, "with_schema", strings.Replace(payload, "COLUMNS(payload", "COLUMNS(id2", 1), "", "预期输入列为 payload"},
		{"wrong order", ModeBeforeAfter, "without_schema", strings.Replace(envelope, "payload,source_data", "source_data,payload", 1), "", "依次"},
		{"unknown schema", ModeAfterOnly, "invalid", payload, "", "不支持的消息格式"},
		{"unknown paths", ModeAfterOnly, "", strings.Replace(payload, "$.payload", "$.custom", 1), "", "无法从现有路径"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmt, err := BuildAlterRoutineLoadSQL("db_supply", "rl_tbl_inout", tc.create, AlterRLInput{Mode: tc.mode, SchemaMode: tc.schema}, []SchemaDiffColumn{{Name: "new_col", PGType: "text", Selected: true}})
			if tc.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tc.problem) || stmt != "" {
					t.Fatal(stmt, err)
				}
				return
			}
			if err != nil || !strings.Contains(stmt, tc.want) || strings.Contains(stmt, "PROPERTIES") || strings.Contains(stmt, "KAFKA") {
				t.Fatal(stmt, err)
			}
		})
	}
}

func TestAlterSharedInventoryJob(t *testing.T) {
	db, d := openRecDB(t, func(q string) error { t.Fatal("must not execute SQL", q); return nil })
	const create = `CREATE ROUTINE LOAD db_supply.rl_tbl_inout ON tbl_inout COLUMNS(payload, id=get_json_string(payload,'$.id'), old=if(id > 1, 1, 0)) PROPERTIES ("jsonpaths"="["$.payload"]")`
	d.query = func(q string) (driver.Rows, error) {
		if strings.HasPrefix(q, "SHOW CREATE") {
			return &alterTestRows{[]string{"Create"}, []driver.Value{create}}, nil
		}
		return &alterTestRows{[]string{"Id", "Name", "TableName", "State", "DataSourceProperties", "Progress"}, []driver.Value{"42", "rl_tbl_inout", "tbl_inout", "RUNNING", `{"topic":"bj_db_sc_inventory.public.tbl_inout"}`, `{"0":12}`}}, nil
	}
	a := AlterRLInput{ParentID: "00", SourceDB: "db_sc_inventory_0", TopicPrefix: "bj_db_sc_inventory", BoundName: "rl_tbl_inout", SourceTables: []string{"tbl_inout"}, Mode: ModeAfterOnly, SchemaMode: "with_schema", SchemaSource: "Connector 9"}
	b := a
	b.ParentID, b.SourceDB, b.SchemaMode = "01", "db_sc_inventory_1", ""
	plan := func() ([]string, error) {
		plans, _ := PlanAlterRoutineLoads(context.Background(), db, "db_supply", "tbl_inout", nil, []SchemaDiffColumn{{Name: "new_col", PGType: "text", Selected: true}}, "", []AlterRLInput{a, b})
		if len(plans) != 1 || len(plans[0].Topics) != 1 || len(plans[0].ParentIDs) != 2 {
			t.Fatal(plans)
		}
		return AlterSteps(plans, "ALTER TABLE tbl_inout ADD COLUMN new_col STRING", "SHOW ALTER")
	}
	steps, err := plan()
	sql := strings.Join(steps, "\n")
	if err != nil || strings.Count(sql, "ALTER TABLE") != 1 || strings.Count(sql, "ALTER ROUTINE LOAD") != 1 || !strings.Contains(sql, "old=if(id > 1, 1, 0)") || !strings.Contains(sql, "'$.new_col'") || strings.Contains(sql, "$.after.") {
		t.Fatal(sql, err)
	}
	b.Mode = ModeBeforeAfter
	if steps, err = plan(); err == nil || len(steps) > 0 || !strings.Contains(err.Error(), "消息结构不一致") {
		t.Fatal(steps, err)
	}
	b.Mode, b.SchemaMode = ModeAfterOnly, "without_schema"
	if steps, err = plan(); err == nil || len(steps) > 0 || !strings.Contains(err.Error(), "父任务 01") || !strings.Contains(err.Error(), "$.payload") {
		t.Fatal(steps, err)
	}
}
