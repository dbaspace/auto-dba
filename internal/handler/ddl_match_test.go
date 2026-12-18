package handler

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"

	"auto-dba/internal/store"
)

// Never replay a user's SQL. Exercise known DDL against disposable temporary
// tables on a single connection, including a negative control.
func TestSafeDDLIsolatedStructure(t *testing.T) {
	dsn := os.Getenv("AUTO_DBA_TEST_DSN")
	if dsn == "" || os.Getenv("AUTO_DBA_BOARD_FIXTURE") != "1" {
		t.Skip("requires isolated fixture")
	}
	db, err := store.OpenWithoutMigrate("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	err = db.WithConn(context.Background(), func(ctx context.Context, c *sql.Conn) error {
		tx, err := c.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, stmt := range []string{
			"CREATE TEMP TABLE ddl_steps (id integer PRIMARY KEY, old_name varchar(20))",
			"ALTER TABLE pg_temp.ddl_steps RENAME COLUMN old_name TO label",
			"ALTER TABLE pg_temp.ddl_steps ALTER COLUMN label TYPE text",
			"ALTER TABLE pg_temp.ddl_steps ADD COLUMN active boolean NOT NULL DEFAULT true",
			"CREATE TEMP TABLE ddl_final (id integer PRIMARY KEY,label text,active boolean NOT NULL DEFAULT true)",
		} {
			if _, err = tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		compare := func(want bool) error {
			var same bool
			err := tx.QueryRowContext(ctx, `WITH shapes AS (
 SELECT attrelid,jsonb_agg(jsonb_build_array(attname,format_type(atttypid,atttypmod),attnotnull,pg_get_expr(adbin,adrelid)) ORDER BY attnum) AS shape
 FROM pg_attribute LEFT JOIN pg_attrdef ON adrelid=attrelid AND adnum=attnum
 WHERE attrelid IN ('pg_temp.ddl_steps'::regclass,'pg_temp.ddl_final'::regclass) AND attnum>0 AND NOT attisdropped GROUP BY attrelid)
 SELECT count(*)=2 AND count(DISTINCT shape)=1 FROM shapes`).Scan(&same)
			if err != nil {
				return err
			}
			if same != want {
				return errors.New("unexpected column structure comparison")
			}
			return nil
		}
		if err = compare(true); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "ALTER TABLE pg_temp.ddl_final ALTER COLUMN active SET DEFAULT false"); err != nil {
			return err
		}
		return compare(false)
	})
	if err != nil {
		t.Fatal(err)
	}
}
