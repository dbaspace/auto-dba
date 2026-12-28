package store

import (
	"database/sql"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestBizServiceGrantPredicate(t *testing.T) {
	for _, tc := range []struct {
		status string
		ids    []string
		want   string
		args   []any
	}{
		{"", nil, "", nil},
		{"granted", nil, " AND EXISTS", []any{ResourceTypeBizService, "now"}},
		{"ungranted", nil, " AND NOT EXISTS", []any{ResourceTypeBizService, "now"}},
		{"", []string{"a"}, " AND EXISTS", []any{ResourceTypeBizService, "now", "a"}},
		{"ungranted", []string{" a ", "b", "a"}, " AND NOT EXISTS", []any{ResourceTypeBizService, "now", "a", "b"}},
	} {
		q, args := (BizGrantFilter{Status: tc.status, TenantIDs: tc.ids, AsOf: "now"}).predicate()
		if !strings.HasPrefix(q, tc.want) || !reflect.DeepEqual(args, tc.args) || strings.Count(q, "?") != len(args) || (tc.want == "" && q != "") {
			t.Errorf("filter %q %v: %s %v", tc.status, tc.ids, q, args)
		}
	}
}

func TestBizServiceGrantList(t *testing.T) {
	dsn := os.Getenv("AUTO_DBA_TEST_DSN")
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN for temporary PostgreSQL tables")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	d := &DB{db: db, driver: "postgres"}
	for _, stmt := range []string{
		`CREATE TEMP TABLE tbl_tenants (id text, name text, code text,status text default '',plan text,description text,created_at text default '',updated_at text default '',approver_template_id text,approver_template_by_type text,ddl_require_service int,ddl_require_test_ticket int default 1)`,
		`CREATE TEMP TABLE tbl_biz_services (id text, tenant_id text,name text,status text,owner text default '',code text default '',description text default '',created_at text default '',updated_at text default '')`,
		`CREATE TEMP TABLE tbl_biz_service_runtimes (id text, service_id text, tenant_id text, env_id text, cluster_id text, namespace text, workload_kind text, workload_name text, missing int, last_synced_at text, created_at text, updated_at text)`,
		`CREATE TEMP TABLE tbl_tenant_grants (resource_id text,resource_type text,to_tenant_id text,to_user_id text,expires_at text)`,
		`INSERT INTO tbl_tenants(id,name,code) VALUES ('a','同名','A'),('b','同名','B'),('c','其他','C')`,
		`INSERT INTO tbl_biz_services(id,tenant_id,name,status) VALUES ('1','owner','alpha','active'),('2','owner','beta','retired'),('3','owner','gamma','active'),('4','other','delta','active')`,
		`INSERT INTO tbl_tenant_grants VALUES
 ('1','biz_service','a',NULL,NULL),('1','biz_service','a','',''),('1','biz_service','b','','2030-01-01T00:00:00Z'),
 ('2','biz_service','b','',''),('3','biz_service','b','','2026-01-01T00:00:00Z'),
 ('3','biz_service','a','user',''),('3','database','a','',''),('4','biz_service','c','','')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	const asOf = "2026-01-01T00:00:00Z"
	for _, tc := range []struct {
		status string
		ids    []string
		want   string
	}{
		{"", nil, "123"}, {"granted", nil, "12"}, {"ungranted", nil, "3"},
		{"granted", []string{"a"}, "1"}, {"ungranted", []string{"a"}, "23"},
		{"granted", []string{"a", "b"}, "12"}, {"ungranted", []string{"a", "b"}, "3"},
	} {
		for i, id := range tc.want {
			rows, total, err := d.ListBizServices("owner", "", "", BizGrantFilter{Status: tc.status, TenantIDs: tc.ids, AsOf: asOf}, i+1, 1)
			if err != nil || total != len(tc.want) || len(rows) != 1 || rows[0].ID != string(id) {
				t.Fatalf("%+v page %d: rows=%v total=%d err=%v", tc, i+1, rows, total, err)
			}
		}
	}
	opts, err := d.BizServiceGrantOptions("owner", asOf)
	if err != nil || len(opts) != 2 || opts[0].ID != "a" || opts[1].ID != "b" {
		t.Fatalf("options %v %v", opts, err)
	}
	rows := []BizService{{ID: "1"}, {ID: "3"}}
	if err := d.DecorateBizServices(rows, asOf); err != nil || len(rows[0].GrantTargets) != 2 || len(rows[0].GrantedTenants) != 2 || len(rows[1].GrantTargets) != 0 {
		t.Fatalf("tags %v %v", rows, err)
	}
}
