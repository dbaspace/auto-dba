package store

import (
	"database/sql"
	"os"
	"testing"
)

// 单连接临时表，避免读写测试库中已有的租户和授权。
func TestBrowserQueryCatalogIsolation(t *testing.T) {
	dsn := os.Getenv("AUTO_DBA_TEST_DSN")
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN to run")
	}
	conn, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	d := &DB{db: conn, driver: "postgres"}
	exec := func(q string) {
		t.Helper()
		if _, err := conn.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TEMP TABLE tbl_instances(id text,tenant_id text,name text,db_type text,idc text)")
	exec("CREATE TEMP TABLE tbl_access_domains(id text,tenant_id text,instance_id text,env_code text,domain text)")
	exec("CREATE TEMP TABLE tbl_databases(id text,tenant_id text,instance_id text,db_name text,visibility text,access_users text,role_ids text,tags text,domains text)")
	exec("CREATE TEMP TABLE tbl_tenant_grants(resource_type text,resource_id text,from_tenant_id text,to_tenant_id text,to_user_id text,expires_at text)")
	exec("INSERT INTO tbl_instances VALUES ('pg','bill','pg','postgres','sea')")
	exec("INSERT INTO tbl_access_domains VALUES ('owned','sc','pg','','sc'),('shared','bill','pg','','shared'),('member-domain','member','pg','','member')")
	exec("INSERT INTO tbl_databases(id,tenant_id,instance_id,db_name,visibility) VALUES ('sc','sc','pg','db_sc_platform','global'),('member','member','pg','db_member','global'),('marketing','member','pg','db_marketing','global'),('b1','bill','pg','db_bill_1','private'),('b2','bill','pg','db_bill_2','global')")
	check := func(tenant, user string, expected ...string) {
		t.Helper()
		rows, _, err := d.ListQueryCatalog(tenant, user, "", "")
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]bool{}
		for _, id := range expected {
			want[id] = true
		}
		got := map[string]bool{}
		for _, r := range rows {
			got[r.ID] = true
		}
		for id, owner := range map[string]string{"sc": "sc", "member": "member", "marketing": "member", "b1": "bill", "b2": "bill"} {
			allowed, err := d.BrowserQueryAllowed(&Database{ID: id, TenantID: owner}, tenant, user, "", "")
			if err != nil || got[id] != want[id] || allowed != want[id] {
				t.Fatalf("%s/%s db=%s catalog=%v execution=%v want=%v err=%v", tenant, user, id, got, allowed, want, err)
			}
		}
	}
	check("member", "m", "member", "marketing")
	check("sc", "lixin", "sc")
	pat, _, err := d.ListQueryCatalogForTenants([]string{"sc"}, "lixin", "", "")
	if err != nil || len(pat) != 5 {
		t.Fatalf("PAT domain scope changed: %v %v", pat, err)
	}
	exec("INSERT INTO tbl_tenant_grants VALUES ('database','b1','bill','','lixin',''),('instance','pg','bill','sc','','2000-01-01T00:00:00Z'),('domain','owned','bill','sc','','')")
	check("sc", "lixin", "sc", "b1")
	check("sc", "other", "sc")
	exec("DELETE FROM tbl_tenant_grants")
	check("sc", "lixin", "sc")
	exec("INSERT INTO tbl_tenant_grants VALUES ('database','sc','sc','member','','')")
	check("member", "m", "member", "marketing", "sc")
	for _, grant := range []string{"'instance','pg'", "'domain','shared'"} {
		exec("DELETE FROM tbl_tenant_grants")
		exec("INSERT INTO tbl_tenant_grants VALUES (" + grant + ",'bill','sc','','')")
		check("sc", "lixin", "sc", "b1", "b2")
	}

	exec(`UPDATE tbl_databases SET db_name='db_bill_1', tags='["IDC = beijing"]' WHERE id='b2'`)
	check("sc", "lixin", "sc", "b1")
	exec("UPDATE tbl_access_domains SET env_code='beijing' WHERE id='shared'")
	check("sc", "lixin", "sc", "b2")
	exec(`UPDATE tbl_databases SET domains='["other"]' WHERE id='b2'`)
	check("sc", "lixin", "sc")
	exec("INSERT INTO tbl_tenant_grants VALUES ('instance','pg','bill','sc','','')")
	check("sc", "lixin", "sc", "b1")
	exec("INSERT INTO tbl_tenant_grants VALUES ('database','b2','bill','','lixin','')")
	check("sc", "lixin", "sc", "b1", "b2")
	check("sc", "other", "sc", "b1")
}

func TestBrowserQueryEnvironment(t *testing.T) {
	row := catalogRow{inst: QueryCatalogInstance{IDC: "sea"}}
	row.db.Tags = []string{"idc=", " IDC = beijing ", "idc=sea", "domain=app.bj"}
	if row.matchesGrant("instance", "sea", "") || row.matchesGrant("domain", "sea", "app.bj") || row.matchesGrant("domain", "beijing", "other") {
		t.Fatal("inherited grant escaped its environment or domain")
	}
	if !row.matchesGrant("database", "", "") || !row.matchesGrant("domain", "beijing", "APP.BJ.") {
		t.Fatal("direct or matching domain grant lost")
	}
}
