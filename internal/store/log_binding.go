package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"auto-dba/internal/clientaccess"
	"auto-dba/internal/hostlog"
)

// Persist only the identifiers and fingerprints needed to approve this grant.
// The raw bearer value, endpoint, directory and files stay out of ticket data.
type LogBindingSnapshot struct {
	hostlog.Identity
	Ref             string `json:"policy_ref"`
	ResourceVersion string `json:"resource_version"`
	BaseVersion     string `json:"base_version"`
	Expires         string `json:"expires"`
}

type logRowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type businessPAT struct {
	actor                     LogActor
	scopes, grantScopes       string
	sources, allowed, proxies string
	expires, grantExpires     string
	updated, tokenHash        string
}

func (p businessPAT) identity() hostlog.Identity {
	a := p.actor
	return hostlog.Identity{Tenant: a.Tenant, User: a.User, Grant: a.Grant, Token: a.Token}
}

func (p businessPAT) fingerprint() string {
	return ClientPreviewVersion(p.identity(), p.scopes, p.grantScopes, p.sources, p.allowed, p.expires, p.grantExpires, p.updated, p.tokenHash)
}

func bindingGrant(id string) bool {
	return strings.HasPrefix(strings.TrimSpace(id), hostlog.BindingPrefix)
}

func ordinaryScopes(scopes string) bool {
	for _, s := range strings.Split(scopes, ",") {
		switch strings.TrimSpace(s) {
		case ClientScopeQuery, ClientScopeCredential:
		default:
			return false
		}
	}
	return true
}

// The same joined identity is checked at preview, submit, final review, use
// and audit. Never select the user's latest manual grant on this path.
func readBusinessPAT(ctx context.Context, q logRowQuery, id hostlog.Identity, hash string, lock bool) (businessPAT, error) {
	var p businessPAT
	stmt := `SELECT u.id,g.tenant_id,g.id,p.id,u.username,u.role,m.role_ids,
 p.scopes,g.scopes,p.expires_at,g.expires_at,g.source_cidrs,COALESCE(g.allowed_tenant_ids,''),g.updated_at,p.token_hash,
 COALESCE(u.login_disabled,0),COALESCE(u.failed_login_count,0),COALESCE(u.locked_at,''),COALESCE(a.cooldown_until,''),
 COALESCE((SELECT value FROM tbl_global_args WHERE key=$1),''),
 COALESCE((SELECT value FROM tbl_global_args WHERE key=$2),'')
 FROM tbl_client_pats p JOIN tbl_client_access_grants g ON g.id=p.grant_id AND g.user_id=p.user_id
 JOIN tbl_users u ON u.id=p.user_id
 JOIN tbl_tenants t ON t.id=g.tenant_id AND t.status='active'
 JOIN tbl_tenant_members m ON m.tenant_id=t.id AND m.user_id=p.user_id AND m.status='active'
 LEFT JOIN tbl_login_attempt a ON a.username=LOWER(u.username)
 WHERE COALESCE(p.revoked_at,'')='' AND g.status='active' AND `
	args := []any{ArgClientAccessEnabled, ArgClientAccessTrustedProxies}
	if hash != "" {
		stmt += "p.token_hash=$3"
		args = append(args, hash)
	} else {
		stmt += "p.id=$3 AND p.user_id=$4 AND g.tenant_id=$5 AND g.id=$6"
		args = append(args, id.Token, id.User, id.Tenant, id.Grant)
	}
	if lock {
		stmt += " FOR UPDATE OF p FOR SHARE OF g,u,t,m"
	}
	a := &p.actor
	var disabled, failed int
	var locked, cooldown, enabled string
	err := q.QueryRowContext(ctx, stmt, args...).Scan(&a.User, &a.Tenant, &a.Grant, &a.Token, &a.Name, &a.Role, &a.MemberRoles,
		&p.scopes, &p.grantScopes, &p.expires, &p.grantExpires, &p.sources, &p.allowed, &p.updated, &p.tokenHash,
		&disabled, &failed, &locked, &cooldown, &enabled, &p.proxies)
	if errors.Is(err, sql.ErrNoRows) {
		return businessPAT{}, ErrLogDenied
	}
	if err != nil {
		return businessPAT{}, err
	}
	now := time.Now()
	if a.User == "" || a.Name == "" || a.Tenant == "" || a.Token == "" || a.Grant == "" || bindingGrant(a.Grant) ||
		p.tokenHash == "" || (hash != "" && hash != p.tokenHash) || (hash == "" && p.identity() != id) || !ordinaryScopes(p.scopes) || !ordinaryScopes(p.grantScopes) ||
		previewLoginBlocked(disabled, failed, locked, cooldown, now) ||
		p.expires != "" && !validLogExpiry(p.expires, now) || p.grantExpires != "" && !validLogExpiry(p.grantExpires, now) {
		return businessPAT{}, ErrLogDenied
	}
	if !clientAccessEnabledValue(enabled) || p.allowed != "" && !slices.Contains(splitIDList(p.allowed), a.Tenant) {
		return businessPAT{}, ErrLogForbidden
	}
	if _, err := clientaccess.NormalizeSourceCIDRs(p.sources); err != nil {
		return businessPAT{}, ErrLogForbidden
	}
	return p, nil
}

func (p businessPAT) snapshot(b hostlog.Binding) (LogBindingSnapshot, error) {
	if p.identity() != b.Identity || b.Fingerprint() == "" {
		return LogBindingSnapshot{}, ErrLogForbidden
	}
	until := b.Expires
	for _, s := range []string{p.expires, p.grantExpires} {
		if s == "" {
			continue
		}
		t, e := time.Parse(time.RFC3339, s)
		if e != nil {
			return LogBindingSnapshot{}, ErrLogDenied
		}
		if t.Before(until) {
			until = t
		}
	}
	return LogBindingSnapshot{Identity: b.Identity, Ref: b.Ref, ResourceVersion: b.Fingerprint(), BaseVersion: p.fingerprint(), Expires: until.UTC().Format(time.RFC3339Nano)}, nil
}

// BindingDeadline limits a grant to the requested days from submission and the earliest upstream expiry.
func BindingDeadline(created string, days int, expires string) (time.Time, error) {
	start, e := time.Parse(time.RFC3339, created)
	limit, err := time.Parse(time.RFC3339, expires)
	if e != nil || err != nil || days < 1 || days > 90 {
		return time.Time{}, ErrLogDenied
	}
	if until := start.Add(time.Duration(days) * 24 * time.Hour); until.Before(limit) {
		limit = until
	}
	return limit.UTC(), nil
}

func (a *ClientApplication) validBinding(it *Issue) bool {
	if a.Version == 1 {
		return a.Binding == nil && a.Mode == ""
	}
	b := a.Binding
	return a.Version == hostlog.BindingVersion && a.Mode == hostlog.BindMode && b != nil && b.User == a.UserID && b.Tenant == it.TenantID && b.Tenant != "" &&
		b.Token != "" && b.Grant != "" && !bindingGrant(b.Grant) && b.Ref != "" && len(b.ResourceVersion) == 64 && len(b.BaseVersion) == 64 &&
		a.Defaults.Scopes == ClientScopeHostLog && a.Defaults.Sources != "" && a.Defaults.Concurrency == 0 && a.Defaults.Timeout == 0 && len(a.Recipients) == 0 && len(a.ExistingGrants) == 0 && a.CustomSources == ""
}

func (d *DB) LogBindingPreview(ctx context.Context, b hostlog.Binding) (LogBindingSnapshot, string, error) {
	return d.LogBindingReview(ctx, b, "")
}

// LogBindingReview excludes only the pending application under review.
func (d *DB) LogBindingReview(ctx context.Context, b hostlog.Binding, issueID string) (LogBindingSnapshot, string, error) {
	p, err := readBusinessPAT(ctx, d, b.Identity, "", false)
	if err != nil {
		return LogBindingSnapshot{}, "", err
	}
	if err := d.LogTarget(ctx, p.actor, b.Host, b.Agent); err != nil {
		return LogBindingSnapshot{}, "", err
	}
	snap, err := p.snapshot(b)
	if err == nil {
		err = bindingConflict(ctx, d, snap, issueID)
	}
	return snap, p.sources, err
}

type LogPolicyReader func() (hostlog.Policy, error)

// Called with the same per-user advisory lock used by ordinary applications.
// Only a pending or live attachment for the same tenant, token and policy
// conflicts. A revoked or expired grant does not block a new approval.
func checkLogApplication(ctx context.Context, tx *sql.Tx, it *Issue, a *ClientApplication, readers []LogPolicyReader) error {
	b := a.Binding
	p, err := readBusinessPAT(ctx, tx, b.Identity, "", true)
	if err != nil || p.fingerprint() != b.BaseVersion || p.actor.Name != it.Submitter {
		return ClientApplyError("原令牌或授权已变更，请重新预览")
	}
	if len(readers) != 1 || readers[0] == nil {
		return ClientApplyError("缺少日志策略")
	}
	policy, err := readers[0]()
	if err != nil {
		return ClientApplyError("日志策略不可用")
	}
	draft, err := policy.Draft(b.Identity, b.Ref, time.Now())
	expected, e := p.snapshot(draft)
	sources, se := clientaccess.NormalizeSourceCIDRs(draft.Sources)
	if err != nil || e != nil || se != nil || expected != *b || sources != a.Defaults.Sources {
		return ClientApplyError("审批范围已变更，请重新预览")
	}
	if err := checkLogTarget(ctx, tx, p.actor, draft.Host, draft.Agent, true); err != nil {
		return ClientApplyError("日志目标不可用")
	}
	if until, e := BindingDeadline(it.CreatedAt, a.Days, b.Expires); e != nil || !until.After(time.Now()) {
		return ClientApplyError("日志授权已到期")
	}
	return bindingConflict(ctx, tx, *b, it.ID)
}

func bindingConflict(ctx context.Context, q clientQuery, b LogBindingSnapshot, except string) error {
	rows, err := q.QueryContext(ctx, `SELECT i.status,COALESCE(g.expires_at,'')
 FROM tbl_issues i LEFT JOIN tbl_client_access_grants g ON g.id=$7||i.id AND g.user_id=$2 AND g.tenant_id=$3 AND g.status='active'
 WHERE i.issue_type=$1 AND i.tenant_id=$3 AND i.id<>$4
 AND (i.status='pending' OR (i.status='executed' AND g.id IS NOT NULL))
 AND CASE WHEN i.issue_type=$1 THEN i.sql_content::jsonb END @>
 jsonb_build_object('version',2,'mode','bind_host_log','user_id',$2::text,'binding',jsonb_build_object('token_id',$5::text,'policy_ref',$6::text))`,
		IssueTypeClientAccessApply, b.User, b.Tenant, except, b.Token, b.Ref, hostlog.BindingPrefix)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var status, expires string
		if err := rows.Scan(&status, &expires); err != nil {
			return err
		}
		end, e := time.Parse(time.RFC3339, expires)
		if status == StatusPending || e != nil || end.After(time.Now()) {
			return ClientApplyError("该令牌已有待审或有效的同一日志授权")
		}
	}
	return rows.Err()
}

func issueLogBinding(ctx context.Context, tx *sql.Tx, it *Issue, a *ClientApplication, reviewer string, now time.Time) (ClientApplyResult, error) {
	until, err := BindingDeadline(it.CreatedAt, a.Days, a.Binding.Expires)
	if err != nil || !until.After(now) {
		return ClientApplyResult{}, ClientApplyError("日志授权已到期")
	}
	at := now.UTC().Format(time.RFC3339)
	g := &ClientAccessGrant{ID: hostlog.BindingPrefix + it.ID, UserID: a.UserID, TenantID: it.TenantID, Scopes: ClientScopeHostLog, Status: ClientAccessStatusActive, Remark: "主机日志附加授权-" + it.TicketNo,
		CreatedBy: reviewer, CreatedAt: at, UpdatedAt: at, ExpiresAt: until.Format(time.RFC3339Nano), SourceCIDRs: a.Defaults.Sources}
	if err := insertClientGrant(ctx, tx, g); err != nil {
		return ClientApplyResult{}, err
	}
	return ClientApplyResult{Mode: hostlog.BindMode, GrantID: a.Binding.Grant, LogGrantID: g.ID, TokenID: a.Binding.Token, ExpiresAt: g.ExpiresAt}, nil
}
