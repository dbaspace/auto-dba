package store

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"auto-dba/internal/hostlog"
)

const syntheticBearer = PATPrefix + "fixture-business"

type bindingFixture struct {
	db                *DB
	m                 *approverRecorder
	it                *Issue
	flow              *ApprovalFlow
	b                 hostlog.Binding
	base              []driver.Value
	conflict, failure string
	result            ClientApplyResult
	locks             int
}

func (x *bindingFixture) policy() (hostlog.Policy, error) {
	return hostlog.Policy{Version: hostlog.BindingVersion, Audit: true, Bindings: []hostlog.Binding{x.b}}, nil
}
func (x *bindingFixture) reset() {
	x.m.writes, x.m.args, x.m.committed, x.m.rolledBack, x.m.fail = nil, nil, false, false, ""
	x.locks = 0
}

func newBindingFixture(t *testing.T, grant string) *bindingFixture {
	t.Helper()
	it, flow := clientTestIssue(t)
	it.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	x := &bindingFixture{it: it, flow: flow, m: clientRecorder(t, it, "ok")}
	x.b = hostlog.Binding{Mode: hostlog.BindMode, Ref: "orders", Sources: "192.0.2.1", Rule: hostlog.Rule{
		Identity: hostlog.Identity{Tenant: "A", User: "u", Grant: grant, Token: "p"},
		Target:   hostlog.Target{Host: "h", Source: "s", Agent: "ag", Directory: "/approved", Manifest: "m1", Revision: "r1"},
		Endpoint: "https://agent.test:9443", Peer: "agent.test", Expires: time.Now().UTC().Truncate(time.Second).Add(48 * time.Hour), Complete: true,
		Files: []hostlog.Entry{{Name: "orders.log", Permit: hostlog.Permit{Alias: "current", Fields: []string{"time", "level", "event"}}}},
	}}
	x.base = []driver.Value{"u", "A", grant, "p", "applicant", "member", `["role"]`, "query", "query", logFuture, "", "192.0.2.0/24", "A", "updated", HashClientPAT(syntheticBearer), 0, 0, "", "", "true", ""}
	other := x.m.query
	x.m.query = func(q string, args []driver.NamedValue) (driver.Rows, error) {
		row := func(v ...driver.Value) driver.Rows { return &ticketRows{len(v), [][]driver.Value{v}} }
		check := func(parts ...string) {
			for _, part := range parts {
				if !strings.Contains(q, part) {
					t.Fatalf("missing %s in %s", part, q)
				}
			}
		}
		switch {
		case strings.Contains(q, "p.scopes,g.scopes,p.expires_at"):
			check("g.id=p.grant_id", "g.user_id=p.user_id", "g.status='active'", "m.status='active'", "t.status='active'", "revoked_at")
			if strings.Contains(q, "FOR UPDATE") {
				check("FOR UPDATE OF p FOR SHARE OF g,u,t,m")
				x.locks++
			}
			if len(args) == 3 {
				check("p.token_hash=$3")
				if args[2].Value != x.base[14] {
					return &ticketRows{21, nil}, nil
				}
			} else {
				check("p.id=$3 AND p.user_id=$4 AND g.tenant_id=$5 AND g.id=$6")
				if len(args) != 6 || args[2].Value != "p" || args[3].Value != "u" || args[4].Value != "A" || args[5].Value != grant {
					return &ticketRows{21, nil}, nil
				}
			}
			if x.failure == "revoked" {
				return &ticketRows{21, nil}, nil
			}
			return row(x.base...), nil
		case strings.Contains(q, "FROM tbl_instances i"):
			check("i.tenant_id=$2", "b.id=$3")
			if strings.Contains(q, "FOR SHARE") {
				x.locks++
			}
			if x.failure == "acl" {
				return &ticketRows{5, nil}, nil
			}
			return row("host", "private", "[]", `["role"]`, "host:h"), nil
		case strings.Contains(q, "SELECT i.status,COALESCE(g.expires_at"):
			check("i.tenant_id=$3", "i.id<>$4", "'token_id',$5", "'policy_ref',$6", "g.status='active'", "'bind_host_log'")
			if args[1].Value != "u" || args[2].Value != "A" || args[4].Value != "p" || args[5].Value != "orders" {
				t.Fatal("wrong pending scope")
			}
			switch x.conflict {
			case "pending":
				return row("pending", ""), nil
			case "live":
				return row("executed", logFuture), nil
			case "expired":
				return row("executed", "2001-01-01T00:00:00Z"), nil
			}
			return &ticketRows{2, nil}, nil
		case strings.Contains(q, "SELECT g.expires_at,g.source_cidrs,i.sql_content"):
			check("g.status='active'", "g.user_id=$2", "g.tenant_id=$3", "i.id=$5", "i.issue_type=$6", "i.status=$7", "g.scopes=$4")
			if strings.Contains(q, "FOR SHARE") {
				x.locks++
			}
			if x.failure == "unbound" || it.Status != StatusExecuted || args[0].Value != x.result.LogGrantID || args[4].Value != it.ID || args[6].Value != StatusExecuted {
				return &ticketRows{5, nil}, nil
			}
			return row(x.result.ExpiresAt, "192.0.2.1", it.SQLContent, it.ExecuteResult, it.CreatedAt), nil
		case strings.Contains(q, "FROM tbl_client_pats WHERE token_hash="):
			if args[0].Value != HashClientPAT(syntheticBearer) {
				t.Fatal("different credential")
			}
			return row("p", "u", grant, "cli", "prefix", x.base[14], "query", "cli", logFuture, "", "", "then"), nil
		case strings.Contains(q, "FROM tbl_client_access_grants WHERE id="):
			if args[0].Value != grant {
				t.Fatal("business used wrong grant")
			}
			return row(grant, "u", "A", "query", "", "admin", "active", "", "192.0.2.0/24", 3, 65, "A", "then", "updated"), nil
		case strings.Contains(q, "FROM tbl_users WHERE id=") && strings.Contains(q, "username, display_name"):
			return row("u", "applicant", "name", "member", "", "", "platform", "then", 0, 0, "", ""), nil
		case strings.Contains(q, "FROM tbl_user_roles"), strings.Contains(q, "FROM tbl_login_attempt"):
			return &ticketRows{1, nil}, nil
		}
		return other(q, args)
	}
	x.db = x.m.store(t)
	snap, base, e := x.db.LogBindingPreview(t.Context(), x.b)
	if e != nil || base != x.base[11] || len(x.m.writes) != 0 {
		t.Fatal("preview", e)
	}
	a, _, _ := ParseClientApplication(it)
	a.Version, a.Mode, a.Binding, a.Recipients, a.Reason = hostlog.BindingVersion, hostlog.BindMode, &snap, nil, "故障排查"
	a.Defaults = ClientApplyDefaults{Scopes: ClientScopeHostLog, Sources: x.b.Sources}
	data, _ := json.Marshal(a)
	it.SQLContent = string(data)
	return x
}

func (x *bindingFixture) approve(t *testing.T) {
	t.Helper()
	x.reset()
	x.flow.Stages[0].ApprovedBy = "reviewer"
	r, raw, e := x.db.SaveClientReview(t.Context(), x.it, TicketReviewActor{UserID: "r", Username: "reviewer", TenantID: "A"}, x.flow, "", x.policy)
	if e != nil || raw != "" || r.TokenID != "p" || r.GrantID != x.b.Grant || r.LogGrantID != hostlog.BindingPrefix+x.it.ID || r.Mode != hostlog.BindMode || r.Delivery != "" || r.ExpiresAt != x.b.Expires.Format(time.RFC3339Nano) {
		t.Fatalf("approval %v %+v", e, r)
	}
	if !x.m.committed || len(x.m.writes) != 3 || !strings.Contains(x.m.writes[1], "INSERT INTO tbl_client_access_grants") || !strings.Contains(x.m.writes[2], "UPDATE tbl_issues") || x.m.args[1][3].Value != ClientScopeHostLog || x.locks != 2 {
		t.Fatal(x.m.writes)
	}
	x.it.Status = StatusExecuted
	x.it.SQLContent = x.m.args[2][3].Value.(string)
	x.it.ExecuteResult = x.m.args[2][6].Value.(string)
	for _, s := range []string{"delivery", "issued_at", "orders.log", "/approved", "agent.test", syntheticBearer, HashClientPAT(syntheticBearer)} {
		if strings.Contains(x.it.SQLContent+x.it.ExecuteResult, s) {
			t.Fatal("stored sensitive or issuance data")
		}
	}
	x.result = r
	x.b.Approval, x.b.LogGrant = x.it.ID, r.LogGrantID
	x.reset()
}

func (x *bindingFixture) auth(t *testing.T) (LogActor, error) {
	t.Helper()
	p, _ := x.policy()
	a, _, err := x.db.AuthorizeBoundLog(t.Context(), syntheticBearer, LogPeer{Remote: "192.0.2.1:4200", TLS: true}, p, hostlog.Query{Host: "h", Directory: "/approved", Source: "s"})
	return a, err
}

func TestHostLogBindingLifecycle(t *testing.T) {
	for _, grant := range []string{"manual", "client-apply-existing"} {
		t.Run(grant, func(t *testing.T) {
			x := newBindingFixture(t, grant)
			for _, phase := range []string{"before", "pending", "approved", "revoked"} {
				switch phase {
				case "before":
					x.b.Ref = "other"
				case "pending":
					x.b.Ref = "orders"
					a, _, e := ParseClientApplication(x.it)
					if e != nil {
						t.Fatal(e)
					}
					tpl := &ApproverTemplate{ID: "tpl", Scope: "global", Name: "全局", IssueType: IssueTypeClientAccessApply, CreatedBy: "admin", AdminCreated: true, Stages: []ApproverStage{{Title: "复核", Approvers: []string{"reviewer"}}}}
					if e := x.db.CreateClientApplication(t.Context(), x.it, a, x.flow, tpl, x.policy); e != nil || !x.m.committed || len(x.m.writes) != 3 || !strings.Contains(x.m.writes[2], "INSERT INTO tbl_issues") {
						t.Fatal(e, x.m.writes)
					}
				case "approved":
					x.approve(t)
				case "revoked":
					if e := x.db.RevokeClientAccessGrant(x.b.LogGrant, "reviewer"); e != nil || len(x.m.writes) != 1 || !strings.Contains(x.m.writes[0], "UPDATE tbl_client_access_grants") || x.m.args[0][2].Value != x.b.LogGrant {
						t.Fatal("wrong grant revoked", e)
					}
					x.failure = "unbound"
				}
				x.reset()
				p, g, u, e := x.db.LookupValidClientPAT(syntheticBearer)
				if e != nil || p == nil || g == nil || u == nil || p.ID != "p" || g.ID != grant || p.Scopes != "query" || g.QueryConcurrency != 3 || g.QueryTimeoutSec != 65 || len(x.m.writes) != 1 {
					t.Fatal(phase, e, x.m.writes)
				}
				x.reset()
				a, e := x.auth(t)
				if len(x.m.writes) != 0 || (phase == "approved") != (e == nil) {
					t.Fatal(phase, e, x.m.writes)
				}
				if phase != "approved" {
					continue
				}
				if e := x.db.LogAudit(t.Context(), a, "request", "h", "s", 200, "ok"); e != nil || !x.m.committed || x.locks != 3 || len(x.m.writes) != 2 || x.m.args[0][1].Value != "p" || x.m.args[0][3].Value != grant || !strings.Contains(x.m.args[1][3].Value.(string), x.b.LogGrant) || strings.Contains(fmt.Sprint(x.m.args), syntheticBearer) {
					t.Fatal(e, x.m.writes)
				}
				x.reset()
			}
		})
	}
}

func TestHostLogBindingConflicts(t *testing.T) {
	for _, tc := range []string{"pending", "live", "expired", "revoked", "acl", "grant-change", "rekey", "source", "policy", "stale", "duplicate", "grant-write", "issue-write", "impersonation", "reject", "no-policy"} {
		t.Run(tc, func(t *testing.T) {
			x := newBindingFixture(t, "manual")
			x.conflict, x.failure = tc, tc
			actor := TicketReviewActor{UserID: "r", Username: "reviewer", TenantID: "A"}
			read := x.policy
			x.flow.Stages[0].ApprovedBy = "reviewer"
			reason := ""
			switch tc {
			case "grant-change":
				x.base[13] = "changed"
			case "rekey":
				x.base[14] = "other"
			case "source":
				x.base[11] = "192.0.2.1"
			case "policy":
				x.b.Files[0].Fields = append(x.b.Files[0].Fields, "message")
			case "stale":
				x.it.CreatedAt = "2000-01-01T00:00:00Z"
			case "duplicate":
				x.it.Status = StatusExecuted
			case "grant-write":
				x.m.fail = "INSERT INTO tbl_client_access_grants"
			case "issue-write":
				x.m.fail = "UPDATE tbl_issues"
			case "impersonation":
				actor.Impersonating = true
			case "reject":
				reason = "不同意"
				x.flow.Stages[0].ApprovedBy = ""
				x.flow.RejectedBy, x.flow.RejectedTitle = "reviewer", x.flow.Stages[0].Title
			case "no-policy":
				read = nil
			}
			r, raw, e := x.db.SaveClientReview(t.Context(), x.it, actor, x.flow, reason, read)
			if raw != "" || strings.Contains(strings.Join(x.m.writes, " "), "INSERT INTO tbl_client_pats") {
				t.Fatal("credential issued")
			}
			if tc == "expired" || tc == "reject" {
				if e != nil || !x.m.committed || (tc == "reject" && (len(x.m.writes) != 1 || r.LogGrantID != "")) {
					t.Fatal(e, x.m.writes)
				}
			} else if e == nil || !x.m.rolledBack || r.GrantID != "" {
				t.Fatal("expected rollback", e, x.m.writes)
			}
		})
	}
}

func TestHostLogBindingDeliveryAndReplay(t *testing.T) {
	x := newBindingFixture(t, "manual")
	x.approve(t)
	g, e := x.db.HostLogGrant(t.Context(), x.b.LogGrant, "u", "A")
	p := &ClientPAT{UserID: "u", GrantID: x.b.LogGrant, Scopes: ClientScopeHostLog, ExpiresAt: logFuture}
	if e != nil || g != nil || x.db.CreateClientPAT(p, HostLogPrefix+"test") == nil || insertClientPAT(nil, p, "") == nil || x.db.CreateClientAccessGrant(&ClientAccessGrant{ID: x.b.LogGrant, UserID: "u"}) == nil {
		t.Fatal("reissued")
	}
	if x.db.FinishClientDelivery(t.Context(), x.it.ID, ClientDeliveryFailed, nil) == nil || len(x.m.writes) != 0 {
		t.Fatal("delivery recovery touched original")
	}
	if _, raw, e := x.db.SaveClientReview(t.Context(), x.it, TicketReviewActor{UserID: "r", Username: "reviewer"}, x.flow, "", x.policy); e == nil || raw != "" || len(x.m.writes) != 0 {
		t.Fatal("replayed approval")
	}
}

func TestHostLogBindingAuthority(t *testing.T) {
	for _, tc := range []string{"token", "grant", "user", "tenant", "tenant-list", "wrong-scope", "mixed", "disabled", "account", "expiry", "expired", "bad-time", "revoked", "unbound", "ticket", "grant-id", "scope", "review", "deadline", "base-source", "log-source", "proto", "wrong-credential", "fallback", "draft", "rollback", "old-replica", "source", "ref", "same-id-rotation"} {
		t.Run(tc, func(t *testing.T) {
			x := newBindingFixture(t, "manual")
			x.approve(t)
			b := &x.b
			p, _ := x.policy()
			peer := LogPeer{Remote: "192.0.2.1:4200", TLS: true}
			raw := syntheticBearer
			switch tc {
			case "token":
				x.base[3] = "second"
			case "grant":
				x.base[2] = "latest"
			case "user":
				x.base[0] = "other"
			case "tenant":
				x.base[1] = "B"
			case "tenant-list":
				x.base[12] = "B"
			case "wrong-scope":
				x.base[7] = ClientScopeHostLog
			case "mixed":
				x.base[8] = "query," + ClientScopeHostLog
			case "disabled":
				x.base[19] = "false"
			case "account":
				x.base[15] = 1
			case "expiry":
				x.base[9] = "2001-01-01T00:00:00Z"
			case "expired":
				x.base[10] = "2001-01-01T00:00:00Z"
			case "bad-time":
				x.base[10] = "bad"
			case "revoked", "unbound":
				x.failure = tc
			case "ticket":
				b.Approval, b.LogGrant = "different", hostlog.BindingPrefix+"different"
			case "grant-id":
				x.it.ExecuteResult = strings.Replace(x.it.ExecuteResult, `"grant_id":"manual"`, `"grant_id":"other"`, 1)
			case "scope":
				b.Files[0].Fields = append(b.Files[0].Fields, "message")
			case "review":
				x.it.SQLContent = strings.Replace(x.it.SQLContent, `"approved"`, `"rejected"`, 1)
			case "deadline":
				x.it.CreatedAt = "2001-01-01T00:00:00Z"
			case "base-source":
				x.base[11] = "192.0.2.8"
			case "log-source":
				peer.Remote = "192.0.2.8:4200"
			case "proto":
				peer.TLS = false
			case "wrong-credential":
				raw = PATPrefix + "someone-else"
			case "fallback":
				raw = HostLogPrefix + "legacy"
			case "draft":
				b.Approval, b.LogGrant = "", ""
			case "rollback":
				p.Version = hostlog.Version
			case "old-replica":
				x.failure = "unbound"
			case "source":
				b.Sources = "192.0.2.0/24"
			case "ref":
				b.Ref = "alternate"
			case "same-id-rotation":
				raw = PATPrefix + "replacement"
				x.base[14] = HashClientPAT(raw)
			}
			p.Bindings[0] = *b
			q := hostlog.Query{Host: "h", Directory: "/approved", Source: "s"}
			for range 2 {
				if a, _, e := x.db.AuthorizeBoundLog(t.Context(), raw, peer, p, q); e == nil || a.Token != "" || len(x.m.writes) != 0 {
					t.Fatal("unexpected permission")
				}
			}
		})
	}
}

func TestHostLogBindingAuditRace(t *testing.T) {
	for _, tc := range []string{"revoked", "unbound", "acl", "role", "proxy", "host", "rekey", "grant", "audit", "refresh", "denied"} {
		t.Run(tc, func(t *testing.T) {
			x := newBindingFixture(t, "manual")
			x.approve(t)
			a, e := x.auth(t)
			if e != nil {
				t.Fatal(e)
			}
			x.failure = tc
			status, code, host := 200, "ok", "h"
			switch tc {
			case "role":
				x.base[6] = "[]"
			case "proxy":
				x.base[20] = "192.0.2.10"
			case "host":
				host = "h2"
			case "rekey":
				x.base[14] = "replacement"
			case "grant":
				x.base[13] = "changed"
			case "audit":
				x.m.fail = "INSERT INTO tbl_client_api_audits"
			case "refresh":
				x.m.fail = "UPDATE tbl_client_pats"
			case "denied":
				status, code = 403, "forbidden"
			}
			e = x.db.LogAudit(t.Context(), a, "request", host, "s", status, code)
			if status != 200 {
				if e != nil || !x.m.committed || len(x.m.writes) != 1 || !strings.Contains(x.m.writes[0], "INSERT INTO tbl_client_api_audits") {
					t.Fatal("wrong denial audit")
				}
			} else if e == nil || !x.m.rolledBack || x.m.committed {
				t.Fatal("race not closed", x.m.writes)
			}
		})
	}
}

func TestHostLogBindingPreviewIdentity(t *testing.T) {
	x := newBindingFixture(t, "manual")
	for _, tc := range []string{"owner", "tenant", "grant", "token", "pending", "live", "revoked", "acl", "expired"} {
		b := x.b
		x.conflict, x.failure = tc, tc
		switch tc {
		case "owner":
			b.User = "wrong"
		case "tenant":
			b.Tenant = "wrong"
		case "grant":
			b.Grant = "wrong"
		case "token":
			b.Token = "wrong"
		}
		_, _, e := x.db.LogBindingPreview(t.Context(), b)
		if (e == nil) != (tc == "expired") || len(x.m.writes) > 0 {
			t.Fatal(tc, e)
		}
	}
	x.base[7], x.base[8] = "credential", "credential"
	x.base[9], x.base[10] = "", time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	s, _, err := x.db.LogBindingPreview(t.Context(), x.b)
	if err != nil || s.Expires != x.base[10] {
		t.Fatal("shortest expiry", err)
	}
	x.base[9] = time.Now().UTC().Add(time.Minute).Format(time.RFC3339)
	s, _, err = x.db.LogBindingPreview(t.Context(), x.b)
	if err != nil || s.Expires != x.base[9] {
		t.Fatal("shortest PAT expiry", err)
	}
	if end, e := BindingDeadline("2026-01-01T00:00:00Z", 1, logFuture); e != nil || end.Format(time.RFC3339) != "2026-01-02T00:00:00Z" {
		t.Fatal("application expiry")
	}
}

func TestHostLogBindingStatusAndIsolation(t *testing.T) {
	uid, base, logID := "u", "manual", hostlog.BindingPrefix+"i"
	db := mockTicketStore(t, false, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "SELECT g.status,g.expires_at,p.revoked_at"):
			if args[1].Value != base || args[2].Value != "p" {
				t.Fatal("wrong original PAT")
			}
			return &ticketRows{4, [][]driver.Value{{"active", "", "", logFuture}}}, nil
		case strings.Contains(q, "SELECT status,expires_at FROM tbl_client_access_grants"):
			if args[0].Value != logID || args[1].Value != uid || args[2].Value != ClientScopeHostLog {
				t.Fatal("wrong log grant")
			}
			return &ticketRows{2, [][]driver.Value{{"revoked", logFuture}}}, nil
		case strings.Contains(q, "SELECT id,expires_at,updated_at,source_cidrs"):
			return &ticketRows{9, [][]driver.Value{{logID, logFuture, "now", "192.0.2.1", 0, 0, "", ClientScopeHostLog, "A"}}}, nil
		case strings.Contains(q, "SELECT ticket_no,tenant_id"):
			if !strings.Contains(q, "<>'bind_host_log'") {
				t.Fatal("legacy blocker")
			}
			return &ticketRows{2, nil}, nil
		case strings.Contains(q, "FROM tbl_client_access_grants WHERE user_id="):
			return &ticketRows{14, [][]driver.Value{
				{logID, uid, "A", ClientScopeHostLog, logFuture, "user", "active", "", "192.0.2.1", 0, 0, "", "then", "then"},
				{base, uid, "A", "query", logFuture, "user", "active", "", "192.0.2.1", 3, 65, "", "then", "then"}}}, nil
		}
		t.Fatal("unrelated query", q)
		return nil, nil
	})
	r := ClientApplyResult{Mode: hostlog.BindMode, TokenID: "p", GrantID: base, LogGrantID: logID}
	gs, ps, e := db.ClientApplyStatus(t.Context(), uid, r)
	if e != nil || gs != "revoked" || ps != "active" {
		t.Fatal(gs, ps, e)
	}
	for _, logOnly := range []bool{false, true} {
		if prior, e := db.ClientApplyGrantsFor(t.Context(), uid, logOnly); e != nil || len(prior) != 0 {
			t.Fatal("changed preview")
		}
		if pending, e := db.PendingClientApplyFor(t.Context(), uid, logOnly); e != nil || pending != nil {
			t.Fatal("changed pending")
		}
	}
	if g, e := db.ActiveManualClientAccessGrantForUser(uid); e != nil || g == nil || g.ID != base {
		t.Fatal("manual selection")
	}
}
