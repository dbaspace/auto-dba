package ticketver

import "testing"

func TestEarlyGateVersionWithoutDDLPasses(t *testing.T) {
	got, ok := EarlyGate(GateRequest{ReleaseVersion: "v1.2.3"})
	if !ok || got.Blocking || got.Conclusion != ConclusionNoDDL {
		t.Fatalf("version without ddl should pass: %+v ok=%v", got, ok)
	}
	if got.Message != "当前版本无 DDL：v1.2.3" {
		t.Fatalf("message: %s", got.Message)
	}
}

func TestEarlyGateEmptyScopeBlocks(t *testing.T) {
	got, ok := EarlyGate(GateRequest{})
	if !ok || !got.Blocking || got.Conclusion != ConclusionUnscoped {
		t.Fatalf("empty scope should block: %+v", got)
	}
	if got.Message != "未指定检查范围" {
		t.Fatalf("message: %s", got.Message)
	}
}

func TestEarlyGateVersionDoesNotOverrideScope(t *testing.T) {
	_, ok := EarlyGate(GateRequest{ReleaseVersion: "v9", TicketNo: "Te4048ab00caca"})
	if ok {
		t.Fatal("a ticket number is a ddl scope; version must not short-circuit")
	}
	_, ok = EarlyGate(GateRequest{ReleaseVersion: "v9", DBPrefix: "db_order_"})
	if ok {
		t.Fatal("a db prefix is a ddl scope")
	}
	_, ok = EarlyGate(GateRequest{ReleaseVersion: "v9", LogicalSHA: "abc"})
	if ok {
		t.Fatal("a logical sha is a ddl scope")
	}
}

func TestItemBlockingFiveConclusions(t *testing.T) {
	if !ItemBlocking(ExpectExecuted, ConclusionMissing, "", "", false) {
		t.Fatal("missing blocks")
	}
	if !ItemBlocking(ExpectExecuted, ConclusionPending, "approved", "approved", true) {
		t.Fatal("submitted not executed blocks the release")
	}
	if !ItemBlocking(ExpectExecuted, ConclusionPartial, "approved", "executed", true) {
		t.Fatal("partial blocks")
	}
	if ItemBlocking(ExpectExecuted, ConclusionDone, "approved", "executed", true) {
		t.Fatal("executed does not block")
	}
	if ItemBlocking(ExpectExecuted, ConclusionHistoryDone, "", "executed", true) {
		t.Fatal("history does not block")
	}
}

func TestItemBlockingApprovedExpect(t *testing.T) {
	if !ItemBlocking(ExpectApproved, ConclusionMissing, "", "", false) {
		t.Fatal("no ticket blocks approved expect")
	}
	if ItemBlocking(ExpectApproved, ConclusionPending, "approved", "approved", true) {
		t.Fatal("approved but not executed does not block a pre-merge check")
	}
	if !ItemBlocking(ExpectApproved, ConclusionPending, "unreviewed", "pending", true) {
		t.Fatal("unreviewed blocks")
	}
	if !ItemBlocking(ExpectApproved, ConclusionPending, "approved", "rejected", true) {
		t.Fatal("rejected blocks")
	}
	if ItemBlocking(ExpectApproved, ConclusionMissing, "approved", "executed", true) {
		t.Fatal("approved test ticket without a prod ticket does not block expect=approved")
	}
	if ItemBlocking("", ConclusionDone, "", "executed", true) {
		t.Fatal("default expect is executed and done passes")
	}
}

func TestSameChangeShardCounts(t *testing.T) {
	shape := QueryShape{Kind: ShapeShardDBTable, DBPrefix: "db_order_master_", TablePrefix: "t_bill_"}
	testSQL := "ALTER TABLE db_order_master_000.t_bill_00 ADD COLUMN amount int"
	prodSQL := "ALTER TABLE db_order_master_007.t_bill_63 ADD COLUMN amount int"
	if !SameChange(testSQL, shape, prodSQL, shape) {
		t.Fatal("16 and 64 tables in many databases are one change")
	}
	rollback := `{"shard_db":true,"shard_db_prefix":"db_order_master_","shard_table":true,"shard_table_prefix":"t_bill_"}`
	if LogicalSHA("ddl", testSQL, rollback) != LogicalSHA("ddl", prodSQL, rollback) {
		t.Fatal("stored logical sha still matches across shard counts")
	}
}

func TestSameChangeSourceShardTableTargetSingleTable(t *testing.T) {
	src := QueryShape{Kind: ShapeShardDBTable, DBPrefix: "db_order_", TablePrefix: "t_bill_"}
	dst := QueryShape{Kind: ShapeShardDB, DBPrefix: "db_order_", FixedTable: "t_bill"}
	testSQL := "ALTER TABLE db_order_000.t_bill_00 ADD COLUMN c int"
	prodSQL := "ALTER TABLE db_order_003.t_bill ADD COLUMN c int"
	if !SameChange(testSQL, src, prodSQL, dst) {
		t.Fatal("sharded source table should meet the single target table")
	}
	other := "ALTER TABLE db_order_003.t_order ADD COLUMN c int"
	if SameChange(testSQL, src, other, dst) {
		t.Fatal("a different target table is not the same change")
	}
}

func TestSameChangeSingleDBMultiTable(t *testing.T) {
	shape := QueryShape{Kind: ShapeSingleDBMultiTable, TablePrefix: "t_bill_", DBName: "billing"}
	testSQL := "ALTER TABLE billing.t_bill_00 ADD COLUMN c int"
	prodSQL := "ALTER TABLE billing.t_bill_63 ADD COLUMN c int"
	if !SameChange(testSQL, shape, prodSQL, shape) {
		t.Fatal("one database with many tables still matches")
	}
}

func TestSameChangeExactDBDoesNotStrip(t *testing.T) {
	shape := QueryShape{Kind: ShapeExact, DBName: "billing"}
	a := "ALTER TABLE billing.t ADD COLUMN c int"
	b := "ALTER TABLE other.t ADD COLUMN c int"
	if SameChange(a, shape, b, shape) {
		t.Fatal("exact database names must stay distinct")
	}
	if !SameChange(a, shape, "ALTER TABLE billing.t ADD COLUMN c int", shape) {
		t.Fatal("same exact database should match")
	}
}

func TestShapePrefixMismatch(t *testing.T) {
	shape := QueryShape{Kind: ShapeShardDBTable, DBPrefix: "db_order_", TablePrefix: "t_bill_"}
	sql := "ALTER TABLE billing_00.t_pay_00 ADD COLUMN c int"
	if ShapeApplies(sql, shape) {
		t.Fatal("prefix that misses the statement must not apply")
	}
	if SameChange(sql, shape, sql, shape) {
		t.Fatal("mismatch must not be treated as the same change")
	}
}

func TestGateMessage(t *testing.T) {
	if got := GateMessage(ConclusionMissing, "Te4048ab00caca", "", 0, 0, false, false, false); got != "生产未提交：Te4048ab00caca" {
		t.Fatalf("missing: %s", got)
	}
	if got := GateMessage(ConclusionPartial, "Tp1", "", 1, 4, false, false, false); got != "生产部分执行：Tp1 1/4" {
		t.Fatalf("partial: %s", got)
	}
	if got := GateMessage(ConclusionMissing, "", "", 0, 0, false, false, false); got != "工单不存在" {
		t.Fatalf("absent: %s", got)
	}
}
