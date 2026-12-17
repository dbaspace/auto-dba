package dbprobe

import (
	"auto-dba/internal/store"
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestClickHouseNativeLive(t *testing.T) {
	host := os.Getenv("AUTO_DBA_TEST_CLICKHOUSE_NATIVE_HOST")
	if host == "" {
		t.Skip("set AUTO_DBA_TEST_CLICKHOUSE_NATIVE_HOST for read-only integration testing")
	}
	inst := &store.Instance{DBType: "clickhouse", Host: host, Port: 9000}
	if err := PrepareClickHouseProtocol(inst, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	if err := CheckClickHouseConnection(ctx, inst, ""); err != nil {
		t.Fatal(err)
	}
	dbs, err := List(ctx, inst, "")
	if err != nil || len(dbs) == 0 {
		t.Fatal(err)
	}
	tables, err := ListTables(ctx, inst, "", "system")
	if err != nil || len(tables) == 0 {
		t.Fatal(err)
	}
	t.Log("connection, databases, tables OK")
	for _, exec := range []func(context.Context, *store.Instance, string, string, string, int) (*QueryResult, error){ExecQuery, ExecExport} {
		res, err := exec(ctx, inst, "", "system", "SELECT toUInt64('18446744073709551615') AS n, toInt64('-9223372036854775808') AS m, toNullable(toInt64(123)) AS z, NULL AS v", 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Rows) != 1 || res.Rows[0][0] != "18446744073709551615" || res.Rows[0][1] != "-9223372036854775808" || res.Rows[0][2] != "123" || res.Rows[0][3] != nil {
			t.Fatalf("%#v", res.Rows)
		}
	}
	t.Log("query and export OK")
	limited, err := ExecQuery(ctx, inst, "", "system", "SELECT number FROM numbers(3)", 1)
	if err != nil || !limited.Truncated || len(limited.Rows) != 1 {
		t.Fatal(limited, err)
	}
	stop, abort := context.WithCancel(ctx)
	defer abort()
	timer := time.AfterFunc(100*time.Millisecond, abort)
	defer timer.Stop()
	if _, err := ExecQuery(stop, inst, "", "system", "SELECT sleep(0.5)", 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	timed, end := context.WithDeadline(ctx, time.Now().Add(100*time.Millisecond))
	defer end()
	if _, err := ExecQuery(timed, inst, "", "system", "SELECT sleep(0.5)", 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
