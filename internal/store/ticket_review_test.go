package store

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestTicketReviewIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, whitelist string
		dba             bool
		disabled        int
		want            TicketReviewRole
	}{
		{"admin", "admin", true, 0, ReviewBuiltinAdmin}, {"Reviewer", "a,reviewer", true, 0, ReviewWhitelist},
		{"ops", "", true, 0, ReviewDBA}, {"ops", "", false, 0, ""}, {"admin", "", true, 1, ""}, {"tenant_admin", "", false, 0, ""},
	} {
		db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if len(args) != 7 || args[0].Value != "id" || args[1].Value != tc.name || args[2].Value != ArgIssueGlobalApproverWhitelist || args[3].Value != DBATenantCode || args[6].Value != "B" {
				t.Fatal(args)
			}
			for _, s := range []string{"t.status=$5", "m.status=$6", "w.status=$5", "u.id=$1 AND u.username=$2"} {
				if !strings.Contains(q, s) {
					t.Fatal(q)
				}
			}
			return &ticketRows{6, [][]driver.Value{{tc.disabled, 0, "", "", tc.whitelist, tc.dba}}}, nil
		})
		a := TicketReviewActor{UserID: "id", Username: tc.name, TenantID: "B", Impersonating: true}
		got := db.TicketReviewRole(t.Context(), a)
		if got != tc.want || got.CanReviewClient(a, "id", tc.name) != (tc.want == ReviewBuiltinAdmin) {
			t.Fatal(tc, got)
		}
	}
}

func TestTicketReviewProxyTransaction(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		role                    TicketReviewRole
		self, reject, imp, deny bool
	}{
		{"admin", ReviewBuiltinAdmin, true, false, true, false},
		{"other", ReviewWhitelist, false, false, false, false},
		{"other", ReviewDBA, false, true, true, false},
		{"other", ReviewWhitelist, true, false, true, true},
		{"other", ReviewDBA, true, true, false, true},
		{"revoked", "", false, false, true, true},
		{"reviewer", "", false, false, true, true},
	} {
		it, f := clientTestIssue(t)
		actor := TicketReviewActor{UserID: "actor-id", Username: tc.name, TenantID: "B", Impersonating: tc.imp}
		if tc.self {
			it.Submitter = tc.name
			actor.UserID = "u"
		}
		if tc.name == "reviewer" {
			actor.UserID = "r"
		}
		reason := ""
		if tc.reject {
			reason = "退回"
			f.RejectedBy = tc.name
			f.RejectedTitle = f.Stages[0].Title
		} else {
			f.Stages[0].ApprovedBy = tc.name
		}
		m := clientRecorder(t, it, "")
		original := m.query
		var locked, checked bool
		m.query = func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "FROM tbl_issues") && strings.Contains(q, "FOR UPDATE") {
				locked = true
			}
			if strings.Contains(q, "JOIN tbl_tenants w") {
				if !locked || args[0].Value != actor.UserID || args[1].Value != actor.Username || args[6].Value != "B" {
					t.Fatal("unlocked or wrong identity")
				}
				checked = true
				white := ""
				if tc.role == ReviewWhitelist {
					white = tc.name
				}
				return &ticketRows{6, [][]driver.Value{{0, 0, "", "", white, tc.role == ReviewDBA}}}, nil
			}
			return original(q, args)
		}
		result, raw, err := m.store(t).SaveClientReview(t.Context(), it, actor, f, reason)
		if !checked {
			t.Fatal("permission not rechecked", tc, err)
		}
		if tc.deny {
			if !errors.Is(err, ErrClientReviewForbidden) || !m.rolledBack || len(m.writes) != 0 || raw != "" {
				t.Fatal("unauthorized approval", tc, err)
			}
			continue
		}
		if err != nil || !m.committed {
			t.Fatal(tc, err)
		}
		if tc.reject {
			if len(m.writes) != 1 || raw != "" || result.TokenID != "" || m.args[0][0].Value != StatusRejected {
				t.Fatal("unsafe reject")
			}
		} else if len(m.writes) != 4 || raw == "" || m.args[1][5].Value != actor.Username || m.args[1][1].Value != "u" {
			t.Fatal("incorrect grant attribution")
		}
		saved := m.args[len(m.args)-1]
		var snap ClientApplication
		if json.Unmarshal([]byte(saved[3].Value.(string)), &snap) != nil || len(snap.Reviews) != 1 || snap.ReviewerIDs[0] != "r" || snap.AdminSelfReview {
			t.Fatal("snapshot changed")
		}
		review := snap.Reviews[0]
		if review.Source != string(tc.role) || review.ActorID != actor.UserID || review.Actor != actor.Username || review.Assigned != "reviewer" || review.AssignedID != "r" || review.WorkingTenant != "B" || review.IssueTenant != "A" || review.Reason != reason || review.At == "" || review.Impersonating != tc.imp {
			t.Fatal(review)
		}
		if saved[1].Value != "reviewer" || strings.Contains(saved[3].Value.(string), "adba_pat_") {
			t.Fatal("changed assignee or persisted secret")
		}
		// 另一位审批人已完成该级，旧请求不能再次签发或写入。
		stale := *it
		it.Status = saved[0].Value.(string)
		replay := clientRecorder(t, it, "")
		_, raw, err = replay.store(t).SaveClientReview(t.Context(), &stale, actor, f, reason)
		if !errors.Is(err, ErrClientReviewChanged) || raw != "" || len(replay.writes) > 0 {
			t.Fatal("accepted replay", tc)
		}
	}
}

func TestTicketReviewDelegatedMenu(t *testing.T) {
	all := []Menu{
		{ID: "parent", Enabled: true, Title: "工单申请"},
		{ID: "list", ParentID: "parent", Enabled: true, URN: "um.sidebar.ops-tickets", Path: "/ops/tickets"},
		{ID: "form", ParentID: "parent", Enabled: true, URN: "um.sidebar.ops-client-access-apply"},
		{ID: "home", Enabled: true, URN: "um.sidebar.ops-dashboard", Path: "/ops/dashboard"},
	}
	for _, eligible := range []bool{true, false} {
		access := UserAccess{ticketReviewer: eligible}
		access.addResourceMenus(all, true, true)
		if !eligible && len(access.Menus) > 0 {
			t.Fatal("unrelated menu")
		}
		if eligible {
			var found bool
			for _, n := range access.Menus {
				if n.ID == "parent" && len(n.Children) == 1 && n.Children[0].ID == "list" {
					found = true
				}
			}
			if !found || len(access.Menus) != 2 || len(access.Permissions) != 2 {
				t.Fatal(access)
			}
		}
	}
}

func TestTicketReviewTodoScope(t *testing.T) {
	it, _ := clientTestIssue(t)
	for _, tc := range []struct {
		role           TicketReviewRole
		uid, name      string
		total, pending int
	}{
		{ReviewBuiltinAdmin, "a", "admin", 1, 1}, {ReviewDBA, "d", "dba1", 1, 1}, {ReviewWhitelist, "r", "reviewer", 1, 1},
		{ReviewWhitelist, "u", "applicant", 1, 0}, {"", "r", "reviewer", 0, 0},
	} {
		db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if !strings.Contains(q, "i.issue_type=$1") || strings.Contains(q, "i.tenant_id=") || len(args) != 2 || args[0].Value != it.IssueType || args[1].Value != StatusPending {
				t.Fatal(q, args)
			}
			row := []driver.Value{it.ID, it.TicketNo, it.IssueType, "", "", "", it.SQLContent, "", it.Status, it.Submitter, it.AssignedTo, "", "", "", "", "", "", "", it.TenantID, it.ApprovalFlow}
			return &ticketRows{len(row), [][]driver.Value{row, row}}, nil
		})
		f := DashboardFilter{IssueType: IssueTypeClientAccessApply, ViewerID: tc.uid, ClientTracking: &ClientTodoScope{TenantID: "B", ReadOnly: true, Role: tc.role}}
		page, err := db.DashboardTodosContext(t.Context(), f, tc.name, 1, 10, true, true)
		if err != nil || page.Total != tc.total || page.Pending != tc.pending || len(page.List) != tc.total {
			t.Fatal(tc, page, err)
		}
		if tc.pending == 1 && (page.List[0].ClientView != "review" || !*page.List[0].CanApprove) {
			t.Fatal(page)
		}
	}
}

func TestTicketReviewAllIncludesCDC(t *testing.T) {
	calls := 0
	db := mockTicketStore(t, true, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		calls++
		if strings.Contains(q, "i.issue_type<>") || strings.Contains(q, "i.tenant_id=") || strings.Contains(q, "i.assigned_to=") || args[0].Value != "approved" {
			t.Fatal(q, args)
		}
		if strings.Contains(q, "SELECT COUNT") {
			return &ticketRows{1, [][]driver.Value{{int64(1)}}}, nil
		}
		row := make([]driver.Value, 20)
		for i := range row {
			row[i] = ""
		}
		row[0], row[2], row[16] = "id", IssueTypeCDC, "A"
		return &ticketRows{20, [][]driver.Value{row}}, nil
	})
	rows, n, err := db.ListAllIssueSummaries(t.Context(), "", "approved", "", 10, 0)
	if err != nil || n != 1 || len(rows) != 1 || rows[0].IssueType != IssueTypeCDC || calls != 2 {
		t.Fatal(rows, n, calls, err)
	}
}

func TestTicketReviewSingleTransition(t *testing.T) {
	for _, typ := range []string{IssueTypeMigration, IssueTypeCDC, IssueTypeDDL, IssueTypeDQL, IssueTypeDML} {
		var accepted bool
		db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
			for _, s := range []string{"status='pending'", "scheduled_at=", "approval_flow", "assignee_transfer_history", "current_version_no", "RETURNING id"} {
				if !strings.Contains(q, s) {
					t.Fatal(q)
				}
			}
			if accepted {
				return &ticketRows{width: 1}, nil
			}
			accepted = true
			return &ticketRows{1, [][]driver.Value{{"id"}}}, nil
		})
		it := &Issue{IssueType: typ, Status: StatusPending, ID: "id"}
		if err := db.SaveIssueReview(t.Context(), it, it, StatusApproved, ""); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveIssueReview(t.Context(), it, it, StatusRejected, "退回"); !errors.Is(err, ErrIssueReviewChanged) {
			t.Fatal("duplicate approval", err)
		}
	}
}

func TestTicketReviewMigrationAtomic(t *testing.T) {
	for _, test := range []string{"linked", "standalone", "stale_issue", "stale_task"} {
		m := new(approverRecorder)
		var updates []string
		m.query = func(query string, args []driver.NamedValue) (driver.Rows, error) {
			kind := "issue"
			if strings.Contains(query, "UPDATE tbl_migration_tasks") {
				kind = "task"
				if !strings.Contains(query, "approval_status='pending'") || args[2].Value != "admin" {
					t.Fatal(query, args)
				}
			} else if !strings.Contains(query, "UPDATE tbl_issues") || strings.Contains(query, "?") {
				t.Fatal(query)
			}
			updates = append(updates, kind)
			if test == "stale_"+kind {
				return &ticketRows{width: 1}, nil
			}
			return &ticketRows{1, [][]driver.Value{{"id"}}}, nil
		}
		task := &MigrationTask{ID: "m", IssueID: "i", ApprovalStatus: StatusApproved, ApprovedBy: "admin"}
		it := &Issue{ID: "i", IssueType: IssueTypeMigration, Status: StatusPending}
		if test == "standalone" {
			task.IssueID = ""
			it = nil
		}
		err := m.store(t).SaveMigrationReview(t.Context(), task, it, it)
		expected := map[string]string{"linked": "issue,task", "standalone": "task", "stale_issue": "issue", "stale_task": "issue,task"}
		stale := strings.HasPrefix(test, "stale")
		if strings.Join(updates, ",") != expected[test] || stale != m.rolledBack || stale == m.committed || errors.Is(err, ErrIssueReviewChanged) != stale || (!stale && err != nil) {
			t.Fatal(test, updates, err)
		}
	}
}

func TestTicketReviewProxyKeepsStages(t *testing.T) {
	it, f := clientTestIssue(t)
	a, _, _ := ParseClientApplication(it)
	a.ReviewerIDs = append(a.ReviewerIDs, "r2")
	a.ReviewedAt = append(a.ReviewedAt, "")
	data, _ := json.Marshal(a)
	it.SQLContent = string(data)
	f.Stages = append(f.Stages, ApprovalFlowStage{Title: "终审", Approvers: []string{"alice"}, Assignee: "alice"})
	it.ApprovalFlow, _ = EncodeApprovalFlow(f)
	actor := TicketReviewActor{UserID: "root", Username: "admin", TenantID: "B", Impersonating: true}
	for i := 0; i < 2; i++ {
		stale := *it
		f.Stages[i].ApprovedBy = actor.Username
		f.Current = 1
		rec := clientRecorder(t, it, "")
		original := rec.query
		rec.query = func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "JOIN tbl_tenants w") {
				return &ticketRows{6, [][]driver.Value{{0, 0, "", "", "", false}}}, nil
			}
			return original(q, args)
		}
		if i == 0 {
			f.Stages[1].Assignee = "admin"
			_, _, err := rec.store(t).SaveClientReview(t.Context(), it, actor, f, "")
			if !errors.Is(err, ErrClientReviewChanged) || len(rec.writes) > 0 {
				t.Fatal("forged next assignee")
			}
			f.Stages[1].Assignee = "alice"
		}
		_, raw, err := rec.store(t).SaveClientReview(t.Context(), it, actor, f, "")
		if err != nil || (raw != "") != (i == 1) {
			t.Fatal(i, err)
		}
		row := rec.args[len(rec.args)-1]
		it.Status, it.AssignedTo, it.ApprovalFlow, it.SQLContent = row[0].Value.(string), row[1].Value.(string), row[2].Value.(string), row[3].Value.(string)
		snapshot, flow, err := ParseClientApplication(it)
		if err != nil || len(snapshot.Reviews) != i+1 || flow.Stages[i].ApprovedBy != "admin" || it.AssignedTo != "alice" || lastReviewActor(it) != "admin" {
			t.Fatal("lost stage", err)
		}
		replay := clientRecorder(t, it, "")
		_, _, err = replay.store(t).SaveClientReview(t.Context(), &stale, actor, f, "")
		if !errors.Is(err, ErrClientReviewChanged) || len(replay.writes) > 0 {
			t.Fatal("double approval")
		}
	}
}
