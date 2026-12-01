package handler

import (
	"strings"
	"sync/atomic"
	"testing"

	"auto-dba/internal/sqlcheck"
)

func TestConfirmStarRocksDDLTablesNamesMissingInstance(t *testing.T) {
	h := &TicketHandler{}
	prev := srDDLTableProbe
	var called int32
	srDDLTableProbe = func(instanceID, dbName, domain string, tables []sqlcheck.DDLObject) ([]string, error) {
		atomic.AddInt32(&called, 1)
		if dbName != "db_ods" || len(tables) != 1 || tables[0].Table != "ods_tbl" {
			t.Errorf("probe %s %s %+v", instanceID, dbName, tables)
		}
		if instanceID == "bill-b" {
			return []string{"ods_tbl"}, nil
		}
		return nil, nil
	}
	defer func() { srDDLTableProbe = prev }()
	res := h.confirmStarRocksDDLTables(sqlcheck.Result{OK: true}, "ddl", "starrocks",
		"ALTER TABLE ods_tbl ADD COLUMN a int;", "db_ods", "bill-a", false,
		[]ddlCheckSource{
			{InstanceID: "bill-a", Domain: "a.example"},
			{InstanceID: "bill-b", Domain: "b.example"},
		})
	if res.OK || atomic.LoadInt32(&called) != 2 {
		t.Fatalf("ok=%v called=%d res=%+v", res.OK, called, res)
	}
	var hit bool
	for _, row := range res.Statements {
		if row.ErrorLevel == "ERROR" && strings.Contains(row.Message, "bill-b") && strings.Contains(row.Message, "db_ods") && strings.Contains(row.Message, "ods_tbl") {
			hit = true
		}
		if strings.Contains(row.Message, "bill-a") && strings.Contains(row.Message, "不存在表") {
			t.Fatalf("present instance marked missing: %s", row.Message)
		}
	}
	if !hit {
		t.Fatalf("missing instance not named: %+v", res.Statements)
	}
}

func TestConfirmStarRocksDDLTablesSkipsCreateAndShard(t *testing.T) {
	h := &TicketHandler{}
	prev := srDDLTableProbe
	called := 0
	srDDLTableProbe = func(instanceID, dbName, domain string, tables []sqlcheck.DDLObject) ([]string, error) {
		called++
		return nil, nil
	}
	defer func() { srDDLTableProbe = prev }()
	create := h.confirmStarRocksDDLTables(sqlcheck.Result{OK: true}, "ddl", "starrocks",
		"CREATE TABLE t (id int);", "db_ods", "bill-a", false,
		[]ddlCheckSource{{InstanceID: "bill-a"}})
	if !create.OK || called != 0 {
		t.Fatalf("create should not probe: ok=%v called=%d", create.OK, called)
	}
	shard := h.confirmStarRocksDDLTables(sqlcheck.Result{OK: true}, "ddl", "starrocks",
		"ALTER TABLE t ADD COLUMN a int;", "db_ods", "bill-a", true,
		[]ddlCheckSource{{InstanceID: "bill-a"}})
	if !shard.OK || called != 0 {
		t.Fatalf("shard should skip: ok=%v called=%d", shard.OK, called)
	}
	pg := h.confirmStarRocksDDLTables(sqlcheck.Result{OK: true}, "ddl", "postgres",
		"ALTER TABLE t ADD COLUMN a int;", "db_ods", "bill-a", false,
		[]ddlCheckSource{{InstanceID: "bill-a"}})
	if !pg.OK || called != 0 {
		t.Fatalf("postgres should skip: ok=%v called=%d", pg.OK, called)
	}
}
