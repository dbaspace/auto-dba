package handler

import (
	"fmt"
	"strings"
	"testing"

	"auto-dba/internal/sqlcheck"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
)

func TestDMLSelectionKeepsSingleTarget(t *testing.T) {
	sources, dbs, msg := dmlSelection(`{"env":"prod","instance_type":"postgres","domain":"pg.a"}`, "a", "pg.a", "db_order")
	if msg != "" || len(sources) != 1 || sources[0].InstanceID != "a" || len(dbs) != 1 || dbs[0] != "db_order" {
		t.Fatalf("sources=%+v dbs=%v msg=%s", sources, dbs, msg)
	}
	if got := dmlSerialDepth(`{"env":"prod"}`, "a", "db_order"); got != 1 {
		t.Fatalf("single depth=%d", got)
	}
}

func TestDMLSelectionMultiSourceAndMultiDB(t *testing.T) {
	raw := `{"env":"prod","domain":"pg.a","data_sources":[{"instance_id":"a","domain":"pg.a"},{"instance_id":"b","domain":"pg.b"}],"db_names":["db_order"]}`
	sources, dbs, msg := dmlSelection(raw, "a", "pg.a", "db_order")
	if msg != "" || len(sources) != 2 || len(dbs) != 1 {
		t.Fatalf("sources=%+v dbs=%v msg=%s", sources, dbs, msg)
	}
	targets := dmlTargetsOf(sources, dbs)
	if len(targets) != 2 || targets[1].InstanceID != "b" || targets[1].Domain != "pg.b" || targets[1].DBName != "db_order" {
		t.Fatalf("targets=%+v", targets)
	}
	if got := dmlSerialDepth(raw, "a", "db_order"); got != 1 {
		t.Fatalf("parallel instances stay one database deep: %d", got)
	}

	one := `{"data_sources":[{"instance_id":"a","domain":"pg.a"}],"db_names":["db1","db2"]}`
	sources, dbs, msg = dmlSelection(one, "a", "pg.a", "db1")
	targets = dmlTargetsOf(sources, dbs)
	if msg != "" || len(targets) != 2 || targets[0].DBName != "db1" || targets[1].DBName != "db2" || targets[0].InstanceID != "a" {
		t.Fatalf("serial targets=%+v msg=%s", targets, msg)
	}
	if got := dmlSerialDepth(one, "a", "db1"); got != 2 {
		t.Fatalf("two databases on one instance: %d", got)
	}

	_, _, msg = dmlSelection(`{"data_sources":[{"instance_id":"a","domain":"d"},{"instance_id":"b","domain":"e"}],"db_names":["db1","db2"]}`, "a", "d", "db1")
	if msg != "多个数据源时只能选择一个库" {
		t.Fatalf("msg=%s", msg)
	}
}

func TestDMLCheckNamesMissingDatabase(t *testing.T) {
	reviewRulesForCheck = func(string) []sqlcheck.Rule {
		return []sqlcheck.Rule{{Name: "noop", Value: "1"}}
	}
	defer func() {
		reviewRulesForCheck = nil
		dmlPingForCheck = nil
		dmlTableProbeForCheck = nil
	}()
	dmlPingForCheck = func(instanceID, dbName, domain string) error {
		if instanceID == "b" {
			return fmt.Errorf(`database "db_order" does not exist (SQLSTATE 3D000)`)
		}
		return nil
	}
	probed := 0
	dmlTableProbeForCheck = func(sqlContent, instanceID, dbName, dialDomain, engine string) ([]ticketexec.ExplainHit, error) {
		probed++
		return []ticketexec.ExplainHit{{SQL: sqlContent}}, nil
	}
	h := &TicketHandler{}
	res := h.checkDMLRequest(ticketCheckReq{
		SQLContent:  "UPDATE t SET c=1 WHERE id=1;",
		Type:        store.IssueTypeDML,
		DBType:      "postgres",
		InstanceID:  "a",
		Domain:      "pg.a",
		DBName:      "db_order",
		DataSources: []ddlCheckSource{{InstanceID: "a", Domain: "pg.a"}, {InstanceID: "b", Domain: "pg.b"}},
		DBNames:     []string{"db_order"},
	})
	if res.OK {
		t.Fatal("missing database must fail the check")
	}
	blob := checkBlob(res)
	for _, want := range []string{"b", "pg.b", "db_order", "不存在"} {
		if !strings.Contains(blob, want) {
			t.Fatalf("missing %q in %s", want, blob)
		}
	}
	if probed != 1 {
		t.Fatalf("missing database should not be explained, probed=%d", probed)
	}
}

func TestDMLCheckPrefixesStatementError(t *testing.T) {
	reviewRulesForCheck = func(string) []sqlcheck.Rule {
		return []sqlcheck.Rule{{Name: "noop", Value: "1"}}
	}
	defer func() {
		reviewRulesForCheck = nil
		dmlPingForCheck = nil
		dmlTableProbeForCheck = nil
	}()
	dmlPingForCheck = func(string, string, string) error { return nil }
	sqlText := "UPDATE t SET c=1 WHERE id=1;"
	dmlTableProbeForCheck = func(sqlContent, instanceID, dbName, dialDomain, engine string) ([]ticketexec.ExplainHit, error) {
		if instanceID == "b" {
			return []ticketexec.ExplainHit{{SQL: sqlContent, ErrText: `relation "t" does not exist`}}, nil
		}
		return []ticketexec.ExplainHit{{SQL: sqlContent}}, nil
	}
	h := &TicketHandler{}
	res := h.checkDMLRequest(ticketCheckReq{
		SQLContent:  sqlText,
		Type:        store.IssueTypeDML,
		DBType:      "postgres",
		DataSources: []ddlCheckSource{{InstanceID: "a", Domain: "pg.a"}, {InstanceID: "b", Domain: "pg.b"}},
		DBNames:     []string{"db_order"},
	})
	if res.OK {
		t.Fatal("statement error on one source must fail")
	}
	blob := checkBlob(res)
	if !strings.Contains(blob, "pg.b") || !strings.Contains(blob, "db_order") || !strings.Contains(blob, "does not exist") {
		t.Fatalf("error lost its source: %s", blob)
	}
}

func TestDMLSingleCheckDoesNotFanOut(t *testing.T) {
	reviewRulesForCheck = func(string) []sqlcheck.Rule {
		return []sqlcheck.Rule{{Name: "noop", Value: "1"}}
	}
	defer func() {
		reviewRulesForCheck = nil
		dmlPingForCheck = nil
		dmlTableProbeForCheck = nil
	}()
	pinged := false
	dmlPingForCheck = func(string, string, string) error {
		pinged = true
		return nil
	}
	dmlTableProbeForCheck = func(sqlContent, instanceID, dbName, dialDomain, engine string) ([]ticketexec.ExplainHit, error) {
		return []ticketexec.ExplainHit{{SQL: sqlContent}}, nil
	}
	h := &TicketHandler{}
	res := h.checkDMLRequest(ticketCheckReq{
		SQLContent: "UPDATE t SET c=1 WHERE id=1;",
		Type:       store.IssueTypeDML,
		DBType:     "postgres",
		InstanceID: "a",
		Domain:     "pg.a",
		DBName:     "db_order",
	})
	if !res.OK {
		t.Fatalf("single target check failed: %+v", res.Statements)
	}
	if pinged {
		t.Fatal("single target keeps the existing check and does not ping separately")
	}
}

func TestDMLExecutionShapeAndRetry(t *testing.T) {
	parallel := ddlJobsByInstance([]ddlExecJob{{id: "a", dbName: "db_order"}, {id: "b", dbName: "db_order"}})
	if len(parallel) != 2 {
		t.Fatalf("two instances should be two groups: %d", len(parallel))
	}
	serial := ddlJobsByInstance([]ddlExecJob{{id: "a", dbName: "db1"}, {id: "a", dbName: "db2"}, {id: "a", dbName: "db3"}})
	if len(serial) != 1 || serial[0][0].dbName != "db1" || serial[0][2].dbName != "db3" {
		t.Fatalf("one instance keeps database order: %+v", serial)
	}
	var ran []string
	for _, db := range []string{"db1", "db2", "db3"} {
		ran = append(ran, db)
		if dmlHaltInstance(false) {
			break
		}
	}
	if len(ran) != 1 || ran[0] != "db1" {
		t.Fatalf("failure stops later databases: %v", ran)
	}

	prev := &ticketexec.Result{
		Records: []ticketexec.Record{
			{InstanceID: "a", Host: "h", DB: "db1", Status: "success", SQL: "UPDATE t SET c=1 WHERE id=1"},
			{InstanceID: "a", Host: "h", DB: "db2", Status: "failed", SQL: "UPDATE t SET c=1 WHERE id=1"},
		},
		TargetStats: []ticketexec.TargetStat{
			{Host: "h", DB: "db1", Success: 1},
			{Host: "h", DB: "db2", Success: 0, Failed: 1},
		},
	}
	if ddlDoneSource(prev, "a", "db1", 1) == nil {
		t.Fatal("successful database is skipped on retry")
	}
	if ddlDoneSource(prev, "a", "db2", 1) != nil {
		t.Fatal("failed database runs again")
	}
}

func TestDMLApproverUnion(t *testing.T) {
	sources, dbs, msg := dmlSelection(`{"data_sources":[{"instance_id":"a","domain":"pg.a"},{"instance_id":"b","domain":"pg.b"}],"db_names":["db1","db2"]}`, "a", "pg.a", "db1")
	if msg == "" {
		t.Fatal("both dimensions are rejected before approver lookup")
	}
	sources, dbs, msg = dmlSelection(`{"data_sources":[{"instance_id":"a","domain":"pg.a"},{"instance_id":"b","domain":"pg.b"}],"db_names":["db_order"]}`, "a", "pg.a", "db_order")
	targets := dmlTargetsOf(sources, dbs)
	lists := [][]string{{"wanlexiang"}, {"other"}}
	if len(targets) != len(lists) {
		t.Fatalf("one list per target: %d %d", len(targets), len(lists))
	}
	if reviewerAllowedByUnion("wanlexiang", lists) != "" {
		t.Fatal("a reviewer on one database is in the union")
	}
	if reviewerAllowedByUnion("nobody", lists) == "" {
		t.Fatal("a reviewer on neither list is rejected")
	}
	if reviewerAllowedByUnion("wanlexiang", [][]string{nil, {}}) != "" {
		t.Fatal("no configured approver still passes")
	}
	_ = msg
}

func TestDMLDatabaseMissing(t *testing.T) {
	if !dmlDatabaseMissing(fmt.Errorf(`database "db_order" does not exist (SQLSTATE 3D000)`)) {
		t.Fatal("postgres missing database")
	}
	if !dmlDatabaseMissing(fmt.Errorf("Error 1049 (42000): Unknown database 'db_order'")) {
		t.Fatal("mysql missing database")
	}
	if dmlDatabaseMissing(fmt.Errorf(`relation "t" does not exist`)) {
		t.Fatal("missing table is not a missing database")
	}
}

func checkBlob(res sqlcheck.Result) string {
	var b strings.Builder
	for _, st := range res.Statements {
		b.WriteString(st.Message)
		b.WriteByte('\n')
	}
	return b.String()
}
