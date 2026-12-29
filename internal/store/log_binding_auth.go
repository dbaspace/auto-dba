package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"auto-dba/internal/clientaccess"
	"auto-dba/internal/hostlog"
)

// Comparable for the response-time recheck. Only grant_id is included in
// the audit resource. No bearer, search term or path is carried in the proof.
type logBindingProof struct {
	Snapshot                                               LogBindingSnapshot
	Approval, Host, Agent, Source, Sources, ProxiesVersion string
}

// The immutable ticket must authorize the selected grant. A policy file by
// itself is never sufficient, including after rollback or on a stale replica.
func approvedLogGrant(ctx context.Context, q logRowQuery, proof logBindingProof, logID string, lock bool) (time.Time, error) {
	var zero time.Time
	s := proof.Snapshot
	if logID != hostlog.BindingPrefix+proof.Approval || proof.Approval == "" {
		return zero, ErrLogForbidden
	}
	stmt := `SELECT g.expires_at,g.source_cidrs,i.sql_content,i.execute_result,i.created_at
 FROM tbl_client_access_grants g JOIN tbl_issues i ON i.tenant_id=g.tenant_id
 WHERE g.id=$1 AND g.user_id=$2 AND g.tenant_id=$3 AND g.status='active'
 AND g.scopes=$4 AND COALESCE(g.allowed_tenant_ids,'')=''
 AND i.id=$5 AND i.issue_type=$6 AND i.status=$7`
	if lock {
		stmt += " FOR SHARE OF g,i"
	}
	var expires, sources, data, result, created string
	err := q.QueryRowContext(ctx, stmt, logID, s.User, s.Tenant, ClientScopeHostLog, proof.Approval, IssueTypeClientAccessApply, StatusExecuted).Scan(&expires, &sources, &data, &result, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, ErrLogForbidden
	}
	if err != nil {
		return zero, err
	}
	var app ClientApplication
	var issued ClientApplyResult
	if json.Unmarshal([]byte(data), &app) != nil || json.Unmarshal([]byte(result), &issued) != nil ||
		!app.validBinding(&Issue{TenantID: s.Tenant}) || app.Binding == nil || *app.Binding != s ||
		app.Defaults.Sources != sources || sources != proof.Sources ||
		issued.Mode != hostlog.BindMode || issued.GrantID != s.Grant || issued.LogGrantID != logID || issued.TokenID != s.Token ||
		issued.Delivery != "" || issued.IssuedAt != "" || len(issued.Attempts) != 0 || issued.ExpiresAt != expires || len(app.ReviewerIDs) == 0 || len(app.Reviews) != len(app.ReviewerIDs) || len(app.ReviewedAt) != len(app.Reviews) {
		return zero, ErrLogForbidden
	}
	for idx, review := range app.Reviews {
		if review.ResourceVersion != s.ResourceVersion || review.Impersonating || review.At == "" || review.At != app.ReviewedAt[idx] || review.Stage != idx || review.Action != "approved" || review.IssueTenant != s.Tenant || review.AssignedID != app.ReviewerIDs[idx] || review.ActorID == "" {
			return zero, ErrLogForbidden
		}
	}
	until, e := BindingDeadline(created, app.Days, s.Expires)
	if e != nil || until.Format(time.RFC3339Nano) != expires || !until.After(time.Now()) {
		return zero, ErrLogForbidden
	}
	return until, nil
}

type LogPeer struct {
	Remote, Forwarded, Proto string
	TLS                      bool
}

func (d *DB) AuthorizeBoundLog(ctx context.Context, raw string, peer LogPeer, policy hostlog.Policy, query hostlog.Query) (LogActor, hostlog.Binding, error) {
	var denied LogActor
	var none hostlog.Binding
	if !strings.HasPrefix(raw, PATPrefix) || strings.HasPrefix(raw, HostLogPrefix) || strings.TrimSpace(raw) != raw {
		return denied, none, ErrLogDenied
	}
	if !policy.Ready() || policy.Version != hostlog.BindingVersion {
		return denied, none, ErrLogForbidden
	}
	p, e := readBusinessPAT(ctx, d, hostlog.Identity{}, HashClientPAT(raw), false)
	if e != nil {
		return denied, none, e
	}
	if !logSourceAllowed(peer.Remote, peer.Forwarded, peer.Proto, peer.TLS, p.proxies, p.sources) {
		return denied, none, ErrLogForbidden
	}
	bound := false
	for _, candidate := range policy.Bindings {
		if candidate.Identity == p.identity() && candidate.Active() {
			bound = true
			break
		}
	}
	if !bound {
		return denied, none, ErrLogForbidden
	}
	b, e := policy.BoundTarget(p.identity(), query, time.Now())
	if e != nil {
		return denied, none, e
	}
	sources, e := clientaccess.NormalizeSourceCIDRs(b.Sources)
	if e != nil || !logSourceAllowed(peer.Remote, peer.Forwarded, peer.Proto, peer.TLS, p.proxies, sources) {
		return denied, none, ErrLogForbidden
	}
	snap, e := p.snapshot(b)
	if e != nil {
		return denied, none, e
	}
	a := p.actor
	a.LogGrant = b.LogGrant
	a.proof = logBindingProof{Snapshot: snap, Approval: b.Approval, Host: b.Host, Agent: b.Agent, Source: b.Source, Sources: sources, ProxiesVersion: ClientPreviewVersion(p.proxies)}
	a.Until, e = approvedLogGrant(ctx, d, a.proof, a.LogGrant, false)
	if e != nil {
		return denied, none, e
	}
	return a, b, nil
}

func auditBoundLog(ctx context.Context, tx *sql.Tx, a LogActor, host, source string) error {
	proof := a.proof
	s := proof.Snapshot
	if host != proof.Host || source != proof.Source {
		return ErrLogDenied
	}
	p, e := readBusinessPAT(ctx, tx, s.Identity, "", true)
	if e != nil {
		return e
	}
	expected := a
	expected.proof = logBindingProof{}
	expected.LogGrant = ""
	expected.Until = time.Time{}
	if expected != p.actor || p.fingerprint() != s.BaseVersion || proof.ProxiesVersion != ClientPreviewVersion(p.proxies) {
		return ErrLogDenied
	}
	until, e := approvedLogGrant(ctx, tx, proof, a.LogGrant, true)
	if e != nil || !until.Equal(a.Until) {
		return ErrLogDenied
	}
	if e = checkLogTarget(ctx, tx, a, host, proof.Agent, true); e != nil {
		return e
	}
	now := time.Now().UTC()
	if !now.Before(until) {
		return ErrLogDenied
	}
	res, e := tx.ExecContext(ctx, `UPDATE tbl_client_pats SET last_used_at=$1 WHERE id=$2 AND user_id=$3 AND grant_id=$4 AND COALESCE(revoked_at,'')=''`, now.Format(time.RFC3339Nano), s.Token, s.User, s.Grant)
	if e != nil {
		return e
	}
	if n, e := res.RowsAffected(); e != nil || n != 1 {
		return ErrLogDenied
	}
	return nil
}
