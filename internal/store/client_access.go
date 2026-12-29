package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"

	"auto-dba/internal/clientaccess"
)

const (
	ArgClientAccessEnabled           = "client_access_enabled"
	ArgClientAccessEnforceMachinePAT = "client_access_enforce_machine_pat"
	ArgClientAccessTrustedProxies    = "client_access_trusted_proxies"

	ClientAccessStatusActive  = "active"
	ClientAccessStatusRevoked = "revoked"

	ClientScopeQuery   = "query"
	ClientScopeHostLog = "host_log.read"
	HostLogPrefix      = PATPrefix + "log_"
	// ClientScopeCredential 见 harden.go；须 AllowCredentialScope 才写入

	PATPrefix = "adba_pat_"
)

// ClientAccessGrant 用户本地 AI/CLI/MCP 访问授权。
type ClientAccessGrant struct {
	ID               string `json:"id"`
	UserID           string `json:"user_id"`
	Username         string `json:"username,omitempty"`
	Display          string `json:"display_name,omitempty"`
	TenantID         string `json:"tenant_id,omitempty"`
	Scopes           string `json:"scopes"` // 逗号分隔，默认 query
	ExpiresAt        string `json:"expires_at,omitempty"`
	CreatedBy        string `json:"created_by"`
	Status           string `json:"status"`
	Remark           string `json:"remark,omitempty"`
	SourceCIDRs      string `json:"source_cidrs,omitempty"`
	QueryConcurrency int    `json:"query_concurrency"`
	QueryTimeoutSec  int    `json:"query_timeout_sec"`
	AllowedTenants   string `json:"allowed_tenant_ids,omitempty"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`
}

// AllowedTenantIDs 解析授权上的可访问租户。空表示不限制，仍查全部生效成员。
func (g *ClientAccessGrant) AllowedTenantIDs() []string {
	if g == nil {
		return nil
	}
	return splitIDList(g.AllowedTenants)
}

func splitIDList(raw string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '，' || r == '；'
	}) {
		id := strings.TrimSpace(part)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

const MaxNewPATLifetime = 90 * 24 * time.Hour

// ClampNewPATExpiry 给新签发的 PAT 一个不超过 90 天的到期时间。未填时按 90 天。
func ClampNewPATExpiry(expiresAt string, days int, now time.Time) string {
	maxAt := now.Add(MaxNewPATLifetime)
	expiresAt = strings.TrimSpace(expiresAt)
	if expiresAt != "" {
		if t, err := time.Parse(time.RFC3339, expiresAt); err == nil && t.After(now) {
			if t.After(maxAt) {
				return maxAt.Format(time.RFC3339)
			}
			return t.UTC().Format(time.RFC3339)
		}
	}
	if days <= 0 || days > 90 {
		days = 90
	}
	return now.Add(time.Duration(days) * 24 * time.Hour).Format(time.RFC3339)
}

const (
	DefaultPATQueryConcurrency = 2
	DefaultPATInstanceInflight = 8
	DefaultPATQueryTimeoutSec  = 18
	MaxPATQueryTimeoutSec      = 120
)

// EffectiveQueryConcurrency 未填或 0 时用默认同时在途数。
func (g *ClientAccessGrant) EffectiveQueryConcurrency() int {
	if g == nil || g.QueryConcurrency <= 0 {
		return DefaultPATQueryConcurrency
	}
	return g.QueryConcurrency
}

// EffectiveQueryTimeout 未填或 0 时用默认 18 秒，超过 120 秒按 120 秒。
func (g *ClientAccessGrant) EffectiveQueryTimeout() time.Duration {
	sec := DefaultPATQueryTimeoutSec
	if g != nil && g.QueryTimeoutSec > 0 {
		sec = g.QueryTimeoutSec
	}
	if sec > MaxPATQueryTimeoutSec {
		sec = MaxPATQueryTimeoutSec
	}
	if sec < 1 {
		sec = DefaultPATQueryTimeoutSec
	}
	return time.Duration(sec) * time.Second
}

// ClientPAT 个人访问令牌（仅存哈希；创建时一次性返回明文）。
type ClientPAT struct {
	ID          string `json:"id"`
	UserID      string `json:"user_id"`
	Username    string `json:"username,omitempty"`
	GrantID     string `json:"grant_id"`
	Name        string `json:"name"`
	TokenPrefix string `json:"token_prefix"`
	Status      string `json:"status,omitempty"`
	Scopes      string `json:"scopes"`
	ClientType  string `json:"client_type"` // mcp | cli | local_ai | machine
	ExpiresAt   string `json:"expires_at,omitempty"`
	LastUsedAt  string `json:"last_used_at,omitempty"`
	RevokedAt   string `json:"revoked_at,omitempty"`
	CreatedAt   string `json:"created_at"`
	TokenHash   string `json:"-"`
}

// ClientAPIAudit 机器通道接口访问审计。
type ClientAPIAudit struct {
	ID         string `json:"id"`
	UserID     string `json:"user_id"`
	Username   string `json:"username"`
	TokenID    string `json:"token_id,omitempty"`
	ClientType string `json:"client_type"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	Resource   string `json:"resource,omitempty"`
	IP         string `json:"ip"`
	UserAgent  string `json:"user_agent,omitempty"`
	Status     int    `json:"status"`
	LatencyMS  int64  `json:"latency_ms"`
	Message    string `json:"message,omitempty"`
	CreatedAt  string `json:"created_at"`
}

func (d *DB) ensureClientAccessSchema() error {
	_, err := d.db.Exec(`CREATE TABLE IF NOT EXISTS tbl_client_access_grants (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL,
		tenant_id TEXT NOT NULL DEFAULT '',
		scopes TEXT NOT NULL DEFAULT 'query',
		expires_at TEXT NOT NULL DEFAULT '',
		created_by TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'active',
		remark TEXT NOT NULL DEFAULT '',
		source_cidrs TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`)
	if err != nil {
		return err
	}
	if err = d.ensureColumnIfMissing("tbl_client_access_grants", "source_cidrs", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err = d.ensureColumnIfMissing("tbl_client_access_grants", "query_concurrency", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err = d.ensureColumnIfMissing("tbl_client_access_grants", "query_timeout_sec", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err = d.ensureColumnIfMissing("tbl_client_access_grants", "allowed_tenant_ids", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if _, err = d.db.Exec(`CREATE INDEX IF NOT EXISTS idx_client_access_grants_user ON tbl_client_access_grants(user_id, status)`); err != nil {
		return err
	}
	if _, err = d.db.Exec(`CREATE INDEX IF NOT EXISTS idx_client_access_grants_status_created ON tbl_client_access_grants(status, created_at DESC)`); err != nil {
		return err
	}
	_, err = d.db.Exec(`CREATE TABLE IF NOT EXISTS tbl_client_pats (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL,
		grant_id TEXT NOT NULL,
		name TEXT NOT NULL DEFAULT '',
		token_prefix TEXT NOT NULL DEFAULT '',
		token_hash TEXT NOT NULL UNIQUE,
		scopes TEXT NOT NULL DEFAULT 'query',
		client_type TEXT NOT NULL DEFAULT 'machine',
		expires_at TEXT NOT NULL DEFAULT '',
		last_used_at TEXT NOT NULL DEFAULT '',
		revoked_at TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL
	)`)
	if err != nil {
		return err
	}
	if _, err = d.db.Exec(`CREATE INDEX IF NOT EXISTS idx_client_pats_user ON tbl_client_pats(user_id)`); err != nil {
		return err
	}
	_, err = d.db.Exec(`CREATE TABLE IF NOT EXISTS tbl_client_api_audits (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL DEFAULT '',
		username TEXT NOT NULL DEFAULT '',
		token_id TEXT NOT NULL DEFAULT '',
		client_type TEXT NOT NULL DEFAULT '',
		method TEXT NOT NULL DEFAULT '',
		path TEXT NOT NULL DEFAULT '',
		resource TEXT NOT NULL DEFAULT '',
		ip TEXT NOT NULL DEFAULT '',
		user_agent TEXT NOT NULL DEFAULT '',
		status INTEGER NOT NULL DEFAULT 0,
		latency_ms BIGINT NOT NULL DEFAULT 0,
		message TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL
	)`)
	if err != nil {
		return err
	}
	if _, err = d.db.Exec(`CREATE INDEX IF NOT EXISTS idx_client_api_audits_created ON tbl_client_api_audits(created_at DESC)`); err != nil {
		return err
	}
	if err := d.ensureQueryAuditClientColumns(); err != nil {
		return err
	}
	return d.ensureCredentialAuditsTable()
}

func (d *DB) ensureQueryAuditClientColumns() error {
	for _, col := range []struct{ name, ddl string }{
		{"client_type", `ALTER TABLE tbl_query_audits ADD COLUMN client_type TEXT NOT NULL DEFAULT ''`},
		{"token_id", `ALTER TABLE tbl_query_audits ADD COLUMN token_id TEXT NOT NULL DEFAULT ''`},
		{"client_request_id", `ALTER TABLE tbl_query_audits ADD COLUMN client_request_id TEXT NOT NULL DEFAULT ''`},
	} {
		var n int
		err := d.db.QueryRow(`
			SELECT COUNT(1) FROM information_schema.columns
			WHERE table_name = 'tbl_query_audits' AND column_name = $1
		`, col.name).Scan(&n)
		if err != nil {
			return err
		}
		if n == 0 {
			if _, err := d.db.Exec(col.ddl); err != nil {
				return err
			}
		}
	}
	_, err := d.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_query_audits_client_req ON tbl_query_audits(client_request_id) WHERE client_request_id <> ''`)
	return err
}

func NormalizeClientScopes(raw string) string {
	return NormalizeClientScopesOpt(raw, false)
}

// NormalizeClientScopesOpt allowCredential 为 true 时才保留 credential（二期开关）。
func NormalizeClientScopesOpt(raw string, allowCredential bool) string {
	parts := strings.Split(raw, ",")
	seen := map[string]bool{}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" || seen[p] {
			continue
		}
		switch p {
		case ClientScopeQuery:
		case ClientScopeCredential:
			if !allowCredential {
				continue
			}
		default:
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	if len(out) == 0 {
		return ClientScopeQuery
	}
	return strings.Join(out, ",")
}

func (d *DB) NormalizeClientScopesLive(raw string) string {
	allow := false
	if d != nil {
		allow = d.AllowCredentialScope()
	}
	return NormalizeClientScopesOpt(raw, allow)
}

func ScopeHas(scopes, want string) bool {
	want = strings.ToLower(strings.TrimSpace(want))
	for _, p := range strings.Split(scopes, ",") {
		if strings.ToLower(strings.TrimSpace(p)) == want {
			return true
		}
	}
	return false
}

func (d *DB) ClientAccessEnabled() bool {
	v, _ := d.GetGlobalArg(ArgClientAccessEnabled)
	return clientAccessEnabledValue(v)
}

func clientAccessEnabledValue(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return true
	}
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func (d *DB) ClientAccessTrustedProxyNets() []*net.IPNet {
	raw, _ := d.GetGlobalArg(ArgClientAccessTrustedProxies)
	return clientaccess.ParseTrustedProxies(raw)
}

func (d *DB) ClientAccessEnforceMachinePAT() bool {
	v, _ := d.GetGlobalArg(ArgClientAccessEnforceMachinePAT)
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return true
	}
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func grantExpired(expiresAt string) bool {
	return patExpired(expiresAt, time.Now())
}

func patExpired(expiresAt string, now time.Time) bool {
	expiresAt = strings.TrimSpace(expiresAt)
	if expiresAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		return false
	}
	return now.After(t)
}

// PATDisplayStatus 已吊销优先于已过期，过期时间为空仍是有效。
func PATDisplayStatus(revokedAt, expiresAt string, now time.Time) string {
	if strings.TrimSpace(revokedAt) != "" {
		return ClientAccessStatusRevoked
	}
	if patExpired(expiresAt, now) {
		return "expired"
	}
	return ClientAccessStatusActive
}

// MatchPATKeyword 空关键字匹配全部。只看名称、前缀、类型；管理员才看用户名。
func MatchPATKeyword(name, prefix, clientType, username, keyword string, matchUsername bool) bool {
	keyword = strings.ToLower(strings.TrimSpace(keyword))
	if keyword == "" {
		return true
	}
	fields := []string{name, prefix, clientType}
	if matchUsername {
		fields = append(fields, username)
	}
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), keyword) {
			return true
		}
	}
	return false
}

// SelectClientPATs 先标状态再按状态和关键字收窄，保持原有顺序。
func SelectClientPATs(rows []ClientPAT, status, keyword string, matchUsername bool, now time.Time) []ClientPAT {
	out := make([]ClientPAT, 0, len(rows))
	for _, it := range rows {
		it.Status = PATDisplayStatus(it.RevokedAt, it.ExpiresAt, now)
		if !patStatusWanted(it.Status, status) {
			continue
		}
		if !MatchPATKeyword(it.Name, it.TokenPrefix, it.ClientType, it.Username, keyword, matchUsername) {
			continue
		}
		out = append(out, it)
	}
	return out
}

func patStatusWanted(got, want string) bool {
	switch strings.ToLower(strings.TrimSpace(want)) {
	case "", "all":
		return true
	default:
		return got == want
	}
}

func (d *DB) CreateClientAccessGrant(it *ClientAccessGrant) error {
	if it == nil || strings.TrimSpace(it.UserID) == "" {
		return errors.New("user_id required")
	}
	if bindingGrant(it.ID) {
		return errors.New("附加授权仅可通过审批建立")
	}
	if it.ID == "" {
		it.ID = uuid.NewString()
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if it.CreatedAt == "" {
		it.CreatedAt = now
	}
	it.UpdatedAt = now
	if RequestsHostLog(it.Scopes) {
		if it.Scopes != ClientScopeHostLog || strings.TrimSpace(it.TenantID) == "" || it.AllowedTenants != "" || !validLogExpiry(it.ExpiresAt, time.Now()) {
			return errors.New("日志专用授权须指定租户和有效期，不可混用其他授权")
		}
	} else {
		it.Scopes = d.NormalizeClientScopesLive(it.Scopes)
	}
	it.Status = ClientAccessStatusActive
	it.TenantID = strings.TrimSpace(it.TenantID)
	it.ExpiresAt = strings.TrimSpace(it.ExpiresAt)
	it.CreatedBy = strings.TrimSpace(it.CreatedBy)
	it.Remark = strings.TrimSpace(it.Remark)
	normalized, nerr := clientaccess.NormalizeSourceCIDRs(it.SourceCIDRs)
	if nerr != nil {
		return nerr
	}
	it.SourceCIDRs = normalized
	it.AllowedTenants = strings.Join(splitIDList(it.AllowedTenants), ",")
	if it.QueryConcurrency < 0 {
		it.QueryConcurrency = 0
	}
	if it.QueryTimeoutSec < 0 {
		it.QueryTimeoutSec = 0
	}
	ctx := context.Background()
	return d.withApproverTx(ctx, func(tx *sql.Tx) error {
		if err := lockClientUser(ctx, tx, it.UserID); err != nil {
			return err
		}
		return insertClientGrant(ctx, tx, it)
	})
}

func insertClientGrant(ctx context.Context, tx *sql.Tx, it *ClientAccessGrant) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO tbl_client_access_grants(
		id, user_id, tenant_id, scopes, expires_at, created_by, status, remark, source_cidrs, query_concurrency, query_timeout_sec, allowed_tenant_ids, created_at, updated_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		it.ID, it.UserID, it.TenantID, it.Scopes, it.ExpiresAt, it.CreatedBy, it.Status, it.Remark, it.SourceCIDRs, it.QueryConcurrency, it.QueryTimeoutSec, it.AllowedTenants, it.CreatedAt, it.UpdatedAt)
	return err
}

func (d *DB) UpdateClientAccessGrantSources(id, raw string) error {
	return d.UpdateClientAccessGrantSettings(id, raw, nil, nil, nil)
}

func (d *DB) UpdateClientAccessGrantSettings(id, raw string, concurrency, timeoutSec *int, allowed *string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("id required")
	}
	cur, err := d.GetClientAccessGrant(id)
	if err != nil {
		return err
	}
	if cur == nil || cur.Status != ClientAccessStatusActive {
		return errors.New("授权不存在或已吊销")
	}
	if cur.Scopes == ClientScopeHostLog {
		return errors.New("日志授权变更须重新核准并单独签发")
	}
	normalized, err := clientaccess.NormalizeSourceCIDRs(raw)
	if err != nil {
		return err
	}
	conc, timeout := cur.QueryConcurrency, cur.QueryTimeoutSec
	if concurrency != nil {
		if *concurrency < 0 {
			return errors.New("同时在途数不能为负数")
		}
		conc = *concurrency
	}
	if timeoutSec != nil {
		if *timeoutSec < 0 {
			return errors.New("语句超时不能为负数")
		}
		timeout = *timeoutSec
	}
	allowedTenants := cur.AllowedTenants
	if allowed != nil {
		allowedTenants = strings.Join(splitIDList(*allowed), ",")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := d.Exec(`UPDATE tbl_client_access_grants SET source_cidrs=?, query_concurrency=?, query_timeout_sec=?, allowed_tenant_ids=?, updated_at=? WHERE id=? AND status=?`,
		normalized, conc, timeout, allowedTenants, now, id, ClientAccessStatusActive)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return errors.New("授权不存在或已吊销")
	}
	return nil
}

func (d *DB) RevokeClientAccessGrant(id, by string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("id required")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.Exec(`UPDATE tbl_client_access_grants SET status=?, updated_at=? WHERE id=?`,
		ClientAccessStatusRevoked, now, id)
	if err != nil {
		return err
	}
	if bindingGrant(id) {
		return nil
	}
	_, err = d.Exec(`UPDATE tbl_client_pats SET revoked_at=? WHERE grant_id=? AND (revoked_at IS NULL OR TRIM(revoked_at)='')`, now, id)
	return err
}

func (d *DB) GetClientAccessGrant(id string) (*ClientAccessGrant, error) {
	row := d.QueryRow(`SELECT id, user_id, tenant_id, scopes, expires_at, created_by, status, remark, source_cidrs, query_concurrency, query_timeout_sec, COALESCE(allowed_tenant_ids,''), created_at, updated_at
		FROM tbl_client_access_grants WHERE id=?`, strings.TrimSpace(id))
	return scanClientAccessGrant(row)
}

func (d *DB) ListClientAccessGrants(ctx context.Context, username, status string, page, pageSize int) ([]ClientAccessGrant, int, error) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 20
	}
	where := `WHERE 1=1`
	args := []any{}
	if s := strings.TrimSpace(status); s != "" {
		where += ` AND g.status=?`
		args = append(args, s)
	}
	if s := strings.TrimSpace(username); s != "" {
		where += ` AND (u.username LIKE ? OR u.display_name LIKE ?)`
		like := "%" + s + "%"
		args = append(args, like, like)
	}
	var total int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(1) FROM tbl_client_access_grants g
		LEFT JOIN tbl_users u ON u.id=g.user_id `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	q := `SELECT g.id, g.user_id, COALESCE(u.username,''), COALESCE(u.display_name,''),
		g.tenant_id, g.scopes, g.expires_at, g.created_by, g.status, g.remark, g.source_cidrs, g.query_concurrency, g.query_timeout_sec, COALESCE(g.allowed_tenant_ids,''), g.created_at, g.updated_at
		FROM tbl_client_access_grants g
		LEFT JOIN tbl_users u ON u.id=g.user_id ` + where + ` ORDER BY g.created_at DESC LIMIT ? OFFSET ?`
	args = append(args, pageSize, (page-1)*pageSize)
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []ClientAccessGrant{}
	for rows.Next() {
		var it ClientAccessGrant
		if err := rows.Scan(&it.ID, &it.UserID, &it.Username, &it.Display, &it.TenantID, &it.Scopes,
			&it.ExpiresAt, &it.CreatedBy, &it.Status, &it.Remark, &it.SourceCIDRs, &it.QueryConcurrency, &it.QueryTimeoutSec, &it.AllowedTenants, &it.CreatedAt, &it.UpdatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, it)
	}
	return out, total, rows.Err()
}

// ActiveClientAccessGrantForUser 返回用户当前有效授权（未吊销且未过期）。
func (d *DB) ActiveClientAccessGrantForUser(userID string) (*ClientAccessGrant, error) {
	return d.activeClientAccessGrantForUser(userID, false)
}

// ActiveManualClientAccessGrantForUser 保留手工令牌按最新有效手工授权校验的行为。
func (d *DB) ActiveManualClientAccessGrantForUser(userID string) (*ClientAccessGrant, error) {
	return d.activeClientAccessGrantForUser(userID, true)
}

func (d *DB) activeClientAccessGrantForUser(userID string, manualOnly bool) (*ClientAccessGrant, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, nil
	}
	rows, err := d.Query(`SELECT id, user_id, tenant_id, scopes, expires_at, created_by, status, remark, source_cidrs, query_concurrency, query_timeout_sec, COALESCE(allowed_tenant_ids,''), created_at, updated_at
		FROM tbl_client_access_grants WHERE user_id=? AND status=? ORDER BY created_at DESC`, userID, ClientAccessStatusActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var it ClientAccessGrant
		if err := rows.Scan(&it.ID, &it.UserID, &it.TenantID, &it.Scopes, &it.ExpiresAt, &it.CreatedBy, &it.Status, &it.Remark, &it.SourceCIDRs, &it.QueryConcurrency, &it.QueryTimeoutSec, &it.AllowedTenants, &it.CreatedAt, &it.UpdatedAt); err != nil {
			return nil, err
		}
		if !bindingGrant(it.ID) && !ScopeHas(it.Scopes, ClientScopeHostLog) && (!manualOnly || !it.FromClientApplication()) && !grantExpired(it.ExpiresAt) {
			return &it, nil
		}
	}
	return nil, rows.Err()
}

func scanClientAccessGrant(row *sql.Row) (*ClientAccessGrant, error) {
	var it ClientAccessGrant
	err := row.Scan(&it.ID, &it.UserID, &it.TenantID, &it.Scopes, &it.ExpiresAt, &it.CreatedBy, &it.Status, &it.Remark, &it.SourceCIDRs, &it.QueryConcurrency, &it.QueryTimeoutSec, &it.AllowedTenants, &it.CreatedAt, &it.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &it, nil
}

func HashClientPAT(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])
}

func GenerateClientPATRaw() (raw, prefix string, err error) {
	b := make([]byte, 24)
	if _, err = rand.Read(b); err != nil {
		return "", "", err
	}
	raw = PATPrefix + hex.EncodeToString(b)
	prefix = raw
	if len(prefix) > 16 {
		prefix = prefix[:16]
	}
	return raw, prefix, nil
}

func (d *DB) CreateClientPAT(it *ClientPAT, rawToken string) error {
	if it == nil || strings.TrimSpace(it.UserID) == "" || strings.TrimSpace(it.GrantID) == "" {
		return errors.New("user_id and grant_id required")
	}
	if bindingGrant(it.GrantID) {
		return errors.New("日志附加授权不可签发令牌")
	}
	if strings.TrimSpace(rawToken) == "" {
		return errors.New("token required")
	}
	if it.ID == "" {
		it.ID = uuid.NewString()
	}
	now := time.Now().UTC().Format(time.RFC3339)
	it.CreatedAt = now
	if RequestsHostLog(it.Scopes) || strings.HasPrefix(rawToken, HostLogPrefix) {
		if it.Scopes != ClientScopeHostLog || !strings.HasPrefix(rawToken, HostLogPrefix) || !validLogExpiry(it.ExpiresAt, time.Now()) {
			return errors.New("日志令牌范围或有效期无效")
		}
	} else {
		it.Scopes = d.NormalizeClientScopesLive(it.Scopes)
	}
	it.ClientType = strings.ToLower(strings.TrimSpace(it.ClientType))
	if it.ClientType == "" {
		it.ClientType = "machine"
	}
	it.Name = strings.TrimSpace(it.Name)
	if it.Name == "" {
		it.Name = "default"
	}
	return insertClientPAT(d.Exec, it, rawToken)
}

func insertClientPAT(exec func(string, ...any) (sql.Result, error), it *ClientPAT, rawToken string) error {
	if bindingGrant(it.GrantID) {
		return errors.New("日志附加授权不可签发令牌")
	}
	it.TokenHash = HashClientPAT(rawToken)
	if it.TokenPrefix == "" {
		p := rawToken
		if len(p) > 16 {
			p = p[:16]
		}
		it.TokenPrefix = p
	}
	_, err := exec(`INSERT INTO tbl_client_pats(
		id, user_id, grant_id, name, token_prefix, token_hash, scopes, client_type, expires_at, last_used_at, revoked_at, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		it.ID, it.UserID, it.GrantID, it.Name, it.TokenPrefix, it.TokenHash, it.Scopes, it.ClientType,
		strings.TrimSpace(it.ExpiresAt), "", "", it.CreatedAt)
	return err
}

func (d *DB) ListClientPATsByUser(userID string) ([]ClientPAT, error) {
	return d.ListClientPATRows(context.Background(), userID)
}

// ListClientPATRows 按创建时间倒序列出令牌。userID 为空时列出全部用户。不读取 token_hash。
func (d *DB) ListClientPATRows(ctx context.Context, userID string) ([]ClientPAT, error) {
	q := `SELECT p.id, p.user_id, COALESCE(u.username,''), p.grant_id, p.name, p.token_prefix, p.scopes, p.client_type, p.expires_at, p.last_used_at, p.revoked_at, p.created_at
		FROM tbl_client_pats p
		LEFT JOIN tbl_users u ON u.id = p.user_id`
	args := []any{}
	if s := strings.TrimSpace(userID); s != "" {
		q += ` WHERE p.user_id=?`
		args = append(args, s)
	}
	q += ` ORDER BY p.created_at DESC`
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ClientPAT{}
	for rows.Next() {
		var it ClientPAT
		if err := rows.Scan(&it.ID, &it.UserID, &it.Username, &it.GrantID, &it.Name, &it.TokenPrefix, &it.Scopes, &it.ClientType,
			&it.ExpiresAt, &it.LastUsedAt, &it.RevokedAt, &it.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (d *DB) RevokeClientPAT(id, userID string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := d.Exec(`UPDATE tbl_client_pats SET revoked_at=? WHERE id=? AND user_id=? AND (revoked_at IS NULL OR TRIM(revoked_at)='')`,
		now, strings.TrimSpace(id), strings.TrimSpace(userID))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("token not found")
	}
	return nil
}

// LookupValidClientPAT 按明文令牌查找未吊销、未过期且授权仍有效的 PAT。
func (d *DB) LookupValidClientPAT(raw string) (*ClientPAT, *ClientAccessGrant, *User, error) {
	raw = strings.TrimSpace(raw)
	// 专用令牌不能进入普通路由，尤其不能被工单兼容逻辑改写为 query。
	if strings.HasPrefix(raw, HostLogPrefix) {
		return nil, nil, nil, nil
	}
	if !strings.HasPrefix(raw, PATPrefix) {
		return nil, nil, nil, nil
	}
	hash := HashClientPAT(raw)
	var it ClientPAT
	err := d.QueryRow(`SELECT id, user_id, grant_id, name, token_prefix, token_hash, scopes, client_type, expires_at, last_used_at, revoked_at, created_at
		FROM tbl_client_pats WHERE token_hash=?`, hash).Scan(
		&it.ID, &it.UserID, &it.GrantID, &it.Name, &it.TokenPrefix, &it.TokenHash, &it.Scopes, &it.ClientType,
		&it.ExpiresAt, &it.LastUsedAt, &it.RevokedAt, &it.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if strings.TrimSpace(it.RevokedAt) != "" {
		return nil, nil, nil, errors.New("token revoked")
	}
	if grantExpired(it.ExpiresAt) {
		return nil, nil, nil, errors.New("token expired")
	}
	g, err := d.GetClientAccessGrant(it.GrantID)
	if err != nil {
		return nil, nil, nil, err
	}
	if g == nil || bindingGrant(g.ID) || ScopeHas(it.Scopes, ClientScopeHostLog) || ScopeHas(g.Scopes, ClientScopeHostLog) || g.UserID != it.UserID || g.Status != ClientAccessStatusActive || grantExpired(g.ExpiresAt) {
		return nil, nil, nil, errors.New("access grant inactive")
	}
	u, err := d.GetUserByID(it.UserID)
	if err != nil || u == nil {
		return nil, nil, nil, errors.New("user not found")
	}
	if u.IsLoginBlocked() {
		return nil, nil, nil, errors.New(u.LoginBlockedMessage())
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, _ = d.Exec(`UPDATE tbl_client_pats SET last_used_at=? WHERE id=?`, now, it.ID)
	return &it, g, u, nil
}

// MaxPATLastUsedByUsers 返回这些用户未吊销令牌里最新的 last_used_at。
func (d *DB) MaxPATLastUsedByUsers(userIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if d == nil || len(userIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(userIDs))
	ph := make([]string, 0, len(userIDs))
	for _, id := range userIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		ph = append(ph, "?")
		args = append(args, id)
	}
	if len(args) == 0 {
		return out, nil
	}
	rows, err := d.Query(`SELECT user_id, MAX(last_used_at) FROM tbl_client_pats
		WHERE COALESCE(revoked_at,'')='' AND user_id IN (`+strings.Join(ph, ",")+`)
		GROUP BY user_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid, at string
		if err := rows.Scan(&uid, &at); err != nil {
			return nil, err
		}
		out[uid] = at
	}
	return out, rows.Err()
}

// RecentPATActivity 未吊销且 last_used_at 不早于 since 的令牌。调用方按用户取最新一条。
type RecentPATActivity struct {
	UserID     string
	Username   string
	LastUsedAt string
	ExpiresAt  string
}

func (d *DB) ListRecentPATActivity(since string) ([]RecentPATActivity, error) {
	if d == nil || strings.TrimSpace(since) == "" {
		return nil, nil
	}
	rows, err := d.Query(`SELECT p.user_id, COALESCE(u.username,''), p.last_used_at, COALESCE(p.expires_at,'')
		FROM tbl_client_pats p
		LEFT JOIN tbl_users u ON u.id = p.user_id
		WHERE COALESCE(p.revoked_at,'')='' AND p.last_used_at <> '' AND p.last_used_at >= ?`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RecentPATActivity
	for rows.Next() {
		var it RecentPATActivity
		if err := rows.Scan(&it.UserID, &it.Username, &it.LastUsedAt, &it.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (d *DB) CreateClientAPIAudit(it *ClientAPIAudit) error {
	if it == nil {
		return nil
	}
	if it.ID == "" {
		it.ID = uuid.NewString()
	}
	if it.CreatedAt == "" {
		it.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if len(it.UserAgent) > 512 {
		it.UserAgent = it.UserAgent[:512]
	}
	it.Message = TruncateQueryAuditStatement(it.Message)
	_, err := d.Exec(`INSERT INTO tbl_client_api_audits(
		id, user_id, username, token_id, client_type, method, path, resource, ip, user_agent, status, latency_ms, message, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		it.ID, it.UserID, it.Username, it.TokenID, it.ClientType, it.Method, it.Path, it.Resource,
		it.IP, it.UserAgent, it.Status, it.LatencyMS, it.Message, it.CreatedAt)
	return err
}

type ClientAPIAuditFilter struct {
	Username   string
	ClientType string
	Page       int
	PageSize   int
}

// ListClientAPIAudits 按创建时间取当前页。多取一行判断还有没有下一页，不对整张审计表 COUNT。
func (d *DB) ListClientAPIAudits(ctx context.Context, f ClientAPIAuditFilter) ([]ClientAPIAudit, bool, error) {
	if f.Page <= 0 {
		f.Page = 1
	}
	if f.PageSize <= 0 || f.PageSize > 200 {
		f.PageSize = 20
	}
	where := `WHERE 1=1`
	args := []any{}
	if s := strings.TrimSpace(f.Username); s != "" {
		where += ` AND username LIKE ?`
		args = append(args, "%"+s+"%")
	}
	if s := strings.TrimSpace(f.ClientType); s != "" {
		where += ` AND client_type=?`
		args = append(args, strings.ToLower(s))
	}
	q := `SELECT id, user_id, username, token_id, client_type, method, path, resource, ip, user_agent, status, latency_ms, message, created_at
		FROM tbl_client_api_audits ` + where + ` ORDER BY created_at DESC LIMIT ? OFFSET ?`
	args = append(args, f.PageSize+1, (f.Page-1)*f.PageSize)
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []ClientAPIAudit{}
	for rows.Next() {
		var it ClientAPIAudit
		if err := rows.Scan(&it.ID, &it.UserID, &it.Username, &it.TokenID, &it.ClientType, &it.Method, &it.Path, &it.Resource,
			&it.IP, &it.UserAgent, &it.Status, &it.LatencyMS, &it.Message, &it.CreatedAt); err != nil {
			return nil, false, err
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(out) > f.PageSize
	if hasMore {
		out = out[:f.PageSize]
	}
	return out, hasMore, nil
}
