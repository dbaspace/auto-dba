package dbprobe

import "testing"

func TestSplitHintTable(t *testing.T) {
	schema, table := SplitHintTable("public.orders")
	if schema != "public" || table != "orders" {
		t.Fatalf("got %s.%s", schema, table)
	}
	schema, table = SplitHintTable("debezium_signal")
	if schema != "" || table != "debezium_signal" {
		t.Fatalf("got %q %q", schema, table)
	}
	schema, table = SplitHintTable("`db`.`t`")
	if schema != "db" || table != "t" {
		t.Fatalf("got %s.%s", schema, table)
	}
}

func TestMySQLHintSchema(t *testing.T) {
	if got := mysqlHintSchema("db_ods", "db_ods_expiry"); got != "db_ods_expiry" {
		t.Fatalf("schema got %q", got)
	}
	if got := mysqlHintSchema("db_ods", ""); got != "db_ods" {
		t.Fatalf("empty schema got %q", got)
	}
	if got := mysqlHintSchema("db_ods", "  "); got != "db_ods" {
		t.Fatalf("blank schema got %q", got)
	}
}

func TestValidSchemaIdent(t *testing.T) {
	if !ValidSchemaIdent("db_ods_expiry") || !ValidSchemaIdent("db_ods") {
		t.Fatal("plain names should pass")
	}
	if ValidSchemaIdent("db.ods") || ValidSchemaIdent("a b") || ValidSchemaIdent("`db`") || ValidSchemaIdent("") {
		t.Fatal("dotted or quoted names should fail")
	}
}

func TestHintColumnsSupported(t *testing.T) {
	if !HintColumnsSupported("mysql") || !HintColumnsSupported("starrocks") || !HintColumnsSupported("postgres") {
		t.Fatal("mysql family and postgres should support column hints")
	}
	if HintColumnsSupported("redis") || HintColumnsSupported("clickhouse") || HintColumnsSupported("kafka") {
		t.Fatal("other engines must be rejected before dialing")
	}
}
