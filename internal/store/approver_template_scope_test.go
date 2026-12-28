package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// 仅内存回调，验证 SQL、参数、事务顺序，不使用连接串或实际驱动。
type approverRecorder struct {
	driver.Conn
	query                 ticketQuery
	writes                []string
	args                  [][]driver.NamedValue
	fail                  string
	committed, rolledBack bool
}

func (m *approverRecorder) Connect(context.Context) (driver.Conn, error) { return m, nil }
func (m *approverRecorder) Driver() driver.Driver                        { return nil }
func (m *approverRecorder) Close() error                                 { return nil }
func (m *approverRecorder) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return m, nil
}
func (m *approverRecorder) Commit() error   { m.committed = true; return nil }
func (m *approverRecorder) Rollback() error { m.rolledBack = true; return nil }
func (m *approverRecorder) QueryContext(_ context.Context, q string, a []driver.NamedValue) (driver.Rows, error) {
	return m.query(q, a)
}
func (m *approverRecorder) ExecContext(_ context.Context, q string, a []driver.NamedValue) (driver.Result, error) {
	m.writes = append(m.writes, q)
	m.args = append(m.args, a)
	if m.fail != "" && strings.Contains(q, m.fail) {
		return nil, errors.New("mock failure")
	}
	return driver.RowsAffected(1), nil
}
func (m *approverRecorder) store(t *testing.T) *DB {
	t.Helper()
	db := sql.OpenDB(m)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return &DB{db: db, driver: "postgres"}
}
func approverRow(id, scope, tid, kind string) *ticketRows {
	return &ticketRows{11, [][]driver.Value{{id, tid, "同名", "[]", "", "", "", kind, "admin", true, scope}}}
}

func TestOfflineApproverVisibility(t *testing.T) {
	for _, adopt := range []bool{false, true} {
		for _, include := range []bool{false, true} {
			db := mockTicketStore(t, false, func(q string, a []driver.NamedValue) (driver.Rows, error) {
				if !strings.Contains(q, "(t.scope='tenant' AND (t.tenant_id=$1") || len(a) != 1 || a[0].Value != "A" ||
					strings.Contains(q, "OR COALESCE(t.admin_created") != adopt || strings.Contains(q, "OR (t.scope='global' AND t.tenant_id='')") != include {
					t.Fatalf("过滤错误 %s %v", q, a)
				}
				return &ticketRows{width: 11}, nil
			})
			list, err := db.ListApproverTemplatesContext(t.Context(), "A", ApproverTemplateListOptions{Adoptable: adopt, IncludeGlobal: include})
			if err != nil || list == nil || len(list) > 0 {
				t.Fatal(list, err)
			}
		}
	}
}

func TestOfflineApproverUsage(t *testing.T) {
	db := mockTicketStore(t, false, func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "FROM tbl_databases"):
			return &ticketRows{3, [][]driver.Value{{"A", "g", `{"ddl":"g"}`}, {"B", "", `{"ddl":"g"}`}, {"A", "t", "{}"}}}, nil
		case strings.Contains(q, "FROM tbl_instances"):
			return &ticketRows{3, [][]driver.Value{{"B", "g", "{}"}}}, nil
		case strings.Contains(q, "FROM tbl_tenants"):
			return &ticketRows{3, [][]driver.Value{{"B", "", `{"ddl":"g"}`}, {"A", "t", "{}"}}}, nil
		}
		return nil, fmt.Errorf("unexpected %s", q)
	})
	list := []ApproverTemplate{{ID: "g", Scope: "global"}, {ID: "t", TenantID: "A", Scope: "tenant"}}
	if err := db.attachApproverTemplateUsage(t.Context(), list, "A", true); err != nil {
		t.Fatal(err)
	}
	g, local := list[0], list[1]
	if g.DatabaseCount != 1 || g.InstanceCount != 0 || g.TenantUsing || g.GlobalUsage == nil || *g.GlobalUsage != (ApproverTemplateUsage{Databases: 2, Instances: 1, Tenants: 1, AffectedTenants: 2}) || !local.TenantUsing || local.DatabaseCount != 1 || local.GlobalUsage != nil {
		t.Fatalf("%+v %+v", list, g.GlobalUsage)
	}
	if err := db.attachApproverTemplateUsage(t.Context(), list, "B", false); err != nil {
		t.Fatal(err)
	}
	if list[0].GlobalUsage != nil || !list[0].TenantUsing || list[0].DatabaseCount != 1 || list[0].InstanceCount != 1 {
		t.Fatal(list)
	}
}

func TestOfflineApproverResolution(t *testing.T) {
	for _, tc := range []struct{ db, instance, instTenant, tenant, want string }{
		{"g", "local", "A", "local", "g"}, {"local", "g", "A", "g", "local"}, {"", "g", "A", "local", "g"},
		{"", "g", "B", "local", "local"}, {"", "", "A", "g", "g"}, {"", "", "A", "", ""},
		{"foreign", "g", "A", "local", ""}, {"wrong", "g", "A", "local", ""}, {"invalid", "", "A", "g", ""},
	} {
		db := mockTicketStore(t, false, func(q string, a []driver.NamedValue) (driver.Rows, error) {
			byType := func(id string) string { return EncodeApproverTemplateByType(map[string]string{"ddl": id}) }
			switch {
			case strings.Contains(q, "FROM tbl_databases"):
				return &ticketRows{15, [][]driver.Value{{"db", "A", "inst", "orders", "[]", "", "", "", "", "", 0, "", "", "", byType(tc.db)}}}, nil
			case strings.Contains(q, "FROM tbl_instances"):
				values := make([]driver.Value, 27)
				for i := range values {
					values[i] = ""
				}
				values[0], values[1], values[4], values[26] = "inst", tc.instTenant, 3306, byType(tc.instance)
				return &ticketRows{27, [][]driver.Value{values}}, nil
			case strings.Contains(q, "FROM tbl_tenants"):
				return &ticketRows{12, [][]driver.Value{{"A", "", "", "", "", "", "", "", "", byType(tc.tenant), 0, 1}}}, nil
			case strings.Contains(q, "FROM tbl_approver_templates"):
				id := a[0].Value.(string)
				switch id {
				case "g":
					return approverRow(id, "global", "", "ddl"), nil
				case "local":
					return approverRow(id, "tenant", "A", ""), nil
				case "foreign":
					return approverRow(id, "tenant", "B", "ddl"), nil
				case "wrong":
					return approverRow(id, "global", "", "dql"), nil
				case "invalid":
					return approverRow(id, "global", "A", "ddl"), nil
				}
			}
			return nil, fmt.Errorf("unexpected %s", q)
		})
		tpl, _, tid, err := db.ResolveApproverTemplate("inst", "orders", "ddl")
		id := ""
		if tpl != nil {
			id = tpl.ID
		}
		if err != nil || id != tc.want || tid != "A" {
			t.Fatalf("%+v got %s %s %v", tc, id, tid, err)
		}
	}
}

func TestOfflineApproverGlobalTypes(t *testing.T) {
	for _, kind := range ApproverTemplateIssueTypes() {
		db := mockTicketStore(t, false, func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "FROM tbl_tenants") {
				return &ticketRows{12, [][]driver.Value{{"B", "", "", "", "", "", "", "", "legacy", `{"cloud_apply":"g"}`, 0, 1}}}, nil
			}
			return approverRow("g", "global", "", kind), nil
		})
		for _, tid := range []string{"A", "B"} {
			tpl, err := db.usableApproverTemplate("g", tid, kind)
			if err != nil || !tpl.IsGlobal() {
				t.Fatalf("%s: %+v %v", kind, tpl, err)
			}
		}
		if _, err := db.usableApproverTemplate("g", "", kind); err == nil {
			t.Fatal("missing resource tenant")
		}
		cloud, err := db.TenantCloudApplyTemplate("B")
		if err != nil || (cloud != nil) != (kind == IssueTypeCloudApply) {
			t.Fatal(kind, cloud, err)
		}
		tpl := &ApproverTemplate{Scope: "global", IssueType: kind}
		if checkApproverSlot(tpl, "tbl_tenants", kind) != nil || checkApproverSlot(tpl, "tbl_tenants", "") == nil {
			t.Fatal(kind)
		}
		for _, table := range []string{"tbl_databases", "tbl_instances"} {
			if (checkApproverSlot(tpl, table, kind) != nil) != (kind == IssueTypeCloudApply || kind == IssueTypeClientAccessApply) {
				t.Fatal(kind, table)
			}
		}
	}
}

func TestOfflineApproverGlobalLifecycle(t *testing.T) {
	for _, tc := range []struct {
		action, refTable, fail string
		bound                  bool
	}{
		{"create", "", "", false}, {"update", "tbl_databases", "", false}, {"delete", "", "", false}, {"change", "", "", false},
		{"delete", "tbl_tenants", "", true}, {"delete", "tbl_instances", "", true}, {"change", "tbl_databases", "", true},
		{"create", "", "tbl_tenant_audit_logs", false},
	} {
		t.Run(tc.action+tc.refTable+tc.fail, func(t *testing.T) {
			locked := false
			m := &approverRecorder{fail: tc.fail}
			m.query = func(q string, a []driver.NamedValue) (driver.Rows, error) {
				if strings.Contains(q, "FROM tbl_approver_templates") {
					locked = strings.HasSuffix(q, "FOR UPDATE") && a[0].Value == "g"
					return approverRow("g", "global", "", "ddl"), nil
				}
				if !locked || len(a) != 2 || a[0].Value != "g" || a[1].Value != "%g%" {
					t.Fatalf("未锁定或参数错误 %s %v", q, a)
				}
				if tc.refTable != "" && strings.Contains(q, "FROM "+tc.refTable) {
					if tc.refTable == "tbl_instances" {
						return &ticketRows{3, [][]driver.Value{{"B", "g", "{}"}}}, nil
					}
					return &ticketRows{3, [][]driver.Value{{"B", "", `{"ddl":"g"}`}}}, nil
				}
				return &ticketRows{3, [][]driver.Value{{"B", "", `{"ddl":"g2"}`}}}, nil
			}
			id := "g"
			next := &ApproverTemplate{Name: " x ", IssueType: "ddl", TenantID: "fake"}
			switch tc.action {
			case "create":
				id = ""
			case "delete":
				next = nil
			case "change":
				next.IssueType = "dml"
			}
			got, err := m.store(t).ChangeGlobalApproverTemplate(t.Context(), "actor", "admin", id, next)
			if tc.bound || tc.fail != "" {
				if err == nil || errors.Is(err, ErrApproverTemplateBound) != tc.bound || m.committed || !m.rolledBack || (tc.bound && len(m.writes) > 0) {
					t.Fatalf("err=%v writes=%v", err, m.writes)
				}
				return
			}
			if err != nil || !m.committed || len(m.writes) != 2 || !strings.Contains(m.writes[1], "tbl_tenant_audit_logs") || m.args[1][1].Value != "actor" {
				t.Fatal(err, m.writes)
			}
			if tc.action != "delete" && (!got.IsGlobal() || got.Name != "x" || got.ID == "") {
				t.Fatal(got)
			}
			if tc.action == "update" && !strings.Contains(m.args[1][3].Value.(string), "affected_tenants=1") {
				t.Fatal(m.args)
			}
			if tc.action == "create" && (!strings.Contains(m.writes[0], "'global',''") || m.args[0][4].Value != "ddl") {
				t.Fatal(m.writes, m.args)
			}
		})
	}
}

func TestOfflineApproverBinding(t *testing.T) {
	for _, tc := range []struct {
		table, scope, owner, resource string
		batch, admin, deny            bool
	}{
		{"tbl_databases", "global", "", "A", false, false, false},
		{"tbl_instances", "global", "", "B", false, false, false},
		{"tbl_tenants", "global", "", "B", false, false, false},
		{"tbl_databases", "global", "", "A", true, true, false},
		{"tbl_databases", "tenant", "A", "A", false, false, false},
		{"tbl_databases", "tenant", "B", "A", false, false, true},
		{"tbl_databases", "tenant", "B", "A", false, true, false},
		{"tbl_databases", "global", "B", "A", false, true, true},
	} {
		m := &approverRecorder{}
		m.query = func(q string, a []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "SELECT EXISTS"):
				return &ticketRows{1, [][]driver.Value{{false}}}, nil
			case strings.Contains(q, "FROM tbl_approver_templates"):
				if !strings.HasSuffix(q, "FOR UPDATE") {
					t.Fatal(q)
				}
				return approverRow("x", tc.scope, tc.owner, "ddl"), nil
			case strings.Contains(q, "FOR UPDATE"):
				return &ticketRows{2, [][]driver.Value{{tc.resource, `{"dql":"old"}`}}}, nil
			case strings.Contains(q, "LIKE"):
				return &ticketRows{width: 3}, nil
			}
			return nil, fmt.Errorf("unexpected %s", q)
		}
		b := ApproverBinding{Batch: tc.batch, WriteByType: true, ByType: map[string]string{"ddl": "x"}}
		err := m.store(t).SaveApproverBindings(t.Context(), tc.table, tc.resource, []string{"r"}, b, ApproverBindingActor{Admin: tc.admin})
		if (err != nil) != tc.deny || m.committed == tc.deny {
			t.Fatalf("%+v %v", tc, err)
		}
		if tc.deny {
			continue
		}
		if tc.scope == "global" && (len(m.writes) != 1 || !strings.Contains(m.writes[0], "UPDATE "+tc.table)) {
			t.Fatal("全局模版被改归属", m.writes)
		}
		if tc.scope == "tenant" && tc.resource != tc.owner && !strings.Contains(m.writes[0], "SET tenant_id") {
			t.Fatal("未改归属")
		}
		if tc.batch && m.args[0][0].Value != `{"ddl":"x","dql":"old"}` {
			t.Fatal(m.args)
		}
	}
}

func TestOfflineApproverTenantLifecycle(t *testing.T) {
	db := mockTicketStore(t, false, func(q string, a []driver.NamedValue) (driver.Rows, error) {
		if !strings.Contains(q, "'tenant') RETURNING id") || len(a) != 10 || a[1].Value != "A" || a[2].Value != "同名" {
			t.Fatal(q, a)
		}
		return &ticketRows{1, [][]driver.Value{{a[0].Value}}}, nil
	})
	created, err := db.CreateTenantApproverTemplate(t.Context(), "A", &ApproverTemplate{Name: " 同名 ", Scope: "global", TenantID: "B", IssueType: "ddl"}, "creator", true)
	if err != nil || created.Scope != "tenant" || created.TenantID != "A" || created.ID == "" {
		t.Fatal(created, err)
	}
	for _, scope := range []string{"tenant", "global"} {
		m := &approverRecorder{}
		m.query = func(q string, a []driver.NamedValue) (driver.Rows, error) {
			if !strings.HasSuffix(q, "FOR UPDATE") {
				t.Fatal("missing row lock", q)
			}
			if strings.Contains(q, "FROM tbl_approver_templates") {
				if scope == "global" {
					return approverRow("local", scope, "", "ddl"), nil
				}
				return approverRow("local", scope, "A", "ddl"), nil
			}
			if strings.Contains(q, "FROM tbl_databases") {
				return &ticketRows{2, [][]driver.Value{{"db", `{"ddl":"local","dql":"global"}`}}}, nil
			}
			if strings.Contains(q, "FROM tbl_tenants") {
				// 删除 DDL 模版不能导致其他租户的异常客户端绑定静默回退。
				return &ticketRows{2, [][]driver.Value{{"B", `{"client_access_apply":"local"}`}}}, nil
			}
			return &ticketRows{width: 2}, nil
		}
		_, err := m.store(t).ChangeTenantApproverTemplate(t.Context(), "A", "local", nil)
		if scope == "global" {
			if !errors.Is(err, ErrApproverTemplateMissing) || len(m.writes) != 0 || !m.rolledBack {
				t.Fatal(err, m.writes)
			}
			continue
		}
		if err != nil || !m.committed || len(m.writes) != 5 || m.args[1][0].Value != `{"dql":"global"}` || !strings.Contains(m.writes[4], "AND scope='tenant'") {
			t.Fatal(err, m.writes, m.args)
		}
	}
}

func TestOfflineApproverBindingProtection(t *testing.T) {
	for _, tc := range []string{"missing", "typeChanged", "otherOwner", "cancelled", "taken", "otherBinding", "clear"} {
		t.Run(tc, func(t *testing.T) {
			m := &approverRecorder{}
			m.query = func(q string, a []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.HasPrefix(q, "SELECT EXISTS"):
					return &ticketRows{1, [][]driver.Value{{tc == "taken"}}}, nil
				case strings.Contains(q, "FROM tbl_approver_templates"):
					switch tc {
					case "missing":
						return &ticketRows{width: 11}, nil
					case "typeChanged":
						return approverRow("x", "global", "", "dql"), nil
					case "taken", "otherBinding":
						return approverRow("x", "tenant", "B", "ddl"), nil
					default:
						return approverRow("x", "global", "", "ddl"), nil
					}
				case strings.Contains(q, "LIKE"):
					return &ticketRows{3, [][]driver.Value{{"B", "x", "{}"}}}, nil
				case strings.Contains(q, "FOR UPDATE"):
					owner := "A"
					if tc == "otherOwner" && a[0].Value == "db2" {
						owner = "B"
					}
					return &ticketRows{2, [][]driver.Value{{owner, `{"dql":"other","ddl":"x"}`}}}, nil
				}
				return nil, fmt.Errorf("unexpected %s", q)
			}
			b := ApproverBinding{WriteByType: true, Batch: true, ByType: map[string]string{"ddl": "x"}}
			if tc == "clear" {
				b.ByType["ddl"] = ""
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc == "cancelled" {
				cancel()
			}
			err := m.store(t).SaveApproverBindings(ctx, "tbl_databases", "A", []string{"db2", "db1"}, b, ApproverBindingActor{Admin: true})
			if tc == "clear" {
				if err != nil || !m.committed || len(m.writes) != 2 || m.args[0][0].Value != `{"dql":"other"}` {
					t.Fatal(err, m.writes, m.args)
				}
			} else if err == nil || m.committed || (tc != "cancelled" && !m.rolledBack) {
				t.Fatal(err, m.writes)
			}
		})
	}
}

func TestOfflineApproverHiddenCloudSlot(t *testing.T) {
	for _, previous := range []string{"", "old", "other"} {
		m := &approverRecorder{}
		m.query = func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if !strings.Contains(q, "FROM tbl_instances") || !strings.HasSuffix(q, "FOR UPDATE") {
				t.Fatal(q)
			}
			return &ticketRows{2, [][]driver.Value{{"A", EncodeApproverTemplateByType(map[string]string{IssueTypeCloudApply: previous})}}}, nil
		}
		b := ApproverBinding{WriteByType: true, ByType: map[string]string{IssueTypeCloudApply: "old"}}
		err := m.store(t).SaveApproverBindings(t.Context(), "tbl_instances", "A", []string{"inst"}, b, ApproverBindingActor{})
		if previous == "old" {
			if err != nil || !m.committed || m.args[0][1].Value != `{"cloud_apply":"old"}` {
				t.Fatal(err, m.args)
			}
		} else if err == nil || len(m.writes) > 0 || !m.rolledBack {
			t.Fatal(err, m.writes)
		}
	}
}

func TestOfflineApproverClientAccessType(t *testing.T) {
	kind, err := NormalizeApproverIssueType(" CLIENT_ACCESS_APPLY ")
	if err != nil || kind != IssueTypeClientAccessApply || !TemplateAppliesTo(kind, kind) || IssueTypeUsesApproverTemplate(kind) {
		t.Fatal(kind, err)
	}
	for _, other := range []string{"", IssueTypeCloudApply, IssueTypeDDL} {
		if TemplateAppliesTo(other, kind) || TemplateAppliesTo(kind, other) {
			t.Fatalf("客户端申请不能与 %q 共用类型", other)
		}
	}
	for _, scope := range []string{ApproverScopeGlobal, ApproverScopeTenant} {
		tpl := &ApproverTemplate{Name: "客户端访问", Scope: scope, IssueType: kind}
		if _, err := (&DB{}).prepareApproverTemplate(tpl); err == nil || !strings.Contains(err.Error(), "客户端访问申请至少要有一级审核") {
			t.Fatal(scope, err)
		}
		if checkApproverSlot(tpl, "tbl_tenants", kind) != nil || checkApproverSlot(tpl, "tbl_tenants", "") == nil ||
			checkApproverSlot(tpl, "tbl_tenants", IssueTypeCloudApply) == nil || checkApproverSlot(tpl, "tbl_databases", kind) == nil ||
			checkApproverSlot(tpl, "tbl_instances", kind) == nil {
			t.Fatalf("绑定位置或类型校验错误 %s", scope)
		}
	}
}

func TestOfflineApproverClientAccessTenantBinding(t *testing.T) {
	for _, tc := range []struct {
		scope, owner, kind, id string
		match                  bool
	}{
		{"tenant", "A", "client_access_apply", "client", true},
		{"global", "", "client_access_apply", "client", true},
		{"tenant", "B", "client_access_apply", "client", false},
		{"global", "", "cloud_apply", "client", false},
		{"global", "", "client_access_apply", "", false},
	} {
		db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "FROM tbl_tenants") {
				byType := EncodeApproverTemplateByType(map[string]string{IssueTypeClientAccessApply: tc.id, IssueTypeCloudApply: "cloud"})
				return &ticketRows{12, [][]driver.Value{{"A", "", "", "", "", "", "", "", "legacy", byType, 0, 1}}}, nil
			}
			if args[0].Value != "client" || tc.id == "" {
				t.Fatalf("读取了其他模版 %s %v", q, args)
			}
			return approverRow(tc.id, tc.scope, tc.owner, tc.kind), nil
		})
		tpl, err := db.TenantApplicationTemplate("A", IssueTypeClientAccessApply)
		if err != nil || (tpl != nil) != tc.match {
			t.Fatalf("%+v got %+v %v", tc, tpl, err)
		}
	}
}

func TestOfflineApproverClientAccessRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		byType map[string]string
		want   string
	}{
		{map[string]string{}, "original"},
		{map[string]string{IssueTypeClientAccessApply: ""}, ""},
		{map[string]string{IssueTypeClientAccessApply: "new"}, "new"},
	} {
		m := &approverRecorder{}
		m.query = func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "FROM tbl_approver_templates") {
				return approverRow("new", "tenant", "A", IssueTypeClientAccessApply), nil
			}
			if strings.Contains(q, "FROM tbl_users u") {
				return clientPolicyRow("admin", "", "[]", false), nil
			}
			return &ticketRows{2, [][]driver.Value{{"A", `{"client_access_apply":"original","ddl":"other"}`}}}, nil
		}
		expected := "original"
		actor := ApproverBindingActor{UserID: "u", Username: "admin", TemplateEntry: true}
		b := ApproverBinding{WriteByType: true, ByType: tc.byType, ExpectedClientBinding: &expected}
		if _, sent := tc.byType[IssueTypeClientAccessApply]; !sent {
			b.ExpectedClientBinding = nil
			actor = ApproverBindingActor{}
		}
		err := m.store(t).SaveApproverBindings(t.Context(), "tbl_tenants", "A", []string{"A"}, b, actor)
		if err != nil || !m.committed || len(m.writes) != 1+len(tc.byType) {
			t.Fatal(err, m.writes)
		}
		if len(tc.byType) > 0 && (!strings.Contains(m.writes[0], "tbl_tenant_audit_logs") || m.args[0][2].Value != "u") {
			t.Fatal("missing binding audit")
		}
		if got := ParseApproverTemplateByType(m.args[len(m.args)-1][1].Value.(string))[IssueTypeClientAccessApply]; got != tc.want {
			t.Fatalf("got %s want %s", got, tc.want)
		}
	}
}
