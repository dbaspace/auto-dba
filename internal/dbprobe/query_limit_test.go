package dbprobe

import (
	"strings"
	"testing"
)

func TestIsReadOnlySQL(t *testing.T) {
	if err := IsReadOnlySQL("SELECT 1"); err != nil {
		t.Fatal(err)
	}
	if err := IsReadOnlySQL("with x as (select 1) select * from x"); err != nil {
		t.Fatal(err)
	}
	if err := IsReadOnlySQL("SELECT 'insert into t' AS txt"); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		"WITH x AS (SELECT 1) INSERT INTO t SELECT * FROM x",
		"SELECT * INTO new_t FROM old_t",
		"EXPLAIN ANALYZE INSERT INTO t VALUES (1)",
	} {
		if err := IsReadOnlySQL(sql); err == nil {
			t.Fatalf("expected deny nested write: %s", sql)
		}
	}
	for _, sql := range []string{
		"TRUNCATE TABLE t",
		"DELETE FROM t",
		"INSERT INTO t VALUES (1)",
		"UPDATE t SET a=1",
		"DROP TABLE t",
		"ALTER TABLE t ADD c int",
		"CREATE TABLE t(a int)",
	} {
		if err := IsReadOnlySQL(sql); err == nil {
			t.Fatalf("expected deny: %s", sql)
		} else if !strings.Contains(err.Error(), "禁止") {
			t.Fatalf("msg=%v sql=%s", err, sql)
		}
	}
}

func TestEnsureQueryLimit(t *testing.T) {
	got := EnsureQueryLimit("SELECT * FROM t", 1000, 10000)
	if !strings.HasSuffix(strings.TrimSuffix(got.SQL, ";"), "limit 1000") {
		t.Fatalf("inject: %q", got.SQL)
	}
	if got.AppliedLimit != 1000 || got.MaxLimit != 10000 {
		t.Fatalf("%+v", got)
	}

	got = EnsureQueryLimit("SELECT * FROM t LIMIT 50", 1000, 10000)
	if got.AppliedLimit != 50 || !strings.Contains(got.SQL, "limit 50") {
		t.Fatalf("keep user: %q applied=%d", got.SQL, got.AppliedLimit)
	}
	if strings.Contains(got.SQL, "LIMIT") {
		t.Fatalf("should lowercase: %q", got.SQL)
	}

	got = EnsureQueryLimit("SELECT * FROM t LIMIT 5000", 1000, 1000)
	if got.AppliedLimit != 1000 || !strings.Contains(got.SQL, "limit 1000") {
		t.Fatalf("clamp: %q applied=%d", got.SQL, got.AppliedLimit)
	}

	got = EnsureQueryLimit("SHOW TABLES", 1000, 10000)
	if got.SQL != "SHOW TABLES" || got.AppliedLimit != 10000 {
		t.Fatalf("show: %+v", got)
	}

	got = EnsureQueryLimit("WITH c AS (SELECT 1 AS a) SELECT * FROM c", 100, 200)
	if !strings.Contains(got.SQL, "limit 100") {
		t.Fatalf("with: %q", got.SQL)
	}
}

func TestEnsureQueryLimitOffsetAndComma(t *testing.T) {
	got := EnsureQueryLimit("SELECT * FROM t LIMIT 10 OFFSET 0", 1000, 10000)
	if got.AppliedLimit != 10 || got.SQL != "SELECT * FROM t limit 10 offset 0" {
		t.Fatalf("offset keep: %+v", got)
	}
	if strings.Count(strings.ToLower(got.SQL), "limit") != 1 {
		t.Fatalf("offset duplicated: %q", got.SQL)
	}

	got = EnsureQueryLimit("SELECT * FROM t LIMIT 5000 OFFSET 0", 1000, 1000)
	if got.AppliedLimit != 1000 || got.SQL != "SELECT * FROM t limit 1000 offset 0" {
		t.Fatalf("offset clamp: %+v", got)
	}
	if strings.Count(strings.ToLower(got.SQL), "limit") != 1 {
		t.Fatalf("offset clamp duplicated: %q", got.SQL)
	}

	got = EnsureQueryLimit("SELECT * FROM t LIMIT 0, 10", 1000, 10000)
	if got.AppliedLimit != 10 || got.SQL != "SELECT * FROM t limit 0, 10" {
		t.Fatalf("comma keep: %+v", got)
	}
	if strings.Count(strings.ToLower(got.SQL), "limit") != 1 {
		t.Fatalf("comma duplicated: %q", got.SQL)
	}

	got = EnsureQueryLimit("SELECT * FROM t LIMIT 0, 5000", 1000, 1000)
	if got.AppliedLimit != 1000 || got.SQL != "SELECT * FROM t limit 0, 1000" {
		t.Fatalf("comma clamp: %+v", got)
	}

	n, ok := ParseSQLTailLimit("select * from t LIMIT 10 OFFSET 0")
	if !ok || n != 10 {
		t.Fatalf("parse offset n=%d ok=%v", n, ok)
	}
	n, err := RequireExportSQLLimit("select * from t LIMIT 10 OFFSET 0")
	if err != nil || n != 10 {
		t.Fatalf("export offset n=%d err=%v", n, err)
	}
	n, ok = ParseSQLTailLimit("select * from t LIMIT 20, 5")
	if !ok || n != 5 {
		t.Fatalf("parse comma n=%d ok=%v", n, ok)
	}
}

func TestRewriteTailLimitDoesNotStack(t *testing.T) {
	raw := `select * from (WITH discount_rows AS (
    SELECT corporation_id FROM t
)
SELECT discount_rows.* FROM discount_rows) oncall_cli_q limit 100`
	got, ok := RewriteTailLimit(raw, 1)
	if !ok {
		t.Fatal("expected existing limit")
	}
	low := strings.ToLower(got)
	if strings.Count(low, "limit") != 1 || !strings.HasSuffix(strings.TrimSpace(low), "limit 1") || strings.Contains(low, "limit 100") {
		t.Fatalf("probe sql %s", got)
	}
	formal := EnsureQueryLimit(raw, 1000, 10000)
	if strings.Count(strings.ToLower(formal.SQL), "limit") != 1 || formal.AppliedLimit != 100 {
		t.Fatalf("formal %+v", formal)
	}
	if _, ok := RewriteTailLimit("SELECT 1", 1); ok {
		t.Fatal("must not append a limit")
	}
	off, ok := RewriteTailLimit("SELECT 1 FROM t LIMIT 10 OFFSET 0", 1)
	if !ok || strings.ToLower(off) != "select 1 from t limit 1 offset 0" {
		t.Fatalf("offset %s", off)
	}
	comma, ok := RewriteTailLimit("SELECT 1 FROM t LIMIT 0, 100", 1)
	if !ok || strings.ToLower(comma) != "select 1 from t limit 0, 1" {
		t.Fatalf("comma %s", comma)
	}
}

func TestMissingPATSelectLimit(t *testing.T) {
	if _, missing := MissingPATSelectLimit([]string{"SELECT * FROM t"}); !missing {
		t.Fatal("expected missing LIMIT")
	}
	if _, missing := MissingPATSelectLimit([]string{"SELECT * FROM (SELECT * FROM t LIMIT 10) x"}); !missing {
		t.Fatal("subquery LIMIT must not count")
	}
	if _, missing := MissingPATSelectLimit([]string{"SELECT * FROM t LIMIT 0"}); !missing {
		t.Fatal("LIMIT 0 is not a positive count")
	}
	for _, sql := range []string{
		"SELECT * FROM t LIMIT 100",
		"select * from t limit 10;",
		"SELECT * FROM t LIMIT 10 OFFSET 5",
		"SELECT * FROM t LIMIT 20, 5",
		"WITH c AS (SELECT 1 AS a) SELECT * FROM c LIMIT 10",
		"SHOW TABLES",
		"EXPLAIN SELECT * FROM t",
		"DESC t",
	} {
		if _, missing := MissingPATSelectLimit([]string{sql}); missing {
			t.Fatalf("should allow: %s", sql)
		}
	}
	idx, missing := MissingPATSelectLimit([]string{"SHOW TABLES", "SELECT * FROM t"})
	if !missing || idx != 1 {
		t.Fatalf("idx=%d missing=%v", idx, missing)
	}
	msg := PATSelectLimitMessage(0, 1)
	if msg != "PAT 查询的 SELECT 必须在语句末尾写 LIMIT，例如 LIMIT 100" {
		t.Fatalf("msg=%s", msg)
	}
	if !strings.Contains(PATSelectLimitMessage(1, 2), "第 2 条") {
		t.Fatal(PATSelectLimitMessage(1, 2))
	}
	if _, bad := PATNonZeroOffset([]string{"SELECT * FROM t LIMIT 10"}); bad {
		t.Fatal("LIMIT without offset should pass")
	}
	if _, bad := PATNonZeroOffset([]string{"SELECT * FROM t LIMIT 10 OFFSET 0"}); bad {
		t.Fatal("OFFSET 0 should pass")
	}
	if _, bad := PATNonZeroOffset([]string{"SELECT * FROM t LIMIT 10 OFFSET 5"}); !bad {
		t.Fatal("non-zero OFFSET should be rejected")
	}
	if _, bad := PATNonZeroOffset([]string{"SELECT * FROM t LIMIT 20, 5"}); !bad {
		t.Fatal("LIMIT offset, count should be rejected")
	}
}

func TestRequireExportSQLLimit(t *testing.T) {
	if _, err := RequireExportSQLLimit("select * from t"); err == nil {
		t.Fatal("expected reject without LIMIT")
	}
	n, err := RequireExportSQLLimit("select * from t LIMIT 280000")
	if err != nil || n != 280000 {
		t.Fatalf("got n=%d err=%v", n, err)
	}
	n, err = RequireExportSQLLimit("select * from t limit 50;")
	if err != nil || n != 50 {
		t.Fatalf("trailing semi n=%d err=%v", n, err)
	}
	n, err = RequireExportSQLLimit("select * from t LIMIT 2000000")
	if err != nil || n != exportLimitSanityMax {
		t.Fatalf("clamp n=%d err=%v", n, err)
	}
}

func TestEnsureExportLimit(t *testing.T) {
	got := EnsureExportLimit("SELECT * FROM t LIMIT 100", 500000, 500000)
	if got.AppliedLimit != 100 || !strings.Contains(got.SQL, "limit 100") {
		t.Fatalf("keep user limit: %+v", got)
	}
}

func TestSplitReadOnlyStatements(t *testing.T) {
	parts, err := SplitReadOnlyStatements("SELECT 1; SELECT 2", 3)
	if err != nil || len(parts) != 2 {
		t.Fatalf("%v %v", parts, err)
	}
	if _, err := SplitReadOnlyStatements("SELECT 1; DELETE FROM t", 3); err == nil {
		t.Fatal("expected deny delete")
	}
	if _, err := SplitReadOnlyStatements("SELECT 1; SELECT 2; SELECT 3; SELECT 4", 3); err == nil {
		t.Fatal("expected max 3")
	}

	parts, err = SplitReadOnlyStatements("SELECT 1;\n-- comment only", 3)
	if err != nil || len(parts) != 1 || parts[0] != "SELECT 1" {
		t.Fatalf("trailing comment: %v %v", parts, err)
	}
	parts, err = SplitReadOnlyStatements("-- note; select 2", 3)
	if err == nil || !strings.Contains(err.Error(), "不能为空") {
		t.Fatalf("semicolon inside comment should not run: %v %v", parts, err)
	}
	parts, err = SplitReadOnlyStatements("SELECT 1;\n# comment", 3)
	if err != nil || len(parts) != 1 || parts[0] != "SELECT 1" {
		t.Fatalf("hash comment: %v %v", parts, err)
	}
	if _, err := SplitReadOnlyStatements("-- only\n/* block */", 3); err == nil || !strings.Contains(err.Error(), "不能为空") {
		t.Fatalf("comment only: %v", err)
	}
	if err := IsReadOnlySQL("(SELECT 1)"); err == nil || !strings.Contains(err.Error(), "禁止 DDL/DML") {
		t.Fatalf("parenthesized select keeps the old error: %v", err)
	}
	if err := IsReadOnlySQL("SELECT a #> '{b}' FROM t"); err != nil {
		t.Fatalf("json operator: %v", err)
	}
}
