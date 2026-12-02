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

	both := `{"data_sources":[{"instance_id":"a","domain":"d"},{"instance_id":"b","domain":"e"}],"db_names":["db1","db2"]}`
	sources, dbs, msg = dmlSelection(both, "a", "d", "db1")
	targets = dmlTargetsOf(sources, dbs)
	if msg != "" || len(targets) != 4 || targets[0].DBName != "db1" || targets[1].DBName != "db2" || targets[2].InstanceID != "b" || targets[3].DBName != "db2" {
		t.Fatalf("each address runs every database in order: %+v msg=%s", targets, msg)
	}
	if got := dmlSerialDepth(both, "a", "db1"); got != 2 {
		t.Fatalf("depth follows databases, not instances: %d", got)
	}

	same := `{"data_sources":[{"instance_id":"a","domain":"pg.sea"},{"instance_id":"a","domain":"pg.bj"}],"db_names":["db1","db2"]}`
	sources, dbs, msg = dmlSelection(same, "a", "pg.sea", "db1")
	targets = dmlTargetsOf(sources, dbs)
	if msg != "" || len(targets) != 4 || targets[0].Domain != "pg.sea" || targets[2].Domain != "pg.bj" {
		t.Fatalf("same instance keeps both addresses: %+v msg=%s", targets, msg)
	}
	jobs := make([]ddlExecJob, len(targets))
	for i, target := range targets {
		jobs[i] = ddlExecJob{id: target.InstanceID, domain: target.Domain, dbName: target.DBName}
	}
	groups := ddlJobsByInstance(jobs)
	if len(groups) != 1 || len(groups[0]) != 4 || groups[0][2].domain != "pg.bj" {
		t.Fatalf("same instance stays one serial queue: %+v", groups)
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

func TestDecorateDMLTargetDenyIncludesInstanceAndDomain(t *testing.T) {
	h := &TicketHandler{}
	one := h.decorateDMLTargetDeny(dmlTarget{
		InstanceID: "inst-1", Domain: "pg.bill01.bj.restosuite.cn", DBName: "db_order_master_1",
	}, "库未登记，请先在「配置 → 已登记库」中登记 db_order_master_1")
	if !strings.Contains(one, "实例 inst-1") || !strings.Contains(one, "域名 pg.bill01.bj.restosuite.cn") || !strings.Contains(one, "db_order_master_1") {
		t.Fatal(one)
	}
	joined := strings.Join([]string{one, h.decorateDMLTargetDeny(dmlTarget{InstanceID: "inst-2", Domain: "pg.bill02", DBName: "db_order_master_9"}, "库 db_order_master_9 已登记在租户「订单/账单」，当前租户未获授权")}, "；")
	if !strings.Contains(joined, "inst-2") || !strings.Contains(joined, "pg.bill02") || strings.Count(joined, "；") != 1 {
		t.Fatal(joined)
	}
}

func TestDMLSubmitMultiSkipsRemoteConfirm(t *testing.T) {
	reviewRulesForCheck = func(string) []sqlcheck.Rule {
		return []sqlcheck.Rule{{Name: "noop", Value: "1"}}
	}
	defer func() {
		reviewRulesForCheck = nil
		dmlPingForCheck = nil
		dmlTableProbeForCheck = nil
	}()
	dmlPingForCheck = func(string, string, string) error {
		t.Fatal("multi submit must not ping each database")
		return nil
	}
	dmlTableProbeForCheck = func(string, string, string, string, string) ([]ticketexec.ExplainHit, error) {
		t.Fatal("multi submit must not explain each database")
		return nil, nil
	}
	h := &TicketHandler{}
	req := ticketCheckReq{
		SQLContent:  "UPDATE t SET c=1 WHERE id=1;",
		Type:        store.IssueTypeDML,
		DBType:      "postgres",
		DataSources: []ddlCheckSource{{InstanceID: "a", Domain: "pg.a"}, {InstanceID: "b", Domain: "pg.b"}},
		DBNames:     []string{"db_order", "db_pay"},
	}
	if !dmlCheckIsMulti(req) {
		t.Fatal("two addresses and two databases is a multi check")
	}
	res := h.checkDMLStatic(req)
	if !res.OK {
		t.Fatalf("static check should pass: %+v", res.Statements)
	}
	single := ticketCheckReq{InstanceID: "a", Domain: "pg.a", DBName: "db_order"}
	if dmlCheckIsMulti(single) {
		t.Fatal("one address and one database stays on the full check")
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

func TestDMLTargetsFollowRegistration(t *testing.T) {
	sources := []ddlCheckSource{{InstanceID: "bill01", Domain: "pg.bill01"}, {InstanceID: "bill02", Domain: "pg.bill02"}}
	rows := []store.Database{
		{InstanceID: "bill01", DBName: "db_0", Domains: []string{"pg.bill01"}},
		{InstanceID: "bill01", DBName: "db_1", Domains: []string{"pg.bill01"}},
		{InstanceID: "bill02", DBName: "db_9", Tags: []string{"domain=pg.bill02"}},
		{InstanceID: "bill01", DBName: "db_unbound"},
	}
	targets, msg := dmlTargetsFromBindings(sources, []string{"db_9", "db_0", "db_1"}, rows)
	if msg != "" || len(targets) != 3 || targets[0].DBName != "db_0" || targets[1].DBName != "db_1" || targets[2].InstanceID != "bill02" {
		t.Fatalf("each address keeps its own databases in selection order: %+v %s", targets, msg)
	}
	if _, msg = dmlTargetsFromBindings(sources, []string{"db_0"}, rows); msg != "pg.bill02 没有选中任何已登记的库" {
		t.Fatalf("empty address: %s", msg)
	}
	if _, msg = dmlTargetsFromBindings(sources, []string{"db_missing"}, rows); msg != "库 db_missing 没有登记在所选数据源上" {
		t.Fatalf("missing registration: %s", msg)
	}
	if _, msg = dmlTargetsFromBindings(sources, []string{"db_unbound"}, rows); !strings.Contains(msg, "没有登记") {
		t.Fatalf("unbound database must not run on every address: %s", msg)
	}

	stamped := stampDMLTargets(`{"data_sources":[{"instance_id":"bill01","domain":"pg.bill01"}],"db_names":["db_9","db_0","db_1"],"targets":[{"instance_id":"forged","db_name":"db_x"}]}`, targets)
	saved := dmlSavedTargets(stamped)
	if len(saved) != 3 || saved[0].InstanceID != "bill01" || dmlSerialDepth(stamped, "bill01", "db_0") != 2 {
		t.Fatalf("saved targets replace a client list and depth follows the longer instance: %+v", saved)
	}
	stripped := stripDMLTargets(stamped)
	if len(dmlSavedTargets(stripped)) != 0 {
		t.Fatal("submit resolves again instead of trusting the stored list")
	}

	h := &TicketHandler{}
	dmlBindingsForCheck = func([]ddlCheckSource) ([]store.Database, error) { return rows, nil }
	defer func() { dmlBindingsForCheck = nil }()
	resolved, msg := h.resolveDMLTargets(sources, []string{"db_0", "db_9"})
	if msg != "" || len(resolved) != 2 || resolved[0].DBName != "db_0" || resolved[1].DBName != "db_9" {
		t.Fatalf("check uses registration, not the full product: %+v %s", resolved, msg)
	}
	one, msg := h.resolveDMLTargets([]ddlCheckSource{{InstanceID: "bill01", Domain: "pg.bill01"}}, []string{"db_unbound", "db_0"})
	if msg != "" || len(one) != 2 || one[0].DBName != "db_unbound" {
		t.Fatalf("one address still runs every selected database: %+v %s", one, msg)
	}
}

func TestDMLApproverUnion(t *testing.T) {
	sources, dbs, msg := dmlSelection(`{"data_sources":[{"instance_id":"a","domain":"pg.a"},{"instance_id":"b","domain":"pg.b"}],"db_names":["db1","db2"]}`, "a", "pg.a", "db1")
	targets := dmlTargetsOf(sources, dbs)
	if msg != "" || len(targets) != 4 {
		t.Fatalf("approvers cover every instance and database: %+v msg=%s", targets, msg)
	}
	sources, dbs, msg = dmlSelection(`{"data_sources":[{"instance_id":"a","domain":"pg.a"},{"instance_id":"b","domain":"pg.b"}],"db_names":["db_order"]}`, "a", "pg.a", "db_order")
	targets = dmlTargetsOf(sources, dbs)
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
