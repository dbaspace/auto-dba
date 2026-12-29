package store

import (
	"database/sql/driver"
	"strings"
	"testing"
)

// Replay pre-existing token rows through the unchanged lookup and last-use update.
// Only in-memory driver callbacks are used.
func TestHostLogLegacyLookup(t *testing.T) {
	for _, tc := range []string{"manual", "ticket", "credential", "expired", "revoked", "inactive"} {
		t.Run(tc, func(t *testing.T) {
			raw := PATPrefix + "synthetic"
			scope, grant, expires, revoked, status := "query", "manual", logFuture, "", "active"
			switch tc {
			case "ticket":
				grant = "client-apply-existing"
			case "credential":
				scope = "query,credential"
			case "expired":
				expires = "2000-01-01T00:00:00Z"
			case "revoked":
				revoked = "2000-01-01T00:00:00Z"
			case "inactive":
				status = "revoked"
			}
			m := &approverRecorder{query: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM tbl_client_pats WHERE token_hash="):
					if args[0].Value != HashClientPAT(raw) {
						t.Fatal("hash mismatch")
					}
					return &ticketRows{12, [][]driver.Value{{"old", "user", grant, "cli", "prefix", HashClientPAT(raw), scope, "cli", expires, "", revoked, "then"}}}, nil
				case strings.Contains(q, "FROM tbl_client_access_grants WHERE id="):
					if args[0].Value != grant {
						t.Fatal("wrong grant")
					}
					return &ticketRows{14, [][]driver.Value{{grant, "user", "tenant", scope, logFuture, "admin", status, "", "192.0.2.1", 3, 65, "", "then", "then"}}}, nil
				case strings.Contains(q, "FROM tbl_users WHERE id=") && strings.Contains(q, "username, display_name"):
					return &ticketRows{12, [][]driver.Value{{"user", "actor", "name", "member", "", "", "platform", "then", 0, 0, "", ""}}}, nil
				case strings.Contains(q, "FROM tbl_user_roles"), strings.Contains(q, "FROM tbl_users"), strings.Contains(q, "FROM tbl_login_attempt"):
					return &ticketRows{1, nil}, nil
				}
				t.Fatal("unrelated query", q)
				return nil, nil
			}}
			db := m.store(t)
			for _, phase := range []string{"before", "coexist", "revoked", "after"} {
				switch phase {
				case "coexist":
					p, g, u, e := db.LookupValidClientPAT(HostLogPrefix + "synthetic")
					if e != nil || p != nil || g != nil || u != nil || len(m.writes) != 0 {
						t.Fatal("log token on legacy route")
					}
				case "revoked":
					if e := db.RevokeClientAccessGrant("only-log", "reviewer"); e != nil || len(m.writes) != 2 || m.args[0][2].Value != "only-log" || m.args[1][1].Value != "only-log" || !strings.Contains(m.writes[1], "WHERE grant_id=") {
						t.Fatal("revoke isolation")
					}
					m.writes = nil
					m.args = nil
				}
				p, g, u, e := db.LookupValidClientPAT(raw)
				if tc == "expired" || tc == "revoked" || tc == "inactive" {
					if e == nil || p != nil || g != nil || u != nil || len(m.writes) > 0 {
						t.Fatal(phase, "unexpected allow")
					}
					continue
				}
				if e != nil || p == nil || g == nil || u == nil || p.Scopes != scope || p.GrantID != grant || g.QueryConcurrency != 3 || g.QueryTimeoutSec != 65 || g.TenantID != "tenant" || g.SourceCIDRs != "192.0.2.1" || u.ID != "user" {
					t.Fatal(phase, e)
				}
				if len(m.writes) != 1 || !strings.Contains(m.writes[0], "UPDATE tbl_client_pats SET last_used_at=") || m.args[0][1].Value != "old" {
					t.Fatal("changed last-use update")
				}
				m.writes = nil
				m.args = nil
			}
		})
	}
}
func TestHostLogApplyCounts(t *testing.T) {
	for _, logs := range []bool{false, true} {
		db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if !strings.Contains(q, "g.scopes") || (strings.Contains(q, "g.scopes = 'host_log.read'") != logs) || args[0].Value != "u" {
				t.Fatal("scope filter")
			}
			return &ticketRows{3, [][]driver.Value{{"", logFuture, logFuture}, {"revoked", logFuture, logFuture}, {"", "2000-01-01T00:00:00Z", logFuture}}}, nil
		})
		if count, e := db.ClientApplyCountFor(t.Context(), "u", logs); e != nil || count != 1 {
			t.Fatal(count, e)
		}
	}
}
