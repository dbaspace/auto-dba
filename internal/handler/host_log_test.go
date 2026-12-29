package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"auto-dba/internal/hostlog"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

type logMock struct {
	failure                              string
	actor                                store.LogActor
	calls, targets, auth, audits, status int
	audit                                string
}

func (m *logMock) AuthorizeLog(ctx context.Context, raw, peer, xff, proto string, tls bool) (store.LogActor, error) {
	m.auth++
	if !tls || raw != store.HostLogPrefix+"private-marker" || m.failure == "denied" || m.failure == "revoke" && m.auth > 1 {
		return store.LogActor{}, store.ErrLogDenied
	}
	if m.failure == "disabled" {
		return store.LogActor{}, store.ErrLogForbidden
	}
	return m.actor, nil
}
func (m *logMock) LogTarget(ctx context.Context, a store.LogActor, host, agent string) error {
	m.targets++
	if a != m.actor || host != "h" || agent != "ag" || m.failure == "private" || (m.targets > 1 && m.failure == "unbind") {
		return store.ErrLogDenied
	}
	return nil
}
func (m *logMock) LogAudit(ctx context.Context, a store.LogActor, id, host, source string, status int, code string) error {
	m.audits++
	m.status = status
	m.audit = fmt.Sprint(a, id, host, source, code)
	if m.failure == "audit" {
		return errors.New("private-marker")
	}
	return nil
}

func TestHostLogQuery(t *testing.T) {
	at := time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		status, calls int
	}{
		{"ok", 200, 1}, {"missing", 503, 0}, {"noaudit", 503, 0}, {"denied", 401, 0}, {"disabled", 403, 0}, {"jwt", 401, 0}, {"ordinary", 403, 0}, {"wrongtenant", 404, 0}, {"wronggrant", 404, 0}, {"wrongtoken", 404, 0}, {"private", 404, 0}, {"directory", 404, 0}, {"empty", 400, 0}, {"mixed", 400, 0}, {"files", 404, 0}, {"query", 400, 0}, {"old", 503, 0}, {"expired", 503, 0}, {"oversize", 413, 0}, {"revoke", 401, 1}, {"unbind", 404, 1}, {"rotated", 503, 1}, {"reload", 503, 1}, {"audit", 503, 1}, {"busy", 429, 1}, {"unreachable", 503, 1}, {"panic", 503, 1}, {"cancel", 504, 1}, {"timeout", 504, 1}, {"reply", 503, 1}, {"unknown", 503, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Keep the SQL quota full while the log-only route runs, including every failure path.
			release, ok := acquirePATQuery("u", "h", 1)
			if !ok {
				t.Fatal("SQL permit leaked")
			}
			defer release()
			db := &logMock{failure: tc.name, actor: store.LogActor{Tenant: "t", User: "u", Token: "key", Grant: "g"}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := LogHandler{db: db, now: func() time.Time { return at }}
			h.policy = func() (hostlog.Policy, error) {
				p := hostlog.Policy{Version: 1, Audit: true, Rules: []hostlog.Rule{{
					Identity: hostlog.Identity{Tenant: "t", User: "u", Token: "key", Grant: "g"},
					Target:   hostlog.Target{Directory: "/approved", Host: "h", Source: "s", Agent: "ag", Revision: "v1", Manifest: "m"},
					Approval: "approved", Expires: at.Add(time.Hour), Complete: true,
					Files: []hostlog.Entry{{Permit: hostlog.Permit{Alias: "orders", Fields: []string{"time", "event", "level"}}, Name: "approved.log"}},
				}}}
				switch tc.name {
				case "noaudit":
					p.Audit = false
				case "missing":
					return p, hostlog.ErrPolicy
				case "old":
					p.Version = 2
				case "expired":
					p.Rules[0].Expires = at
				case "wrongtenant":
					p.Rules[0].Tenant = "other"
				case "wrongtoken":
					p.Rules[0].Token = "other"
				case "wronggrant":
					p.Rules[0].Grant = "other"
				case "rotated":
					if db.calls > 0 {
						p.Rules[0].Manifest = "m2"
					}
				case "reload":
					if db.calls > 0 {
						return p, hostlog.ErrPolicy
					}
				}
				return p, nil
			}
			h.fetch = func(ctx context.Context, _ hostlog.Certificates, _ hostlog.Rule, j hostlog.Job) (hostlog.Result, error) {
				db.calls++
				if j.User != "u" || j.Token != "key" || j.Grant != "g" || !j.Filter.From.Equal(at.Add(-24*time.Hour)) || len(j.Files) != 1 {
					t.Fatal("wrong binding")
				}
				res := hostlog.Result{Version: 1, Request: j.Request, Files: []hostlog.FileResult{{Alias: "orders", Bytes: 1024, Ranges: []hostlog.Window{j.Filter.Window}, Reasons: []string{}}}, Records: []hostlog.Record{}, Stats: []hostlog.Stat{}}
				switch tc.name {
				case "busy":
					return res, hostlog.ErrBudget
				case "unreachable":
					return res, errors.New("private-marker")
				case "panic":
					panic("private-marker")
				case "cancel":
					cancel()
				case "timeout":
					return res, context.DeadlineExceeded
				case "unknown":
					return res, hostlog.ErrTime
				case "reply":
					res.Files[0].Alias = "private-marker"
				}
				return res, nil
			}
			payload := `{"host_instance_id":"h","directory":"/approved","source_id":"s","keyword":"private-marker"}`
			token := store.HostLogPrefix + "private-marker"
			url := "https://example.test" + hostlog.Route
			switch tc.name {
			case "jwt":
				token = "jwt"
			case "ordinary":
				token = store.PATPrefix + "abcdef"
			case "empty":
				payload = strings.Replace(payload, "/approved", "", 1)
			case "directory":
				payload = strings.Replace(payload, "/approved", "/approved/child", 1)
			case "files":
				payload = payload[:len(payload)-1] + `,"file_names":["approved.log","denied.log"]}`
			case "mixed":
				payload = payload[:len(payload)-1] + `,"action":"delete"}`
			case "query":
				url += "?keyword=private-marker"
			case "oversize":
				payload = strings.Repeat("x", 4097)
			}
			req := httptest.NewRequest("POST", url, strings.NewReader(payload)).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+token)
			router := gin.New()
			router.POST(hostlog.Route, h.Query)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if extra, ok := acquirePATQuery("u", "h", 1); ok {
				extra()
				t.Fatal("SQL quota changed")
			}
			if w.Code != tc.status || db.calls != tc.calls || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal(w.Code, db.calls)
			}
			var res map[string]any
			if json.Unmarshal(w.Body.Bytes(), &res) != nil || res["request_id"] == nil || (res["analysis"] != nil) != (w.Code == 200) {
				t.Fatal("response contract")
			}
			if db.calls == 1 && w.Code == 200 && (db.targets != 2 || db.auth != 2) {
				t.Fatal("no recheck")
			}
			for _, marker := range []string{"private-marker", "/approved", "approved.log", store.HostLogPrefix} {
				if strings.Contains(w.Body.String()+db.audit, marker) {
					t.Fatal("private data")
				}
			}
			if tc.name == "missing" || tc.name == "noaudit" || tc.name == "old" {
				if db.audits != 0 {
					t.Fatal("unapproved audit")
				}
			} else if db.audits != 1 || tc.name != "audit" && db.status != tc.status {
				t.Fatal("audit", db.audits, db.status)
			}
		})
	}
}
