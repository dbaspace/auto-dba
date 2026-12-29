package store

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

const logFuture = "2099-01-01T00:00:00Z"

func TestHostLogAuthorization(t *testing.T) {
	raw, _, err := GenerateScopedPAT(ClientScopeHostLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []string{"ok", "off", "blocked", "missing", "expired", "expiredGrant", "source", "proxied", "untrusted", "http", "db"} {
		t.Run(tc, func(t *testing.T) {
			db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
				for _, clause := range []string{"g.id=p.grant_id", "g.user_id=p.user_id", "p.scopes=", "g.scopes=", "m.user_id=p.user_id", "m.tenant_id=t.id", "revoked_at", "t.status='active'", "m.status='active'", "g.status='active'"} {
					if !strings.Contains(q, clause) {
						t.Fatal("missing guard", clause)
					}
				}
				if len(args) != 5 || args[2].Value != HashClientPAT(raw) || args[3].Value != ClientScopeHostLog || args[4].Value != ClientScopeHostLog {
					t.Fatal("scope or token mismatch")
				}
				row := []driver.Value{"u", "t", "g", "p", "applicant", "member", `["r"]`, 0, 0, "", "", logFuture, logFuture, "192.0.2.1", "true", "192.0.2.2"}
				switch tc {
				case "off":
					row[14] = "false"
				case "blocked":
					row[7] = 1
				case "expired":
					row[11] = "2000-01-01T00:00:00Z"
				case "expiredGrant":
					row[12] = ""
				case "missing":
					return &ticketRows{16, nil}, nil
				case "source":
					row[13] = "192.0.2.5"
				case "db":
					return nil, errors.New("mock read failure")
				}
				return &ticketRows{16, [][]driver.Value{row}}, nil
			})
			peer, xff, proto, tls := "192.0.2.1:1000", "", "", true
			if tc == "proxied" || tc == "untrusted" {
				peer, xff, proto, tls = "192.0.2.2:1000", "192.0.2.1", "https", false
			}
			if tc == "untrusted" {
				peer = "192.0.2.3:1000"
			}
			if tc == "http" {
				tls = false
			}
			actor, e := db.AuthorizeLog(t.Context(), raw, peer, xff, proto, tls)
			ok := tc == "ok" || tc == "proxied"
			if (e == nil) != ok || ok && (actor.Grant != "g" || actor.Tenant != "t" || actor.Token != "p") || !ok && actor != (LogActor{}) {
				t.Fatal(e)
			}
			if p, g, u, e := db.LookupValidClientPAT(raw); e != nil || p != nil || g != nil || u != nil {
				t.Fatal("ordinary gate accepted log token")
			}
			if _, e = db.AuthorizeLog(t.Context(), PATPrefix+"abcdef", peer, xff, proto, tls); e != ErrLogDenied {
				t.Fatal("legacy token")
			}
		})
	}
}
func TestHostLogTarget(t *testing.T) {
	for _, tc := range []string{"ok", "private", "db", "duplicate", "jump", "wrong-agent", "missing", "other"} {
		db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if !strings.Contains(q, "i.tenant_id=b.tenant_id") || args[0].Value != "host" || args[1].Value != "t" || args[2].Value != "agent" || strings.Contains(q, "password") {
				t.Fatal("target binding")
			}
			row := []driver.Value{"host", "private", "[]", `["r"]`, "service,host:host"}
			switch tc {
			case "private":
				row[3] = "[]"
			case "db":
				row[0] = "postgres"
			case "duplicate":
				row[4] = "host:host,host:host"
			case "wrong-agent":
				row[4] = "host:host,host:other"
			case "jump":
				row[4] = "jump"
			case "other":
				row[4] = "host:host2"
			case "missing":
				return &ticketRows{5, nil}, nil
			}
			return &ticketRows{5, [][]driver.Value{row}}, nil
		})
		err := db.LogTarget(t.Context(), LogActor{Tenant: "t", User: "u", Name: "n", MemberRoles: `["r"]`}, "host", "agent")
		if (err == nil) != (tc == "ok") {
			t.Fatal(tc, err)
		}
	}
}

func TestHostLogGrants(t *testing.T) {
	logGrant := []driver.Value{"log", "u", "A", ClientScopeHostLog, logFuture, "r", "active", "", "192.0.2.2", 1, 10, "", "later", "later"}
	ordinary := []driver.Value{"manual", "u", "A", "query,credential", "", "r", "active", "", "192.0.2.1", 4, 65, "A", "then", "then"}
	all := [][]driver.Value{ordinary}
	db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "WHERE id=") {
			if len(args) != 3 || args[0].Value != "log" || args[1].Value != "u" || args[2].Value != "A" {
				return &ticketRows{14, nil}, nil
			}
			return &ticketRows{14, [][]driver.Value{logGrant}}, nil
		}
		return &ticketRows{14, all}, nil
	})
	for _, phase := range []string{"before", "enabled", "resigned", "changed", "revoked", "rollback"} {
		switch phase {
		case "enabled":
			all = [][]driver.Value{logGrant, ordinary}
		case "changed":
			logGrant[8] = "192.0.2.4"
		case "revoked":
			logGrant[6] = "revoked"
		case "rollback":
			all = [][]driver.Value{ordinary}
		}
		for _, get := range []func(string) (*ClientAccessGrant, error){db.ActiveClientAccessGrantForUser, db.ActiveManualClientAccessGrantForUser} {
			g, e := get("u")
			if e != nil || g == nil || g.ID != "manual" || g.Scopes != "query,credential" || g.SourceCIDRs != "192.0.2.1" || g.QueryConcurrency != 4 || g.QueryTimeoutSec != 65 || g.AllowedTenants != "A" {
				t.Fatal(phase, e)
			}
		}
		if phase == "enabled" || phase == "revoked" {
			g, e := db.HostLogGrant(t.Context(), "log", "u", "A")
			if e != nil || (g != nil) != (phase == "enabled") {
				t.Fatal("log grant", phase, e)
			}
		}
	}
	for _, uid := range []string{"other", "u"} {
		if g, e := db.HostLogGrant(t.Context(), "log", uid, "B"); e != nil || g != nil {
			t.Fatal("wrong tenant")
		}
	}
}

func TestHostLogIssue(t *testing.T) {
	for _, scope := range []string{ClientScopeQuery, ClientScopeHostLog, ClientScopeHostLog + ",query"} {
		it, f := clientTestIssue(t)
		var a ClientApplication
		if json.Unmarshal([]byte(it.SQLContent), &a) != nil {
			t.Fatal("fixture")
		}
		a.Defaults.Scopes = scope
		b, _ := json.Marshal(a)
		it.SQLContent = string(b)
		f.Stages[0].ApprovedBy = "reviewer"
		m := clientRecorder(t, it, "ok")
		original := m.query
		m.query = func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "SELECT ticket_no,tenant_id") && (len(args) != 4 || args[3].Value != (scope == ClientScopeHostLog) || !strings.Contains(q, "'defaults'->>'scopes'")) {
				t.Fatal("pending scope")
			}
			if strings.Contains(q, "SELECT id,expires_at,updated_at,source_cidrs") {
				other := ClientScopeHostLog
				if scope == ClientScopeHostLog {
					other = ClientScopeQuery
				}
				return &ticketRows{9, [][]driver.Value{{"other", logFuture, "now", "192.0.2.1", 1, 21, "", other, "A"}}}, nil
			}
			return original(q, args)
		}
		result, raw, err := m.store(t).SaveClientReview(t.Context(), it, TicketReviewActor{UserID: "r", Username: "reviewer", TenantID: "A"}, f, "")
		if strings.Contains(scope, ",") {
			if err == nil || raw != "" || !m.rolledBack {
				t.Fatal("mixed grant")
			}
			continue
		}
		if err != nil || !m.committed || len(m.writes) != 4 || result.GrantID == "" || (scope == ClientScopeHostLog) != strings.HasPrefix(raw, HostLogPrefix) || m.args[1][3].Value != scope || m.args[2][6].Value != scope || strings.Contains(fmt.Sprint(m.args), raw) {
			t.Fatal("ticket", scope, err)
		}
	}
	m := &approverRecorder{}
	db := m.store(t)
	raw, prefix, e := GenerateScopedPAT(ClientScopeHostLog)
	if e != nil || !strings.HasPrefix(raw, HostLogPrefix) {
		t.Fatal("format")
	}
	p := ClientPAT{UserID: "u", GrantID: "g", Scopes: ClientScopeHostLog, ExpiresAt: logFuture, TokenPrefix: prefix}
	if err := db.CreateClientPAT(&p, raw); err != nil || len(m.args) != 1 || m.args[0][6].Value != ClientScopeHostLog || strings.Contains(fmt.Sprint(m.args), raw) {
		t.Fatal("manual", err)
	}
	for _, invalid := range []string{"query", "credential", ClientScopeHostLog + ",query", ""} {
		p.Scopes = invalid
		if db.CreateClientPAT(&p, raw) == nil {
			t.Fatal("fallback")
		}
	}
	p.Scopes = ClientScopeHostLog
	p.ExpiresAt = time.Now().Add(-time.Hour).Format(time.RFC3339)
	if db.CreateClientPAT(&p, raw) == nil || len(m.args) != 1 {
		t.Fatal("expired")
	}
}

func TestHostLogAudit(t *testing.T) {
	for _, status := range []int{200, 401, 403, 503} {
		m := &approverRecorder{}
		a := LogActor{User: "u", Grant: "g", Token: "key", Tenant: "t", Name: "private-marker", MemberRoles: "private-marker"}
		err := m.store(t).LogAudit(t.Context(), a, "request", "h", "s", status, "ok")
		if err != nil || !m.committed || (len(m.writes) == 2) != (status == 200) || strings.Contains(fmt.Sprint(m.args), "private-marker") {
			t.Fatal("audit", err)
		}
		last := len(m.writes) - 1
		if len(m.args[last]) != 7 || !strings.Contains(m.writes[last], "INSERT INTO tbl_client_api_audits") || strings.Contains(m.writes[last], "user_agent") {
			t.Fatal("fields")
		}
	}
	m := &approverRecorder{fail: "INSERT INTO tbl_client_api_audits"}
	if m.store(t).LogAudit(t.Context(), LogActor{}, "req", "", "", 200, "ok") == nil || !m.rolledBack {
		t.Fatal("no rollback")
	}
}
