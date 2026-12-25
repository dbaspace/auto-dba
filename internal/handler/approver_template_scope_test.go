package handler

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

func TestOfflineApproverScopeInput(t *testing.T) {
	global := &store.ApproverTemplate{Scope: "global"}
	local := &store.ApproverTemplate{Scope: "tenant", TenantID: "A"}
	for _, tc := range []struct {
		raw  string
		row  *store.ApproverTemplate
		want string
	}{
		{"", nil, "tenant"}, {`"tenant"`, nil, "tenant"}, {`"global"`, nil, "global"},
		{"", global, "global"}, {`"tenant"`, global, ""}, {`"global"`, local, ""},
		{`"global"`, global, "global"}, {`"all"`, nil, ""}, {`""`, nil, ""}, {`null`, nil, ""}, {`1`, nil, ""},
	} {
		got, err := approverScope(json.RawMessage(tc.raw), tc.row)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Fatalf("%+v: %s %v", tc, got, err)
		}
	}
}

func TestOfflineApproverPlatformAuthority(t *testing.T) {
	for _, tc := range []struct {
		platform bool
		err      error
		status   int
	}{
		{false, nil, 403}, {true, nil, 200}, {true, errors.New("denied"), 500},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Set(middleware.CtxRole, "admin")
		c.Set(middleware.CtxUserID, "uid")
		ok := requireGlobalTemplateAdmin(c, func(uid string) (bool, error) {
			if uid != "uid" {
				t.Fatal(uid)
			}
			return tc.platform, tc.err
		})
		if ok != (tc.status == 200) || w.Code != tc.status {
			t.Fatal(ok, w.Code)
		}
	}
}

func TestOfflineApproverListPrivacy(t *testing.T) {
	for _, opts := range []store.ApproverTemplateListOptions{{OptionsOnly: true}, {ManageGlobal: true}, {}} {
		list := []store.ApproverTemplate{{ID: "g", Name: "global", Scope: "global", CreatedBy: "creator", Description: "private", GlobalUsage: &store.ApproverTemplateUsage{AffectedTenants: 12}, Stages: []store.ApproverStage{{Title: "review", Approvers: []string{"alice"}}}}}
		raw, err := json.Marshal(approverTemplateListData(list, opts))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{"creator", "private", "global_usage", "alice"} {
			if strings.Contains(string(raw), s) != opts.ManageGlobal {
				t.Fatalf("%+v %s", opts, raw)
			}
		}
		if strings.Contains(string(raw), "review") == opts.OptionsOnly {
			t.Fatalf("%s", raw)
		}
	}
}

func TestOfflineApproverClientOptions(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		list := []store.ApproverTemplate{
			{ID: "global", Scope: "global", IssueType: store.IssueTypeClientAccessApply},
			{ID: "other", Scope: "tenant", TenantID: "B", IssueType: store.IssueTypeClientAccessApply},
			{ID: "ddl", Scope: "global", IssueType: store.IssueTypeDDL},
			{ID: "local", Scope: "tenant", TenantID: "A", IssueType: store.IssueTypeClientAccessApply},
		}
		got := filterClientTemplateOptions(list, "A", allowed)
		if len(got) == 0 || got[0].ID != "ddl" || !allowed && len(got) != 1 || allowed && (len(got) != 2 || got[1].ID != "local") {
			t.Fatal(allowed, got)
		}
	}
}

func TestOfflineApproverGlobalTargets(t *testing.T) {
	for _, tc := range []struct {
		ids []string
		ok  bool
	}{
		{[]string{"A"}, true}, {[]string{"A", "A"}, true}, {[]string{"A", "B"}, false},
		{[]string{"A", ""}, false}, {[]string{"", ""}, false},
	} {
		if globalApproverTargetsMatch(tc.ids) != tc.ok {
			t.Fatal(tc.ids)
		}
	}
}
