package dbmig

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"auto-dba/internal/store"
)

func TestDatabaseMissing(t *testing.T) {
	yes := []string{
		`failed to connect to "host=pg.agent.sea.restosuite.ai user=dbx_pg dbname=db_boh_operation": server error (FATAL: database "db_boh_operation" does not exist (SQLSTATE 3D000))`,
		`Error 1049 (42000): Unknown database 'db_boh_operation'`,
	}
	for _, msg := range yes {
		if !databaseMissing(fmt.Errorf("%s", msg)) {
			t.Fatalf("should be a missing database: %s", msg)
		}
	}
	no := []string{
		`ERROR: relation "public.tbl_login_config" does not exist (SQLSTATE 42P01)`,
		`ERROR: column "id" does not exist (SQLSTATE 42703)`,
	}
	for _, msg := range no {
		if databaseMissing(fmt.Errorf("%s", msg)) {
			t.Fatalf("should not be a missing database: %s", msg)
		}
	}
}

func TestTargetDatabaseMissingBlocksPrecheck(t *testing.T) {
	prev := openPrecheckDB
	t.Cleanup(func() { openPrecheckDB = prev })
	openPrecheckDB = func(ctx context.Context, inst *store.Instance, secretKey, dbName string) (*sql.DB, error) {
		return nil, fmt.Errorf(`database "%s" does not exist (SQLSTATE 3D000)`, dbName)
	}
	items, closed := targetDatabaseChecks(context.Background(), &store.Instance{ID: "tgt"}, "", []string{"db_boh_operation", "db_other"})
	if PrecheckPassed(items) {
		t.Fatal("missing databases should fail precheck")
	}
	if len(items) != 1 || items[0].Item != "target_database" || items[0].Level != "required" || items[0].Status != "failed" {
		t.Fatalf("item %+v", items)
	}
	if items[0].Message != "目标库 db_boh_operation、db_other 不存在" {
		t.Fatalf("message %q", items[0].Message)
	}
	if _, ok := closed["db_boh_operation"]; !ok {
		t.Fatal("missing database should be closed for later checks")
	}
	if _, ok := closed["db_other"]; !ok {
		t.Fatal("second missing database should be closed")
	}

	task := &store.MigrationTask{
		TargetDB: "db_boh_operation",
		Objects: []store.MigrationObject{
			{SourceTable: "a", TargetDB: "db_boh_operation"},
			{SourceTable: "b", TargetDB: "db_ok"},
		},
	}
	if _, ok := taskForConflictCheck(task, map[string]struct{}{"db_boh_operation": {}, "db_ok": {}}); ok {
		t.Fatal("conflict check should be skipped when every target database is closed")
	}

	openPrecheckDB = func(ctx context.Context, inst *store.Instance, secretKey, dbName string) (*sql.DB, error) {
		if dbName == "db_boh_operation" {
			return nil, fmt.Errorf(`database "db_boh_operation" does not exist (SQLSTATE 3D000)`)
		}
		return nil, nil
	}
	items, closed = targetDatabaseChecks(context.Background(), &store.Instance{ID: "tgt"}, "", []string{"db_boh_operation", "db_ok"})
	if PrecheckPassed(items) || !strings.Contains(items[0].Message, "db_boh_operation") {
		t.Fatalf("partial missing %+v", items)
	}
	got, ok := taskForConflictCheck(task, closed)
	if !ok || len(got.Objects) != 1 || got.Objects[0].TargetDB != "db_ok" {
		t.Fatalf("only the open database should remain: ok=%v %+v", ok, got)
	}
}
