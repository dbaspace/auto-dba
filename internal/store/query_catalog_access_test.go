package store

import (
	"database/sql"
	"fmt"
	"os"
	"testing"
)

// 单连接临时表，避免读写测试库中已有的租户和授权。
func newQueryCatalogFixture(t *testing.T) (*DB, func(string)) {
	t.Helper()
	dsn := os.Getenv("AUTO_DBA_TEST_DSN")
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN to run")
	}
	conn, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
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
	return d, exec
}

func TestBrowserQueryCatalogIsolation(t *testing.T) {
	d, exec := newQueryCatalogFixture(t)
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
		if len(rows) != len(want) {
			t.Fatalf("%s/%s unexpected catalog: %+v want %v", tenant, user, rows, want)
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
	// 共享实例授权和未绑定的域名授权均不能把账单库整批带入供应链。
	exec("DELETE FROM tbl_tenant_grants")
	exec("INSERT INTO tbl_tenant_grants VALUES ('instance','pg','bill','sc','',''),('domain','shared','bill','','lixin','')")
	check("sc", "lixin", "sc")
	exec(`UPDATE tbl_databases SET domains='["shared"]' WHERE id='b1'`)
	check("sc", "lixin", "sc", "b1")
	check("sc", "other", "sc")
	exec(`UPDATE tbl_databases SET db_name='db_bill_1', tags='["IDC = beijing","domain=shared"]' WHERE id='b2'`)
	check("sc", "lixin", "sc", "b1")
	exec("UPDATE tbl_access_domains SET env_code='beijing' WHERE id='shared'")
	check("sc", "lixin", "sc", "b2")
	exec(`UPDATE tbl_databases SET domains='["other"]' WHERE id='b2'`)
	check("sc", "lixin", "sc")
	exec("INSERT INTO tbl_tenant_grants VALUES ('database','b2','bill','','lixin',''),('database','b2','bill','sc','','')")
	check("sc", "lixin", "sc", "b2")
	check("sc", "other", "sc", "b2")
	exec("DELETE FROM tbl_tenant_grants WHERE resource_type='database'")
	check("sc", "lixin", "sc")

	// 单租户实例仍按环境展开，另一个环境的同名库需要单独授权。
	exec("INSERT INTO tbl_instances VALUES ('dedicated','bill','dedicated','postgres','sea')")
	exec("UPDATE tbl_databases SET instance_id='dedicated' WHERE tenant_id='bill'")
	exec("INSERT INTO tbl_tenant_grants VALUES ('instance','dedicated','bill','sc','','')")
	check("sc", "lixin", "sc", "b1")
	exec("INSERT INTO tbl_tenant_grants VALUES ('database','b2','bill','','lixin','')")
	check("sc", "lixin", "sc", "b1", "b2")
	check("sc", "other", "sc", "b1")
}

func TestBrowserQueryEnvironment(t *testing.T) {
	row := catalogRow{inst: QueryCatalogInstance{IDC: "sea"}}
	if row.matchesGrant("domain", "sea", "shared") {
		t.Fatal("unbound database inherited a domain grant")
	}
	row.db.Tags = []string{"idc=", " IDC = beijing ", "idc=sea", "domain=app.bj"}
	if row.matchesGrant("instance", "sea", "") || row.matchesGrant("domain", "sea", "app.bj") || row.matchesGrant("domain", "beijing", "other") {
		t.Fatal("inherited grant escaped its environment or domain")
	}
	if !row.matchesGrant("database", "", "") || !row.matchesGrant("domain", "beijing", "APP.BJ.") {
		t.Fatal("direct or matching domain grant lost")
	}
}

// 模拟多环境登记清单。数量仅用于构造样本，验收逐条比对 ID，包括不同实例下的同名库。
func TestBrowserQueryRegisteredInventory(t *testing.T) {
	d, exec := newQueryCatalogFixture(t)
	exec(`INSERT INTO tbl_instances VALUES
		('shared','platform','us-prod-common','postgres','siliconvalley'),
		('other','platform','prod-bj-supply','postgres','beijing'),
		('sr','sc','analytics','starrocks','beijing')`)
	exec(`INSERT INTO tbl_access_domains VALUES ('shared-host','platform','shared','siliconvalley','common.example')`)
	exec(`INSERT INTO tbl_tenant_grants VALUES
		('instance','shared','platform','sc','',''),
		('domain','shared-host','platform','','lixin','')`)
	want := map[string]bool{}
	add := func(inst, owner, prefix string, count int) {
		for n := 0; n < count; n++ {
			name := fmt.Sprintf("%s%d", prefix, n)
			id := inst + "-" + name
			exec(fmt.Sprintf("INSERT INTO tbl_databases(id,tenant_id,instance_id,db_name,visibility) VALUES ('%s','%s','%s','%s','global')", id, owner, inst, name))
			if owner == "sc" {
				want[id] = true
			}
		}
	}
	add("shared", "sc", "db_sc_", 21)
	add("shared", "platform", "db_ai_", 41)
	add("other", "sc", "db_sc_", 95)
	add("sr", "sc", "analytics_", 6)
	check := func() {
		t.Helper()
		rows, _, err := d.ListQueryCatalog("sc", "lixin", "", "")
		if err != nil || len(rows) != len(want) {
			t.Fatalf("got %d, want %d: %v", len(rows), len(want), err)
		}
		seen := map[string]bool{}
		for _, r := range rows {
			if !want[r.ID] || seen[r.ID] {
				t.Fatalf("unexpected or duplicate database %s", r.ID)
			}
			seen[r.ID] = true
		}
		foreign := &Database{ID: "shared-db_ai_0", TenantID: "platform"}
		if ok, err := d.BrowserQueryAllowed(foreign, "sc", "lixin", "", ""); err != nil || ok != want[foreign.ID] {
			t.Fatalf("execution allowed=%v err=%v", ok, err)
		}
	}
	check()
	exec("INSERT INTO tbl_tenant_grants VALUES ('database','shared-db_ai_0','platform','sc','','')")
	want["shared-db_ai_0"] = true
	check()
	exec("DELETE FROM tbl_tenant_grants WHERE resource_type='database'")
	delete(want, "shared-db_ai_0")
	check()
}
