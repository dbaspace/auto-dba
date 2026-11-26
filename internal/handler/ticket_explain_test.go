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
	if res.OK || calls != 1 {
		t.Fatalf("ok=%v calls=%d %+v", res.OK, calls, res)
	}
	var found bool
	for _, row := range res.Statements {
		if row.ErrorLevel == "ERROR" && strings.Contains(row.Message, `relation "public.tbl_login_config"`) && strings.Contains(row.Message, "第 13 个字符") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing table message: %+v", res.Statements)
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
	if bad.OK || calls != before {
		t.Fatalf("static failure should not probe: ok=%v calls=%d", bad.OK, calls)
	}

	dmlTableProbeForCheck = func(string, string, string, string, string) ([]ticketexec.ExplainHit, error) {
		calls++
		return []ticketexec.ExplainHit{{
			SQL:     sqlText,
			ErrText: `ERROR: column "id" does not exist (SQLSTATE 42703)`,
		}}, nil
	}
	col := h.checkTicketSQL(sqlText, "dml", "starrocks", "inst-1", "db_ai_dev", false, "pg.test")
	if !col.OK {
		t.Fatalf("column error should not block: %+v", col)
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
