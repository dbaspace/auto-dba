package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"time"

	"auto-dba/internal/clientaccess"
)

// Never normalize a malformed or mixed log scope to the default query scope.
func RequestsHostLog(raw string) bool {
	return strings.Contains(strings.ToLower(raw), ClientScopeHostLog)
}

// GenerateScopedPAT keeps the normal token format intact. The reserved marker
// also keeps log credentials out of the legacy query/approval path.
func GenerateScopedPAT(scope string) (string, string, error) {
	raw, prefix, err := GenerateClientPATRaw()
	if err == nil && scope == ClientScopeHostLog {
		raw = HostLogPrefix + strings.TrimPrefix(raw, PATPrefix)
		prefix = raw[:16]
	}
	return raw, prefix, err
}

func validLogExpiry(s string, now time.Time) bool {
	end, err := time.Parse(time.RFC3339, s)
	return err == nil && end.After(now)
}

func (d *DB) HostLogGrant(ctx context.Context, id, uid, tenant string) (*ClientAccessGrant, error) {
	if bindingGrant(id) {
		return nil, nil
	}
	g, err := scanClientAccessGrant(d.QueryRowContext(ctx, `SELECT id,user_id,tenant_id,scopes,expires_at,created_by,status,remark,source_cidrs,query_concurrency,query_timeout_sec,COALESCE(allowed_tenant_ids,''),created_at,updated_at
 FROM tbl_client_access_grants WHERE id=? AND user_id=? AND tenant_id=?`, id, uid, tenant))
	if err != nil || g == nil {
		return nil, err
	}
	if bindingGrant(g.ID) || tenant == "" || g.Scopes != ClientScopeHostLog || g.Status != ClientAccessStatusActive || !validLogExpiry(g.ExpiresAt, time.Now()) || g.AllowedTenants != "" {
		return nil, nil
	}
	return g, nil
}

type LogActor struct {
	User, Tenant, Grant, Token string
	Name, Role, MemberRoles    string
	LogGrant                   string
	Until                      time.Time
	proof                      logBindingProof
}

var ErrLogDenied = errors.New("log access denied")
var ErrLogForbidden = errors.New("log channel forbidden")

// AuthorizeLog does not attach profiles or refresh login attempts. In particular
// there is no fallback to an account's latest grant or first tenant.
func (d *DB) AuthorizeLog(ctx context.Context, raw, peer, forwarded, proto string, secure bool) (LogActor, error) {
	var a LogActor
	if !strings.HasPrefix(raw, HostLogPrefix) {
		return a, ErrLogDenied
	}
	var disabled, failed int
	var locked, cooldown, expires, grantExpires, sources, enabled, proxies string
	err := d.QueryRowContext(ctx, `SELECT u.id,g.tenant_id,g.id,p.id,u.username,u.role,m.role_ids,
 COALESCE(u.login_disabled,0),COALESCE(u.failed_login_count,0),COALESCE(u.locked_at,''),COALESCE(a.cooldown_until,''),
 p.expires_at,g.expires_at,g.source_cidrs,
 COALESCE((SELECT value FROM tbl_global_args WHERE key=?),''),
 COALESCE((SELECT value FROM tbl_global_args WHERE key=?),'')
 FROM tbl_client_pats p JOIN tbl_client_access_grants g ON g.id=p.grant_id AND g.user_id=p.user_id
 JOIN tbl_users u ON u.id=p.user_id
 JOIN tbl_tenants t ON t.id=g.tenant_id AND t.status='active'
 JOIN tbl_tenant_members m ON m.tenant_id=t.id AND m.user_id=p.user_id AND m.status='active'
 LEFT JOIN tbl_login_attempt a ON a.username=LOWER(u.username)
 WHERE p.token_hash=? AND p.scopes=? AND g.scopes=? AND g.status='active'
 AND COALESCE(g.allowed_tenant_ids,'')='' AND COALESCE(p.revoked_at,'')=''`,
		ArgClientAccessEnabled, ArgClientAccessTrustedProxies, HashClientPAT(raw), ClientScopeHostLog, ClientScopeHostLog).Scan(
		&a.User, &a.Tenant, &a.Grant, &a.Token, &a.Name, &a.Role, &a.MemberRoles, &disabled, &failed, &locked, &cooldown, &expires, &grantExpires, &sources, &enabled, &proxies)
	if errors.Is(err, sql.ErrNoRows) {
		return LogActor{}, ErrLogDenied
	}
	if err != nil {
		return LogActor{}, err
	}
	now := time.Now()
	if bindingGrant(a.Grant) || a.Name == "" || a.Tenant == "" || previewLoginBlocked(disabled, failed, locked, cooldown, now) ||
		!validLogExpiry(expires, now) || !validLogExpiry(grantExpires, now) {
		return LogActor{}, ErrLogDenied
	}
	if !clientAccessEnabledValue(enabled) || !logSourceAllowed(peer, forwarded, proto, secure, proxies, sources) {
		return LogActor{}, ErrLogForbidden
	}
	return a, nil
}

func logSourceAllowed(peer, forwarded, proto string, secure bool, proxies string, sources ...string) bool {
	trusted := clientaccess.ParseTrustedProxies(proxies)
	if !secure && proto == "https" {
		host, _, err := net.SplitHostPort(peer)
		if err == nil && net.ParseIP(strings.TrimSpace(strings.SplitN(forwarded, ",", 2)[0])) != nil {
			for _, n := range trusted {
				if n.Contains(net.ParseIP(host)) {
					secure = true
					break
				}
			}
		}
	}
	if !secure {
		return false
	}
	ip := clientaccess.ObservedClientIP(peer, forwarded, trusted)
	for _, s := range sources {
		if !clientaccess.SourceAllows(s, ip) {
			return false
		}
	}
	return true
}

// LogTarget reads only the ACL and host binding, never host/agent credentials.
func (d *DB) LogTarget(ctx context.Context, a LogActor, host, agent string) error {
	return checkLogTarget(ctx, d, a, host, agent, false)
}
func checkLogTarget(ctx context.Context, q logRowQuery, a LogActor, host, agent string, lock bool) error {
	var it Instance
	var users, roles, tags string
	stmt := `SELECT i.db_type,COALESCE(i.visibility,'global'),COALESCE(i.access_users,'[]'),COALESCE(i.role_ids,'[]'),b.tags
 FROM tbl_instances i JOIN tbl_backup_agents b ON i.tenant_id=b.tenant_id
 WHERE i.id=$1 AND i.tenant_id=$2 AND b.id=$3`
	if lock {
		stmt += " FOR SHARE OF i,b"
	}
	err := q.QueryRowContext(ctx, stmt, host, a.Tenant, agent).Scan(&it.DBType, &it.Visibility, &users, &roles, &tags)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrLogDenied
	}
	if err != nil {
		return err
	}
	it.AccessUsers = decodeStringSlice(users)
	it.RoleIDs = decodeStringSlice(roles)
	v := Viewer{Username: a.Name, RoleIDs: decodeRoleIDs(a.MemberRoles), Privileged: isPrivilegedRole(a.Role)}
	if !IsHostInstanceType(it.DBType) || !it.VisibleTo(v) || (it.Visibility != "private" && it.Visibility != "global") {
		return ErrLogDenied
	}
	matches := 0
	for _, tag := range strings.Split(tags, ",") {
		tag = strings.TrimSpace(tag)
		if strings.HasPrefix(tag, "host:") {
			if tag != BackupAgentHostTag(host) {
				return ErrLogDenied
			}
			matches++
		}
	}
	if matches != 1 {
		return ErrLogDenied
	}
	return nil
}

// LogAudit only accepts fixed classifications and verified identifiers.
func (d *DB) LogAudit(ctx context.Context, a LogActor, request, host, source string, status int, code string) error {
	grant := a.Grant
	if a.LogGrant != "" {
		grant = a.LogGrant
	}
	resource, err := json.Marshal(map[string]string{"tenant_id": a.Tenant, "grant_id": grant, "host_id": host, "source_id": source})
	if err != nil {
		return err
	}
	return d.withApproverTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if status == 200 && a.LogGrant != "" {
			if err := auditBoundLog(ctx, tx, a, host, source); err != nil {
				return err
			}
		} else if status == 200 {
			res, err := tx.ExecContext(ctx, d.rewrite(`UPDATE tbl_client_pats SET last_used_at=? WHERE id=? AND grant_id=? AND scopes=? AND COALESCE(revoked_at,'')='' AND EXISTS (SELECT 1 FROM tbl_client_access_grants g WHERE g.id=tbl_client_pats.grant_id AND g.user_id=tbl_client_pats.user_id AND g.status='active' AND g.scopes=tbl_client_pats.scopes)`), now, a.Token, a.Grant, ClientScopeHostLog)
			if err != nil {
				return err
			}
			if n, e := res.RowsAffected(); e != nil || n != 1 {
				return ErrLogDenied
			}
		}
		_, err := tx.ExecContext(ctx, d.rewrite(`INSERT INTO tbl_client_api_audits(id,user_id,token_id,client_type,method,path,resource,status,message,created_at) VALUES(?,?,?,'host_log','POST','/api/v1/query/host-logs',?,?,?,?)`), request, a.User, a.Token, string(resource), status, code, now)
		return err
	})
}
