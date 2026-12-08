package store

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"auto-dba/internal/config"
)

func TestListGrantedAccessDomainsIncludesDatabaseGrant(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("AUTO_DBA_TEST_DSN"))
	if dsn == "" {
		_, file, _, ok := runtime.Caller(0)
		if !ok {
			t.Skip("no test dsn")
		}
		cfg, err := config.Load(filepath.Join(filepath.Dir(file), "..", "..", "config", "config.yaml"))
		if err != nil || cfg == nil {
			t.Skip("no test dsn")
		}
		dsn = strings.TrimSpace(cfg.DB.DSN)
	}
	if dsn == "" {
		t.Skip("no test dsn")
	}
	d, err := Open("postgres", dsn)
	if err != nil {
		if strings.Contains(err.Error(), "must be owner") {
			t.Skip(err.Error())
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	suf := strings.ReplaceAll(time.Now().Format("150405.000"), ".", "") + uuid.NewString()[:4]
	now := time.Now().UTC().Format(time.RFC3339)
	fromID := "tenant-adg-a-" + suf
	viewerID := "tenant-adg-b-" + suf
	otherID := "tenant-adg-c-" + suf
	userID := "user-adg-" + suf
	for _, row := range []struct{ id, code, name string }{
		{fromID, "ada" + suf, "from-" + suf},
		{viewerID, "adb" + suf, "view-" + suf},
		{otherID, "adc" + suf, "other-" + suf},
	} {
		if _, err := d.Exec(`INSERT INTO tbl_tenants(id, code, name, status, created_at, updated_at) VALUES(?,?,?,?,?,?)
			ON CONFLICT (id) DO NOTHING`, row.id, row.code, row.name, TenantStatusActive, now, now); err != nil {
			t.Fatal(err)
		}
	}

	newInst := func(tenantID, name string) *Instance {
		t.Helper()
		it := &Instance{
			TenantID: tenantID, Name: name, DomainName: name + ".example", Port: 5432,
			DBType: "postgres", Host: name + ".example", Username: "u", Password: "p", IDC: "prod",
		}
		if err := d.CreateInstance(it); err != nil {
			t.Fatal(err)
		}
		return it
	}
	instDB := newInst(fromID, "db-"+suf)
	instOther := newInst(fromID, "other-"+suf)
	instStale := newInst(otherID, "stale-"+suf)
	instDomain := newInst(fromID, "dom-"+suf)
	instByGrant := newInst(fromID, "inst-"+suf)

	insertDomain := func(tenantID, instanceID, host, envCode, dbType string) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := d.Exec(`INSERT INTO tbl_access_domains(id, tenant_id, instance_id, domain, env_code, db_type, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?)`, id, tenantID, instanceID, host, envCode, dbType, now, now); err != nil {
			t.Fatal(err)
		}
		return id
	}
	hostPobeice := "pobeice-" + suf + ".example"
	hostExtra := "extra-" + suf + ".example"
	hostMySQL := "mysql-" + suf + ".example"
	hostForeign := "foreign-" + suf + ".example"
	hostTestEnv := "testenv-" + suf + ".example"
	hostOther := "otherhost-" + suf + ".example"
	hostStale := "stalehost-" + suf + ".example"
	hostDomain := "domhost-" + suf + ".example"
	hostDirtyDomain := "dirtydom-" + suf + ".example"
	hostInst := "insthost-" + suf + ".example"
	insertDomain(fromID, instDB.ID, hostPobeice, "prod", "postgres")
	insertDomain(fromID, instDB.ID, hostExtra, "prod", "postgres")
	insertDomain(fromID, instDB.ID, hostMySQL, "prod", "mysql")
	insertDomain(otherID, instDB.ID, hostForeign, "prod", "postgres")
	insertDomain(fromID, instDB.ID, hostTestEnv, "test", "postgres")
	insertDomain(fromID, instOther.ID, hostOther, "prod", "postgres")
	insertDomain(fromID, instStale.ID, hostStale, "prod", "postgres")
	domainID := insertDomain(fromID, instDomain.ID, hostDomain, "prod", "postgres")
	dirtyDomainID := insertDomain(otherID, instDomain.ID, hostDirtyDomain, "prod", "postgres")
	insertDomain(fromID, instByGrant.ID, hostInst, "prod", "postgres")

	dbGranted := &Database{TenantID: fromID, InstanceID: instDB.ID, DBName: "fin_" + suf}
	if err := d.CreateDatabase(dbGranted); err != nil {
		t.Fatal(err)
	}
	dbStale := &Database{TenantID: otherID, InstanceID: instStale.ID, DBName: "stale_" + suf}
	if err := d.CreateDatabase(dbStale); err != nil {
		t.Fatal(err)
	}

	grant := func(from, resourceType, resourceID string) {
		t.Helper()
		if err := d.CreateTenantGrant(&TenantGrant{
			FromTenantID: from, ToUserID: userID, ResourceType: resourceType, ResourceID: resourceID,
			Permission: "read", CreatedBy: "test",
		}); err != nil {
			t.Fatal(err)
		}
	}
	grant(fromID, "database", dbGranted.ID)
	grant(fromID, "database", dbStale.ID)
	grant(fromID, "domain", domainID)
	grant(fromID, "domain", dirtyDomainID)
	grant(fromID, "instance", instByGrant.ID)

	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM tbl_tenant_grants WHERE to_user_id=?`, userID)
		_, _ = d.Exec(`DELETE FROM tbl_databases WHERE id IN (?,?)`, dbGranted.ID, dbStale.ID)
		_, _ = d.Exec(`DELETE FROM tbl_access_domains WHERE instance_id IN (?,?,?,?,?)`, instDB.ID, instOther.ID, instStale.ID, instDomain.ID, instByGrant.ID)
		_, _ = d.Exec(`DELETE FROM tbl_instances WHERE id IN (?,?,?,?,?)`, instDB.ID, instOther.ID, instStale.ID, instDomain.ID, instByGrant.ID)
		_, _ = d.Exec(`DELETE FROM tbl_tenants WHERE id IN (?,?,?)`, fromID, viewerID, otherID)
	})

	got, err := d.ListGrantedAccessDomains(viewerID, userID, "postgres", "prod", "")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]struct{}{}
	for _, it := range got {
		seen[it.Domain] = struct{}{}
	}
	for _, host := range []string{hostPobeice, hostExtra, hostDomain, hostInst} {
		if _, ok := seen[host]; !ok {
			t.Errorf("missing granted domain %s", host)
		}
	}
	for _, host := range []string{hostMySQL, hostForeign, hostTestEnv, hostOther, hostStale, hostDirtyDomain} {
		if _, ok := seen[host]; ok {
			t.Errorf("leaked domain %s", host)
		}
	}

	searched, err := d.ListGrantedAccessDomains(viewerID, userID, "", "", "pobeice-"+suf)
	if err != nil {
		t.Fatal(err)
	}
	if len(searched) != 1 || searched[0].Domain != hostPobeice {
		t.Fatalf("search want only %s, got %#v", hostPobeice, domainsOf(searched))
	}

	none, err := d.ListGrantedAccessDomains(viewerID, "user-none-"+suf, "postgres", "prod", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range none {
		if strings.Contains(it.Domain, suf) {
			t.Fatalf("unrelated user saw %s", it.Domain)
		}
	}
}

func domainsOf(list []AccessDomain) []string {
	out := make([]string, 0, len(list))
	for _, it := range list {
		out = append(out, it.Domain)
	}
	return out
}
