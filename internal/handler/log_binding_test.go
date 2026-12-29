package handler

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"auto-dba/internal/hostlog"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

const bindingJSON = `{"mode":"bind_host_log","policy_ref":"orders","token_id":"key","days":7,"reason":"故障排查","preview_version":"version","approval_assignees":["reviewer"]}`

func bindingContext(data string) (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "https://example.test"+hostlog.PreviewRoute, strings.NewReader(data))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(middleware.CtxUserID, "u")
	c.Set(middleware.CtxTenantID, "t")
	c.Set(middleware.CtxUsername, "applicant")
	c.Set(middleware.CtxAuthKind, "jwt")
	return c, w
}

func TestHostLogBindingSchema(t *testing.T) {
	for _, tc := range []struct {
		input           string
		binding, legacy bool
	}{
		{bindingJSON, true, false},
		{`{"days":1,"reason":"legacy","preview_version":"v","custom_source_cidrs":"192.0.2.1"}`, false, true},
		{`{"days":1,"reason":"legacy","host_log":true,"confirm_personal_delivery":true,"preview_version":"v"}`, false, true},
		{`{"token_id":"key","policy_ref":"orders"}`, false, false},
		{strings.Replace(bindingJSON, "bind_host_log", "invalid", 1), false, false},
		{strings.Replace(bindingJSON, "故障排查", store.PATPrefix+"private", 1), false, false},
		{strings.Replace(bindingJSON, "key", store.PATPrefix+"private", 1), false, false},
		{bindingJSON + "{}", false, false},
		{strings.Replace(bindingJSON, `"days":7`, `"days":91`, 1), false, false},
		{strings.Replace(bindingJSON, `"version"`, `""`, 1), false, false},
	} {
		c, _ := bindingContext(tc.input)
		var legacy clientApplyRequest
		b, e := decodeApplication(c, &legacy)
		if (e == nil) != (tc.binding || tc.legacy) || (b != nil) != tc.binding || (tc.legacy && legacy.Reason != "legacy") {
			t.Fatal("application schema", e)
		}
	}
	for _, extra := range []string{`"host_log":false`, `"confirm_personal_delivery":false`, `"custom_source_cidrs":""`, `"grant_id":"g"`, `"scopes":"query"`, `"token_id":"other"`, `"MODE":"bind_host_log"`, `"mode":null`, `"source_cidrs":null`} {
		c, _ := bindingContext(strings.TrimSuffix(bindingJSON, "}") + "," + extra + "}")
		if _, e := decodeApplication(c, &clientApplyRequest{}); e == nil {
			t.Fatal("mixed mode", extra)
		}
	}
	h := new(TicketHandler)
	for _, tc := range []string{"pat", "impersonation", "query", "override", "anonymous"} {
		c, w := bindingContext(`{"token_id":"key","policy_ref":"orders"}`)
		want := 403
		switch tc {
		case "pat":
			c.Set(middleware.CtxAuthKind, "pat")
		case "impersonation":
			c.Set(middleware.CtxImpersonate, true)
		case "query":
			c.Request.URL.RawQuery = "key=private"
			want = 400
		case "override":
			c, w = bindingContext(bindingJSON)
			want = 400
		case "anonymous":
			c.Set(middleware.CtxUsername, "")
		}
		h.HostLogPreview(c)
		if w.Code != want || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") || strings.Contains(w.Body.String(), "private") {
			t.Fatal(tc, w.Code)
		}
	}
}

type bindingMock struct {
	*logMock
	bound int
}

func (m *bindingMock) AuthorizeBoundLog(ctx context.Context, raw string, peer store.LogPeer, p hostlog.Policy, q hostlog.Query) (store.LogActor, hostlog.Binding, error) {
	m.bound++
	if raw != store.PATPrefix+"test-secret" || !peer.TLS || m.failure == "revoke" && m.bound > 1 {
		return store.LogActor{}, hostlog.Binding{}, store.ErrLogDenied
	}
	if m.failure == "missing" {
		return store.LogActor{}, hostlog.Binding{}, store.ErrLogForbidden
	}
	b, e := p.BoundTarget(actorIdentity(m.actor), q, m.actor.Until.Add(-time.Minute))
	return m.actor, b, e
}

func TestHostLogBindingRoute(t *testing.T) {
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		status, calls int
	}{
		{"all", 200, 1}, {"selected", 200, 1}, {"legacy", 200, 1}, {"wrong", 401, 0}, {"missing", 403, 0}, {"disabled", 403, 0},
		{"mixed", 400, 0}, {"no-directory", 400, 0}, {"files", 404, 0}, {"directory", 404, 0}, {"host", 404, 0}, {"identity", 400, 0},
		{"revoke", 401, 1}, {"unbind", 404, 1}, {"private", 404, 0}, {"rotated", 503, 1}, {"expired", 503, 1}, {"audit", 503, 1},
		{"cancel", 504, 1}, {"timeout", 504, 1}, {"busy", 429, 1}, {"conflict", 503, 0}, {"spoof", 401, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release, ok := acquirePATQuery("u", "h", 1)
			if !ok {
				t.Fatal("missing SQL slot")
			}
			defer release()
			a := store.LogActor{Tenant: "t", User: "u", Token: "key", Grant: "g", LogGrant: "log-binding-i", Until: at.Add(time.Minute)}
			b := hostlog.Binding{Mode: hostlog.BindMode, LogGrant: a.LogGrant, Ref: "orders", Sources: "192.0.2.1", Rule: hostlog.Rule{
				Identity: actorIdentity(a), Target: hostlog.Target{Host: "h", Source: "s", Directory: "/approved", Revision: "r", Manifest: "m", Agent: "ag"},
				Endpoint: "https://agent.test:9443", Peer: "agent.test", Approval: "i", Complete: true, Expires: at.Add(time.Hour),
				Files: []hostlog.Entry{{Name: "first.log", Permit: hostlog.Permit{Alias: "first", Fields: []string{"time", "event", "level"}}}, {Name: "second.log", Permit: hostlog.Permit{Alias: "second", Fields: []string{"time", "level", "event"}}}},
			}}
			if tc.name == "legacy" {
				a.LogGrant = ""
				a.Until = time.Time{}
			}
			m := &bindingMock{logMock: &logMock{actor: a, failure: tc.name}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := LogHandler{db: m, now: func() time.Time {
				if m.calls > 0 && tc.name == "expired" {
					return a.Until
				}
				return at
			}}
			h.policy = func() (hostlog.Policy, error) {
				p := hostlog.Policy{Version: hostlog.BindingVersion, Audit: true, Rules: []hostlog.Rule{b.Rule}, Bindings: []hostlog.Binding{b}}
				if tc.name == "rotated" && m.calls > 0 {
					p.Bindings[0].Manifest = "new"
				}
				if tc.name == "disabled" {
					p.Version = 1
					p.Bindings = nil
				}
				if tc.name == "conflict" {
					p.Bindings = append(p.Bindings, b)
				}
				return p, nil
			}
			h.fetch = func(ctx context.Context, _ hostlog.Certificates, _ hostlog.Rule, j hostlog.Job) (hostlog.Result, error) {
				m.calls++
				wire, e := json.Marshal(j)
				if e != nil || strings.Contains(string(wire), "test-secret") || strings.Contains(string(wire), "log-binding-") || j.Token != "key" || j.Grant != "g" || j.Version != 1 || (tc.name != "legacy" && !j.Expires.Equal(a.Until)) {
					t.Fatal("unexpected agent payload")
				}
				if tc.name == "selected" {
					if len(j.Files) != 1 || j.Files[0].Alias != "second" || j.Filter.To.Sub(j.Filter.From) != time.Hour || j.FileMode != "selected" {
						t.Fatal("selection changed")
					}
				} else if len(j.Files) != 2 || j.FileMode != "all" || !j.Filter.From.Equal(at.Add(-24*time.Hour)) {
					t.Fatal("all/24h")
				}
				r := hostlog.Result{Version: 1, Request: j.Request, Records: []hostlog.Record{}, Stats: []hostlog.Stat{}}
				for _, permit := range j.Files {
					r.Files = append(r.Files, hostlog.FileResult{Alias: permit.Alias, Bytes: 1024, Ranges: []hostlog.Window{j.Filter.Window}, Reasons: []string{}})
				}
				switch tc.name {
				case "busy":
					return r, hostlog.ErrBudget
				case "timeout":
					return r, context.DeadlineExceeded
				case "cancel":
					cancel()
				}
				return r, nil
			}
			token := store.PATPrefix + "test-secret"
			payload := `{"host_instance_id":"h","directory":"/approved","source_id":"s"`
			switch tc.name {
			case "selected":
				payload += `,"file_names":["second.log"],"from":"2026-12-29T10:00:00Z","to":"2026-12-29T11:00:00Z"`
			case "files":
				payload += `,"file_names":["second.log","unknown.log"]`
			case "identity":
				payload += `,"token_id":"other"`
			case "mixed":
				payload += `,"command":"delete"`
			case "host":
				payload = strings.Replace(payload, `"h"`, `"other"`, 1)
			case "no-directory":
				payload = strings.Replace(payload, "/approved", "", 1)
			case "directory":
				payload = strings.Replace(payload, "/approved", "/approved/sub", 1)
			case "wrong":
				token = store.PATPrefix + "other"
			case "legacy":
				token = store.HostLogPrefix + "private-marker"
			}
			req := httptest.NewRequest("POST", "https://example.test"+hostlog.Route, strings.NewReader(payload+"}")).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+token)
			if tc.name == "spoof" {
				req.Header.Add("Authorization", "Bearer "+token)
			}
			w := httptest.NewRecorder()
			router := gin.New()
			router.POST(hostlog.Route, h.Query)
			router.ServeHTTP(w, req)
			if w.Code != tc.status || m.calls != tc.calls || m.audits != 1 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal(w.Code, m.calls, m.audits, w.Body.String())
			}
			if tc.name == "legacy" && (m.bound != 0 || m.auth != 2) || tc.name != "legacy" && m.auth != 0 {
				t.Fatal("credential fallback")
			}
			if w.Code != 200 && strings.Contains(w.Body.String(), "files") || strings.Contains(m.audit+w.Body.String(), token) || strings.Contains(m.audit, "/approved") {
				t.Fatal("leak")
			}
			if extra, ok := acquirePATQuery("u", "h", 1); ok {
				extra()
				t.Fatal("SQL slot was released")
			}
		})
	}
}

func TestHostLogBindingReviewVersion(t *testing.T) {
	// A legacy approver knows the stage but has not acknowledged a resource definition.
	h := new(TicketHandler)
	app := store.ClientApplication{Version: hostlog.BindingVersion, Mode: hostlog.BindMode, UserID: "owner", Days: 2,
		Binding:  &store.LogBindingSnapshot{Identity: hostlog.Identity{Tenant: "t", User: "owner", Token: "p", Grant: "g"}, Ref: "orders", BaseVersion: strings.Repeat("b", 64), ResourceVersion: strings.Repeat("a", 64), Expires: "2099-01-01T00:00:00Z"},
		Defaults: store.ClientApplyDefaults{Scopes: store.ClientScopeHostLog, Sources: "192.0.2.1"}, Reason: "故障排查", ReviewerIDs: []string{"u"}, ReviewedAt: []string{""}}
	data, _ := json.Marshal(app)
	flow, _ := store.EncodeApprovalFlow(&store.ApprovalFlow{Stages: []store.ApprovalFlowStage{{Assignee: "applicant"}}})
	it := &store.Issue{ID: "i", IssueType: store.IssueTypeClientAccessApply, TenantID: "t", Submitter: "owner", AssignedTo: "applicant", Status: store.StatusPending, SQLContent: string(data), ApprovalFlow: flow}
	for _, tc := range []struct {
		body   string
		client string
		status int
	}{
		{`{"expected_stage":0}`, "browser", 409},
		{`{"expected_stage":0,"expected_resource_version":"other"}`, "browser", 409},
		{`{"expected_stage":0}`, "cli", 403},
	} {
		c, w := bindingContext(tc.body)
		c.Set(middleware.CtxClientType, tc.client)
		h.reviewClientApply(c, it, false)
		if w.Code != tc.status || (w.Code == 409 && !strings.Contains(w.Body.String(), "确认资源版本")) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}
