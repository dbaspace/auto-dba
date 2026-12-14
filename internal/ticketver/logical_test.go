package ticketver

import "testing"

func TestLogicalSHAIgnoresShardCount(t *testing.T) {
	rollback := `{"shard_db":true,"shard_db_prefix":"db_order_master_","shard_table":true,"shard_table_prefix":"t_bill_"}`
	testSQL := "ALTER TABLE db_order_master_000.t_bill_00 ADD COLUMN c int"
	prodSQL := "ALTER TABLE db_order_master_003.t_bill_63 ADD COLUMN c int"
	a := LogicalSHA("ddl", testSQL, rollback)
	b := LogicalSHA("ddl", prodSQL, rollback)
	if a == "" || a != b {
		t.Fatalf("shard variants should match: %s vs %s", a, b)
	}
	changed := LogicalSHA("ddl", "ALTER TABLE db_order_master_000.t_bill_00 ADD COLUMN c bigint", rollback)
	if changed == a {
		t.Fatal("column definition change must change the logical sha")
	}
}

func TestLogicalSHAKeepsBareNames(t *testing.T) {
	a := LogicalSHA("ddl", "ALTER TABLE db_test.t ADD COLUMN c int", "")
	b := LogicalSHA("ddl", "ALTER TABLE db_prod.t ADD COLUMN c int", "")
	if a == b {
		t.Fatal("different database names without shard flags must not match")
	}
}

func TestLogicalSHANormalizesCaseAndComment(t *testing.T) {
	rollback := `{"shard_db":true,"shard_db_prefix":"db_order_master_"}`
	a := LogicalSHA("ddl", "alter table db_order_master_000.t add column c int", rollback)
	b := LogicalSHA("ddl", "ALTER TABLE db_order_master_001.t ADD COLUMN c INT -- note", rollback)
	if a != b {
		t.Fatalf("normalization mismatch %s vs %s", a, b)
	}
}

func TestReleaseConclusion(t *testing.T) {
	if got := ReleaseConclusion(false, 0, 64, false); got != ConclusionMissing {
		t.Fatalf("missing ticket: %s", got)
	}
	if got := ReleaseConclusion(true, 0, 64, false); got != ConclusionPending {
		t.Fatalf("submitted not executed: %s", got)
	}
	if got := ReleaseConclusion(true, 3, 64, false); got != ConclusionPartial {
		t.Fatalf("partial: %s", got)
	}
	if got := ReleaseConclusion(true, 64, 64, false); got != ConclusionDone {
		t.Fatalf("done: %s", got)
	}
	if got := ReleaseConclusion(true, 0, 64, true); got != ConclusionHistoryDone {
		t.Fatalf("history: %s", got)
	}
	if got := ReleaseConclusion(false, 0, 8, true); got != ConclusionMissing {
		t.Fatalf("history without prod ticket stays missing: %s", got)
	}
}

func TestLogicalSHAKeepsStatementOrder(t *testing.T) {
	a := LogicalSHA("ddl", "ALTER TABLE t ADD COLUMN a int; ALTER TABLE t ADD COLUMN b int", "")
	b := LogicalSHA("ddl", "ALTER TABLE t ADD COLUMN b int; ALTER TABLE t ADD COLUMN a int", "")
	if a == b {
		t.Fatal("statement order is part of the logical sha")
	}
}

func TestLogicalSHAStripsQuotesAndSpace(t *testing.T) {
	a := LogicalSHA("ddl", "ALTER TABLE \"t\" ADD COLUMN c int", "")
	b := LogicalSHA("ddl", "alter   table t   add column c int", "")
	if a != b {
		t.Fatalf("quote and space normalization mismatch %s vs %s", a, b)
	}
}

func TestLogicalSHAOnlyForDDL(t *testing.T) {
	if LogicalSHA("dml", "UPDATE t SET c=1", "") != "" {
		t.Fatal("dml must not get a logical sha")
	}
	if LogicalSHA("dql", "SELECT 1", "") != "" {
		t.Fatal("dql must not get a logical sha")
	}
}

func TestBillingShardCountsShareLogicalSHA(t *testing.T) {
	rollback := `{"shard_db":true,"shard_db_prefix":"db_order_master_","shard_table":true,"shard_table_prefix":"t_bill_"}`
	testSQL := "ALTER TABLE db_order_master_000.t_bill_00 ADD COLUMN amount int"
	prodSQL := "ALTER TABLE db_order_master_007.t_bill_63 ADD COLUMN amount int"
	if LogicalSHA("ddl", testSQL, rollback) != LogicalSHA("ddl", prodSQL, rollback) {
		t.Fatal("16-table test template and 64-table prod template must share one logical sha")
	}
	rawA := RawSHA(testSQL)
	rawB := RawSHA(prodSQL)
	if rawA == rawB {
		t.Fatal("raw sha still identifies the submitted text")
	}
}

func TestSkipForLandedRevision(t *testing.T) {
	if SkipForLandedRevision(false, false) {
		t.Fatal("no revision must not skip")
	}
	if !SkipForLandedRevision(false, true) {
		t.Fatal("another ticket's revision skips a new ticket")
	}
	if SkipForLandedRevision(true, true) {
		t.Fatal("same ticket retry must not skip the whole database")
	}
}

func TestReleaseConclusionHistoryIsNotDone(t *testing.T) {
	if got := ReleaseConclusion(true, 0, 8, true); got != ConclusionHistoryDone {
		t.Fatalf("history: %s", got)
	}
	if got := ReleaseConclusion(true, 0, 8, true); got == ConclusionDone {
		t.Fatal("history must not look like the new executed rule")
	}
	if got := ReleaseConclusion(true, 2, 8, false); got != ConclusionPartial {
		t.Fatalf("partial after revisions exist: %s", got)
	}
}

func TestCanonicalTargetIgnoresDescription(t *testing.T) {
	a := CanonicalTarget("i1", "d.example", "db1", "app", `{"shard_db":true,"shard_db_prefix":"db_order_master_","data_source_ids":["b","a"]}`)
	b := CanonicalTarget("i1", "d.example", "db1", "app", `{"data_source_ids":["a","b"],"shard_db_prefix":"db_order_master_","shard_db":true}`)
	if a != b {
		t.Fatalf("snapshot not stable:\n%s\n%s", a, b)
	}
}
