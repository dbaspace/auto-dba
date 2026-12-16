package dbmig

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPGNotNullGeneratedColumn(t *testing.T) {
	def := buildMigColumnDef(migCol{Name: "g", DataType: "integer", Generated: "s", Default: "x + 1", NotNull: true}, "public", "public")
	if !strings.Contains(def, "STORED NOT NULL") {
		t.Fatal(def)
	}
}

func TestPGNotNullCatalog(t *testing.T) {
	dsn := os.Getenv("AUTO_DBA_TEST_DSN")
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN to run")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	exec := func(stmt string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	exec(`CREATE TEMP TABLE flyway_schema_history (
 installed_rank integer PRIMARY KEY, version varchar(50), description varchar(200) NOT NULL,
 type varchar(20) NOT NULL, script varchar(1000) NOT NULL, checksum integer,
 installed_by varchar(100) NOT NULL, installed_on timestamp NOT NULL DEFAULT now(),
 execution_time integer NOT NULL, success boolean NOT NULL)`)
	var schema string
	var version, raw int
	if err := db.QueryRowContext(ctx, `SELECT pg_my_temp_schema()::regnamespace::text,
 current_setting('server_version_num')::int, count(*) FROM pg_constraint
 WHERE conrelid='pg_temp.flyway_schema_history'::regclass`).Scan(&schema, &version, &raw); err != nil {
		t.Fatal(err)
	}
	t.Logf("server=%d raw constraints=%d", version, raw)
	if version >= 180000 && raw != 9 {
		t.Fatalf("expected 9 constraints, got %d", raw)
	}
	read := func(table string) *pgTableSchemaInfo {
		t.Helper()
		info, err := fetchPGTableSchemaInfo(ctx, db, schema, table)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	const table = "flyway_schema_history"
	src := read(table)
	if len(src.Constraints) != 1 || src.Constraints[0].Type != "p" {
		t.Fatalf("constraints=%+v", src.Constraints)
	}
	info, err := fetchPGMigTable(ctx, db, schema, table, schema)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := buildPGMigrationPlan(schema, table, schema, "copy_history", info, nil)
	if err != nil {
		t.Fatal(err)
	}
	exec("ALTER TABLE pg_temp.flyway_schema_history RENAME CONSTRAINT flyway_schema_history_pkey TO original_pk")
	create := plan.Body[1]
	if strings.Count(create, "NOT NULL") != 8 {
		t.Fatal(create)
	}
	exec(create)
	dst := read("copy_history")
	if err := comparePGTableSchemaInfo(src, dst, table); err != nil {
		t.Fatal(err)
	}
	if diff := diffPGTableSchema(src, dst); len(diff) != 0 {
		t.Fatalf("diff=%+v", diff)
	}
	exec("ALTER TABLE pg_temp.copy_history ALTER COLUMN success DROP NOT NULL")
	dst = read("copy_history")
	if err := comparePGTableSchemaInfo(src, dst, table); err == nil || !strings.Contains(err.Error(), "success NOT NULL") {
		t.Fatalf("expected nullability mismatch, got %v", err)
	}
	if version >= 180000 {
		exec("ALTER TABLE pg_temp.copy_history ADD CONSTRAINT pending_nn NOT NULL success NOT VALID")
		dst = read("copy_history")
		if len(dst.Constraints) != 2 || dst.Constraints[1].Type != "n" {
			t.Fatalf("missing NOT VALID: %+v", dst.Constraints)
		}
		exec("ALTER TABLE pg_temp.copy_history DROP CONSTRAINT pending_nn")
		exec("ALTER TABLE pg_temp.copy_history ADD CONSTRAINT local_nn NOT NULL success NO INHERIT")
		dst = read("copy_history")
		if len(dst.Constraints) != 2 || dst.Constraints[1].Name != "local_nn" {
			t.Fatalf("missing NO INHERIT: %+v", dst.Constraints)
		}
		info.Constraints = dst.Constraints
		if _, err := buildPGMigrationPlan(schema, table, schema, "special", info, nil); err == nil || !strings.Contains(err.Error(), "local_nn") {
			t.Fatalf("expected manual creation warning, got %v", err)
		}
	}
}
