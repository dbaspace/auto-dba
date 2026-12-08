package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// AccessDomain 访问域名资源（由实例 domains / domain_name 同步，可按租户划拨）。
type AccessDomain struct {
	ID           string   `json:"id"`
	TenantID     string   `json:"tenant_id"`
	TenantName   string   `json:"tenant_name,omitempty"`
	InstanceID   string   `json:"instance_id"`
	InstanceName string   `json:"instance_name,omitempty"` // 运行时填充，非表列
	Domain       string   `json:"domain"`
	EnvCode      string   `json:"env_code"`
	DBType       string   `json:"db_type"`
	Approvers    []string `json:"approvers,omitempty"`
	Port         int      `json:"port,omitempty"` // 运行时填充，非表列
	CreatedAt    string   `json:"created_at"`
	UpdatedAt    string   `json:"updated_at"`
}

// SyncAccessDomainsResult 同步统计。
type SyncAccessDomainsResult struct {
	Created int `json:"created"`
	Updated int `json:"updated"`
	Deleted int `json:"deleted"`
	Skipped int `json:"skipped"`
}

const accessDomainCols = `id, COALESCE(tenant_id,''), COALESCE(instance_id,''), domain, COALESCE(env_code,''), COALESCE(db_type,''), COALESCE(approvers,''), created_at, updated_at`

func normalizeAccessDomainHost(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimRight(s, ".")
	return strings.ToLower(s)
}

// NormalizeEngineType 统一引擎别名，避免 mysql/pg 串写或唯一键冲突。
func NormalizeEngineType(dbType string) string {
	n := strings.ToLower(strings.TrimSpace(dbType))
	switch n {
	case "postgresql", "pg", "pgsql":
		return "postgres"
	case "mssql":
		return "sqlserver"
	case "cockroach", "cockroadchdb":
		return "cockroachdb"
	default:
		return n
	}
}

func instanceDomainList(it *Instance) []string {
	if it == nil {
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(it.Domains)+1)
	add := func(raw string) {
		h := normalizeAccessDomainHost(raw)
		if h == "" {
			return
		}
		if _, ok := seen[h]; ok {
			return
		}
		seen[h] = struct{}{}
		out = append(out, h)
	}
	for _, d := range it.Domains {
		add(d)
	}
	add(it.DomainName)
	return out
}

func (d *DB) ensureAccessDomainsTable() error {
	if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS tbl_access_domains (
		id TEXT PRIMARY KEY,
		tenant_id TEXT NOT NULL,
		instance_id TEXT NOT NULL,
		domain TEXT NOT NULL,
		env_code TEXT NOT NULL DEFAULT '',
		db_type TEXT NOT NULL,
		approvers TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		UNIQUE(domain, db_type)
	)`); err != nil {
		return err
	}
	if _, err := d.Exec(`ALTER TABLE tbl_access_domains ADD COLUMN IF NOT EXISTS approvers TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if _, err := d.Exec(`CREATE INDEX IF NOT EXISTS idx_access_domains_tenant ON tbl_access_domains(tenant_id)`); err != nil {
		return err
	}
	if _, err := d.Exec(`CREATE INDEX IF NOT EXISTS idx_access_domains_instance ON tbl_access_domains(instance_id)`); err != nil {
		return err
	}
	_, err := d.Exec(`CREATE INDEX IF NOT EXISTS idx_access_domains_env_type ON tbl_access_domains(env_code, db_type)`)
	return err
}

func scanAccessDomain(row interface{ Scan(dest ...any) error }) (*AccessDomain, error) {
	var it AccessDomain
	var approvers string
	if err := row.Scan(&it.ID, &it.TenantID, &it.InstanceID, &it.Domain, &it.EnvCode, &it.DBType, &approvers, &it.CreatedAt, &it.UpdatedAt); err != nil {
		return nil, err
	}
	it.Approvers = decodeStringSlice(approvers)
	return &it, nil
}

func (d *DB) GetAccessDomain(id string) (*AccessDomain, error) {
	found, err := d.getAccessDomainsByIDs(context.Background(), []string{id})
	if err != nil || found == nil {
		return nil, err
	}
	return found[strings.TrimSpace(id)], nil
}

func (d *DB) getAccessDomainsByIDs(ctx context.Context, ids []string) (map[string]*AccessDomain, error) {
	out := map[string]*AccessDomain{}
	if ctx == nil {
		ctx = context.Background()
	}
	for _, part := range chunkStrings(uniqueTrimmed(ids), idQueryChunk) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		rows, err := d.QueryContext(ctx, `SELECT `+accessDomainCols+` FROM tbl_access_domains WHERE id IN (?`+strings.Repeat(",?", len(part)-1)+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			it, err := scanAccessDomain(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out[it.ID] = it
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ListAccessDomainsByInstance 返回该实例在域名管理中的地址。dbType 为空则不按引擎过滤。
func (d *DB) ListAccessDomainsByInstance(instanceID, dbType string) ([]AccessDomain, error) {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return nil, nil
	}
	want := NormalizeEngineType(dbType)
	rows, err := d.Query(
		`SELECT `+accessDomainCols+` FROM tbl_access_domains WHERE instance_id=? ORDER BY domain`,
		instanceID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AccessDomain
	for rows.Next() {
		it, err := scanAccessDomain(rows)
		if err != nil {
			return nil, err
		}
		if want != "" && NormalizeEngineType(it.DBType) != want {
			continue
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

func (d *DB) GetAccessDomainByDomainType(domain, dbType string) (*AccessDomain, error) {
	domain = normalizeAccessDomainHost(domain)
	dbType = NormalizeEngineType(dbType)
	if domain == "" || dbType == "" {
		return nil, nil
	}
	it, err := scanAccessDomain(d.QueryRow(
		`SELECT `+accessDomainCols+` FROM tbl_access_domains WHERE domain=? AND db_type=?`,
		domain, dbType,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return it, err
}

func (d *DB) ListAccessDomains(dbType, envCode, q string) ([]AccessDomain, error) {
	return d.ListAccessDomainsContext(context.Background(), dbType, envCode, q)
}

func (d *DB) ListAccessDomainsContext(ctx context.Context, dbType, envCode, q string) ([]AccessDomain, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	dbType = NormalizeEngineType(dbType)
	envCode = strings.TrimSpace(envCode)
	q = strings.TrimSpace(q)
	query := `SELECT ` + accessDomainCols + ` FROM tbl_access_domains WHERE 1=1`
	var args []any
	if dbType != "" {
		query += ` AND db_type=?`
		args = append(args, dbType)
	}
	if envCode != "" {
		query += ` AND env_code=?`
		args = append(args, envCode)
	}
	if q != "" {
		query += ` AND (domain LIKE ? OR instance_id LIKE ? OR env_code LIKE ?)`
		like := "%" + q + "%"
		args = append(args, like, like, like)
	}
	query += ` ORDER BY created_at DESC, domain`
	rows, err := d.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AccessDomain
	for rows.Next() {
		it, err := scanAccessDomain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

func (d *DB) ListAccessDomainsInTenant(tenantID, dbType, envCode, q string) ([]AccessDomain, error) {
	return d.ListAccessDomainsInTenantContext(context.Background(), tenantID, dbType, envCode, q)
}

func (d *DB) ListAccessDomainsInTenantContext(ctx context.Context, tenantID, dbType, envCode, q string) ([]AccessDomain, error) {
	return d.listAccessDomainsInTenant(ctx, tenantID, dbType, envCode, q)
}

func (d *DB) GetAccessDomainsByIDsContext(ctx context.Context, ids []string) (map[string]*AccessDomain, error) {
	return d.getAccessDomainsByIDs(ctx, ids)
}

func (d *DB) listAccessDomainsInTenant(ctx context.Context, tenantID, dbType, envCode, q string) ([]AccessDomain, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	tenantID = strings.TrimSpace(tenantID)
	dbType = NormalizeEngineType(dbType)
	envCode = strings.TrimSpace(envCode)
	q = strings.TrimSpace(q)
	query := `SELECT ` + accessDomainCols + ` FROM tbl_access_domains WHERE COALESCE(tenant_id,'')=?`
	args := []any{tenantID}
	if dbType != "" {
		query += ` AND db_type=?`
		args = append(args, dbType)
	}
	if envCode != "" {
		query += ` AND env_code=?`
		args = append(args, envCode)
	}
	if q != "" {
		query += ` AND (domain LIKE ? OR instance_id LIKE ? OR env_code LIKE ?)`
		like := "%" + q + "%"
		args = append(args, like, like, like)
	}
	query += ` ORDER BY created_at DESC, domain`
	rows, err := d.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AccessDomain
	for rows.Next() {
		it, err := scanAccessDomain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

// InstanceReachableViaAccessDomain 本租户是否通过域名归属或 domain grant 可见该实例。
func (d *DB) InstanceReachableViaAccessDomain(instanceID, tenantID, userID string) (bool, error) {
	instanceID = strings.TrimSpace(instanceID)
	tenantID = strings.TrimSpace(tenantID)
	if instanceID == "" || tenantID == "" {
		return false, nil
	}
	var n int
	if err := d.QueryRow(
		`SELECT COUNT(1) FROM tbl_access_domains WHERE instance_id=? AND COALESCE(tenant_id,'')=?`,
		instanceID, tenantID,
	).Scan(&n); err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	gs, err := d.ListTenantGrantsTo(tenantID, userID)
	if err != nil {
		return false, err
	}
	for _, g := range gs {
		if g.ResourceType != "domain" {
			continue
		}
		it, err := d.GetAccessDomain(g.ResourceID)
		if err != nil || it == nil {
			continue
		}
		if strings.TrimSpace(it.InstanceID) == instanceID {
			return true, nil
		}
	}
	return false, nil
}

func (d *DB) ListGrantedAccessDomains(toTenantID, toUserID, dbType, envCode, q string) ([]AccessDomain, error) {
	return d.ListGrantedAccessDomainsContext(context.Background(), toTenantID, toUserID, dbType, envCode, q)
}

// ListGrantedAccessDomainsContext 返回授给该租户或用户的域名。
// 域名授权仍按资源 id 精确匹配。已登记库、实例授权不升成实例级可见库，只补上该实例里仍归属授权方的域名，供工单数据源下拉选中地址。
func (d *DB) ListGrantedAccessDomainsContext(ctx context.Context, toTenantID, toUserID, dbType, envCode, q string) ([]AccessDomain, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	gs, err := d.ListTenantGrantsToContext(ctx, toTenantID, toUserID)
	if err != nil {
		return nil, err
	}
	dbType = NormalizeEngineType(dbType)
	envCode = strings.TrimSpace(envCode)
	q = strings.TrimSpace(q)
	var domainIDs, dbIDs, instIDs []string
	for _, g := range gs {
		id := strings.TrimSpace(g.ResourceID)
		if id == "" {
			continue
		}
		switch g.ResourceType {
		case "domain":
			domainIDs = append(domainIDs, id)
		case "database":
			dbIDs = append(dbIDs, id)
		case "instance":
			instIDs = append(instIDs, id)
		}
	}
	found, err := d.getAccessDomainsByIDs(ctx, domainIDs)
	if err != nil {
		return nil, err
	}
	dbs, err := d.getDatabasesByIDs(ctx, dbIDs)
	if err != nil {
		return nil, err
	}
	insts, err := d.getInstancesByIDs(ctx, instanceCols, instIDs)
	if err != nil {
		return nil, err
	}
	owners := map[string]map[string]struct{}{}
	addOwner := func(instanceID, tenantID string) {
		instanceID = strings.TrimSpace(instanceID)
		tenantID = strings.TrimSpace(tenantID)
		if instanceID == "" || tenantID == "" {
			return
		}
		m := owners[instanceID]
		if m == nil {
			m = map[string]struct{}{}
			owners[instanceID] = m
		}
		m[tenantID] = struct{}{}
	}
	for _, g := range gs {
		from := strings.TrimSpace(g.FromTenantID)
		switch g.ResourceType {
		case "database":
			db := dbs[strings.TrimSpace(g.ResourceID)]
			if db == nil || from != strings.TrimSpace(db.TenantID) {
				continue
			}
			addOwner(db.InstanceID, from)
		case "instance":
			inst := insts[strings.TrimSpace(g.ResourceID)]
			if inst == nil || from != strings.TrimSpace(inst.TenantID) {
				continue
			}
			addOwner(inst.ID, from)
		}
	}
	ownerInst := make([]string, 0, len(owners))
	for id := range owners {
		ownerInst = append(ownerInst, id)
	}
	viaInst, err := d.listAccessDomainsByInstanceIDs(ctx, ownerInst)
	if err != nil {
		return nil, err
	}
	var out []AccessDomain
	seen := map[string]struct{}{}
	appendVisible := func(it *AccessDomain) {
		if it == nil || !grantedAccessDomainVisible(it, dbType, envCode, q) {
			return
		}
		if _, ok := seen[it.ID]; ok {
			return
		}
		seen[it.ID] = struct{}{}
		out = append(out, *it)
	}
	for _, g := range gs {
		if g.ResourceType != "domain" {
			continue
		}
		it := found[strings.TrimSpace(g.ResourceID)]
		if it == nil || strings.TrimSpace(g.FromTenantID) != strings.TrimSpace(it.TenantID) {
			continue
		}
		appendVisible(it)
	}
	for i := range viaInst {
		it := &viaInst[i]
		tenants := owners[strings.TrimSpace(it.InstanceID)]
		if _, ok := tenants[strings.TrimSpace(it.TenantID)]; !ok {
			continue
		}
		appendVisible(it)
	}
	return out, nil
}

func grantedAccessDomainVisible(it *AccessDomain, dbType, envCode, q string) bool {
	if it == nil || strings.TrimSpace(it.ID) == "" {
		return false
	}
	if dbType != "" && NormalizeEngineType(it.DBType) != dbType {
		return false
	}
	if envCode != "" && it.EnvCode != envCode {
		return false
	}
	if q == "" {
		return true
	}
	ql := strings.ToLower(q)
	return strings.Contains(strings.ToLower(it.Domain), ql) ||
		strings.Contains(strings.ToLower(it.EnvCode), ql) ||
		strings.Contains(strings.ToLower(it.InstanceID), ql)
}

func (d *DB) listAccessDomainsByInstanceIDs(ctx context.Context, instanceIDs []string) ([]AccessDomain, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var out []AccessDomain
	for _, part := range chunkStrings(uniqueTrimmed(instanceIDs), idQueryChunk) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		rows, err := d.QueryContext(ctx, `SELECT `+accessDomainCols+` FROM tbl_access_domains WHERE instance_id IN (?`+strings.Repeat(",?", len(part)-1)+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			it, err := scanAccessDomain(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, *it)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// removeInstanceDomainHost 从实例域名列表拿掉一条。domain_name 若就是这一条则清空，其余域名留给规范化补回。
func removeInstanceDomainHost(domains []string, domainName, host string) (next []string, nextName string, changed bool) {
	host = normalizeAccessDomainHost(host)
	nextName = domainName
	if host == "" {
		return append([]string{}, domains...), nextName, false
	}
	next = make([]string, 0, len(domains))
	for _, raw := range domains {
		if normalizeAccessDomainHost(raw) == host {
			changed = true
			continue
		}
		next = append(next, raw)
	}
	if normalizeAccessDomainHost(domainName) == host {
		nextName = ""
		changed = true
	}
	return next, nextName, changed
}

// DeleteAccessDomain 删除域名行，并从关联实例的域名列表去掉这一条，避免一键同步重建。不删除实例。
func (d *DB) DeleteAccessDomain(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("域名不存在")
	}
	row, err := d.GetAccessDomain(id)
	if err != nil {
		return err
	}
	if row == nil {
		return fmt.Errorf("域名不存在")
	}
	if strings.TrimSpace(row.InstanceID) != "" {
		inst, err := d.GetInstance(row.InstanceID)
		if err != nil {
			return err
		}
		if inst != nil {
			next, name, changed := removeInstanceDomainHost(inst.Domains, inst.DomainName, row.Domain)
			if changed {
				inst.Domains = next
				inst.DomainName = name
				if err := d.UpdateInstance(inst); err != nil {
					return err
				}
			}
		}
	}
	if _, err := d.Exec(`DELETE FROM tbl_tenant_grants WHERE resource_type=? AND resource_id=?`, "domain", id); err != nil {
		return err
	}
	res, err := d.Exec(`DELETE FROM tbl_access_domains WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("域名不存在")
	}
	return nil
}

func (d *DB) AssignAccessDomainTenant(id, toTenantID string) error {
	id = strings.TrimSpace(id)
	toTenantID = strings.TrimSpace(toTenantID)
	if id == "" || toTenantID == "" {
		return fmt.Errorf("域名与目标租户必填")
	}
	if t, err := d.GetTenant(toTenantID); err != nil || t == nil {
		return fmt.Errorf("目标租户不存在")
	}
	row, err := d.GetAccessDomain(id)
	if err != nil {
		return err
	}
	if row == nil {
		return fmt.Errorf("域名不存在")
	}
	if strings.TrimSpace(row.TenantID) == toTenantID {
		return nil
	}
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.Exec(d.rewrite(`UPDATE tbl_access_domains SET tenant_id=?, updated_at=? WHERE id=?`), toTenantID, now, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("域名不存在")
	}
	if _, err := d.migrateResourceGrantsOnAssignTx(tx, "domain", id, toTenantID); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdateAccessDomainApprovers 只写 Redis 域名的审核人。同步和划拨不调用这里。
func (d *DB) UpdateAccessDomainApprovers(id string, approvers []string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("域名不存在")
	}
	row, err := d.GetAccessDomain(id)
	if err != nil {
		return err
	}
	if row == nil {
		return fmt.Errorf("域名不存在")
	}
	if NormalizeEngineType(row.DBType) != "redis" {
		return fmt.Errorf("仅 Redis 域名可设置审核人")
	}
	seen := map[string]struct{}{}
	cleaned := make([]string, 0, len(approvers))
	for _, raw := range approvers {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		cleaned = append(cleaned, name)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := d.Exec(`UPDATE tbl_access_domains SET approvers=?, updated_at=? WHERE id=?`, encodeJSON(cleaned), now, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("域名不存在")
	}
	return nil
}

// DomainApproverBatchResult 批量追加或撤销 Redis 域名审核人的结果。
type DomainApproverBatchResult struct {
	OKCount int      `json:"ok_count"`
	Skipped []string `json:"skipped"`
	Dropped []string `json:"dropped"`
}

// LoadRedisDomainsSameTenant 读取勾选的 Redis 域名。类型不是 Redis、或跨租户时整批拒绝。
func (d *DB) LoadRedisDomainsSameTenant(ids []string) ([]AccessDomain, string, error) {
	seen := map[string]struct{}{}
	out := make([]AccessDomain, 0, len(ids))
	tenant := ""
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		row, err := d.GetAccessDomain(id)
		if err != nil {
			return nil, "", err
		}
		if row == nil {
			return nil, "", fmt.Errorf("域名不存在")
		}
		if NormalizeEngineType(row.DBType) != "redis" {
			return nil, "", fmt.Errorf("仅 Redis 域名可设置审核人")
		}
		tid := strings.TrimSpace(row.TenantID)
		if tenant == "" {
			tenant = tid
		} else if tid != tenant {
			return nil, "", fmt.Errorf("请选择同一租户下的域名")
		}
		out = append(out, *row)
	}
	if len(out) == 0 {
		return nil, "", fmt.Errorf("请先勾选域名")
	}
	return out, tenant, nil
}

// BatchAppendAccessDomainApprovers 把审核人追加到各域名现有名单。members 是小写用户名到规范用户名；不在集合里的名字记入 dropped，不让整批失败。
func (d *DB) BatchAppendAccessDomainApprovers(ids, add []string, members map[string]string) (DomainApproverBatchResult, error) {
	list, _, err := d.LoadRedisDomainsSameTenant(ids)
	if err != nil {
		return DomainApproverBatchResult{}, err
	}
	var res DomainApproverBatchResult
	droppedSeen := map[string]struct{}{}
	for _, row := range list {
		merged, dropped, changed := mergeDomainApprovers(row.Approvers, add, members)
		for _, name := range dropped {
			if _, ok := droppedSeen[strings.ToLower(name)]; ok {
				continue
			}
			droppedSeen[strings.ToLower(name)] = struct{}{}
			res.Dropped = append(res.Dropped, name)
		}
		if !changed {
			res.Skipped = append(res.Skipped, domainBatchLabel(row))
			continue
		}
		if err := d.UpdateAccessDomainApprovers(row.ID, merged); err != nil {
			return res, err
		}
		res.OKCount++
	}
	return res, nil
}

// BatchRemoveAccessDomainApprovers 从各域名名单去掉指定审核人。该域名上没有这些人则跳过；名单可以撤空。
func (d *DB) BatchRemoveAccessDomainApprovers(ids, remove []string) (DomainApproverBatchResult, error) {
	list, _, err := d.LoadRedisDomainsSameTenant(ids)
	if err != nil {
		return DomainApproverBatchResult{}, err
	}
	var res DomainApproverBatchResult
	for _, row := range list {
		merged, removed := subtractDomainApprovers(row.Approvers, remove)
		if len(removed) == 0 {
			res.Skipped = append(res.Skipped, domainBatchLabel(row))
			continue
		}
		if err := d.UpdateAccessDomainApprovers(row.ID, merged); err != nil {
			return res, err
		}
		res.OKCount++
	}
	return res, nil
}

func domainBatchLabel(row AccessDomain) string {
	if name := strings.TrimSpace(row.Domain); name != "" {
		return name
	}
	return row.ID
}

func mergeDomainApprovers(existing, add []string, members map[string]string) (merged, dropped []string, changed bool) {
	seen := map[string]struct{}{}
	existKeys := map[string]struct{}{}
	for _, raw := range existing {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		canon, ok := members[strings.ToLower(name)]
		if !ok || canon == "" {
			dropped = append(dropped, name)
			changed = true
			continue
		}
		key := strings.ToLower(canon)
		existKeys[key] = struct{}{}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		merged = append(merged, canon)
	}
	for _, raw := range add {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		canon, ok := members[strings.ToLower(name)]
		if !ok || canon == "" {
			dropped = append(dropped, name)
			continue
		}
		key := strings.ToLower(canon)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		merged = append(merged, canon)
		if _, had := existKeys[key]; !had {
			changed = true
		}
	}
	if merged == nil {
		merged = []string{}
	}
	return merged, dropped, changed
}

func subtractDomainApprovers(existing, remove []string) (merged, removed []string) {
	drop := map[string]struct{}{}
	for _, raw := range remove {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		drop[strings.ToLower(name)] = struct{}{}
	}
	for _, raw := range existing {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if _, ok := drop[strings.ToLower(name)]; ok {
			removed = append(removed, name)
			continue
		}
		merged = append(merged, name)
	}
	if merged == nil {
		merged = []string{}
	}
	return merged, removed
}

// SyncAccessDomainsFromInstance 按实例 domains 同步；新行归属默认租户；禁止跨 db_type 覆盖。
// 不写入、不覆盖 approvers，也不把实例审核人抄到域名上。
func (d *DB) SyncAccessDomainsFromInstance(it *Instance) (SyncAccessDomainsResult, error) {
	var res SyncAccessDomainsResult
	if it == nil || strings.TrimSpace(it.ID) == "" {
		return res, fmt.Errorf("实例无效")
	}
	dbType := NormalizeEngineType(it.DBType)
	if dbType == "" {
		return res, fmt.Errorf("实例类型无效")
	}
	domains := instanceDomainList(it)
	want := map[string]struct{}{}
	for _, h := range domains {
		want[h] = struct{}{}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	envCode := strings.TrimSpace(it.IDC)

	for _, host := range domains {
		exist, err := d.GetAccessDomainByDomainType(host, dbType)
		if err != nil {
			return res, err
		}
		if exist == nil {
			row := &AccessDomain{
				ID:         uuid.NewString(),
				TenantID:   DefaultTenantID,
				InstanceID: it.ID,
				Domain:     host,
				EnvCode:    envCode,
				DBType:     dbType,
				CreatedAt:  now,
				UpdatedAt:  now,
			}
			if _, err := d.Exec(
				`INSERT INTO tbl_access_domains(id, tenant_id, instance_id, domain, env_code, db_type, created_at, updated_at)
				 VALUES(?,?,?,?,?,?,?,?)`,
				row.ID, row.TenantID, row.InstanceID, row.Domain, row.EnvCode, row.DBType, row.CreatedAt, row.UpdatedAt,
			); err != nil {
				return res, err
			}
			res.Created++
			continue
		}
		// 已存在同 domain+db_type：更新 instance/env，保留 tenant_id
		if _, err := d.Exec(
			`UPDATE tbl_access_domains SET instance_id=?, env_code=?, updated_at=? WHERE id=?`,
			it.ID, envCode, now, exist.ID,
		); err != nil {
			return res, err
		}
		res.Updated++
	}

	// 删除本实例下、源列表已不存在的域名行
	rows, err := d.Query(
		`SELECT id, domain FROM tbl_access_domains WHERE instance_id=? AND db_type=?`,
		it.ID, dbType,
	)
	if err != nil {
		return res, err
	}
	defer rows.Close()
	var staleIDs []string
	for rows.Next() {
		var id, domain string
		if err := rows.Scan(&id, &domain); err != nil {
			return res, err
		}
		if _, ok := want[normalizeAccessDomainHost(domain)]; !ok {
			staleIDs = append(staleIDs, id)
		}
	}
	if err := rows.Err(); err != nil {
		return res, err
	}
	for _, id := range staleIDs {
		if _, err := d.Exec(`DELETE FROM tbl_access_domains WHERE id=?`, id); err != nil {
			return res, err
		}
		res.Deleted++
	}
	return res, nil
}

// SyncAllAccessDomains 一键同步；dbTypeFilter 非空时只扫该类型实例。
func (d *DB) SyncAllAccessDomains(dbTypeFilter string) (SyncAccessDomainsResult, error) {
	var total SyncAccessDomainsResult
	filter := NormalizeEngineType(dbTypeFilter)
	list, err := d.ListInstances("", "")
	if err != nil {
		return total, err
	}
	for i := range list {
		it := &list[i]
		if filter != "" && NormalizeEngineType(it.DBType) != filter {
			total.Skipped++
			continue
		}
		if NormalizeEngineType(it.DBType) == "" {
			total.Skipped++
			continue
		}
		part, err := d.SyncAccessDomainsFromInstance(it)
		if err != nil {
			return total, fmt.Errorf("实例 %s: %w", it.Name, err)
		}
		total.Created += part.Created
		total.Updated += part.Updated
		total.Deleted += part.Deleted
	}
	return total, nil
}

// BackfillAccessDomainsFromInstances 首次回填（与全量同步同语义）。
func (d *DB) BackfillAccessDomainsFromInstances() (SyncAccessDomainsResult, error) {
	var n int
	if err := d.QueryRow(`SELECT COUNT(1) FROM tbl_access_domains`).Scan(&n); err != nil {
		return SyncAccessDomainsResult{}, err
	}
	if n > 0 {
		return SyncAccessDomainsResult{}, nil
	}
	return d.SyncAllAccessDomains("")
}

func (d *DB) DeleteAccessDomainsByInstance(instanceID string) error {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return nil
	}
	_, err := d.Exec(`DELETE FROM tbl_access_domains WHERE instance_id=?`, instanceID)
	return err
}
