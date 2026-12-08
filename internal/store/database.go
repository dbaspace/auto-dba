package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	DefaultDatabaseQueryTimeoutSec = 5
	MaxDatabaseQueryTimeoutSec     = 120
)

const databaseCols = `id, COALESCE(tenant_id,''), instance_id, db_name, approvers, visibility, access_users, role_ids, tags, domains, query_timeout_sec, created_at, updated_at, COALESCE(approver_template_id,''), COALESCE(approver_template_by_type,'')`
const databaseInsertCols = `id, instance_id, db_name, approvers, visibility, access_users, role_ids, tags, domains, query_timeout_sec, created_at, updated_at`

// EffectiveQueryTimeout 未填或小于等于 0 时按 5 秒，超过 120 秒按 120 秒。
func (it *Database) EffectiveQueryTimeout() time.Duration {
	sec := DefaultDatabaseQueryTimeoutSec
	if it != nil && it.QueryTimeoutSec > 0 {
		sec = it.QueryTimeoutSec
	}
	if sec > MaxDatabaseQueryTimeoutSec {
		sec = MaxDatabaseQueryTimeoutSec
	}
	if sec < 1 {
		sec = DefaultDatabaseQueryTimeoutSec
	}
	return time.Duration(sec) * time.Second
}

func validateDatabaseQueryTimeout(sec int) error {
	if sec < 0 {
		return errors.New("读查询超时不能为负数")
	}
	return nil
}

// tagDomainValues 取出标签里的 domain= 值，忽略空值，大小写不同视为同一个。
func tagDomainValues(tags []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0)
	for _, raw := range tags {
		t := strings.TrimSpace(raw)
		i := strings.Index(t, "=")
		if i <= 0 {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(t[:i]), "domain") {
			continue
		}
		v := strings.TrimSpace(t[i+1:])
		if v == "" {
			continue
		}
		key := strings.ToLower(v)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, v)
	}
	return out
}

func sameDomainSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]struct{}{}
	for _, s := range a {
		seen[strings.ToLower(strings.TrimSpace(s))] = struct{}{}
	}
	for _, s := range b {
		if _, ok := seen[strings.ToLower(strings.TrimSpace(s))]; !ok {
			return false
		}
	}
	return true
}

// AlignDatabaseDomainBinding 让标签 domain= 和 domains 落库后仍是同一组地址。
// 标签里的 domain= 变了：从 domains 去掉被换掉的旧地址，再写入新的 domain=。
// 标签里的 domain= 没变：把 domain= 改写成当前 domains，其它标签不动。
func AlignDatabaseDomainBinding(oldTags, newTags, domains []string) (outDomains, outTags []string) {
	prev := tagDomainValues(oldTags)
	next := tagDomainValues(newTags)
	if sameDomainSet(prev, next) {
		return uniqueTrimmed(domains), rewriteDomainTags(newTags, domains)
	}
	drop := map[string]struct{}{}
	keep := map[string]struct{}{}
	for _, d := range next {
		keep[strings.ToLower(d)] = struct{}{}
	}
	for _, d := range prev {
		if _, ok := keep[strings.ToLower(d)]; !ok {
			drop[strings.ToLower(d)] = struct{}{}
		}
	}
	kept := make([]string, 0, len(domains)+len(next))
	for _, d := range domains {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if _, ok := drop[strings.ToLower(d)]; ok {
			continue
		}
		kept = append(kept, d)
	}
	kept = append(kept, next...)
	return uniqueTrimmed(kept), uniqueTrimmed(newTags)
}

func rewriteDomainTags(tags, domains []string) []string {
	out := make([]string, 0, len(tags)+len(domains))
	for _, raw := range tags {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		i := strings.Index(t, "=")
		if i > 0 && strings.EqualFold(strings.TrimSpace(t[:i]), "domain") {
			continue
		}
		out = append(out, t)
	}
	for _, d := range uniqueTrimmed(domains) {
		out = append(out, "domain="+d)
	}
	return uniqueTrimmed(out)
}

func normalizeDatabase(it *Database) {
	if it.Approvers == nil {
		it.Approvers = []string{}
	}
	it.Approvers = uniqueTrimmed(it.Approvers)
	it.AccessUsers = uniqueTrimmed(it.AccessUsers)
	it.RoleIDs = uniqueTrimmed(it.RoleIDs)
	it.Tags = uniqueTrimmed(it.Tags)
	it.Domains = uniqueTrimmed(it.Domains)
	if strings.EqualFold(strings.TrimSpace(it.Visibility), "private") {
		it.Visibility = "private"
	} else {
		it.Visibility = "global"
	}
}

func scanDatabase(scanner interface {
	Scan(dest ...any) error
}) (*Database, error) {
	it, _, err := scanDatabaseParts(scanner)
	return it, err
}

func scanDatabaseParts(scanner interface {
	Scan(dest ...any) error
}) (*Database, string, error) {
	var it Database
	var approvers, visibility, accessUsers, roleIDs, tags, domains, byType sql.NullString
	if err := scanner.Scan(
		&it.ID, &it.TenantID, &it.InstanceID, &it.DBName, &approvers, &visibility, &accessUsers, &roleIDs, &tags, &domains, &it.QueryTimeoutSec, &it.CreatedAt, &it.UpdatedAt, &it.ApproverTemplateID, &byType,
	); err != nil {
		return nil, "", err
	}
	rawTenant := strings.TrimSpace(it.TenantID)
	if it.TenantID == "" {
		it.TenantID = DefaultTenantID
	}
	it.Approvers = decodeStringSlice(approvers.String)
	it.AccessUsers = decodeStringSlice(accessUsers.String)
	it.RoleIDs = decodeStringSlice(roleIDs.String)
	it.Tags = decodeStringSlice(tags.String)
	it.Domains = decodeStringSlice(domains.String)
	it.ApproverTemplateByType = ParseApproverTemplateByType(byType.String)
	it.Visibility = strings.TrimSpace(visibility.String)
	if it.Visibility == "" {
		it.Visibility = "global"
	}
	return &it, rawTenant, nil
}

// ResolveListedDatabaseTenant 与 EffectiveDatabaseTenantID 的成功路径一致。
// haveRaw 为 false 表示没读到原始列（查询失败），此时改用实例租户，再退回扫描值。
func ResolveListedDatabaseTenant(raw string, haveRaw bool, instanceTenant, scanned, fallback string) string {
	if haveRaw && strings.TrimSpace(raw) != "" {
		return strings.TrimSpace(raw)
	}
	if s := strings.TrimSpace(instanceTenant); s != "" {
		return s
	}
	if s := strings.TrimSpace(scanned); s != "" {
		return s
	}
	return strings.TrimSpace(fallback)
}

func (d *DB) ListDatabases(instanceID, q string) ([]Database, error) {
	return d.ListDatabasesContext(context.Background(), instanceID, q)
}

func (d *DB) ListDatabasesContext(ctx context.Context, instanceID, q string) ([]Database, error) {
	return d.ListDatabasesInTenantContext(ctx, "", instanceID, q)
}

func (d *DB) ListDatabasesInTenant(tenantID, instanceID, q string) ([]Database, error) {
	return d.ListDatabasesInTenantContext(context.Background(), tenantID, instanceID, q)
}

func (d *DB) ListDatabasesInTenantContext(ctx context.Context, tenantID, instanceID, q string) ([]Database, error) {
	query := `SELECT ` + databaseCols + ` FROM tbl_databases WHERE 1=1`
	var args []any
	query, args = appendTenantFilter(query, args, tenantID)
	if instanceID != "" {
		query += ` AND instance_id=?`
		args = append(args, instanceID)
	}
	if q != "" {
		like := "%" + q + "%"
		query += ` AND (db_name LIKE ? OR COALESCE(tags,'') LIKE ? OR COALESCE(domains,'') LIKE ?)`
		args = append(args, like, like, like)
	}
	query += ` ORDER BY db_name`
	rows, err := d.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Database
	for rows.Next() {
		it, err := scanDatabase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

// LookupDatabaseTenantIDsContext 一次读出这批库的原始 tenant_id。空列保持空串，不填默认租户。
func (d *DB) LookupDatabaseTenantIDsContext(ctx context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range chunkStrings(uniqueTrimmed(ids), idQueryChunk) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		q := `SELECT id, COALESCE(tenant_id,'') FROM tbl_databases WHERE id IN (?` + strings.Repeat(",?", len(part)-1) + `)`
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		rows, err := d.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, tid string
			if err := rows.Scan(&id, &tid); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = strings.TrimSpace(tid)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (d *DB) GetDatabase(id string) (*Database, error) {
	it, err := scanDatabase(d.QueryRow(`SELECT `+databaseCols+` FROM tbl_databases WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return it, err
}

func (d *DB) GetDatabaseInTenant(id, tenantID string) (*Database, error) {
	it, err := d.GetDatabase(id)
	return ownedInTenant(d, it, err, "tbl_databases", id, tenantID)
}

// GetDatabaseVisible 本租户拥有、database grant，或经 domain/instance 展开可见的库。
func (d *DB) GetDatabaseVisible(id, tenantID, userID string) (*Database, error) {
	it, err := d.GetDatabaseInTenant(id, tenantID)
	if err != nil || it != nil {
		return it, err
	}
	it, err = d.GetDatabase(id)
	if err != nil || it == nil {
		return it, err
	}
	ok, err := d.HasResourceGrant(tenantID, userID, "database", id)
	if err != nil {
		return nil, err
	}
	if ok {
		return it, nil
	}
	via, err := d.DatabaseVisibleViaInstanceAccess(tenantID, userID, it)
	if err != nil || !via {
		return nil, err
	}
	return it, nil
}

func (d *DB) CountDatabasesOnInstanceInTenant(instanceID, tenantID string) (int, error) {
	var n int
	err := d.QueryRow(`SELECT COUNT(1) FROM tbl_databases WHERE instance_id=? AND COALESCE(tenant_id,'')=?`,
		strings.TrimSpace(instanceID), strings.TrimSpace(tenantID)).Scan(&n)
	return n, err
}

func (d *DB) ListInstanceIDsForTenantDatabases(tenantID string) ([]string, error) {
	return d.ListInstanceIDsForTenantDatabasesContext(context.Background(), tenantID)
}

func (d *DB) ListInstanceIDsForTenantDatabasesContext(ctx context.Context, tenantID string) ([]string, error) {
	rows, err := d.QueryContext(ctx, `SELECT DISTINCT instance_id FROM tbl_databases WHERE COALESCE(tenant_id,'')=? AND COALESCE(instance_id,'')<>''`,
		strings.TrimSpace(tenantID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (d *DB) ListGrantedDatabases(toTenantID, toUserID, instanceID, q string) ([]Database, error) {
	return d.ListGrantedDatabasesContext(context.Background(), toTenantID, toUserID, instanceID, q)
}

func (d *DB) ListGrantedDatabasesContext(ctx context.Context, toTenantID, toUserID, instanceID, q string) ([]Database, error) {
	gs, err := d.listTenantGrantsTo(ctx, toTenantID, toUserID)
	if err != nil {
		return nil, err
	}
	instanceID = strings.TrimSpace(instanceID)
	q = strings.TrimSpace(q)
	var ids []string
	for _, g := range gs {
		if g.ResourceType == "database" {
			ids = append(ids, g.ResourceID)
		}
	}
	found, err := d.getDatabasesByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	var out []Database
	seen := map[string]struct{}{}
	for _, g := range gs {
		if g.ResourceType != "database" {
			continue
		}
		if _, ok := seen[g.ResourceID]; ok {
			continue
		}
		it := found[strings.TrimSpace(g.ResourceID)]
		if it == nil {
			continue
		}
		// from 须与当前归属一致，否则视为划拨后未迁移的脏授权
		if strings.TrimSpace(g.FromTenantID) != strings.TrimSpace(it.TenantID) {
			continue
		}
		if instanceID != "" && it.InstanceID != instanceID {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(it.DBName), strings.ToLower(q)) {
			continue
		}
		seen[it.ID] = struct{}{}
		out = append(out, *it)
	}
	return out, nil
}

func (d *DB) GetDatabasesByIDsContext(ctx context.Context, ids []string) (map[string]*Database, error) {
	return d.getDatabasesByIDs(ctx, ids)
}

func (d *DB) DatabasesByInstanceIDsContext(ctx context.Context, instanceIDs []string) (map[string][]Database, error) {
	rows, err := d.listDatabasesByInstanceIDs(ctx, instanceIDs, "")
	if err != nil {
		return nil, err
	}
	out := make(map[string][]Database, len(rows))
	for id, list := range rows {
		dbs := make([]Database, 0, len(list))
		for _, item := range list {
			dbs = append(dbs, item.db)
		}
		out[id] = dbs
	}
	return out, nil
}

func (d *DB) getDatabasesByIDs(ctx context.Context, ids []string) (map[string]*Database, error) {
	out := map[string]*Database{}
	if ctx == nil {
		ctx = context.Background()
	}
	for _, part := range chunkStrings(uniqueTrimmed(ids), idQueryChunk) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		q := `SELECT ` + databaseCols + ` FROM tbl_databases WHERE id IN (?` + strings.Repeat(",?", len(part)-1) + `)`
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		rows, err := d.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			it, err := scanDatabase(rows)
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

const idQueryChunk = 400

func chunkStrings(ids []string, size int) [][]string {
	if size < 1 {
		size = idQueryChunk
	}
	var out [][]string
	for len(ids) > 0 {
		n := size
		if n > len(ids) {
			n = len(ids)
		}
		out = append(out, ids[:n])
		ids = ids[n:]
	}
	return out
}

type listedDatabase struct {
	db        Database
	rawTenant string
}

// listDatabasesByInstanceIDs 按实例一批查出登记库。rawTenant 是列上的原始值，空列不改成默认租户。
func (d *DB) listDatabasesByInstanceIDs(ctx context.Context, instanceIDs []string, q string) (map[string][]listedDatabase, error) {
	out := map[string][]listedDatabase{}
	ids := uniqueTrimmed(instanceIDs)
	q = strings.TrimSpace(q)
	for _, part := range chunkStrings(ids, idQueryChunk) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		query := `SELECT ` + databaseCols + ` FROM tbl_databases WHERE instance_id IN (?` + strings.Repeat(",?", len(part)-1) + `)`
		args := make([]any, 0, len(part)+3)
		for _, id := range part {
			args = append(args, id)
		}
		if q != "" {
			like := "%" + q + "%"
			query += ` AND (db_name LIKE ? OR COALESCE(tags,'') LIKE ? OR COALESCE(domains,'') LIKE ?)`
			args = append(args, like, like, like)
		}
		query += ` ORDER BY db_name`
		rows, err := d.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			it, raw, err := scanDatabaseParts(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out[it.InstanceID] = append(out[it.InstanceID], listedDatabase{db: *it, rawTenant: raw})
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// OwnerTenantsViaInstanceAccess 返回：通过 instance/domain grant 或本租拥有域名，
// 在指定实例上可见的「库归属租户」集合（key=tenant_id）。
// instanceID 为空时聚合所有可达实例上的归属租户（用于 GET /databases 全量合并）。
func (d *DB) OwnerTenantsViaInstanceAccess(toTenantID, toUserID, instanceID string) (map[string]struct{}, error) {
	return d.OwnerTenantsViaInstanceAccessContext(context.Background(), toTenantID, toUserID, instanceID)
}

func (d *DB) OwnerTenantsViaInstanceAccessContext(ctx context.Context, toTenantID, toUserID, instanceID string) (map[string]struct{}, error) {
	ownersByInst, _, err := d.accessOwners(ctx, toTenantID, toUserID, instanceID, "", false)
	if err != nil {
		return nil, err
	}
	out := map[string]struct{}{}
	for _, set := range ownersByInst {
		for tid := range set {
			out[tid] = struct{}{}
		}
	}
	return out, nil
}

// accessOwners 汇总域名和授权展开出的「实例 -> 外租归属」。
// withRows 为 true 时把这些实例上的登记库按实例分组返回，列表直接过滤，不再按实例逐条查询。
func (d *DB) accessOwners(ctx context.Context, toTenantID, toUserID, instanceID, q string, withRows bool) (map[string]map[string]struct{}, map[string][]listedDatabase, error) {
	toTenantID = strings.TrimSpace(toTenantID)
	instanceID = strings.TrimSpace(instanceID)
	q = strings.TrimSpace(q)
	ownersByInst := map[string]map[string]struct{}{}
	grouped := map[string][]listedDatabase{}
	if toTenantID == "" {
		return ownersByInst, grouped, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	ensure := func(iid string) map[string]struct{} {
		m := ownersByInst[iid]
		if m == nil {
			m = map[string]struct{}{}
			ownersByInst[iid] = m
		}
		return m
	}
	addOwner := func(iid, tid string) {
		iid = strings.TrimSpace(iid)
		tid = strings.TrimSpace(tid)
		// 本租自有库仍走 ListDatabasesInTenant + VisibleTo，避免展开路径绕过 private ACL
		if iid == "" || tid == "" || tid == toTenantID {
			return
		}
		if instanceID != "" && iid != instanceID {
			return
		}
		ensure(iid)[tid] = struct{}{}
	}

	gs, err := d.listTenantGrantsTo(ctx, toTenantID, toUserID)
	if err != nil {
		return nil, nil, err
	}
	var grantInstIDs, grantDomainIDs []string
	for _, g := range gs {
		switch g.ResourceType {
		case "instance":
			grantInstIDs = append(grantInstIDs, g.ResourceID)
		case "domain":
			grantDomainIDs = append(grantDomainIDs, g.ResourceID)
		}
	}
	grantInsts, err := d.getInstancesByIDs(ctx, instanceCols, grantInstIDs)
	if err != nil {
		return nil, nil, err
	}
	grantDomains, err := d.getAccessDomainsByIDs(ctx, grantDomainIDs)
	if err != nil {
		return nil, nil, err
	}
	for _, g := range gs {
		from := strings.TrimSpace(g.FromTenantID)
		switch g.ResourceType {
		case "instance":
			iid := strings.TrimSpace(g.ResourceID)
			inst := grantInsts[iid]
			if inst == nil || from != strings.TrimSpace(inst.TenantID) {
				continue
			}
			addOwner(iid, from)
		case "domain":
			ad := grantDomains[strings.TrimSpace(g.ResourceID)]
			if ad == nil || from != strings.TrimSpace(ad.TenantID) {
				continue
			}
			addOwner(ad.InstanceID, from)
		}
	}

	owned, err := d.listAccessDomainsInTenant(ctx, toTenantID, "", "", "")
	if err != nil {
		return nil, nil, err
	}
	var ownedInst []string
	seenInst := map[string]struct{}{}
	for _, ad := range owned {
		iid := strings.TrimSpace(ad.InstanceID)
		if iid == "" || (instanceID != "" && iid != instanceID) {
			continue
		}
		if _, ok := seenInst[iid]; ok {
			continue
		}
		seenInst[iid] = struct{}{}
		ownedInst = append(ownedInst, iid)
	}
	grouped, err = d.listDatabasesByInstanceIDs(ctx, ownedInst, q)
	if err != nil {
		return nil, nil, err
	}
	var emptyInst []string
	for _, iid := range ownedInst {
		rows := grouped[iid]
		if len(rows) == 0 {
			emptyInst = append(emptyInst, iid)
			continue
		}
		for i := range rows {
			addOwner(iid, rows[i].db.TenantID)
		}
	}
	if len(emptyInst) > 0 {
		empties, err := d.getInstancesByIDs(ctx, instanceCols, emptyInst)
		if err != nil {
			return nil, nil, err
		}
		for _, iid := range emptyInst {
			if inst := empties[iid]; inst != nil {
				addOwner(iid, inst.TenantID)
			}
		}
	}
	if withRows {
		loaded := map[string]struct{}{}
		for _, iid := range ownedInst {
			loaded[iid] = struct{}{}
		}
		var more []string
		for iid := range ownersByInst {
			if _, ok := loaded[iid]; ok {
				continue
			}
			more = append(more, iid)
		}
		extra, err := d.listDatabasesByInstanceIDs(ctx, more, q)
		if err != nil {
			return nil, nil, err
		}
		for iid, rows := range extra {
			grouped[iid] = append(grouped[iid], rows...)
		}
	}
	return ownersByInst, grouped, nil
}

// ListDatabasesViaInstanceAccess 按 instance/domain grant 与本租域名展开授权方（或实例归属）已登记库。
// 不再二次 VisibleTo，与 ListGrantedDatabases 一致。
func (d *DB) ListDatabasesViaInstanceAccess(toTenantID, toUserID, instanceID, q string) ([]Database, error) {
	return d.ListDatabasesViaInstanceAccessContext(context.Background(), toTenantID, toUserID, instanceID, q)
}

func (d *DB) ListDatabasesViaInstanceAccessContext(ctx context.Context, toTenantID, toUserID, instanceID, q string) ([]Database, error) {
	ownersByInst, grouped, err := d.accessOwners(ctx, toTenantID, toUserID, instanceID, q, true)
	if err != nil || strings.TrimSpace(toTenantID) == "" {
		return nil, err
	}
	var out []Database
	seen := map[string]struct{}{}
	for iid, owners := range ownersByInst {
		for owner := range owners {
			for _, item := range grouped[iid] {
				// 与 ListDatabasesInTenant 一样按原始 tenant_id 过滤，空列不会当成默认租户。
				if item.rawTenant != owner {
					continue
				}
				if _, ok := seen[item.db.ID]; ok {
					continue
				}
				seen[item.db.ID] = struct{}{}
				out = append(out, item.db)
			}
		}
	}
	return out, nil
}

// DatabaseVisibleViaInstanceAccess 异租库是否因 instance/domain grant 或本租域名展开而可见。
func (d *DB) DatabaseVisibleViaInstanceAccess(toTenantID, toUserID string, db *Database) (bool, error) {
	if db == nil {
		return false, nil
	}
	dbTid := strings.TrimSpace(db.TenantID)
	iid := strings.TrimSpace(db.InstanceID)
	if dbTid == "" || iid == "" {
		return false, nil
	}
	owners, err := d.OwnerTenantsViaInstanceAccess(toTenantID, toUserID, iid)
	if err != nil {
		return false, err
	}
	_, ok := owners[dbTid]
	return ok, nil
}

func (d *DB) FindDatabase(instanceID, dbName string) (*Database, error) {
	it, err := scanDatabase(d.QueryRow(
		`SELECT `+databaseCols+` FROM tbl_databases WHERE instance_id=? AND db_name=?`,
		instanceID, dbName,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return it, err
}

func (d *DB) CreateDatabases(tpl *Database, dbNames []string) (created, skipped []string, err error) {
	if tpl == nil {
		tpl = &Database{}
	}
	normalizeDatabase(tpl)
	seen := map[string]struct{}{}
	for _, name := range dbNames {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		exist, findErr := d.FindDatabase(tpl.InstanceID, name)
		if findErr != nil {
			return created, skipped, findErr
		}
		if exist != nil {
			skipped = append(skipped, name)
			continue
		}
		it := *tpl
		it.ID = ""
		it.DBName = name
		if err := d.CreateDatabase(&it); err != nil {
			return created, skipped, err
		}
		created = append(created, name)
	}
	return created, skipped, nil
}

func (d *DB) CreateDatabase(it *Database) error {
	now := time.Now().UTC().Format(time.RFC3339)
	if it.ID == "" {
		it.ID = uuid.NewString()
	}
	it.CreatedAt, it.UpdatedAt = now, now
	normalizeDatabase(it)
	if err := validateDatabaseQueryTimeout(it.QueryTimeoutSec); err != nil {
		return err
	}
	_, err := d.Exec(
		`INSERT INTO tbl_databases(`+databaseInsertCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		it.ID, it.InstanceID, it.DBName, encodeJSON(it.Approvers), it.Visibility,
		encodeJSON(it.AccessUsers), encodeJSON(it.RoleIDs), encodeJSON(it.Tags), encodeJSON(it.Domains), it.QueryTimeoutSec, it.CreatedAt, it.UpdatedAt,
	)
	if err != nil {
		return err
	}
	if it.TenantID == "" {
		it.TenantID = d.inheritTenantFromInstance(it.InstanceID)
	}
	return d.AssignTenantID("tbl_databases", it.ID, it.TenantID)
}

func (d *DB) UpdateDatabase(it *Database) error {
	it.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	normalizeDatabase(it)
	if err := validateDatabaseQueryTimeout(it.QueryTimeoutSec); err != nil {
		return err
	}
	_, err := d.Exec(
		`UPDATE tbl_databases SET db_name=?, approvers=?, visibility=?, access_users=?, role_ids=?, tags=?, domains=?, query_timeout_sec=?, updated_at=? WHERE id=?`,
		it.DBName, encodeJSON(it.Approvers), it.Visibility, encodeJSON(it.AccessUsers), encodeJSON(it.RoleIDs), encodeJSON(it.Tags), encodeJSON(it.Domains), it.QueryTimeoutSec, it.UpdatedAt, it.ID,
	)
	if err == nil {
		d.MaybeSnapshotDatabase(it, "")
	}
	return err
}

// UpdateDatabaseApprovers 仅更新审核人列，避免批量路径全行覆盖其它字段。
func (d *DB) UpdateDatabaseApprovers(id string, approvers []string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("database id required")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	approvers = uniqueTrimmed(approvers)
	if approvers == nil {
		approvers = []string{}
	}
	res, err := d.Exec(
		`UPDATE tbl_databases SET approvers=?, updated_at=? WHERE id=?`,
		encodeJSON(approvers), now, id,
	)
	if err != nil {
		return err
	}
	if n, raErr := res.RowsAffected(); raErr == nil && n == 0 {
		return errors.New("审核人未写入（影响行数为 0）")
	}
	if it, getErr := d.GetDatabase(id); getErr == nil && it != nil {
		d.MaybeSnapshotDatabase(it, "")
	}
	return nil
}

// EffectiveDatabaseTenantID 解析库归属：原始列优先；列空则继承实例；再 fallback（如 JWT）。
// 避免 scan 把空列填成 tenant-default 后，再也走不到实例继承。
func (d *DB) EffectiveDatabaseTenantID(databaseID, instanceID, scannedTenantID, fallback string) string {
	raw, err := d.lookupRowTenantID("tbl_databases", databaseID)
	if err == nil && raw != "" {
		return raw
	}
	if inst := d.inheritTenantFromInstance(instanceID); inst != "" {
		return inst
	}
	if s := strings.TrimSpace(scannedTenantID); s != "" && s != DefaultTenantID {
		return s
	}
	if s := strings.TrimSpace(scannedTenantID); s != "" {
		return s
	}
	return strings.TrimSpace(fallback)
}

func (d *DB) DeleteDatabaseInTenant(id, tenantID string) error {
	it, err := d.GetDatabaseInTenant(id, tenantID)
	if err != nil {
		return err
	}
	if it == nil {
		return nil
	}
	return d.DeleteDatabase(id)
}

func (d *DB) DeleteDatabase(id string) error {
	_, err := d.Exec(`DELETE FROM tbl_databases WHERE id=?`, id)
	return err
}

type Viewer struct {
	Username   string
	RoleID     string   // 主角色，兼容旧逻辑
	RoleIDs    []string // 全部角色，可见性按交集
	Privileged bool
}

// ViewerOf 兼容旧调用：无租户上下文时用平台用户角色（测用 / 兜底）。
func (d *DB) ViewerOf(username, jwtRole string) Viewer {
	return d.ViewerOfInTenant(username, jwtRole, "")
}

// ViewerOfInTenant 按租户成员角色构造可见性 Viewer；tenantID 空则回退平台用户角色。
// Privileged 仍看平台用户角色（运维旁路 private）；RoleIDs 用于 private 角色交集时看租户成员角色。
func (d *DB) ViewerOfInTenant(username, jwtRole, tenantID string) Viewer {
	v := Viewer{Username: strings.TrimSpace(username), Privileged: isPrivilegedRole(jwtRole), RoleIDs: []string{}}
	if v.Username == "" {
		return v
	}
	u, err := d.GetUserByUsername(v.Username)
	if err != nil || u == nil {
		return v
	}
	if isPrivilegedRole(u.Role) {
		v.Privileged = true
	}
	platformRoleIDs := append([]string{}, u.RoleIDs...)
	if len(platformRoleIDs) == 0 && u.RoleID != "" {
		platformRoleIDs = []string{u.RoleID}
	}
	for _, rid := range platformRoleIDs {
		if r, _ := d.GetRole(rid); r != nil && isPrivilegedRole(r.Code) {
			v.Privileged = true
			break
		}
	}
	tenantID = strings.TrimSpace(tenantID)
	if tenantID != "" {
		ids, err := d.effectiveTenantRoleIDs(u.ID, tenantID)
		if err == nil {
			v.RoleIDs = append([]string{}, ids...)
		}
	} else {
		v.RoleIDs = append([]string{}, platformRoleIDs...)
	}
	if len(v.RoleIDs) > 0 {
		v.RoleID = v.RoleIDs[0]
	} else {
		v.RoleID = u.RoleID
	}
	return v
}

// FilterVisibleDatabasesByTenant 按每行 tenant_id 构造 Viewer 过滤（审计多租列表用）。
func FilterVisibleDatabasesByTenant(list []Database, viewerFor func(tenantID string) Viewer) []Database {
	if list == nil {
		return []Database{}
	}
	cache := map[string]Viewer{}
	out := make([]Database, 0, len(list))
	for _, it := range list {
		tid := strings.TrimSpace(it.TenantID)
		if tid == "" {
			tid = DefaultTenantID
		}
		v, ok := cache[tid]
		if !ok {
			v = viewerFor(tid)
			cache[tid] = v
		}
		if it.VisibleTo(v) {
			out = append(out, it)
		}
	}
	return out
}

func isPrivilegedRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "admin", "platform_admin", "super_admin", "operator", "dba", "运维", "平台管理员":
		return true
	default:
		return false
	}
}

func (it Database) VisibleTo(v Viewer) bool {
	if v.Privileged || !strings.EqualFold(it.Visibility, "private") {
		return true
	}
	for _, name := range it.AccessUsers {
		if strings.EqualFold(strings.TrimSpace(name), v.Username) {
			return true
		}
	}
	roleSet := map[string]bool{}
	for _, id := range v.RoleIDs {
		if id != "" {
			roleSet[id] = true
		}
	}
	if v.RoleID != "" {
		roleSet[v.RoleID] = true
	}
	if len(roleSet) == 0 {
		return false
	}
	for _, id := range it.RoleIDs {
		if roleSet[id] {
			return true
		}
	}
	return false
}

func FilterVisibleDatabases(list []Database, v Viewer) []Database {
	if list == nil {
		return []Database{}
	}
	out := make([]Database, 0, len(list))
	for _, it := range list {
		if it.VisibleTo(v) {
			out = append(out, it)
		}
	}
	return out
}
