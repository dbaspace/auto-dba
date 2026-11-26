package handler

import (
	"strings"
	"testing"

	"auto-dba/internal/sqlcheck"
	"auto-dba/internal/ticketexec"
)

func TestDMLTableProbe(t *testing.T) {
	prevRules := reviewRulesForCheck
	prevProbe := dmlTableProbeForCheck
	t.Cleanup(func() {
		reviewRulesForCheck = prevRules
		dmlTableProbeForCheck = prevProbe
	})
	reviewRulesForCheck = func(string) []sqlcheck.Rule {
		return []sqlcheck.Rule{{Name: "DMLWhere", Value: "true", Label: "DML 必须带 WHERE"}}
	}
	var calls int
	dmlTableProbeForCheck = func(sqlContent, instanceID, dbName, dialDomain, engine string) ([]ticketexec.ExplainHit, error) {
		calls++
		if instanceID != "inst-1" || dbName != "db_ai_dev" || dialDomain != "pg.test" || engine != "postgres" && engine != "starrocks" {
			t.Fatalf("probe args sql=%q inst=%s db=%s domain=%s engine=%s", sqlContent, instanceID, dbName, dialDomain, engine)
		}
		return []ticketexec.ExplainHit{{
			SQL:     sqlContent,
			ErrText: `ERROR: relation "public.tbl_login_config" does not exist (SQLSTATE 42P01)` + "\n位置: 第 13 个字符",
		}}, nil
	}
	h := &TicketHandler{}
	sqlText := "INSERT INTO public.tbl_login_config (id) VALUES (1);"

	res := h.checkTicketSQL(sqlText, "dml", "postgres", "inst-1", "db_ai_dev", false, "pg.test")
	if res.OK || calls != 1 || len(res.Statements) != 1 {
		t.Fatalf("ok=%v calls=%d rows=%d %+v", res.OK, calls, len(res.Statements), res.Statements)
	}
	row := res.Statements[0]
	if row.Stage != "explain" || row.ErrorLevel != "ERROR" || !strings.Contains(row.Message, `relation "public.tbl_login_config"`) || !strings.Contains(row.Message, "第 13 个字符") {
		t.Fatalf("missing table should replace the static row: %+v", row)
	}

	before := calls
	skipped := h.checkTicketSQL(sqlText, "dml", "postgres", "inst-1", "db_ai_dev", true, "pg.test")
	if !skipped.OK || calls != before {
		t.Fatalf("shard skip should not probe: ok=%v calls=%d", skipped.OK, calls)
	}
	noInst := h.checkTicketSQL(sqlText, "dml", "postgres", "", "db_ai_dev", false, "pg.test")
	if !noInst.OK || calls != before {
		t.Fatalf("missing instance should not probe: ok=%v calls=%d", noInst.OK, calls)
	}
	ddl := h.checkTicketSQL("ALTER TABLE t ADD COLUMN a int;", "ddl", "postgres", "inst-1", "db_ai_dev", false, "pg.test")
	if calls != before {
		t.Fatalf("ddl should not probe, calls=%d ddl=%+v", calls, ddl)
	}
	bad := h.checkTicketSQL("DELETE FROM t;", "dml", "postgres", "inst-1", "db_ai_dev", false, "pg.test")
	if bad.OK || calls != before+1 || len(bad.Statements) != 1 {
		t.Fatalf("static failure should still probe: ok=%v calls=%d %+v", bad.OK, calls, bad.Statements)
	}
	if !strings.Contains(bad.Statements[0].Message, "WHERE") || !strings.Contains(bad.Statements[0].Message, `relation "public.tbl_login_config"`) {
		t.Fatalf("static and missing table should share one row: %+v", bad.Statements[0])
	}

	shot := "delete from dfdfdf ; delete from tbl_syncfdfdf where id=0; delete from sdfdsafdfdf where id=0;"
	dmlTableProbeForCheck = func(string, string, string, string, string) ([]ticketexec.ExplainHit, error) {
		calls++
		return []ticketexec.ExplainHit{
			{SQL: "delete from dfdfdf", ErrText: `ERROR: relation "dfdfdf" does not exist (SQLSTATE 42P01)`},
			{SQL: "delete from tbl_syncfdfdf where id=0", ErrText: `ERROR: relation "tbl_syncfdfdf" does not exist (SQLSTATE 42P01)`},
			{SQL: "delete from sdfdsafdfdf where id=0", ErrText: `ERROR: relation "sdfdsafdfdf" does not exist (SQLSTATE 42P01)`},
		}, nil
	}
	both := h.checkTicketSQL(shot, "dml", "postgres", "inst-1", "db_ai_dev", false, "pg.test")
	if both.OK || len(both.Statements) != 3 {
		t.Fatalf("want 3 rows: ok=%v %+v", both.OK, both.Statements)
	}
	if !strings.Contains(both.Statements[0].Message, "WHERE") || !strings.Contains(both.Statements[0].Message, `relation "dfdfdf"`) {
		t.Fatalf("first row should keep both errors: %+v", both.Statements[0])
	}
	if both.Statements[1].Stage != "explain" || !strings.Contains(both.Statements[1].Message, `relation "tbl_syncfdfdf"`) {
		t.Fatalf("second: %+v", both.Statements[1])
	}
	if both.Statements[2].Stage != "explain" || !strings.Contains(both.Statements[2].Message, `relation "sdfdsafdfdf"`) {
		t.Fatalf("third: %+v", both.Statements[2])
	}

	dmlTableProbeForCheck = func(string, string, string, string, string) ([]ticketexec.ExplainHit, error) {
		calls++
		return []ticketexec.ExplainHit{{
			SQL:     sqlText,
			ErrText: `ERROR: column "id" does not exist (SQLSTATE 42703)`,
		}}, nil
	}
	col := h.checkTicketSQL(sqlText, "dml", "starrocks", "inst-1", "db_ai_dev", false, "pg.test")
	if !col.OK || len(col.Statements) != 1 || col.Statements[0].ErrorLevel == "ERROR" {
		t.Fatalf("column error should stay a pass row: %+v", col.Statements)
	}

	many := "DELETE FROM dfdfdf WHERE id=0; DELETE FROM tbl_syncfdfdf WHERE id=0; DELETE FROM sdfdsafdfdf WHERE id=0;"
	dmlTableProbeForCheck = func(string, string, string, string, string) ([]ticketexec.ExplainHit, error) {
		calls++
		return []ticketexec.ExplainHit{
			{SQL: "DELETE FROM dfdfdf WHERE id=0", ErrText: `ERROR: relation "dfdfdf" does not exist (SQLSTATE 42P01)` + "\n位置: 第 21 个字符"},
			{SQL: "DELETE FROM tbl_syncfdfdf WHERE id=0", ErrText: `ERROR: column "id" does not exist (SQLSTATE 42703)`},
			{SQL: "DELETE FROM sdfdsafdfdf WHERE id=0", ErrText: `ERROR: relation "sdfdsafdfdf" does not exist (SQLSTATE 42P01)`},
		}, nil
	}
	mixed := h.checkTicketSQL(many, "dml", "postgres", "inst-1", "db_ai_dev", false, "pg.test")
	if mixed.OK || len(mixed.Statements) != 3 {
		t.Fatalf("want 3 rows: ok=%v %+v", mixed.OK, mixed.Statements)
	}
	if mixed.Statements[0].Stage != "explain" || !strings.Contains(mixed.Statements[0].Message, `relation "dfdfdf"`) {
		t.Fatalf("first: %+v", mixed.Statements[0])
	}
	if mixed.Statements[1].ErrorLevel == "ERROR" || mixed.Statements[1].Stage == "explain" {
		t.Fatalf("column miss should stay pass: %+v", mixed.Statements[1])
	}
	if mixed.Statements[2].Stage != "explain" || !strings.Contains(mixed.Statements[2].Message, `relation "sdfdsafdfdf"`) {
		t.Fatalf("third: %+v", mixed.Statements[2])
	}

	dmlTableProbeForCheck = func(string, string, string, string, string) ([]ticketexec.ExplainHit, error) {
		calls++
		return nil, errProbeDown
	}
	down := h.checkTicketSQL(sqlText, "dml", "postgres", "inst-1", "db_ai_dev", false, "pg.test")
	if down.OK || !hasExplainMessage(down, "无法确认表是否存在") {
		t.Fatalf("connect failure: %+v", down)
	}
}

var errProbeDown = probeErr("dial tcp: connection refused")

type probeErr string

func (e probeErr) Error() string { return string(e) }

func hasExplainMessage(res sqlcheck.Result, part string) bool {
	for _, row := range res.Statements {
		if row.Stage == "explain" && strings.Contains(row.Message, part) {
			return true
		}
	}
	return false
}
