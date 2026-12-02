package handler

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"auto-dba/internal/store"
)

func TestCanActOnTarget_GrantedDatabaseAcrossTenant(t *testing.T) {
	dsn := testingDSN(t)
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN or config dsn")
	}
	db, err := store.Open("postgres", dsn)
	if err != nil {
		if strings.Contains(err.Error(), "must be owner") {
			t.Skip(err.Error())
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	suf := strings.ReplaceAll(time.Now().Format("150405.000"), ".", "") + uuid.NewString()[:6]
	now := time.Now().UTC().Format(time.RFC3339)
	fromID := "tenant-cat-from-" + suf
	viewerTenID := "tenant-cat-view-" + suf
	for _, row := range []struct{ id, code, name string }{
		{fromID, "cf" + suf[:10], "from-" + suf},
		{viewerTenID, "cv" + suf[:10], "view-" + suf},
	} {
		if _, err := db.Exec(`INSERT INTO tbl_tenants(id, code, name, status, created_at, updated_at) VALUES(?,?,?,?,?,?)
			ON CONFLICT (id) DO NOTHING`, row.id, row.code, row.name, store.TenantStatusActive, now, now); err != nil {
			t.Fatal(err)
		}
	}

	role := mustTestRole(t, db)
	u := &store.User{Username: "cat-" + suf, DisplayName: "cat", Role: "developer", RoleID: role.ID}
	if err := db.CreateUser(u, "x"); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertTenantMember(&store.TenantMember{
		TenantID: viewerTenID, UserID: u.ID, RoleIDs: []string{role.ID}, Status: store.MemberStatusActive,
	}); err != nil {
		t.Fatal(err)
	}

	inst := &store.Instance{
		TenantID: fromID, Name: "cat-i-" + suf, DomainName: "cat-" + suf + ".local",
		Port: 5432, DBType: "postgres", Host: "127.0.0.1", IDC: "default",
	}
	if err := db.CreateInstance(inst); err != nil {
		t.Fatal(err)
	}
	rec := &store.Database{TenantID: fromID, InstanceID: inst.ID, DBName: "db_cat_" + suf[:8], Visibility: "private"}
	if err := db.CreateDatabase(rec); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM tbl_tenant_grants WHERE resource_id=? OR to_user_id=?`, rec.ID, u.ID)
		_, _ = db.Exec(`DELETE FROM tbl_databases WHERE id=?`, rec.ID)
		_, _ = db.Exec(`DELETE FROM tbl_instances WHERE id=?`, inst.ID)
		_, _ = db.Exec(`DELETE FROM tbl_tenant_members WHERE user_id=?`, u.ID)
		_, _ = db.Exec(`DELETE FROM tbl_user_roles WHERE user_id=?`, u.ID)
		_, _ = db.Exec(`DELETE FROM tbl_users WHERE id=?`, u.ID)
		_, _ = db.Exec(`DELETE FROM tbl_tenants WHERE id IN (?,?)`, fromID, viewerTenID)
	})

	h := &TicketHandler{Store: db}

	// 无授权：他租实例+库应拒绝
	ok, deny, msg, err := h.canActOnTarget(viewerTenID, inst.ID, rec.DBName, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ok || deny != targetActDenyInstanceMissing {
		t.Fatalf("without grant want instance deny: ok=%v deny=%v msg=%s", ok, deny, msg)
	}

	if err := db.CreateTenantGrant(&store.TenantGrant{
		FromTenantID: fromID, ToUserID: u.ID, ResourceType: "database", ResourceID: rec.ID,
		Permission: "read", CreatedBy: "test",
	}); err != nil {
		t.Fatal(err)
	}

	ok, deny, msg, err = h.canActOnTarget(viewerTenID, inst.ID, rec.DBName, u.ID)
	if err != nil || !ok {
		t.Fatalf("with user grant should pass: ok=%v deny=%v msg=%s err=%v", ok, deny, msg, err)
	}

	// 建库类：仅校验实例可达（dbName 空）
	ok, deny, msg, err = h.canActOnTarget(viewerTenID, inst.ID, "", u.ID)
	if err != nil || !ok {
		t.Fatalf("instance-only with db grant should pass: ok=%v deny=%v msg=%s err=%v", ok, deny, msg, err)
	}

	// 错误用户仍拒绝
	ok, deny, msg, err = h.canActOnTarget(viewerTenID, inst.ID, rec.DBName, "other-"+u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatalf("other user should deny, msg=%s deny=%v", msg, deny)
	}
}

func TestCanActOnTarget_DomainGrantExpandsDatabases(t *testing.T) {
	dsn := testingDSN(t)
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN or config dsn")
	}
	db, err := store.Open("postgres", dsn)
	if err != nil {
		if strings.Contains(err.Error(), "must be owner") {
			t.Skip(err.Error())
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	suf := strings.ReplaceAll(time.Now().Format("150405.000"), ".", "") + uuid.NewString()[:6]
	now := time.Now().UTC().Format(time.RFC3339)
	fromID := "tenant-cad-from-" + suf
	viewerTenID := "tenant-cad-view-" + suf
	for _, row := range []struct{ id, code, name string }{
		{fromID, "df" + suf[:10], "from-" + suf},
		{viewerTenID, "dv" + suf[:10], "view-" + suf},
	} {
		if _, err := db.Exec(`INSERT INTO tbl_tenants(id, code, name, status, created_at, updated_at) VALUES(?,?,?,?,?,?)
			ON CONFLICT (id) DO NOTHING`, row.id, row.code, row.name, store.TenantStatusActive, now, now); err != nil {
			t.Fatal(err)
		}
	}

	role := mustTestRole(t, db)
	u := &store.User{Username: "cad-" + suf, DisplayName: "cad", Role: "developer", RoleID: role.ID}
	if err := db.CreateUser(u, "x"); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertTenantMember(&store.TenantMember{
		TenantID: viewerTenID, UserID: u.ID, RoleIDs: []string{role.ID}, Status: store.MemberStatusActive,
	}); err != nil {
		t.Fatal(err)
	}

	inst := &store.Instance{
		TenantID: fromID, Name: "cad-i-" + suf, DomainName: "cad-" + suf + ".local",
		Port: 5432, DBType: "postgres", Host: "127.0.0.1", IDC: "default",
	}
	if err := db.CreateInstance(inst); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SyncAccessDomainsFromInstance(inst); err != nil {
		t.Fatal(err)
	}
	ad, err := db.GetAccessDomainByDomainType(inst.DomainName, "postgres")
	if err != nil || ad == nil {
		t.Fatalf("access domain: %v %#v", err, ad)
	}
	if err := db.AssignAccessDomainTenant(ad.ID, fromID); err != nil {
		t.Fatal(err)
	}
	rec := &store.Database{TenantID: fromID, InstanceID: inst.ID, DBName: "db_cad_" + suf[:8], Visibility: "private"}
	if err := db.CreateDatabase(rec); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM tbl_tenant_grants WHERE resource_id IN (?,?) OR to_user_id=?`, ad.ID, rec.ID, u.ID)
		_, _ = db.Exec(`DELETE FROM tbl_access_domains WHERE id=?`, ad.ID)
		_, _ = db.Exec(`DELETE FROM tbl_databases WHERE id=?`, rec.ID)
		_, _ = db.Exec(`DELETE FROM tbl_instances WHERE id=?`, inst.ID)
		_, _ = db.Exec(`DELETE FROM tbl_tenant_members WHERE user_id=?`, u.ID)
		_, _ = db.Exec(`DELETE FROM tbl_user_roles WHERE user_id=?`, u.ID)
		_, _ = db.Exec(`DELETE FROM tbl_users WHERE id=?`, u.ID)
		_, _ = db.Exec(`DELETE FROM tbl_tenants WHERE id IN (?,?)`, fromID, viewerTenID)
	})

	h := &TicketHandler{Store: db}
	ok, _, msg, err := h.canActOnTarget(viewerTenID, inst.ID, rec.DBName, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatalf("without domain grant should deny, msg=%s", msg)
	}

	if err := db.CreateTenantGrant(&store.TenantGrant{
		FromTenantID: fromID, ToUserID: u.ID, ResourceType: "domain", ResourceID: ad.ID,
		Permission: "read", CreatedBy: "test",
	}); err != nil {
		t.Fatal(err)
	}

	ok, deny, msg, err := h.canActOnTarget(viewerTenID, inst.ID, rec.DBName, u.ID)
	if err != nil || !ok {
		t.Fatalf("domain grant should expand db: ok=%v deny=%v msg=%s err=%v", ok, deny, msg, err)
	}
}

func TestCanActOnTarget_InstanceGrantExpandsDatabases(t *testing.T) {
	dsn := testingDSN(t)
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN or config dsn")
	}
	db, err := store.Open("postgres", dsn)
	if err != nil {
		if strings.Contains(err.Error(), "must be owner") {
			t.Skip(err.Error())
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	suf := strings.ReplaceAll(time.Now().Format("150405.000"), ".", "") + uuid.NewString()[:6]
	now := time.Now().UTC().Format(time.RFC3339)
	fromID := "tenant-cai-from-" + suf
	viewerTenID := "tenant-cai-view-" + suf
	for _, row := range []struct{ id, code, name string }{
		{fromID, "if" + suf[:10], "from-" + suf},
		{viewerTenID, "iv" + suf[:10], "view-" + suf},
	} {
		if _, err := db.Exec(`INSERT INTO tbl_tenants(id, code, name, status, created_at, updated_at) VALUES(?,?,?,?,?,?)
			ON CONFLICT (id) DO NOTHING`, row.id, row.code, row.name, store.TenantStatusActive, now, now); err != nil {
			t.Fatal(err)
		}
	}

	role := mustTestRole(t, db)
	u := &store.User{Username: "cai-" + suf, DisplayName: "cai", Role: "developer", RoleID: role.ID}
	if err := db.CreateUser(u, "x"); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertTenantMember(&store.TenantMember{
		TenantID: viewerTenID, UserID: u.ID, RoleIDs: []string{role.ID}, Status: store.MemberStatusActive,
	}); err != nil {
		t.Fatal(err)
	}

	inst := &store.Instance{
		TenantID: fromID, Name: "cai-i-" + suf, DomainName: "cai-" + suf + ".local",
		Port: 5432, DBType: "postgres", Host: "127.0.0.1", IDC: "default",
	}
	if err := db.CreateInstance(inst); err != nil {
		t.Fatal(err)
	}
	rec := &store.Database{TenantID: fromID, InstanceID: inst.ID, DBName: "db_cai_" + suf[:8], Visibility: "private"}
	if err := db.CreateDatabase(rec); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM tbl_tenant_grants WHERE resource_id IN (?,?) OR to_user_id=?`, inst.ID, rec.ID, u.ID)
		_, _ = db.Exec(`DELETE FROM tbl_databases WHERE id=?`, rec.ID)
		_, _ = db.Exec(`DELETE FROM tbl_instances WHERE id=?`, inst.ID)
		_, _ = db.Exec(`DELETE FROM tbl_tenant_members WHERE user_id=?`, u.ID)
		_, _ = db.Exec(`DELETE FROM tbl_user_roles WHERE user_id=?`, u.ID)
		_, _ = db.Exec(`DELETE FROM tbl_users WHERE id=?`, u.ID)
		_, _ = db.Exec(`DELETE FROM tbl_tenants WHERE id IN (?,?)`, fromID, viewerTenID)
	})

	h := &TicketHandler{Store: db}
	if err := db.CreateTenantGrant(&store.TenantGrant{
		FromTenantID: fromID, ToUserID: u.ID, ResourceType: "instance", ResourceID: inst.ID,
		Permission: "read", CreatedBy: "test",
	}); err != nil {
		t.Fatal(err)
	}

	ok, deny, msg, err := h.canActOnTarget(viewerTenID, inst.ID, rec.DBName, u.ID)
	if err != nil || !ok {
		t.Fatalf("instance grant should expand db: ok=%v deny=%v msg=%s err=%v", ok, deny, msg, err)
	}
}

func TestCanActOnTarget_OwnedDomainAllowsForeignDatabase(t *testing.T) {
	dsn := testingDSN(t)
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN or config dsn")
	}
	db, err := store.Open("postgres", dsn)
	if err != nil {
		if strings.Contains(err.Error(), "must be owner") {
			t.Skip(err.Error())
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	suf := strings.ReplaceAll(time.Now().Format("150405.000"), ".", "") + uuid.NewString()[:6]
	now := time.Now().UTC().Format(time.RFC3339)
	fromID := "tenant-caf-from-" + suf
	viewerTenID := "tenant-caf-view-" + suf
	for _, row := range []struct{ id, code, name string }{
		{fromID, "ff" + suf[:10], "订单账单" + suf[:4]},
		{viewerTenID, "fv" + suf[:10], "默认租户" + suf[:4]},
	} {
		if _, err := db.Exec(`INSERT INTO tbl_tenants(id, code, name, status, created_at, updated_at) VALUES(?,?,?,?,?,?)
			ON CONFLICT (id) DO NOTHING`, row.id, row.code, row.name, store.TenantStatusActive, now, now); err != nil {
			t.Fatal(err)
		}
	}
	inst := &store.Instance{
		TenantID: fromID, Name: "beijing-bill-" + suf[:4], DomainName: "pg.bill-" + suf + ".local",
		Port: 5432, DBType: "postgres", Host: "127.0.0.1", IDC: "default",
	}
	if err := db.CreateInstance(inst); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SyncAccessDomainsFromInstance(inst); err != nil {
		t.Fatal(err)
	}
	ad, err := db.GetAccessDomainByDomainType(inst.DomainName, "postgres")
	if err != nil || ad == nil {
		t.Fatalf("access domain: %v %#v", err, ad)
	}
	if err := db.AssignAccessDomainTenant(ad.ID, viewerTenID); err != nil {
		t.Fatal(err)
	}
	rec := &store.Database{TenantID: fromID, InstanceID: inst.ID, DBName: "db_order_master_" + suf[:4], Visibility: "global"}
	if err := db.CreateDatabase(rec); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM tbl_access_domains WHERE id=?`, ad.ID)
		_, _ = db.Exec(`DELETE FROM tbl_databases WHERE id=?`, rec.ID)
		_, _ = db.Exec(`DELETE FROM tbl_instances WHERE id=?`, inst.ID)
		_, _ = db.Exec(`DELETE FROM tbl_tenants WHERE id IN (?,?)`, fromID, viewerTenID)
	})

	h := &TicketHandler{Store: db}
	ok, _, msg, err := h.canActOnTarget(viewerTenID, inst.ID, rec.DBName, "viewer-"+suf)
	if err != nil || !ok {
		t.Fatalf("owned domain should allow foreign db: ok=%v msg=%s err=%v", ok, msg, err)
	}
	ok, _, msg, err = h.canActOnTarget(fromID, inst.ID, rec.DBName, "owner-"+suf)
	if err != nil || !ok {
		t.Fatalf("owner tenant should still submit: ok=%v msg=%s err=%v", ok, msg, err)
	}
}

func TestCanActOnTarget_ForeignDatabaseNamesOwner(t *testing.T) {
	dsn := testingDSN(t)
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN or config dsn")
	}
	db, err := store.Open("postgres", dsn)
	if err != nil {
		if strings.Contains(err.Error(), "must be owner") {
			t.Skip(err.Error())
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	suf := strings.ReplaceAll(time.Now().Format("150405.000"), ".", "") + uuid.NewString()[:6]
	now := time.Now().UTC().Format(time.RFC3339)
	fromID := "tenant-cfn-from-" + suf
	viewerTenID := "tenant-cfn-view-" + suf
	ownerName := "订单账单" + suf[:4]
	for _, row := range []struct{ id, code, name string }{
		{fromID, "nf" + suf[:10], ownerName},
		{viewerTenID, "nv" + suf[:10], "默认租户" + suf[:4]},
	} {
		if _, err := db.Exec(`INSERT INTO tbl_tenants(id, code, name, status, created_at, updated_at) VALUES(?,?,?,?,?,?)
			ON CONFLICT (id) DO NOTHING`, row.id, row.code, row.name, store.TenantStatusActive, now, now); err != nil {
			t.Fatal(err)
		}
	}
	inst := &store.Instance{
		TenantID: fromID, Name: "beijing-bill-" + suf[:4], DomainName: "pg.bill-" + suf + ".local",
		Port: 5432, DBType: "postgres", Host: "127.0.0.1", IDC: "default",
	}
	if err := db.CreateInstance(inst); err != nil {
		t.Fatal(err)
	}
	foreign := &store.Database{TenantID: fromID, InstanceID: inst.ID, DBName: "db_foreign_" + suf[:4], Visibility: "global"}
	own := &store.Database{TenantID: viewerTenID, InstanceID: inst.ID, DBName: "db_own_" + suf[:4], Visibility: "global"}
	if err := db.CreateDatabase(foreign); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateDatabase(own); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM tbl_databases WHERE id IN (?,?)`, foreign.ID, own.ID)
		_, _ = db.Exec(`DELETE FROM tbl_instances WHERE id=?`, inst.ID)
		_, _ = db.Exec(`DELETE FROM tbl_tenants WHERE id IN (?,?)`, fromID, viewerTenID)
	})

	h := &TicketHandler{Store: db}
	ok, _, msg, err := h.canActOnTarget(viewerTenID, inst.ID, foreign.DBName, "viewer-"+suf)
	if err != nil {
		t.Fatal(err)
	}
	if ok || strings.Contains(msg, "库未登记") || !strings.Contains(msg, "已登记在租户") || !strings.Contains(msg, ownerName) {
		t.Fatalf("want owner tenant deny, ok=%v msg=%s", ok, msg)
	}
	ok, _, msg, err = h.canActOnTarget(viewerTenID, inst.ID, "missing_"+suf[:4], "viewer-"+suf)
	if err != nil {
		t.Fatal(err)
	}
	if ok || !strings.Contains(msg, "库未登记") || !strings.Contains(msg, "missing_"+suf[:4]) {
		t.Fatalf("missing row should stay 库未登记, ok=%v msg=%s", ok, msg)
	}
}
