package store

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"auto-dba/internal/clientaccess"
)

func TestClientApplyDefaults(t *testing.T) {
	d, err := ClientDefaults()
	if err != nil || d.Scopes != "query" || d.Concurrency != 2 || d.Timeout != 18 || d.Sources != "61.49.49.50\n10.110.0.0/16" {
		t.Fatal(d, err)
	}
	if !clientaccess.SourceAllows(d.Sources, "61.49.49.50") || !clientaccess.SourceAllows(d.Sources, "10.110.1.9") || clientaccess.SourceAllows(d.Sources, "10.111.1.9") {
		t.Fatal("source mismatch")
	}
	if !ValidIssueType(IssueTypeClientAccessApply) || !strings.Contains(issueKeywordSQL("i."), "i.issue_type <> 'client_access_apply'") {
		t.Fatal("search should exclude snapshots")
	}
	if _, err := (&DB{}).prepareApproverTemplate(&ApproverTemplate{Name: "local", Scope: "tenant", TenantID: "A", IssueType: IssueTypeClientAccessApply, Stages: []ApproverStage{{Title: "审核"}}}); err == nil {
		t.Fatal("local template")
	}
}

func TestClientApplyCustomSources(t *testing.T) {
	const base = "61.49.49.50\n10.110.0.0/16"
	for _, tc := range []struct{ input, custom string }{
		{"", ""}, {"   ", ""}, {"61.49.49.50,10.110.1.4/16", ""},
		{"192.0.2.14，192.0.2.14\n10.5.1.5/16,61.49.49.50", "192.0.2.14\n10.5.0.0/16"},
		{"2001:db8::1/64", "2001:db8::/64"},
	} {
		cfg, custom, err := ClientApplySettings(tc.input)
		want := strings.TrimPrefix(tc.custom+"\n"+base, "\n")
		if err != nil || custom != tc.custom || cfg.Sources != want || cfg.Scopes != "query" {
			t.Fatal(tc, cfg, custom, err)
		}
	}
	for _, raw := range []string{",,", "bad", "192.0.2.1,bad", "10.0.0.1/33", "0.0.0.0", "::ffff:0.0.0.0", "192.0.2.1/0", "::/0"} {
		if _, _, err := ClientApplySettings(raw); err == nil {
			t.Fatal("accepted", raw)
		}
	}
}

func clientTemplateRow() []driver.Value {
	return []driver.Value{"tpl", "", "全局", `[{"title":"复核","approvers":["reviewer"]}]`, "", "", "", IssueTypeClientAccessApply, "admin", true, "global"}
}

func TestClientApplyTemplate(t *testing.T) {
	for n := 0; n <= 2; n++ {
		db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "FROM tbl_tenants WHERE id=") {
				return &ticketRows{1, [][]driver.Value{{"{}"}}}, nil
			}
			if !strings.Contains(q, "t.scope='global' AND t.tenant_id='' AND t.issue_type=") || args[0].Value != IssueTypeClientAccessApply {
				t.Fatal(q)
			}
			rows := &ticketRows{width: 11}
			for i := 0; i < n; i++ {
				rows.data = append(rows.data, clientTemplateRow())
			}
			return rows, nil
		})
		tpl, err := db.ClientApplyTemplate(t.Context(), "A")
		if (err == nil) != (n == 1) || n == 1 && (tpl.ID != "tpl" || len(tpl.Stages) != 1) {
			t.Fatal(n, err)
		}
		if n != 1 {
			var problem *ClientTemplateError
			if !errors.As(err, &problem) || problem.Source != "global" || errors.Is(err, ClientGlobalMissing) != (n == 0) ||
				problem.Reason != map[int]string{0: "global_missing", 2: "global_duplicate"}[n] {
				t.Fatal(n, err)
			}
		}
	}
}

func TestClientApplyTenantTemplate(t *testing.T) {
	failures := map[string]string{
		"foreign": "wrong_scope", "wrong type": "wrong_type", "missing": "template_missing", "empty stages": "empty_stages",
		"invalid stages": "empty_stages", "damaged": "binding_decode", "null": "binding_decode", "stale global": "stale_global",
		"read error": "template_read",
	}
	for _, tc := range []struct {
		name, binding, owner, kind, want string
	}{
		{"override", "local", "A", IssueTypeClientAccessApply, "local"},
		{"foreign", "local", "B", IssueTypeClientAccessApply, ""},
		{"wrong type", "local", "A", IssueTypeCloudApply, ""},
		{"missing", "gone", "", "", ""},
		{"empty stages", "empty", "A", IssueTypeClientAccessApply, ""},
		{"invalid stages", "unreadable", "A", IssueTypeClientAccessApply, ""},
		{"read error", "failed", "A", IssueTypeClientAccessApply, ""},
		{"damaged", "bad-json", "", "", ""},
		{"null", "null", "", "", ""},
		{"inherited", "", "", "", "tpl"},
		{"legacy global", "tpl", "", IssueTypeClientAccessApply, "tpl"},
		{"stale global", "old", "", IssueTypeClientAccessApply, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM tbl_tenants"):
					if args[0].Value != "A" {
						t.Fatal(args)
					}
					raw := EncodeApproverTemplateByType(map[string]string{IssueTypeClientAccessApply: tc.binding, IssueTypeCloudApply: "cloud"})
					if tc.binding == "bad-json" {
						raw = "{"
					}
					if tc.binding == "null" {
						raw = `{"client_access_apply":null}`
					}
					return &ticketRows{1, [][]driver.Value{{raw}}}, nil
				case strings.Contains(q, "t.scope='global'"):
					if tc.binding != "" && tc.binding != "tpl" && tc.binding != "old" {
						t.Fatal("unexpected fallback")
					}
					return &ticketRows{11, [][]driver.Value{clientTemplateRow()}}, nil
				}
				if tc.binding == "" || args[0].Value != tc.binding {
					t.Fatal(q, args)
				}
				if tc.binding == "gone" {
					return &ticketRows{width: 11}, nil
				}
				if tc.binding == "failed" {
					return nil, errors.New("private driver details")
				}
				row := clientTemplateRow()
				row[0], row[7] = tc.binding, tc.kind
				if tc.owner != "" {
					row[1], row[10] = tc.owner, "tenant"
				}
				if tc.binding == "empty" {
					row[3] = "[]"
				}
				if tc.binding == "unreadable" {
					row[3] = "["
				}
				return &ticketRows{11, [][]driver.Value{row}}, nil
			})
			tpl, err := db.ClientApplyTemplate(t.Context(), "A")
			if (tc.want == "") != (err != nil) || err == nil && (tpl.ID != tc.want || tpl.ClientBindingID != tc.binding) {
				t.Fatal(tpl, err)
			}
			if err != nil {
				var problem *ClientTemplateError
				var validation ClientApplyError
				readFailure := tc.name == "read error" || tc.name == "damaged" || tc.name == "null"
				if !errors.As(err, &problem) || problem.Reason != failures[tc.name] || errors.As(err, &validation) == readFailure ||
					strings.Contains(err.Error(), "private") || (tc.binding == "gone" && problem.TemplateID != "") {
					t.Fatal("wrong classification", err)
				}
			}
		})
	}
}

func TestClientApplyReviewChangedAtCreate(t *testing.T) {
	for _, tc := range []string{"disabled", "missing", "empty", "read"} {
		t.Run(tc, func(t *testing.T) {
			it, flow := clientTestIssue(t)
			app, _, err := ParseClientApplication(it)
			if err != nil {
				t.Fatal(err)
			}
			m := clientRecorder(t, it, "")
			other := m.query
			m.query = func(q string, a []driver.NamedValue) (driver.Rows, error) {
				if strings.Contains(q, "FROM tbl_approver_templates") {
					row := clientTemplateRow()
					if strings.Contains(q, "FOR SHARE") {
						switch tc {
						case "missing":
							return &ticketRows{width: 11}, nil
						case "empty":
							row[3] = "[]"
						case "read":
							return nil, errors.New("private read failure")
						}
					}
					return &ticketRows{11, [][]driver.Value{row}}, nil
				}
				if strings.Contains(q, "FROM tbl_tenants WHERE id=") {
					return &ticketRows{1, [][]driver.Value{{"{}"}}}, nil
				}
				if tc == "disabled" && strings.Contains(q, "FROM tbl_users") && a[0].Value == "r" {
					return &ticketRows{4, [][]driver.Value{{1, 0, "", ""}}}, nil
				}
				return other(q, a)
			}
			db := m.store(t)
			tpl, err := db.ClientApplyTemplate(t.Context(), "A")
			if err != nil {
				t.Fatal(err)
			}
			err = db.CreateClientApplication(t.Context(), it, app, flow, tpl)
			if err == nil || m.committed || !m.rolledBack || strings.Contains(strings.Join(m.writes, " "), "INSERT INTO tbl_issues") {
				t.Fatal("unexpected creation", err, m.writes)
			}
			if tc == "disabled" {
				if !strings.Contains(ClientApplyMessage(err), "审核人已变更") {
					t.Fatal(err)
				}
				return
			}
			var problem *ClientTemplateError
			if !errors.As(err, &problem) || problem.Reason != map[string]string{"missing": "global_missing", "empty": "empty_stages", "read": "global_read"}[tc] {
				t.Fatal(err)
			}
		})
	}
}

func TestClientApplyTenantBindingChanged(t *testing.T) {
	for _, tc := range []struct {
		preview, live string
	}{{"local", "local"}, {"local", ""}, {"local", "other"}, {"", "local"}, {"", "tpl"}, {"tpl", ""}} {
		it, flow := clientTestIssue(t)
		a, _, _ := ParseClientApplication(it)
		m := clientRecorder(t, it, "")
		other := m.query
		templateLocked := false
		binding := tc.preview
		m.query = func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "FROM tbl_tenants WHERE id=") {
				if strings.Contains(q, "FOR SHARE") && !templateLocked {
					t.Fatal("wrong lock order")
				}
				return &ticketRows{1, [][]driver.Value{{EncodeApproverTemplateByType(map[string]string{IssueTypeClientAccessApply: binding})}}}, nil
			}
			if strings.Contains(q, "FROM tbl_approver_templates") {
				templateLocked = strings.Contains(q, "FOR SHARE")
				row := clientTemplateRow()
				if args[0].Value == "local" {
					row[0], row[1], row[10] = "local", "A", "tenant"
				}
				return &ticketRows{11, [][]driver.Value{row}}, nil
			}
			return other(q, args)
		}
		db := m.store(t)
		tpl, err := db.ClientApplyTemplate(t.Context(), "A")
		if err != nil {
			t.Fatal(err)
		}
		flow.TemplateID = tpl.ID
		binding = tc.live
		err = db.CreateClientApplication(t.Context(), it, a, flow, tpl)
		ok := tc.preview == tc.live
		if ok != (err == nil) || ok != m.committed || !templateLocked {
			t.Fatal(tc, err, m.writes)
		}
		if ok && (it.AssignedTo != "reviewer" || !strings.Contains(it.ApprovalFlow, `"template_id":"local"`)) {
			t.Fatal("tenant snapshot missing")
		}
	}
}

// 用内存回调记录事务写入，没有外部驱动、连接串或真实授权。
func clientTestIssue(t *testing.T) (*Issue, *ApprovalFlow) {
	t.Helper()
	defaults, _ := ClientDefaults()
	snapshot, _ := json.Marshal(ClientApplication{UserID: "u", Version: 1, Days: 30, Reason: "query", Defaults: defaults, ReviewerIDs: []string{"r"}, ReviewedAt: []string{""}, Recipients: map[string]string{"email": "digest"}})
	flow := &ApprovalFlow{TemplateID: "tpl", TemplateName: "全局", Stages: []ApprovalFlowStage{{Title: "复核", Approvers: []string{"reviewer"}, Assignee: "reviewer"}}}
	raw, _ := EncodeApprovalFlow(flow)
	return &Issue{ID: "i", TicketNo: "T1", TenantID: "A", Submitter: "applicant", AssignedTo: "reviewer", Status: StatusPending, IssueType: IssueTypeClientAccessApply, SQLContent: string(snapshot), ApprovalFlow: raw}, flow
}

func clientRecorder(t *testing.T, it *Issue, conflict string) *approverRecorder {
	t.Helper()
	m := &approverRecorder{}
	m.query = func(q string, args []driver.NamedValue) (driver.Rows, error) {
		row := func(values ...driver.Value) driver.Rows { return &ticketRows{len(values), [][]driver.Value{values}} }
		switch {
		case strings.Contains(q, "SELECT status,approval_flow"):
			if !strings.Contains(q, "FOR UPDATE") {
				t.Fatal("missing issue lock")
			}
			return row(it.Status, it.ApprovalFlow, it.AssignedTo, it.SQLContent), nil
		case strings.Contains(q, "SELECT sql_content,execute_result"):
			return row(it.SQLContent, it.ExecuteResult), nil
		case strings.Contains(q, "FROM tbl_users"):
			disabled := 0
			if conflict == "disabled" {
				disabled = 1
			}
			return row(disabled, 0, "", ""), nil
		case strings.Contains(q, "FROM tbl_global_args"):
			return row(fmt.Sprint(conflict != "off")), nil
		case strings.Contains(q, "FROM tbl_tenants WHERE id="):
			if !strings.Contains(q, "FOR SHARE") || args[0].Value != it.TenantID {
				t.Fatal("must lock the application tenant")
			}
			return row("{}"), nil
		case strings.Contains(q, "FROM tbl_tenant_members"):
			if conflict == "left" {
				return &ticketRows{width: 1}, nil
			}
			return row(`["role"]`), nil
		case strings.Contains(q, "FROM tbl_roles"):
			return row("operator"), nil
		case strings.Contains(q, "FROM tbl_role_menus"):
			if conflict == "lost" {
				return &ticketRows{width: 1}, nil
			}
			return row(1), nil
		case strings.Contains(q, "SELECT ticket_no,tenant_id"):
			if strings.Contains(q, "AND tenant_id=") || args[2].Value != "u" {
				t.Fatal("pending check must use stable user across tenants")
			}
			if conflict == "pending" {
				return row("T2", "B"), nil
			}
			return &ticketRows{width: 2}, nil
		case strings.Contains(q, "FROM tbl_client_access_grants"):
			if args[0].Value != "u" || !strings.Contains(q, "status='active'") {
				t.Fatal("unexpected grant filter")
			}
			expires := "2001-01-01T00:00:00Z"
			if conflict == "manual" || conflict == "existing" {
				expires = "2099-09-30T00:00:00Z"
			}
			return row("manual", expires, "then", "192.0.2.1", 4, 65, "A", "query", "A"), nil
		case strings.Contains(q, "FROM tbl_system_notices"):
			return &ticketRows{width: 1}, nil
		case strings.Contains(q, "FROM tbl_approver_templates"):
			if !strings.Contains(q, "FOR SHARE") {
				t.Fatal(q)
			}
			return row(clientTemplateRow()...), nil
		}
		return nil, fmt.Errorf("unexpected query %s", q)
	}
	return m
}

func TestClientApplyCreate(t *testing.T) {
	for _, tc := range []string{"ok", "pending", "manual", "changed"} {
		it, f := clientTestIssue(t)
		a, _, _ := ParseClientApplication(it)
		tpl := &ApproverTemplate{ID: "tpl", Scope: "global", Name: "全局", IssueType: IssueTypeClientAccessApply, CreatedBy: "admin", AdminCreated: true, Stages: []ApproverStage{{Title: "复核", Approvers: []string{"reviewer"}}}}
		if tc == "changed" {
			tpl.Name = "旧版"
		}
		m := clientRecorder(t, it, tc)
		err := m.store(t).CreateClientApplication(t.Context(), it, a, f, tpl)
		if tc != "ok" {
			if err == nil || m.committed || !m.rolledBack {
				t.Fatalf("%s should roll back: %v", tc, err)
			}
		} else if err != nil || !m.committed || len(m.writes) != 3 || !strings.Contains(m.writes[2], "INSERT INTO tbl_issues") {
			t.Fatal(err, m.writes)
		}
	}
}

func TestClientApplyAdminFourStages(t *testing.T) {
	it, _ := clientTestIssue(t)
	a, _, _ := ParseClientApplication(it)
	it.Submitter, it.AssignedTo = "admin", "admin"
	var err error
	a.Defaults, a.CustomSources, err = ClientApplySettings("192.0.2.19, 10.18.2.5/16")
	if err != nil {
		t.Fatal(err)
	}
	a.ReviewerIDs, a.ReviewedAt = nil, nil
	tpl := &ApproverTemplate{ID: "tpl", Scope: "global", Name: "全局", IssueType: IssueTypeClientAccessApply, CreatedBy: "admin", AdminCreated: true}
	f := &ApprovalFlow{TemplateID: tpl.ID, TemplateName: tpl.Name}
	for _, title := range []string{"安全员", "dba", "运维", "主管"} {
		tpl.Stages = append(tpl.Stages, ApproverStage{Title: title, Approvers: []string{"admin"}})
		f.Stages = append(f.Stages, ApprovalFlowStage{Title: title, Approvers: []string{"admin"}, Assignee: "admin"})
		a.ReviewerIDs = append(a.ReviewerIDs, a.UserID)
		a.ReviewedAt = append(a.ReviewedAt, "")
	}
	m := clientRecorder(t, it, "")
	query := m.query
	m.query = func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "FROM tbl_approver_templates") {
			row := clientTemplateRow()
			stages, err := json.Marshal(tpl.Stages)
			if err != nil {
				t.Fatal(err)
			}
			row[3] = string(stages)
			return &ticketRows{width: 11, data: [][]driver.Value{row}}, nil
		}
		return query(q, args)
	}
	if err := m.store(t).CreateClientApplication(t.Context(), it, a, f, tpl); err != nil || !m.committed || !a.AdminSelfReview {
		t.Fatal("admin application", err)
	}
	for i := range f.Stages {
		if !clientTodoVisible(a.UserID, "admin", it.AssignedTo, it.Submitter, it.SQLContent) || clientTodoVisible("other", "admin", it.AssignedTo, it.Submitter, it.SQLContent) {
			t.Fatal("incorrect todo", i)
		}
		tracked, ok := clientDashboardTodo(it, DashboardFilter{ViewerID: a.UserID, ClientTracking: &ClientTodoScope{TenantID: it.TenantID}}, "admin")
		if !ok || tracked.CanApprove == nil || !*tracked.CanApprove || tracked.ClientView != "review" {
			t.Fatal("self review must be one actionable todo", i, tracked)
		}
		current, next, err := ParseClientApplication(it)
		if err != nil || next.Current != i || current.ReviewedAt[i] != "" {
			t.Fatal("wrong stage", i, err)
		}
		old := *it
		next.Stages[i].ApprovedBy = "admin"
		if i+1 < len(f.Stages) {
			next.Current++
		}
		step := clientRecorder(t, it, "")
		r, raw, err := step.store(t).SaveClientReview(t.Context(), it, TicketReviewActor{UserID: a.UserID, Username: "admin", TenantID: it.TenantID}, next, "")
		if err != nil || !step.committed {
			t.Fatal("cannot approve", i, err)
		}
		if i < 3 {
			if len(step.writes) != 1 || r.GrantID != "" || raw != "" {
				t.Fatal("issued before final review")
			}
		} else {
			if len(step.writes) != 4 || raw == "" || r.Delivery != ClientDeliveryPending || step.args[2][2].Value != r.GrantID {
				t.Fatal("not issued exactly once")
			}
			sources := step.args[1][8].Value.(string)
			if sources != "192.0.2.19\n10.18.0.0/16\n61.49.49.50\n10.110.0.0/16" || clientaccess.SourceAllows(sources, "203.0.113.19") {
				t.Fatal(sources)
			}
			for _, ip := range []string{"192.0.2.19", "10.18.2.1", "61.49.49.50", "10.110.9.1"} {
				if !clientaccess.SourceAllows(sources, ip) {
					t.Fatal("source excluded", ip)
				}
			}
		}
		update := step.args[len(step.args)-1]
		it.Status, it.AssignedTo, it.ApprovalFlow, it.SQLContent, it.ExecuteResult = update[0].Value.(string), update[1].Value.(string), update[2].Value.(string), update[3].Value.(string), update[6].Value.(string)
		after, _, err := ParseClientApplication(it)
		if err != nil || after.ReviewedAt[i] == "" {
			t.Fatal("missing review timestamp", i, err)
		}
		replay := clientRecorder(t, it, "")
		_, raw, err = replay.store(t).SaveClientReview(t.Context(), &old, TicketReviewActor{UserID: a.UserID, Username: "admin", TenantID: it.TenantID}, next, "")
		if raw != "" || len(replay.writes) != 0 || !errors.Is(err, ErrClientReviewChanged) {
			t.Fatal("replayed stage", i, err)
		}
	}
	if it.Status != StatusExecuted || clientTodoVisible(a.UserID, "admin", it.AssignedTo, it.Submitter, it.SQLContent) {
		t.Fatal("completed ticket still pending")
	}
}

func TestClientApplySelfReviewLimits(t *testing.T) {
	for _, tc := range []struct {
		name, actorID, assignee string
		allow                   bool
	}{
		{"admin", "u", "admin", false}, {"operator", "u", "operator", true}, {"admin", "other", "admin", true}, {"admin", "u", "other", true},
	} {
		it, f := clientTestIssue(t)
		a, _, _ := ParseClientApplication(it)
		it.Submitter, it.AssignedTo = tc.name, tc.assignee
		a.AdminSelfReview, a.ReviewerIDs[0] = tc.allow, tc.actorID
		f.Stages[0].Assignee = tc.assignee
		f.Stages[0].Approvers = []string{tc.assignee}
		it.ApprovalFlow, _ = EncodeApprovalFlow(f)
		data, _ := json.Marshal(a)
		it.SQLContent = string(data)
		if _, _, err := ParseClientApplication(it); err == nil || clientTodoVisible(tc.actorID, tc.assignee, tc.assignee, tc.name, it.SQLContent) {
			t.Fatal(tc)
		}
	}
	it, f := clientTestIssue(t)
	a, _, _ := ParseClientApplication(it)
	a.Defaults.Sources = "192.0.2.1"
	data, _ := json.Marshal(a)
	it.SQLContent = string(data)
	f.Stages[0].ApprovedBy = "reviewer"
	m := clientRecorder(t, it, "")
	_, raw, err := m.store(t).SaveClientReview(t.Context(), it, TicketReviewActor{UserID: "r", Username: "reviewer", TenantID: it.TenantID}, f, "")
	if err == nil || raw != "" || !m.rolledBack {
		t.Fatal("source override allowed")
	}
}

func TestClientApplyActivePATCount(t *testing.T) {
	const past = "2001-01-01T00:00:00Z"
	const future = "2099-01-01T00:00:00Z"
	// 授权有效时，吊销最后一枚令牌只应清除提醒。
	var rows [][]driver.Value
	db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if !strings.Contains(q, "g.id=p.grant_id AND g.user_id=p.user_id") ||
			!strings.Contains(q, "WHERE p.user_id=$1 AND g.status=$2") ||
			len(args) != 2 || args[0].Value != "admin-id" || args[1].Value != "active" ||
			strings.Contains(q, "token_hash") || strings.Contains(q, "token_prefix") {
			t.Fatal("must read only the applicant's token and grant status", q)
		}
		return &ticketRows{width: 3, data: rows}, nil
	})
	check := func(want int) {
		t.Helper()
		n, err := db.ClientApplyActivePATCount(t.Context(), "admin-id")
		if err != nil || n != want {
			t.Fatalf("want %d active, got %d, err %v", want, n, err)
		}
	}
	check(0)
	rows = [][]driver.Value{
		{"", future, future},   // 有效
		{"", "", ""},           // 无到期时间
		{past, future, future}, // 已吊销
		{"", past, future},     // 令牌已过期
		{"", future, past},     // 授权已过期
	}
	check(2)
	rows[0][0] = past
	check(1)
	rows[1][0] = past
	check(0)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := db.ClientApplyActivePATCount(ctx, "admin-id"); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled request should not report zero active tokens", err)
	}
}

func TestClientApplyWithExistingGrant(t *testing.T) {
	for _, tc := range []string{"unchanged", "changed", "revoked", "expired"} {
		t.Run(tc, func(t *testing.T) {
			it, f := clientTestIssue(t)
			m := clientRecorder(t, it, "existing")
			db := m.store(t)
			a, _, _ := ParseClientApplication(it)
			grants, err := db.ClientApplyGrants(t.Context(), a.UserID)
			if err != nil || len(grants) != 1 || grants[0].ExpiresAt != "2099-09-30T00:00:00Z" {
				t.Fatal("preview", err)
			}
			a.ExistingGrants = grants
			tpl := &ApproverTemplate{ID: "tpl", Scope: "global", Name: "全局", IssueType: IssueTypeClientAccessApply, CreatedBy: "admin", AdminCreated: true, Stages: []ApproverStage{{Title: "复核", Approvers: []string{"reviewer"}}}}
			if err := db.CreateClientApplication(t.Context(), it, a, f, tpl); err != nil || !m.committed || len(m.writes) != 3 || !strings.Contains(m.writes[2], "INSERT INTO tbl_issues") {
				t.Fatal("existing grant must not prevent ticket submission", err)
			}
			snapshot, _, err := ParseClientApplication(it)
			if err != nil || len(snapshot.ExistingGrants) != 1 || snapshot.ExistingGrants[0] != grants[0] || strings.Contains(it.SQLContent, "192.0.2.1") {
				t.Fatal("missing or excessive grant data in ticket")
			}
			review := clientRecorder(t, it, "existing")
			switch tc {
			case "changed":
				snapshot.ExistingGrants[0].Fingerprint = "old"
			case "expired", "revoked":
				review = clientRecorder(t, it, "")
				if tc == "expired" {
					snapshot.ExistingGrants[0].ExpiresAt = "2001-01-01T00:00:00Z"
				}
			}
			data, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			it.SQLContent = string(data)
			f.Stages[0].ApprovedBy = "reviewer"
			r, raw, err := review.store(t).SaveClientReview(t.Context(), it, TicketReviewActor{UserID: "r", Username: "reviewer", TenantID: it.TenantID}, f, "")
			if tc == "changed" || tc == "revoked" {
				if err == nil || !review.rolledBack || raw != "" || len(review.writes) != 1 {
					t.Fatal("unexpected grant change must block issuance", err)
				}
				return
			}
			if err != nil || !review.committed || len(review.writes) != 4 || r.GrantID != clientGrantPrefix+it.ID ||
				!strings.Contains(review.writes[1], "INSERT INTO tbl_client_access_grants") || !strings.Contains(review.writes[2], "INSERT INTO tbl_client_pats") ||
				review.args[2][2].Value != r.GrantID || raw == "" || r.Delivery != ClientDeliveryPending {
				t.Fatal("new grant and PAT must be independent", err)
			}
		})
	}
}

func TestClientApplyManualTokenKeepsManualLimits(t *testing.T) {
	db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if !strings.Contains(q, "FROM tbl_client_access_grants") || args[0].Value != "u" {
			t.Fatal(q)
		}
		return &ticketRows{14, [][]driver.Value{
			{"client-apply-i", "u", "A", "query", "", "r", "active", "", "10.110.0.0/16", 0, 0, "", "later", "later"},
			{"manual", "u", "A", "query", "", "r", "active", "", "192.0.2.1", 4, 65, "A", "then", "then"},
		}}, nil
	})
	g, err := db.ActiveClientAccessGrantForUser("u")
	if err != nil || g == nil || !g.FromClientApplication() {
		t.Fatal("latest grant missing", err)
	}
	g, err = db.ActiveManualClientAccessGrantForUser("u")
	if err != nil || g == nil || g.ID != "manual" || g.SourceCIDRs != "192.0.2.1" || g.QueryConcurrency != 4 || g.QueryTimeoutSec != 65 || g.AllowedTenants != "A" {
		t.Fatal("manual token inherited the new grant", err)
	}
}

func TestClientApplyFinalReview(t *testing.T) {
	for _, tc := range []string{"ok", "manual", "off", "disabled", "pending", "lost", "left", "grant", "pat", "issue", "replay", "canceled"} {
		t.Run(tc, func(t *testing.T) {
			it, f := clientTestIssue(t)
			f.Stages[0].ApprovedBy = "reviewer"
			m := clientRecorder(t, it, tc)
			m.fail = map[string]string{"grant": "INSERT INTO tbl_client_access_grants", "pat": "INSERT INTO tbl_client_pats", "issue": "UPDATE tbl_issues"}[tc]
			if tc == "replay" {
				it.Status = StatusExecuted
				it.ExecuteResult = `{"grant_id":"client-apply-i","token_id":"client-pat-i","delivery":"sent"}`
			}
			if tc == "canceled" {
				it.Status = StatusCanceled
			}
			r, raw, err := m.store(t).SaveClientReview(t.Context(), it, TicketReviewActor{UserID: "r", Username: "reviewer", TenantID: it.TenantID}, f, "")
			if tc == "replay" {
				if !errors.Is(err, ErrClientReviewChanged) || raw != "" || len(m.writes) != 0 || r.Delivery != "" {
					t.Fatal("replay triggered a write", err)
				}
				return
			}
			if tc != "ok" {
				if err == nil || m.committed || !m.rolledBack || raw != "" || r.TokenID != "" {
					t.Fatal("unsafe finalization", err)
				}
				return
			}
			if err != nil || !m.committed || raw == "" || r.Delivery != "pending" || len(m.writes) != 4 {
				t.Fatal("final review", err, m.writes)
			}
			grant, pat, issue := m.args[1], m.args[2], m.args[3]
			if grant[1].Value != "u" || grant[5].Value != "reviewer" || grant[3].Value != "query" || grant[9].Value != int64(0) || grant[10].Value != int64(0) || grant[11].Value != "" {
				t.Fatal("grant defaults")
			}
			if pat[1].Value != "u" || pat[2].Value != grant[0].Value || pat[5].Value != HashClientPAT(raw) || pat[6].Value != "query" || pat[7].Value != "mcp" || pat[8].Value != grant[4].Value || pat[0].Value != r.TokenID {
				t.Fatal("wrong PAT binding")
			}
			start, _ := time.Parse(time.RFC3339, r.IssuedAt)
			end, _ := time.Parse(time.RFC3339, r.ExpiresAt)
			if end.Sub(start) != 30*24*time.Hour || issue[0].Value != "executed" || strings.Contains(fmt.Sprint(m.args), raw) {
				t.Fatal("wrong expiry or exposed token")
			}
		})
	}
}

func TestClientApplyStageReplayAndReject(t *testing.T) {
	for _, tc := range []string{"first", "reject", "stale", "cancel"} {
		it, f := clientTestIssue(t)
		a, _, _ := ParseClientApplication(it)
		a.ReviewerIDs = append(a.ReviewerIDs, "r")
		a.ReviewedAt = append(a.ReviewedAt, "")
		b, _ := json.Marshal(a)
		it.SQLContent = string(b)
		f.Stages = append(f.Stages, ApprovalFlowStage{Title: "第二级", Assignee: "reviewer"})
		it.ApprovalFlow, _ = EncodeApprovalFlow(f)
		m := clientRecorder(t, it, "")
		db := m.store(t)
		if tc == "cancel" {
			if err := db.CancelClientApplication(t.Context(), it, "超时"); err != nil || len(m.writes) != 1 || !strings.Contains(m.writes[0], "AND status='pending'") {
				t.Fatal(err)
			}
			continue
		}
		reason, want := "", StatusPending
		if tc == "reject" {
			f.RejectedBy = "reviewer"
			f.RejectedTitle = f.Stages[0].Title
			reason = "退回"
			want = StatusRejected
		} else {
			f.Current = 1
			f.Stages[0].ApprovedBy = "reviewer"
		}
		stale := *it
		if tc == "stale" {
			it.ApprovalFlow, _ = EncodeApprovalFlow(f)
		}
		_, raw, err := db.SaveClientReview(t.Context(), &stale, TicketReviewActor{UserID: "r", Username: "reviewer", TenantID: it.TenantID}, f, reason)
		if tc == "stale" {
			if !errors.Is(err, ErrClientReviewChanged) || len(m.writes) != 0 {
				t.Fatal("stale review accepted")
			}
		} else if err != nil || raw != "" || len(m.writes) != 1 || m.args[0][0].Value != want {
			t.Fatal(err, m.writes)
		}
	}
}

func TestClientApplyDeliveryRecovery(t *testing.T) {
	for _, tc := range []string{"sent", "recent", "timeout", "failed", "mark", "revoke-error"} {
		it, _ := clientTestIssue(t)
		r := ClientApplyResult{GrantID: "client-apply-i", TokenID: "client-pat-i", IssuedAt: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), Delivery: "unknown"}
		state := "timeout"
		switch tc {
		case "sent":
			r.Delivery = "sent"
		case "recent":
			r.IssuedAt = time.Now().UTC().Format(time.RFC3339)
		case "failed", "revoke-error":
			state = "failed"
		case "mark":
			state = "sent"
		}
		b, _ := json.Marshal(r)
		it.ExecuteResult = string(b)
		m := clientRecorder(t, it, "")
		if tc == "revoke-error" {
			m.fail = "UPDATE tbl_client_pats"
		}
		err := m.store(t).FinishClientDelivery(t.Context(), it.ID, state, nil)
		switch tc {
		case "sent", "recent":
			if err != nil || len(m.writes) != 0 {
				t.Fatal("unexpected recovery", err)
			}
		case "mark":
			if err != nil || len(m.writes) != 1 || !strings.Contains(m.writes[0], "UPDATE tbl_issues") {
				t.Fatal(err)
			}
		case "revoke-error":
			if err == nil || m.committed || !m.rolledBack || len(m.writes) != 1 {
				t.Fatal("revoke failure misreported")
			}
		default:
			if err != nil || !m.committed || len(m.writes) != 2 || !strings.Contains(m.writes[0], "WHERE id=$2 AND grant_id=$3 AND user_id=$4") || m.args[0][1].Value != r.TokenID || m.args[0][2].Value != r.GrantID || m.args[0][3].Value != "u" {
				t.Fatal("unsafe revocation", err, m.writes)
			}
		}
	}
}

func TestClientApplyDirectorySync(t *testing.T) {
	for _, tc := range []struct {
		matched  string
		verified bool
	}{{"", false}, {"verified@example.invalid", true}} {
		m := &approverRecorder{query: func(string, []driver.NamedValue) (driver.Rows, error) {
			return &ticketRows{1, [][]driver.Value{{`{"lark_email":"old@example.invalid"}`}}}, nil
		}}
		db := m.store(t)
		if err := db.SetUserLarkIdentity("u", "uid", "oid", tc.matched, time.Now()); err != nil {
			t.Fatal(err)
		}
		var p UserProfile
		if json.Unmarshal([]byte(m.args[0][0].Value.(string)), &p) != nil || p.LarkEmailVerified != tc.verified {
			t.Fatal("email verification mismatch")
		}
	}
}

func TestClientApplyManualGrantCompatibility(t *testing.T) {
	m := &approverRecorder{query: func(string, []driver.NamedValue) (driver.Rows, error) {
		return &ticketRows{1, [][]driver.Value{{"false"}}}, nil
	}}
	db := m.store(t)
	g := &ClientAccessGrant{UserID: "u", SourceCIDRs: "192.0.2.1", QueryConcurrency: 4, QueryTimeoutSec: 65, AllowedTenants: "A,B"}
	if err := db.CreateClientAccessGrant(g); err != nil {
		t.Fatal(err)
	}
	if g.FromClientApplication() || len(m.writes) != 2 || !strings.Contains(m.writes[0], "pg_advisory_xact_lock") || m.args[0][0].Value != "client-access/u" || !strings.Contains(m.writes[1], "INSERT INTO tbl_client_access_grants") || g.QueryConcurrency != 4 || g.QueryTimeoutSec != 65 || g.AllowedTenants != "A,B" {
		t.Fatal("manual grant changed")
	}
	pat := &ClientPAT{UserID: "u", GrantID: g.ID, ClientType: "cli", Name: "manual"}
	if err := db.CreateClientPAT(pat, "mock-pat-value-long-enough"); err != nil || len(m.writes) != 3 || pat.ClientType != "cli" || pat.ID == "" || pat.TokenHash != HashClientPAT("mock-pat-value-long-enough") {
		t.Fatal("manual signing changed", err)
	}
}

func TestClientApplyGlobalUnique(t *testing.T) {
	m := &approverRecorder{}
	m.query = func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "FROM tbl_users WHERE username="):
			return &ticketRows{12, [][]driver.Value{{"id", "reviewer", "name", "role", "", "", "local", "", 0, 0, "", ""}}}, nil
		case strings.Contains(q, "SELECT EXISTS(SELECT 1 FROM tbl_approver_templates"):
			if len(m.writes) != 1 || !strings.Contains(m.writes[0], "pg_advisory_xact_lock") || args[0].Value != IssueTypeClientAccessApply {
				t.Fatal("uniqueness not serialized")
			}
			return &ticketRows{1, [][]driver.Value{{true}}}, nil
		default:
			return &ticketRows{width: 1}, nil
		}
	}
	tpl := &ApproverTemplate{Name: "New", IssueType: IssueTypeClientAccessApply, Stages: []ApproverStage{{Title: "审核", Approvers: []string{"reviewer"}}}}
	_, err := m.store(t).ChangeGlobalApproverTemplate(t.Context(), "admin-id", "admin", "", tpl)
	if err == nil || !strings.Contains(err.Error(), "已有全局") || !m.rolledBack || m.committed {
		t.Fatal("global conflict not rejected", err)
	}
}

func TestClientApplyTodo(t *testing.T) {
	it, _ := clientTestIssue(t)
	if !clientTodoVisible("r", "reviewer", it.AssignedTo, it.Submitter, it.SQLContent) || clientTodoVisible("new-id", "reviewer", it.AssignedTo, it.Submitter, it.SQLContent) || clientTodoVisible("admin", "admin", it.AssignedTo, it.Submitter, it.SQLContent) {
		t.Fatal("wrong todo visibility")
	}
}

func TestClientApplyTrackedTodos(t *testing.T) {
	it, flow := clientTestIssue(t)
	it.Submitter = "admin"
	flow.Stages = append(flow.Stages, ApprovalFlowStage{Title: "dba", Assignee: "admin", Approvers: []string{"admin"}})
	a := ClientApplication{Version: 1, UserID: "u", Days: 90, Reason: "private-data", ReviewerIDs: []string{"r", "u"}, ReviewedAt: []string{"", ""}, AdminSelfReview: true}
	for _, tc := range []struct {
		uid, name, tenant string
		stage             int
		readOnly          bool
		view              string
	}{
		{"u", "admin", "A", 0, false, "submitted"},
		{"r", "reviewer", "B", 0, false, "review"},
		{"u", "admin", "A", 1, false, "review"},
		{"r", "reviewer", "A", 1, false, ""},
		{"u", "admin", "A", 0, true, "read_only"},
		{"u", "admin", "A", 1, true, "read_only"},
		{"r", "reviewer", "A", 0, true, "read_only"},
		{"u", "admin", "B", 0, true, ""},
		{"other", "admin", "A", 1, false, ""},
		{"r", "other", "A", 0, false, ""},
	} {
		flow.Current = tc.stage
		a.ReviewedAt[0] = ""
		if tc.stage == 1 {
			a.ReviewedAt[0] = "done"
		}
		snap, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := EncodeApprovalFlow(flow)
		if err != nil {
			t.Fatal(err)
		}
		row := []driver.Value{it.ID, it.TicketNo, it.IssueType, "", "", "", string(snap), "客户端访问申请", StatusPending, it.Submitter, flow.Stages[tc.stage].Assignee, "", "", "", "", "", "", "", it.TenantID, raw}
		db := mockTicketStore(t, false, func(query string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "FROM tbl_issues i"):
				if !strings.Contains(query, "i.approval_flow") || args[len(args)-1].Value != StatusPending {
					t.Fatal(query, args)
				}
				if !tc.readOnly && (len(args) != 6 || args[3].Value != tc.name || args[0].Value != tc.tenant) {
					t.Fatal(query, args)
				}
				return &ticketRows{width: len(row), data: [][]driver.Value{row, row}}, nil
			case strings.Contains(query, "FROM tbl_migration_tasks"):
				return &ticketRows{width: 1}, nil
			default:
				t.Fatal("unexpected query", query)
				return nil, errors.New("unexpected query")
			}
		})
		f := DashboardFilter{TenantID: tc.tenant, ViewerID: tc.uid, IssueType: it.IssueType, ClientTracking: &ClientTodoScope{TenantID: tc.tenant, ReadOnly: tc.readOnly}}
		if tc.readOnly {
			f.TenantID = "" // 平台汇总不改变真实工作租户
		}
		p, err := db.DashboardTodosContext(t.Context(), f, tc.name, 1, 10, true, true)
		if err != nil {
			t.Fatal(err)
		}
		if tc.view == "" {
			if p.Total != 0 || p.Pending != 0 || len(p.List) != 0 {
				t.Fatal(tc, p)
			}
			continue
		}
		if p.Total != 1 || len(p.List) != 1 || p.List[0].ClientView != tc.view || p.List[0].CanApprove == nil || *p.List[0].CanApprove != (tc.view == "review") || (p.Pending == 1) != (tc.view == "review") {
			t.Fatal(tc, p)
		}
		encoded, err := json.Marshal(p.List)
		if err != nil || strings.Contains(string(encoded), "private-data") || !strings.Contains(string(encoded), `"can_approve":`) {
			t.Fatal(err, string(encoded))
		}
	}
}

func TestClientApplyTodoCompatibility(t *testing.T) {
	it, _ := clientTestIssue(t)
	if _, ok := clientDashboardTodo(it, DashboardFilter{ViewerID: "u"}, "applicant"); ok {
		t.Fatal("legacy owner tracking")
	}
	old, ok := clientDashboardTodo(it, DashboardFilter{ViewerID: "r"}, "reviewer")
	if !ok || old.CanApprove != nil || old.ClientView != "" {
		t.Fatal(old)
	}
	tracked, _ := clientDashboardTodo(it, DashboardFilter{ViewerID: "u", ClientTracking: &ClientTodoScope{TenantID: "A"}}, "applicant")
	todos := []DashboardTodo{tracked, {ID: "ddl"}, {ID: "migration"}, {ID: "dml"}, {ID: "dql"}, {ID: "resource_apply"}}
	for page, want := range []int{2, 2, 2, 0} {
		got := paginateTodos(todos, page+1, 2)
		if got.Total != 6 || got.Pending != 5 || len(got.List) != want {
			t.Fatal(page, got)
		}
	}
}

func TestClientApplyNoDirectGlobalBindings(t *testing.T) {
	m := &approverRecorder{query: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "FROM tbl_approver_templates") {
			return approverRow("new", "global", "", IssueTypeClientAccessApply), nil
		}
		return &ticketRows{2, [][]driver.Value{{"A", "{}"}}}, nil
	}}
	req := ApproverBinding{WriteByType: true, ByType: map[string]string{IssueTypeClientAccessApply: "new"}}
	err := m.store(t).SaveApproverBindings(t.Context(), "tbl_tenants", "A", []string{"A"}, req, ApproverBindingActor{Username: "admin", Admin: true})
	if err == nil || len(m.writes) != 0 || !m.rolledBack {
		t.Fatal("direct global binding allowed")
	}
}
