package ticketexec

import (
	"context"
	"strings"
	"testing"
)

func TestIsMissingRelation(t *testing.T) {
	yes := []string{
		`ERROR: relation "public.tbl_login_config" does not exist (SQLSTATE 42P01)` + "\n位置: 第 13 个字符",
		`Error 1146: Table 'db_ai_dev.tbl_login_config' doesn't exist`,
		`Getting analyzing error. Detail message: Unknown table 'tbl_login_config'.`,
		`relation "tbl_login_config" does not exist`,
		`Error 1064 (HY000): Getting analyzing error. Detail message: Table db_ods.ods_tbl_order_refund_item_master_rt is not found.`,
	}
	no := []string{
		`ERROR: column "id" does not exist (SQLSTATE 42703)`,
		`ERROR: column "id" of relation "tbl_login_config" does not exist (SQLSTATE 42703)`,
		`ERROR: operator does not exist: integer = text (SQLSTATE 42883)`,
		`ERROR: syntax error at or near "INSER" (SQLSTATE 42601)`,
		`Getting analyzing error. Detail message: Column 'id' is not found.`,
		"",
	}
	for _, msg := range yes {
		if !IsMissingRelation(msg) {
			t.Fatalf("should block: %s", msg)
		}
	}
	for _, msg := range no {
		if IsMissingRelation(msg) {
			t.Fatalf("should pass: %s", msg)
		}
	}
}

func TestRelationCreatedEarlier(t *testing.T) {
	prev := []string{
		`CREATE TABLE public.tbl_login_config (id int);`,
		`INSERT INTO public.tbl_login_config (id) VALUES (1)`,
	}
	msg := `ERROR: relation "public.tbl_login_config" does not exist (SQLSTATE 42P01)`
	if !RelationCreatedEarlier(prev[:1], msg) {
		t.Fatal("create table should cover the later insert")
	}
	if RelationCreatedEarlier(prev[1:], msg) {
		t.Fatal("insert does not create the table")
	}
	if RelationCreatedEarlier(nil, msg) {
		t.Fatal("no earlier statement")
	}
	sr := `Error 1146: Table 'db_ai_dev.tbl_login_config' doesn't exist`
	if !RelationCreatedEarlier([]string{"CREATE TABLE IF NOT EXISTS tbl_login_config (id int)"}, sr) {
		t.Fatal("starrocks table name should match")
	}
}

func TestExplainSQL(t *testing.T) {
	if got := ExplainSQL("INSERT INTO t (id) VALUES (1);"); got != "EXPLAIN INSERT INTO t (id) VALUES (1)" {
		t.Fatalf("got %q", got)
	}
	if got := ExplainSQL("EXPLAIN INSERT INTO t (id) VALUES (1)"); !strings.HasPrefix(got, "EXPLAIN INSERT") {
		t.Fatalf("got %q", got)
	}
	if got := ExplainSQL("BEGIN"); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestProbeExplainRejectsEmptyHost(t *testing.T) {
	_, err := ProbeExplain(context.Background(), Target{
		DBType: "postgres", Port: 5432, Username: "u", DBName: "d",
	}, []string{"INSERT INTO t (id) VALUES (1)"})
	if err == nil || !strings.Contains(err.Error(), "主机") {
		t.Fatal(err)
	}
}
