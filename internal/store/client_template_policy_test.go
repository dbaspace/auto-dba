package store

import (
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
)

func clientPolicyRow(username, whitelist, roles string, dba bool) *ticketRows {
	return &ticketRows{8, [][]driver.Value{{username, 0, 0, "", "", whitelist, dba, roles}}}
}

func TestClientApplyTemplateRights(t *testing.T) {
	for _, tc := range []struct {
		name, user, whitelist, role string
		dba, allowed                bool
	}{
		{"builtin", "admin", "", "", false, true},
		{"whitelist", "alice", "other，ALICE", "", false, true},
		{"substring", "alice", "alice2", "", false, false},
		{"dba", "alice", "", "", true, true},
		{"dba role only", "alice", "", "dba", false, false},
		{"local admin", "alice", "", "admin", false, true},
		{"menu only", "alice", "", "viewer", false, false},
		{"blocked", "admin", "", "admin", true, false},
		{"stale name", "alice", "", "admin", false, false},
		{"disabled menu", "admin", "", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
				if strings.Contains(q, "FROM tbl_roles") {
					return &ticketRows{1, [][]driver.Value{{tc.role}}}, nil
				}
				if len(args) != 7 || args[0].Value != "u" || args[2].Value != ArgIssueGlobalApproverWhitelist || args[3].Value != "dba" || args[6].Value != URNSidebarApproverTemplates ||
					!strings.Contains(q, "local_member.tenant_id=target.id") || !strings.Contains(q, "local_member.status=$6") || !strings.Contains(q, "t.status=$5 AND m.status=$6") || !strings.Contains(q, "enabled=1") {
					t.Fatal(q, args)
				}
				if tc.name == "disabled menu" {
					return &ticketRows{width: 8}, nil
				}
				roles := "[]"
				if tc.role != "" && args[1].Value == "A" {
					roles = `["r"]`
				}
				row := clientPolicyRow(tc.user, tc.whitelist, roles, tc.dba)
				if tc.name == "blocked" {
					row.data[0][1] = 1
				}
				if tc.name == "stale name" {
					row.data[0][0] = "someone-else"
				}
				return row, nil
			})
			actor := ApproverBindingActor{UserID: "u", Username: tc.user, Admin: true, TemplateEntry: true}
			for _, tenant := range []string{"A", "B"} {
				allowed, err := db.CanConfigureClientTemplate(t.Context(), tenant, actor)
				want := tc.allowed && !(tc.name == "local admin" && tenant == "B")
				if err != nil || allowed != want {
					t.Fatal(tenant, allowed, err)
				}
			}
			actor.TemplateEntry = false
			if allowed, err := db.CanConfigureClientTemplate(t.Context(), "A", actor); err != nil || allowed {
				t.Fatal("entry required", err)
			}
		})
	}
}

func TestClientApplyTemplateBindingGuards(t *testing.T) {
	for _, tc := range []string{"cross tenant", "global", "wrong kind", "no entry", "unauthorized clear", "stale", "audit failure", "batch clear", "resource", "bad json"} {
		t.Run(tc, func(t *testing.T) {
			m := &approverRecorder{}
			m.query = func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				if strings.Contains(q, "FROM tbl_users u") {
					return clientPolicyRow("alice", "", "[]", tc != "unauthorized clear"), nil
				}
				if strings.Contains(q, "FROM tbl_approver_templates") {
					switch tc {
					case "cross tenant":
						return approverRow("new", "tenant", "B", IssueTypeClientAccessApply), nil
					case "global":
						return approverRow("new", "global", "", IssueTypeClientAccessApply), nil
					case "wrong kind":
						return approverRow("new", "tenant", "A", IssueTypeCloudApply), nil
					}
					return approverRow("new", "tenant", "A", IssueTypeClientAccessApply), nil
				}
				raw := `{"client_access_apply":"old"}`
				if tc == "bad json" {
					raw = "{"
				}
				return &ticketRows{2, [][]driver.Value{{"A", raw}}}, nil
			}
			actor := ApproverBindingActor{Username: "alice", UserID: "u", Admin: true, TemplateEntry: tc != "no entry"}
			old := "old"
			if tc == "stale" {
				old = "first"
			}
			next, table := "new", "tbl_tenants"
			if tc == "audit failure" {
				m.fail = "tbl_tenant_audit_logs"
			}
			if tc == "unauthorized clear" || tc == "batch clear" {
				next = ""
			}
			if tc == "batch clear" || tc == "resource" {
				table = "tbl_databases"
			}
			req := ApproverBinding{WriteByType: true, ExpectedClientBinding: &old, Batch: tc == "batch clear", ByType: map[string]string{IssueTypeClientAccessApply: next}}
			err := m.store(t).SaveApproverBindings(t.Context(), table, "A", []string{"A"}, req, actor)
			if err == nil || m.committed || tc != "audit failure" && len(m.writes) != 0 {
				t.Fatal("unsafe write", err, m.writes)
			}
			if tc == "stale" && !errors.Is(err, ErrClientBindingChanged) {
				t.Fatal(err)
			}
			if (tc == "no entry" || tc == "unauthorized clear") && !errors.Is(err, ErrClientTemplateForbidden) {
				t.Fatal(err)
			}
		})
	}
}

func TestClientApplyTemplateLifecycle(t *testing.T) {
	for _, tc := range []string{"create", "update", "delete", "delete unused", "reclassify", "unauthorized create", "unauthorized delete", "change from", "change to", "audit failure"} {
		t.Run(tc, func(t *testing.T) {
			m := &approverRecorder{}
			allowed := tc == "create" || tc == "update" || tc == "delete" || tc == "delete unused" || tc == "reclassify"
			if tc == "audit failure" {
				m.fail = "tbl_tenant_audit_logs"
			}
			m.query = func(q string, a []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM tbl_users WHERE username="):
					return &ticketRows{12, [][]driver.Value{{"r", "reviewer", "", "role", "", "", "local", "", 0, 0, "", ""}}}, nil
				case strings.Contains(q, "FROM tbl_users WHERE id="), strings.Contains(q, "FROM tbl_user_roles"), strings.Contains(q, "FROM tbl_login_attempt"):
					return &ticketRows{width: 1}, nil
				case strings.Contains(q, "FROM tbl_users u"):
					return clientPolicyRow("alice", "", "[]", allowed || tc == "audit failure"), nil
				case strings.Contains(q, "INSERT INTO tbl_approver_templates"):
					return &ticketRows{1, [][]driver.Value{{a[0].Value}}}, nil
				case strings.Contains(q, "FROM tbl_approver_templates"):
					kind := IssueTypeClientAccessApply
					if tc == "change to" || tc == "reclassify" && !strings.Contains(q, "FOR UPDATE") {
						kind = IssueTypeDDL
					}
					return approverRow("local", "tenant", "A", kind), nil
				case strings.Contains(q, "approver_template_by_type NOT IN"):
					return &ticketRows{width: 3}, nil
				case strings.Contains(q, "FROM tbl_tenants"):
					if !strings.Contains(q, "WHERE id=$1 FOR UPDATE") || a[0].Value != "A" {
						t.Fatal(q, a)
					}
					if tc == "delete unused" {
						return &ticketRows{1, [][]driver.Value{{`{"client_access_apply":"in-use"}`}}}, nil
					}
					return &ticketRows{1, [][]driver.Value{{`{"client_access_apply":"local","ddl":"other"}`}}}, nil
				}
				t.Fatal(q)
				return nil, nil
			}
			actor := ApproverBindingActor{Username: "alice", UserID: "u", TemplateEntry: true}
			db := m.store(t)
			tpl := &ApproverTemplate{Name: "test", IssueType: IssueTypeClientAccessApply, Stages: []ApproverStage{{Title: "复核", Approvers: []string{"reviewer"}}}}
			var err error
			if strings.Contains(tc, "create") || tc == "audit failure" {
				_, err = db.CreateTenantApproverTemplateAs(t.Context(), "A", tpl, actor)
			} else {
				if tc == "change from" || tc == "reclassify" {
					tpl.IssueType = IssueTypeDDL
				}
				if strings.Contains(tc, "delete") {
					tpl = nil
				}
				_, err = db.ChangeTenantApproverTemplateAs(t.Context(), "A", "local", tpl, actor)
			}
			if allowed {
				if err != nil || !m.committed || len(m.writes) == 0 || !strings.Contains(m.writes[0], "tbl_tenant_audit_logs") {
					t.Fatal(err, m.writes)
				}
				if strings.Contains(tc, "delete") && !strings.Contains(m.writes[len(m.writes)-1], "DELETE FROM tbl_approver_templates") {
					t.Fatal(m.writes)
				}
				if tc == "delete" || tc == "reclassify" {
					if len(m.writes) != 4 || !strings.Contains(m.writes[1], "UPDATE tbl_tenants") || m.args[1][0].Value != `{"ddl":"other"}` || m.args[1][2].Value != "A" || m.args[2][3].Value != "client_access_template.bind" {
						t.Fatal(m.writes, m.args)
					}
				} else if tc == "delete unused" && len(m.writes) != 2 {
					t.Fatal(m.writes)
				}
			} else if err == nil || m.committed || tc != "audit failure" && !errors.Is(err, ErrClientTemplateForbidden) {
				t.Fatal(err, m.writes)
			}
		})
	}
}
