package sqlcheck

import (
	"strings"
	"testing"
)

func TestDDLObjectsManyStatements(t *testing.T) {
	sql := `
CREATE TABLE new_t (id int);
ALTER TABLE ods_a ADD COLUMN x int;
ALTER TABLE db_ods.ods_a ADD COLUMN y int;
DROP TABLE ods_b, ods_c;
TRUNCATE TABLE ods_b;
STOP ROUTINE LOAD FOR rl_ods_tbl_member_program;
CREATE ROUTINE LOAD db_ods.rl_ods_tbl_member_program ON ods_tbl_member_program
COLUMNS(id);
CREATE ROUTINE LOAD rl_plain ON ods_tbl_member_program;
`
	tables, rejects := DDLObjectsToConfirm(sql, "db_ods")
	if len(rejects) != 0 {
		t.Fatalf("rejects %+v", rejects)
	}
	got := make([]string, 0, len(tables))
	for _, table := range tables {
		got = append(got, table.Table)
	}
	want := []string{"ods_a", "ods_b", "ods_c", "ods_tbl_member_program"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("tables %v", got)
	}
}

func TestDDLObjectsRoutineLoadOmitsDB(t *testing.T) {
	sql := "create routine load rl_ods_tbl_member_program on ods_tbl_member_program COLUMNS(id);"
	tables, rejects := DDLObjectsToConfirm(sql, "db_ods")
	if len(rejects) != 0 || len(tables) != 1 || tables[0].Table != "ods_tbl_member_program" || tables[0].Schema != "" {
		t.Fatalf("tables %+v rejects %+v", tables, rejects)
	}
	qualified := "create routine load `db_ods`.`rl_job` on `db_ods`.`ods_tbl_member_program`"
	tables, rejects = DDLObjectsToConfirm(qualified, "db_ods")
	if len(rejects) != 0 || len(tables) != 1 || tables[0].Schema != "db_ods" || tables[0].Table != "ods_tbl_member_program" {
		t.Fatalf("qualified %+v rejects %+v", tables, rejects)
	}
}

func TestDDLObjectsSchemaMismatchAndCreateOnly(t *testing.T) {
	tables, rejects := DDLObjectsToConfirm("ALTER TABLE other_db.t ADD COLUMN a int;", "db_ods")
	if len(tables) != 0 || len(rejects) != 1 || !strings.Contains(rejects[0], "other_db") {
		t.Fatalf("tables %+v rejects %+v", tables, rejects)
	}
	tables, rejects = DDLObjectsToConfirm("CREATE TABLE t (id int);", "db_ods")
	if len(tables) != 0 || len(rejects) != 0 {
		t.Fatalf("create should not require the table: %+v %+v", tables, rejects)
	}
}

func TestPauseResumeRoutineLoadOnlyStarRocks(t *testing.T) {
	sql := `PAUSE ROUTINE LOAD FOR rl_job;
PAUSE ROUTINE LOAD FOR db_ods.rl_job;
RESUME ROUTINE LOAD FOR rl_job;
RESUME ROUTINE LOAD FOR db_ods.rl_job;
ALTER ROUTINE LOAD FOR rl_job PROPERTIES ("desired_concurrent_number"="3");`
	sr := CheckTicketWithRules(sql, "ddl", "starrocks", nil)
	if !sr.OK || hasMsg(sr, "语句必须是 DDL") {
		t.Fatalf("starrocks pause/resume/alter: %+v", sr)
	}
	tables, rejects := DDLObjectsToConfirm(sql, "db_ods")
	if len(tables) != 0 || len(rejects) != 0 {
		t.Fatalf("control statements should not name a table: %+v %+v", tables, rejects)
	}
	for _, engine := range []string{"postgres", "mysql"} {
		for _, stmt := range []string{
			"PAUSE ROUTINE LOAD FOR rl_job;",
			"RESUME ROUTINE LOAD FOR db_ods.rl_job;",
		} {
			res := CheckTicketWithRules(stmt, "ddl", engine, nil)
			if res.OK || !hasMsg(res, "语句必须是 DDL") {
				t.Fatalf("%s %s should stay rejected: %+v", engine, stmt, res)
			}
		}
	}
	pipe := CheckTicketWithRules("PAUSE PIPE FOR p1;", "ddl", "starrocks", nil)
	if pipe.OK || !hasMsg(pipe, "语句必须是 DDL") {
		t.Fatalf("pause pipe should stay rejected: %+v", pipe)
	}
}

func TestPostgresDDLObjectsSchemaIsNotDatabase(t *testing.T) {
	sql := `
ALTER TABLE public.tbl_order_save_fail_0 ADD COLUMN IF NOT EXISTS insert_time timestamptz;
COMMENT ON COLUMN public.tbl_order_save_fail_0.insert_time IS '记录插入时间';
CREATE OR REPLACE TRIGGER trg_tbl_order_save_fail_0_update_time
BEFORE UPDATE ON public.tbl_order_save_fail_0
FOR EACH ROW EXECUTE FUNCTION set_update_time();
CREATE TABLE public.tbl_new (id int);
ALTER TABLE public.tbl_new ADD COLUMN a int;
`
	tables := PostgresDDLObjects(sql)
	if len(tables) != 1 || tables[0].Schema != "public" || tables[0].Table != "tbl_order_save_fail_0" {
		t.Fatalf("tables %+v", tables)
	}
}

func TestStopRoutineLoadOnlyStarRocks(t *testing.T) {
	sql := "stop routine load for rl_ods_tbl_member_program; create routine load rl_ods_tbl_member_program on ods_tbl_member_program COLUMNS(id);"
	sr := CheckTicketWithRules(sql, "ddl", "starrocks", nil)
	if !sr.OK || hasMsg(sr, "语句必须是 DDL") {
		t.Fatalf("starrocks stop+create: %+v", sr)
	}
	pg := CheckTicketWithRules("stop routine load for rl_job;", "ddl", "postgres", nil)
	if pg.OK || !hasMsg(pg, "语句必须是 DDL") {
		t.Fatalf("postgres stop should stay rejected: %+v", pg)
	}
	my := CheckTicketWithRules("stop routine load for rl_job;", "ddl", "mysql", nil)
	if my.OK || !hasMsg(my, "语句必须是 DDL") {
		t.Fatalf("mysql stop should stay rejected: %+v", my)
	}
	pipe := CheckTicketWithRules("stop pipe for p1;", "ddl", "starrocks", nil)
	if pipe.OK || !hasMsg(pipe, "语句必须是 DDL") {
		t.Fatalf("stop pipe should stay rejected: %+v", pipe)
	}
}
