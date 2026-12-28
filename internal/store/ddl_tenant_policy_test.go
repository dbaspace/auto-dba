package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// Shares the offline recorder for publication transactions. It has no DSN.
type ddlPolicyRecorder struct {
	scopeRecorder
	tenantFlag  int64
	serviceFlag int64
	lock        string
	saved       []driver.NamedValue
	audit       []driver.NamedValue
}

func (r *ddlPolicyRecorder) Connect(context.Context) (driver.Conn, error) { return r, nil }
func (r *ddlPolicyRecorder) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "SELECT ddl_require_service, ddl_require_test_ticket"):
		r.lock = q
		return &scopeRows{[]driver.Value{r.serviceFlag, r.tenantFlag}}, nil
	case strings.HasPrefix(q, "SELECT ddl_require_test_ticket FROM tbl_tenants"):
		if len(args) != 1 || args[0].Value != "tenant" {
			return &scopeRows{}, nil
		}
		r.lock = q
		return &scopeRows{[]driver.Value{r.tenantFlag}}, nil
	case strings.Contains(q, "ddl_require_test_ticket FROM tbl_tenants"):
		return &scopeRows{[]driver.Value{"tenant", "code", "name", "active", "standard", "", "", "", "", "", r.serviceFlag, r.tenantFlag}}, nil
	case strings.Contains(q, "t.ddl_require_test_ticket") && strings.Contains(q, "tbl_tenant_members"):
		return &scopeRows{[]driver.Value{"tenant", "code", "name", "active", "standard", "", "", "", r.tenantFlag}}, nil
	default:
		return r.scopeRecorder.QueryContext(ctx, q, args)
	}
}
func (r *ddlPolicyRecorder) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	switch {
	case strings.HasPrefix(q, "UPDATE tbl_tenants"), strings.HasPrefix(q, "INSERT INTO tbl_tenants("):
		r.saved = args
	case strings.HasPrefix(q, "INSERT INTO tbl_tenant_audit_logs"):
		r.audit = args
	}
	return r.scopeRecorder.ExecContext(ctx, q, args)
}

func policyDB(t *testing.T, r *ddlPolicyRecorder) *DB {
	t.Helper()
	conn := sql.OpenDB(r)
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	return &DB{db: conn, driver: "postgres"}
}

func TestOfflineDDLTenantPolicyRead(t *testing.T) {
	ctx := context.Background()
	for _, flag := range []int64{0, 1, 2} {
		r := &ddlPolicyRecorder{tenantFlag: flag}
		db := policyDB(t, r)
		on, err := db.DDLTestTicketRequired(ctx, "tenant")
		if on != (flag != 0) || (err != nil) != (flag == 2) {
			t.Fatal(flag, on, err)
		}
		if on, err = db.DDLTestTicketRequired(ctx, "missing"); !on || err == nil {
			t.Error("missing tenant allowed")
		}
		byID, err := db.GetTenant("tenant")
		if err != nil {
			t.Fatal(err)
		}
		byCode, err := db.GetTenantByCode("code")
		if err != nil {
			t.Fatal(err)
		}
		list, err := db.ListTenants()
		if err != nil || len(list) != 1 {
			t.Fatal(err)
		}
		mine, err := db.ListUserTenants("uid")
		if err != nil || len(mine) != 1 {
			t.Fatal(err)
		}
		for _, ten := range []*Tenant{byID, byCode, &list[0], &mine[0]} {
			if ten.DDLRequireTestTicket == nil || *ten.DDLRequireTestTicket != int(flag) {
				t.Fatalf("incorrect tenant flag: %+v", ten)
			}
		}
	}
}

func TestOfflineDDLTenantPolicyInvalid(t *testing.T) {
	for _, flag := range []int{-1, 2} {
		r := &ddlPolicyRecorder{}
		db := policyDB(t, r)
		ten := &Tenant{ID: "tenant", Code: "test", Name: "demo", DDLRequireTestTicket: &flag}
		if db.CreateTenant(ten) == nil || db.UpdateTenant(ten) == nil || len(r.saved) > 0 {
			t.Fatal("invalid value saved", flag)
		}
	}
}

func TestOfflineDDLTenantPolicyEdits(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name                                         string
		create, serviceChange                        bool
		before, flag, service, wantService, wantTest int
		fail                                         string
	}{
		{"new default", true, false, 0, -1, 0, 0, 1, ""},
		{"explicit off", true, false, 0, 0, 1, 1, 0, ""},
		{"older client service only", false, true, 0, -1, 1, 1, 0, ""},
		{"test only preserves concurrent service", false, false, 1, 0, 0, 1, 0, ""},
		{"turn back on", false, false, 0, 1, 0, 1, 1, ""},
		{"failed audit", false, false, 1, 0, 0, 1, 0, "tbl_tenant_audit_logs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &ddlPolicyRecorder{tenantFlag: int64(tc.before), serviceFlag: 1}
			r.fail = tc.fail
			db := policyDB(t, r)
			ten := &Tenant{ID: "tenant", Code: "test", Name: "My tenant", DDLRequireService: tc.service}
			if tc.flag >= 0 {
				ten.DDLRequireTestTicket = &tc.flag
			}
			var err error
			offset := 4
			if tc.create {
				offset = 6
				err = db.CreateTenantContext(ctx, ten, "actor")
			} else {
				err = db.UpdateTenantContext(ctx, ten, "actor", tc.serviceChange)
				if !strings.Contains(r.lock, "FOR UPDATE") {
					t.Fatal("missing row lock")
				}
			}
			if (err != nil) != (tc.fail != "") || r.committed != (err == nil) || r.rolledBack != (err != nil) {
				t.Fatal(err, r.committed, r.rolledBack)
			}
			if len(r.saved) <= offset+1 || r.saved[offset].Value != int64(tc.wantService) || r.saved[offset+1].Value != int64(tc.wantTest) {
				t.Fatal(r.saved)
			}
			if tc.create || tc.wantTest != tc.before {
				if len(r.audit) != 6 || r.audit[1].Value != "tenant" || r.audit[2].Value != "actor" || r.audit[3].Value != "tenant.ddl_require_test_ticket" || r.audit[5].Value == "" {
					t.Fatal(r.audit)
				}
			} else if len(r.audit) != 0 {
				t.Fatal("spurious change")
			}
		})
	}
}

func TestOfflineDDLIndependentTransaction(t *testing.T) {
	for _, tc := range []struct {
		name        string
		flag        int64
		stamp, fail string
		conflict    bool
	}{
		{"independent", 0, "stamp", "", false},
		{"policy changed before lock", 1, "stamp", "", true},
		{"target changed", 0, "stale", "", true},
		{"missing stamp", 0, "", "", true},
		{"snapshot failed", 0, "stamp", "INSERT INTO tbl_ddl_release_events", false},
		{"version failed", 0, "stamp", "INSERT INTO tbl_issue_sql_versions", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &ddlPolicyRecorder{tenantFlag: tc.flag}
			r.fail = tc.fail
			db := policyDB(t, r)
			required := false
			it := &Issue{IssueType: IssueTypeDDL, ID: "P", TenantID: "tenant", Submitter: "actor", MatchStamp: tc.stamp, DDLTestTicketRequired: &required,
				IndependentDDL: &IndependentDDL{Rule: IndependentDDLRule, Version: 1, Basis: "proof", Targets: []IndependentTarget{{Database: "one", Instance: "inst", Name: "db"}}}}
			err := db.CreateIssueContext(context.Background(), it, nil)
			fail := tc.conflict || tc.fail != ""
			if (err != nil) != fail || r.committed == fail || r.rolledBack != fail || r.wroteIssue == tc.conflict {
				t.Fatalf("%+v %v", r, err)
			}
			if tc.flag == 1 && !errors.Is(err, ErrDDLPolicyChanged) {
				t.Fatal(err)
			}
			if !tc.conflict {
				if !strings.Contains(r.lock, "FOR SHARE") {
					t.Fatal("missing policy lock")
				}
				var e DDLEvent
				if err := json.Unmarshal([]byte(r.event), &e); err != nil || e.Kind != "match_decision" || e.Actor != "actor" || e.ProdID != "P" || e.TestID != "P" || e.At == "" || e.Independent == nil || e.Independent.Basis != "proof" || e.Publication != nil {
					t.Fatal(r.event, err)
				}
			}
		})
	}
}
