package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

func TestClientApplySelection(t *testing.T) {
	o := clientApplyOptions{Preview: "v", template: &store.ApproverTemplate{ID: "tpl"}, ids: map[string]string{"a": "uid-a", "b": "uid-b", "c": "uid-c"},
		Stages: []store.ApproverStage{{Title: "初审", Approvers: []string{"a"}}, {Title: "终审", Approvers: []string{"b", "c"}}}}
	req := clientApplyRequest{Days: 90, Preview: "v", Reason: "query", Assignees: []string{"", "b"}}
	f, ids, err := o.selection(req)
	if err != nil || len(f.Stages) != 2 || f.Stages[0].Assignee != "a" || f.Stages[1].Assignee != "b" || ids[1] != "uid-b" {
		t.Fatal(err)
	}
	for _, picks := range [][]string{{"", "c"}, {"a"}, {"a", "a"}, {"b", "c"}, {"a", "stranger"}, {"a", "b", "c"}} {
		req.Assignees = picks
		if _, _, err := o.selection(req); err == nil {
			t.Fatal("accepted", picks)
		}
	}
	req.Assignees = nil
	if _, _, err := o.selection(req); err != nil {
		t.Fatal(err)
	}
	for _, days := range []int{0, 91, -1} {
		req.Days = days
		if _, _, err := o.selection(req); err == nil {
			t.Fatal(days)
		}
	}
	req.Days = 30
	req.Preview = "stale"
	if _, _, err := o.selection(req); err == nil {
		t.Fatal("accepted stale preview")
	}
}

func TestClientApplyReviewerOrder(t *testing.T) {
	admin := &store.User{ID: "a", Username: "admin"}
	other := &store.User{ID: "b", Username: "operator", Role: "admin"}
	users := map[string]*store.User{"admin": admin, "operator": other,
		"locked":   {ID: "l", Username: "locked", LockedAt: "then"},
		"disabled": {ID: "d", Username: "disabled", LoginDisabled: true}}
	lookup := func(name string) (*store.User, error) { return users[name], nil }
	tpl := &store.ApproverTemplate{ID: "tpl", Stages: []store.ApproverStage{
		{Title: "安全员", Approvers: []string{"missing,disabled", "locked", "operator", "admin"}},
		{Title: "dba", Approvers: []string{"admin"}},
	}}
	for _, applicant := range []*store.User{admin, other} {
		o := clientApplyOptions{Preview: "v"}
		if err := o.resolveReviewers(applicant, tpl, lookup); err != nil {
			t.Fatal(err)
		}
		flow, ids, err := o.selection(clientApplyRequest{Days: 10, Reason: "test", Preview: "v"})
		if err != nil || len(ids) != 2 || ids[1] != admin.ID || flow.Stages[1].Assignee != "admin" {
			t.Fatal("fixed reviewer", err)
		}
		if (ids[0] == admin.ID) != (applicant == other) {
			t.Fatal("must use first eligible reviewer", ids)
		}
	}
	tpl.Stages[1].Approvers = []string{"operator"}
	o := clientApplyOptions{}
	if err := o.resolveReviewers(other, tpl, lookup); err == nil || len(o.Stages) > 0 || strings.Contains(err.Error(), "dba") {
		t.Fatal("ordinary admin role allowed self-review or exposed partial flow")
	}
}

func TestClientApplySupplyChain(t *testing.T) {
	users := map[string]*store.User{}
	for _, name := range []string{"chenjiachi", "daiyong", "zhanghui", "backup", "other"} {
		users[name] = &store.User{ID: "id-" + name, Username: name}
	}
	users["locked"] = &store.User{ID: "l", Username: "locked", FailedLoginCount: store.MaxFailedLogins}
	users["disabled"] = &store.User{ID: "d", Username: "disabled", LoginDisabled: true}
	users["recreated"] = &store.User{ID: "new", Username: "DAIYONG"}
	lookup := func(name string) (*store.User, error) {
		if name == "broken" {
			return nil, errors.New("sensitive lookup detail")
		}
		return users[name], nil
	}
	var logs bytes.Buffer
	writer := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(writer) })
	for _, tc := range []struct {
		name, applicant, second, code, detail string
	}{
		{"only self", "daiyong", "daiyong", "review_self_only", "stage=2 total=1 self=1"},
		{"extra level", "daiyong", "daiyong", "review_self_only", "stage=2 total=1 self=1"},
		{"locked backup", "daiyong", "daiyong,locked", "review_self_only", "self=1 missing=0 disabled=0 locked=1"},
		{"none active", "daiyong", "gone,disabled,locked,recreated", "review_unavailable", "self=0 missing=1 disabled=1 locked=1 invalid=1"},
		{"read error", "daiyong", "daiyong,broken", "review_read_failed", "stage=2 total=2"},
		{"first node", "chenjiachi", "daiyong", "review_self_only", "stage=1 total=1 self=1"},
		{"last node", "zhanghui", "daiyong", "review_self_only", "stage=3 total=1 self=1"},
		{"same level", "daiyong", "daiyong,backup", "", "backup"},
		{"original priority", "other", "daiyong,backup", "", "daiyong"},
		{"single reviewer", "other", "daiyong", "", "daiyong"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs.Reset()
			tpl := &store.ApproverTemplate{ID: "local", Scope: "tenant", TenantID: "supply", Name: "ai-supply", Stages: []store.ApproverStage{
				{Title: "DBA", Approvers: []string{"chenjiachi"}},
				{Title: "一级审批", Approvers: []string{tc.second}},
				{Title: "部门领导", Approvers: []string{"zhanghui"}},
			}}
			if tc.name == "extra level" {
				tpl.Stages = append(tpl.Stages, store.ApproverStage{Title: "额外审核", Approvers: []string{"backup"}})
			}
			var o clientApplyOptions
			err := o.resolveReviewers(users[tc.applicant], tpl, lookup)
			req := clientApplyRequest{Reason: "查询数据库", Days: 90, Preview: "version"}
			if tc.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				o.Preview = req.Preview
				f, ids, err := o.selection(req)
				if err != nil || len(f.Stages) != 3 || f.Stages[0].Assignee != "chenjiachi" || f.Stages[1].Assignee != tc.detail || f.Stages[2].Assignee != "zhanghui" || ids[1] != users[tc.detail].ID {
					t.Fatal(f, ids, err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted incomplete flow")
			}
			var host clientApplyOptions
			legacy := host.reviewError("supply", err, true)
			if host.BlockedCode != "" || legacy.Error() != err.Error() || (tc.code != "review_read_failed" && legacy.Error() != clientTemplateError.Error()) {
				t.Fatal("host log error contract changed", legacy)
			}
			o.Blocked = o.reviewError("supply", err, false).Error()
			if o.BlockedCode != tc.code || o.Preview != "" || len(o.Stages) != 0 || o.template != nil || !strings.Contains(logs.String(), tc.detail) {
				t.Fatal(o, logs.String())
			}
			if f, _, err := o.selection(req); err == nil || f != nil {
				t.Fatal("stale request accepted")
			}
			b, err := json.Marshal(o)
			if err != nil || !strings.Contains(string(b), `"blocked_code":"`+tc.code+`"`) || strings.Contains(string(b), "stage=") {
				t.Fatal(string(b), err)
			}
			for _, secret := range []string{"ai-supply", "一级审批", "chenjiachi", "daiyong", "zhanghui", "sensitive lookup detail"} {
				if strings.Contains(string(b)+logs.String(), secret) {
					t.Fatal("leaked private reviewer data")
				}
			}
		})
	}
}

func TestClientApplyReviewMessages(t *testing.T) {
	for _, tc := range []struct {
		err        error
		code, hint string
	}{
		{store.ClientGlobalMissing, "review_not_configured", "当前租户尚未配置"},
		{store.ClientApplyError("private template info"), "review_invalid", "审核配置无效"},
		{errors.New("private database info"), "review_read_failed", "审核配置读取失败"},
	} {
		var o, host clientApplyOptions
		err := o.reviewError("t", tc.err, false)
		if o.BlockedCode != tc.code || !strings.Contains(err.Error(), tc.hint) || strings.Contains(err.Error(), "private") {
			t.Fatal(err, o.BlockedCode)
		}
		want := clientTemplateError.Error()
		if tc.code == "review_read_failed" {
			want = reviewReadMessage
		}
		if old := host.reviewError("t", tc.err, true); old.Error() != want || host.BlockedCode != "" {
			t.Fatal(old)
		}
	}
}

func TestClientApplyAdminActor(t *testing.T) {
	a := store.ClientApplication{Version: 1, UserID: "u", AdminSelfReview: true, Days: 5, ReviewerIDs: []string{"r", "u"}, ReviewedAt: []string{"then", ""}}
	snapshot, _ := json.Marshal(a)
	f := &store.ApprovalFlow{TemplateID: "tpl", Current: 1, Stages: []store.ApprovalFlowStage{
		{Title: "安全员", Assignee: "reviewer", ApprovedBy: "reviewer"},
		{Title: "dba", Assignee: "admin", Approvers: []string{"admin"}},
	}}
	flow, _ := store.EncodeApprovalFlow(f)
	it := &store.Issue{IssueType: store.IssueTypeClientAccessApply, Status: store.StatusPending, AssignedTo: "admin", Submitter: "admin", SQLContent: string(snapshot), ApprovalFlow: flow}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)
	c.Set(middleware.CtxUsername, "admin")
	c.Set(middleware.CtxUserID, "other-id")
	if clientVisibleIssue(c, it) != nil {
		t.Fatal("new identity inherited self-review")
	}
	c.Set(middleware.CtxUserID, "u")
	owner, reviewer, _ := clientActor(c, it)
	if !owner || !reviewer {
		t.Fatal("both actions required")
	}
	first := *it
	f.Current = 0
	first.AssignedTo = "reviewer"
	first.ApprovalFlow, _ = store.EncodeApprovalFlow(f)
	if _, rev, _ := clientActor(c, &first); rev {
		t.Fatal("admin skipped first reviewer")
	}
	(&TicketHandler{}).clientApplyDetail(c, it)
	for _, field := range []string{`"can_approve":true`, `"can_cancel":true`, `"self_review_stages":[false,true]`} {
		if !strings.Contains(w.Body.String(), field) {
			t.Fatal(field, w.Body.String())
		}
	}
}

func TestClientApplyRejectOverrides(t *testing.T) {
	for _, body := range []string{`{"admin_self_review":true}`, `{"days":1.1}`, `{"user_id":"other"}`, `{"existing_grants":[]}`, `{"existing_grant_count":1}`, `{"active_pat_count":0}`, `{"tenant_id":"B"}`, `{"template_id":"other"}`, `{"source_cidrs":"0.0.0.0/0"}`, `{"query_timeout_sec":60}`, `{"scopes":"credential"}`, `{"email":"elsewhere"}`, `{} {}`} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(body))
		if decodeClientRequest(c, &clientApplyRequest{}) == nil {
			t.Fatal("accepted", body)
		}
	}
}

func TestClientApplyParticipantVisibility(t *testing.T) {
	a := store.ClientApplication{Version: 1, UserID: "u", Reason: "query", Days: 1, ReviewerIDs: []string{"r1", "r2", "r3"}, ReviewedAt: []string{"then", "", ""}, Recipients: map[string]string{"lark": "private-hash"}}
	a.ExistingGrants = []store.ClientApplyGrantSnapshot{{Fingerprint: "private-grant"}}
	snapshot, _ := json.Marshal(a)
	flow, _ := store.EncodeApprovalFlow(&store.ApprovalFlow{Current: 1, Stages: []store.ApprovalFlowStage{{Assignee: "first", ApprovedBy: "first"}, {Assignee: "now"}, {Assignee: "future"}}})
	for _, tc := range []struct {
		id, name         string
		visible, approve bool
	}{
		{"u", "user", true, false}, {"r1", "first", true, false}, {"r2", "now", true, true}, {"r3", "future", false, false}, {"recreated", "now", false, false}, {"admin", "admin", false, false},
	} {
		it := &store.Issue{TenantID: "A", IssueType: store.IssueTypeClientAccessApply, Status: store.StatusPending, AssignedTo: "now", Submitter: "user", SQLContent: string(snapshot), ApprovalFlow: flow}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/", nil)
		c.Set(middleware.CtxUserID, tc.id)
		c.Set(middleware.CtxUsername, tc.name)
		c.Set(middleware.CtxRole, "admin")
		h := &TicketHandler{}
		if (clientVisibleIssue(c, it) != nil) != tc.visible || h.actorCanApproveIssue(c, it) != tc.approve {
			t.Fatal(tc)
		}
		c.Set(middleware.CtxAuthKind, "pat")
		if clientVisibleIssue(c, it) != nil || clientVisibleDetail(c, it) != nil {
			t.Fatal("PAT accepted")
		}
		c.Set(middleware.CtxAuthKind, "jwt")
		c.Set(middleware.CtxImpersonate, true)
		for _, tenant := range []string{"", "B", "A"} {
			c.Set(middleware.CtxTenantID, tenant)
			if (clientVisibleDetail(c, it) != nil) != (tenant == "A" && tc.visible) {
				t.Fatal("unexpected tenant visibility", tc, tenant)
			}
		}
		if clientVisibleIssue(c, it) != nil || h.actorCanApproveIssue(c, it) || clientBrowser(c) {
			t.Fatal("impersonation accepted for writing")
		}
		if owner, reviewer, _ := clientActor(c, it); owner || reviewer {
			t.Fatal("tenant viewer can cancel or review")
		}
		if tc.visible {
			copy := *it
			h.clientApplyDetail(c, &copy)
			body := w.Body.String()
			if !strings.Contains(body, `"read_only":true`) || !strings.Contains(body, `"can_approve":false`) || !strings.Contains(body, `"can_cancel":false`) ||
				strings.Contains(body, "private-") || strings.Contains(body, "sql_content") {
				t.Fatal("read-only projection", body)
			}
			w.Body.Reset()
		}
		c.Set(middleware.CtxImpersonate, false)
		if tc.visible {
			h.clientApplyDetail(c, it)
			body := w.Body.String()
			if !strings.Contains(body, `"existing_grant_count":1`) || strings.Contains(body, "private-grant") || strings.Contains(body, "private-hash") || strings.Contains(body, "sql_content") || strings.Contains(body, "reviewer_ids") || !strings.Contains(body, "query") {
				t.Fatal(body)
			}
		}
	}
}
