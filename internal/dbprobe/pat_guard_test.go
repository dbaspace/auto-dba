package dbprobe

import (
	"strings"
	"testing"
)

func TestPATQueryBlocked(t *testing.T) {
	allowed := []string{
		"SELECT id FROM t LIMIT 10",
		"SELECT 'pg_read_file' AS x LIMIT 1",
		"SHOW TABLES",
		"SHOW FULL COLUMNS FROM t",
		"SHOW CREATE TABLE t",
		"DESC t",
	}
	for _, sql := range allowed {
		if _, msg, blocked := PATQueryBlocked([]string{sql}); blocked {
			t.Fatalf("%s blocked: %s", sql, msg)
		}
	}
	denied := map[string]string{
		"SHOW GRANTS":                                patShowDeniedHint,
		"SHOW CREATE USER app":                       patShowDeniedHint,
		"SELECT * FROM pg_authid LIMIT 1":            patSecretReadHint,
		"SELECT * FROM pg_shadow LIMIT 1":            patSecretReadHint,
		"SELECT * FROM mysql.user LIMIT 1":           patSecretReadHint,
		"SELECT pg_read_file('a') LIMIT 1":           patSecretReadHint,
		"SELECT load_file('/etc/passwd') LIMIT 1":    patSecretReadHint,
		"SELECT dblink_exec('c','select 1') LIMIT 1": patSecretReadHint,
		`SELECT * FROM "tbl_users" LIMIT 1`:          patMetaTableHint,
		"SELECT password FROM tbl_instances LIMIT 1": patMetaTableHint,
		"SELECT * FROM tbl_nacos_admin LIMIT 1":      patMetaTableHint,
		"SELECT * FROM tbl_db_accounts LIMIT 1":      patMetaTableHint,
	}
	for sql, want := range denied {
		_, msg, blocked := PATQueryBlocked([]string{sql})
		if !blocked || msg != want {
			t.Fatalf("%s got blocked=%v msg=%q want %q", sql, blocked, msg, want)
		}
	}
	_, msg, blocked := PATQueryBlocked([]string{"SHOW TABLES", "SHOW GRANTS"})
	if !blocked || msg == "" {
		t.Fatal("second statement")
	}
}

func TestPATStarRocksShow(t *testing.T) {
	allowed := []string{
		"SHOW TABLET FROM db_ods.ods_tbl_coupon_code WHERE indexname = 'ods_tbl_coupon_code' ORDER BY TabletId",
		"SHOW PARTITIONS FROM ods_tbl_coupon_code",
		"SHOW BACKENDS",
		"SHOW PROC '/frontends'",
		"SHOW ROUTINE LOAD",
		"SHOW DATA FROM t",
		"SHOW TEMPORARY PARTITIONS FROM t",
		"SHOW COMPUTE NODES",
		"SHOW CREATE MATERIALIZED VIEW mv",
		"SHOW RUNNING QUERIES",
		"SHOW SESSION VARIABLES",
		"SHOW GLOBAL VARIABLES",
		"SHOW STATS META",
		"SHOW HISTOGRAM META",
		"SHOW ANALYZE JOB",
		"ADMIN SHOW CONFIG",
		"ADMIN SHOW REPLICA STATUS FROM t",
	}
	for _, sql := range allowed {
		if _, msg, blocked := PATQueryBlocked([]string{sql}); blocked {
			t.Fatalf("%s blocked before engine check: %s", sql, msg)
		}
		if _, msg, blocked := PATStarRocksShowOnly([]string{sql}, "starrocks"); blocked {
			t.Fatalf("starrocks %s blocked: %s", sql, msg)
		}
		if _, msg, blocked := PATStarRocksShowOnly([]string{sql}, "mysql"); !blocked || msg != patShowStarRocksHint {
			t.Fatalf("mysql %s got blocked=%v msg=%q", sql, blocked, msg)
		}
	}
	if _, _, blocked := PATStarRocksShowOnly([]string{"SHOW TABLES"}, "mysql"); blocked {
		t.Fatal("SHOW TABLES is not starrocks-only")
	}
	denied := []string{
		"SHOW REPOSITORIES",
		"SHOW CREATE STORAGE VOLUME v",
		"SHOW STORAGE VOLUMES",
		"SHOW USERS",
		"SHOW ROLES",
		"SHOW PROPERTY",
		"SHOW AUTHENTICATION",
		"SHOW WHITELIST",
		"SHOW SQLBLACKLIST",
	}
	for _, sql := range denied {
		if _, msg, blocked := PATQueryBlocked([]string{sql}); !blocked || msg != patShowDeniedHint {
			t.Fatalf("%s got blocked=%v msg=%q", sql, blocked, msg)
		}
	}
	for _, sql := range []string{
		"SHOW TABLET FROM t INTO OUTFILE '/tmp/a'",
		"ADMIN SHOW CONFIG INTO OUTFILE '/tmp/a'",
		"COPY t TO STDOUT",
		"COPY (SELECT id FROM t) TO PROGRAM 'cat'",
		"SELECT lo_export(1, '/tmp/a')",
	} {
		_, msg, blocked := PATQueryBlocked([]string{sql})
		if !blocked || (msg != patExportHint && msg != patSecretReadHint) {
			t.Fatalf("%s got blocked=%v msg=%q", sql, blocked, msg)
		}
	}
	if err := IsReadOnlySQL("ADMIN SET FRONTEND CONFIG ('x' = 'y')"); err == nil {
		t.Fatal("ADMIN SET must stay rejected")
	}
	if err := IsReadOnlySQL("ADMIN SHOW CONFIG"); err != nil {
		t.Fatal(err)
	}
}

func TestPATShowDatabasesDenied(t *testing.T) {
	for _, sql := range []string{"SHOW DATABASES", "SHOW SCHEMAS", "SHOW FULL DATABASES"} {
		if _, msg, blocked := PATQueryBlocked([]string{sql}); !blocked || msg != patShowDeniedHint {
			t.Fatalf("%s got blocked=%v msg=%q", sql, blocked, msg)
		}
	}
}

func TestPATForeignDatabase(t *testing.T) {
	current := "app"
	blocked := []string{
		"SELECT * FROM other.secret LIMIT 10",
		"SELECT * FROM app.t JOIN other.u ON t.id = u.id LIMIT 10",
		"SHOW TABLES FROM other",
		"SHOW COLUMNS FROM t FROM other",
		"SHOW CREATE TABLE other.t",
		"SELECT * FROM `other`.`secret` LIMIT 1",
	}
	for _, sql := range blocked {
		if _, msg, hit := PATForeignDatabase([]string{sql}, "mysql", current); !hit || !strings.Contains(msg, "other") {
			t.Fatalf("%s got blocked=%v msg=%q", sql, hit, msg)
		}
		if _, _, hit := PATForeignDatabase([]string{sql}, "clickhouse", current); !hit {
			t.Fatalf("clickhouse should block %s", sql)
		}
		if _, _, hit := PATForeignDatabase([]string{sql}, "postgres", current); hit {
			t.Fatalf("postgres should keep schema access: %s", sql)
		}
	}
	allowed := []string{
		"SELECT * FROM app.t LIMIT 10",
		"SELECT t.id FROM app.t t LIMIT 10",
		"SELECT * FROM information_schema.tables LIMIT 10",
		"SHOW TABLES",
		"SHOW TABLES FROM app",
		"SHOW COLUMNS FROM t",
	}
	for _, sql := range allowed {
		if _, msg, hit := PATForeignDatabase([]string{sql}, "mysql", current); hit {
			t.Fatalf("%s blocked: %s", sql, msg)
		}
		if _, msg, hit := PATForeignDatabase([]string{sql}, "starrocks", current); hit {
			t.Fatalf("starrocks %s blocked: %s", sql, msg)
		}
	}
}

func TestBrowserDatabasesAllowed(t *testing.T) {
	allowed := func(name string) bool { return name == "db_sc" || name == "db_shared" }
	for _, tc := range []struct {
		engine, sql string
		want        bool
	}{
		{"mysql", "SELECT * FROM db_sc.a JOIN db_shared.b ON a.id=b.id", true},
		{"mysql", "SELECT * FROM db_sc.a JOIN db_bill.b ON a.id=b.id", false},
		{"mysql", "SELECT * FROM db_sc.a, db_bill.b", false},
		{"clickhouse", "SELECT * FROM db_bill.orders", false},
		{"mysql", "SHOW TABLES FROM db_bill", false},
		{"postgres", "SELECT * FROM public.orders", true},
	} {
		if BrowserDatabasesAllowed([]string{tc.sql}, tc.engine, allowed) != tc.want {
			t.Errorf("%s %s", tc.engine, tc.sql)
		}
	}
}
