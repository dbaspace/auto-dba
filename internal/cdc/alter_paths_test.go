package cdc

import (
	"context"
	"database/sql/driver"
	"slices"
	"strings"
	"testing"
)

const inventoryPaths = `["$.payload","$.payload.production_date","$.payload.create_time","$.payload.modify_time"]`
const inventoryColumns = `payload, tmp_production_date, tmp_create_time, tmp_modify_time, id=get_json_string(payload,'$.id'), production_date=date_add('1970-01-01', INTERVAL tmp_production_date DAY), create_time=from_unixtime(tmp_create_time/1000), modify_time=if(tmp_modify_time=0, NULL, from_unixtime(tmp_modify_time/1000))`

func TestAlterInventoryPaths(t *testing.T) {
	create := "COLUMNS(" + inventoryColumns + `) PROPERTIES ("jsonpaths"="` + inventoryPaths + `")`
	in := AlterRLInput{Mode: ModeAfterOnly, SchemaMode: "with_schema"}
	add := []SchemaDiffColumn{{Name: "remark", PGType: "text", Selected: true}, {Name: "quantity", PGType: "int", Selected: true}, {Name: "expire_date", PGType: "date", Selected: true}, {Name: "arrival", PGType: "timestamp", Selected: true}, {Name: "ignored"}, {Name: "id", Selected: true}}
	stmt, err := BuildAlterRoutineLoadSQL("db_supply", "rl_tbl_inout_item", create, in, add)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := mappingParts(create)
	after, err := mappingParts(stmt)
	if err != nil || len(after) != len(before)+4 || !slices.Equal(before, after[:len(before)]) {
		t.Fatal(stmt, err)
	}
	for _, want := range []string{"get_json_string(payload,'$.remark')", "get_json_string(payload,'$.quantity')", "INTERVAL get_json_string(payload,'$.expire_date') DAY", "get_json_string(payload,'$.arrival') / 86400000"} {
		if !strings.Contains(stmt, want) {
			t.Fatal(want, stmt)
		}
	}
	for _, unexpected := range []string{"jsonpaths", "PROPERTIES", "FROM KAFKA", "$.after.", "ignored"} {
		if strings.Contains(stmt, unexpected) {
			t.Fatal(unexpected, stmt)
		}
	}
	again := strings.Replace(create, inventoryColumns, strings.Join(after, ", "), 1)
	if sql, err := BuildAlterRoutineLoadSQL("db_supply", "rl_tbl_inout_item", again, in, add); err != nil || sql != "" {
		t.Fatal(sql, err)
	}
}

func TestAlterPathPositions(t *testing.T) {
	for _, tc := range []struct{ name, mode, schema, columns, paths, want, problem string }{
		{"custom alias", ModeAfterOnly, "", "t, json_data, x=abs(t)", `[\"$.payload.create_time\",\"$.payload\"]`, "get_json_string(json_data,'$.remark')", ""},
		{"quoted alias", ModeBeforeAfter, "with_schema", "t, `Data`", `["$.payload.after.created","$.payload"]`, "get_json_string(`Data`,'$.after.remark')", ""},
		{"source first", ModeBeforeAfter, "without_schema", "src, body, dt", `["$.source","$.after","$.after.dt"]`, "get_json_string(body,'$.remark')", ""},
		{"no root", ModeAfterOnly, "with_schema", "t", `["$.payload.t"]`, "", "缺少完整"},
		{"two roots", ModeAfterOnly, "with_schema", "a,b", `["$.payload","$.payload"]`, "", "多个完整"},
		{"missing input", ModeAfterOnly, "with_schema", "a,t=abs(a)", `["$.payload","$.payload.t"]`, "", "数量"},
		{"duplicate alias", ModeAfterOnly, "with_schema", "a,A", `["$.payload","$.payload.t"]`, "", "重复"},
		{"name collision", ModeAfterOnly, "with_schema", "a,remark", `["$.payload","$.payload.t"]`, "", "冲突"},
		{"mixed modes", ModeAfterOnly, "with_schema", "a,t", `["$.payload","$.after.t"]`, "", "消息格式不一致"},
		{"missing after", ModeBeforeAfter, "without_schema", "src,t", `["$.source","$.after.t"]`, "", "缺少完整"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			create := "COLUMNS(" + tc.columns + `) PROPERTIES ("jsonpaths"="` + tc.paths + `")`
			stmt, err := BuildAlterRoutineLoadSQL("db", "rl", create, AlterRLInput{Mode: tc.mode, SchemaMode: tc.schema}, []SchemaDiffColumn{{Name: "remark", PGType: "text", Selected: true}})
			if tc.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tc.problem) || stmt != "" {
					t.Fatal(stmt, err)
				}
				return
			}
			if err != nil || !strings.Contains(stmt, tc.want) {
				t.Fatal(stmt, err)
			}
		})
	}
}

func TestAlterProtectedSettings(t *testing.T) {
	for _, tc := range []string{"unchanged", "before", "reordered", "removed", "group", "topic"} {
		t.Run(tc, func(t *testing.T) {
			ctx := context.Background()
			const head = "CREATE ROUTINE LOAD db.rl ON t "
			props := ` PROPERTIES ("jsonpaths"="` + inventoryPaths + `") FROM KAFKA ("kafka_topic"="topic","property.group.id"="group1")`
			columns := "COLUMNS(" + inventoryColumns + ")"
			state := "RUNNING"
			altered := false
			db, d := openRecDB(t, func(q string) error {
				switch {
				case strings.HasPrefix(q, "PAUSE "):
					state = "PAUSED"
				case strings.HasPrefix(q, "ALTER ROUTINE LOAD"):
					altered = true
					columns = q[strings.Index(q, "COLUMNS"):]
					switch tc {
					case "reordered":
						props = strings.Replace(props, `"$.payload","$.payload.production_date"`, `"$.payload.production_date","$.payload"`, 1)
					case "removed":
						props = strings.Replace(props, inventoryPaths, "[]", 1)
					case "topic":
						props = strings.Replace(props, `"topic"`, `"other"`, 1)
					case "group":
						props = strings.Replace(props, "group1", "group2", 1)
					}
				case strings.HasPrefix(q, "RESUME "):
					state = "RUNNING"
				default:
					t.Fatal(q)
				}
				return nil
			})
			d.query = func(q string) (driver.Rows, error) {
				if strings.HasPrefix(q, "SHOW CREATE") {
					return &alterTestRows{[]string{"Create"}, []driver.Value{head + columns + props}}, nil
				}
				return &alterTestRows{[]string{"Id", "Name", "TableName", "State", "DataSourceProperties", "Progress"}, []driver.Value{"42", "rl", "t", state, `{"topic":"topic"}`, `{"0":12}`}}, nil
			}
			plans, _ := PlanAlterRoutineLoads(ctx, db, "db", "t", nil, []SchemaDiffColumn{{Name: "remark", PGType: "text", Selected: true}}, "", []AlterRLInput{{BoundName: "rl", Mode: ModeAfterOnly, SchemaMode: "with_schema"}})
			if len(plans) != 1 || plans[0].Problem != "" || !slices.Equal(plans[0].AddedColumns, []string{"remark"}) || len(plans[0].Format.JSONPaths) != 4 {
				t.Fatal(plans)
			}
			var sqls []string
			run := alterRun{jobs: map[string]*alterRecord{}, db: db, target: "db", sqls: &sqls, save: func() error { return nil }}
			err := run.execute(ctx, [][]AlterRLPlan{plans}, func() error {
				if tc == "before" {
					props = strings.Replace(props, "production_date", "other", 1)
				}
				return nil
			})
			if tc == "unchanged" {
				if err != nil || state != "RUNNING" || !altered {
					t.Fatal(err, sqls)
				}
			} else if err == nil || state != "PAUSED" || altered != (tc != "before") {
				t.Fatal(err, sqls)
			}
		})
	}
}
