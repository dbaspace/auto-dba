package store

import (
	"database/sql"
	"strings"
	"sync"
	"time"
)

// QueryCatalogDB 查询页库树用的已登记库，不含账号密码。
type QueryCatalogDB struct {
	ID         string   `json:"id"`
	DBName     string   `json:"db_name"`
	InstanceID string   `json:"instance_id"`
	Tags       []string `json:"tags"`
	Domains    []string `json:"domains"`
}

// QueryCatalogInstance 库树需要的实例字段。不含主机、账号和密码。
type QueryCatalogInstance struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	DBType string `json:"db_type"`
	IDC    string `json:"idc"`
}

type catalogRow struct {
	db        Database
	inst      QueryCatalogInstance
	grantKind string
}

const catalogSelect = `SELECT d.id, COALESCE(d.tenant_id,''), d.instance_id, d.db_name,
	COALESCE(d.visibility,''), COALESCE(d.access_users,''), COALESCE(d.role_ids,''), COALESCE(d.tags,''), COALESCE(d.domains,''),
	i.id, COALESCE(i.name,''), COALESCE(i.db_type,''), COALESCE(i.idc,'')`

const catalogEngineSQL = ` AND lower(COALESCE(i.db_type,'')) NOT IN ('kafka','redis')`

const catalogGrantAliveSQL = ` AND (g.expires_at IS NULL OR g.expires_at='' OR g.expires_at > ?)`

func queryCatalogExcludedEngine(dbType string) bool {
	switch strings.ToLower(strings.TrimSpace(dbType)) {
	case "kafka", "redis":
		return true
	default:
		return false
	}
}

// 浏览器目录和单库执行共用同一组显式授权条件。域名归属本身不能授权其它租户的库。
const catalogGrantRecipient = ` AND (g.to_tenant_id=? OR (g.to_user_id<>'' AND g.to_user_id=?))` + catalogGrantAliveSQL

const catalogDbGrants = ` FROM tbl_tenant_grants g
		JOIN tbl_databases d ON d.id = g.resource_id AND COALESCE(d.tenant_id,'') = g.from_tenant_id
		JOIN tbl_instances i ON i.id = d.instance_id
		WHERE g.resource_type='database'` + catalogGrantRecipient

const catalogInstGrants = ` FROM tbl_tenant_grants g
		JOIN tbl_instances i ON i.id = g.resource_id AND COALESCE(i.tenant_id,'') = g.from_tenant_id
		JOIN tbl_databases d ON d.instance_id = i.id AND COALESCE(d.tenant_id,'') = g.from_tenant_id
		WHERE g.resource_type='instance'
		  AND g.from_tenant_id <> ?` + catalogGrantRecipient

const catalogDomainGrants = ` FROM tbl_tenant_grants g
		JOIN tbl_access_domains ad ON ad.id = g.resource_id AND COALESCE(ad.tenant_id,'') = g.from_tenant_id
		JOIN tbl_instances i ON i.id = ad.instance_id
		JOIN tbl_databases d ON d.instance_id = ad.instance_id AND COALESCE(d.tenant_id,'') = g.from_tenant_id
		WHERE g.resource_type='domain'
		  AND g.from_tenant_id <> ?` + catalogGrantRecipient

// 网页查询只允许单一归属的实例展开整实例授权。判断时查看全部登记库，
// 不能先按当前用户、可见性或环境过滤，否则会把共享实例误判为独占。
const browserInstanceGrants = catalogInstGrants + `
		AND NOT EXISTS (
			SELECT 1 FROM tbl_databases sibling
			WHERE sibling.instance_id=i.id AND COALESCE(sibling.tenant_id,'')<>g.from_tenant_id
		)`

// BrowserQueryAllowed 在读取表、字段或运行 SQL 前重新检查授权，不依赖前端目录。
func (d *DB) BrowserQueryAllowed(rec *Database, tenantID, userID, username, role string) (bool, error) {
	if rec == nil || rec.ID == "" || tenantID == "" || userID == "" {
		return false, nil
	}
	if rec.TenantID == tenantID && rec.VisibleTo(d.ViewerOfInTenant(username, role, tenantID)) {
		return true, nil
	}
	rows, err := d.browserGrantRows(tenantID, userID, time.Now().UTC().Format(time.RFC3339), rec.ID)
	return len(rows) > 0, err
}

// 目录和单库复核只在是否限定登记 ID 上有区别。直接授权跟随登记 ID，
// 实例、域名授权展开时还要校验每个库的实际环境。
func (d *DB) browserGrantRows(tenantID, userID, now, dbID string) ([]catalogRow, error) {
	query, args := browserGrantQuery(tenantID, userID, now, dbID)
	return d.scanCatalogRows(query, args...)
}

func browserGrantQuery(tenantID, userID, now, dbID string) (string, []any) {
	var queries []string
	var args []any
	for _, grant := range []struct{ kind, fields, joins string }{
		{"database", "'',''", catalogDbGrants},
		{"instance", "COALESCE(i.idc,''),''", browserInstanceGrants},
		{"domain", "COALESCE(NULLIF(TRIM(ad.env_code),''),i.idc,''),COALESCE(ad.domain,'')", catalogDomainGrants},
	} {
		q := catalogSelect + ", '" + grant.kind + "'," + grant.fields + grant.joins + catalogEngineSQL
		if grant.kind != "database" {
			args = append(args, tenantID)
		}
		args = append(args, tenantID, userID, now)
		if dbID != "" {
			q += " AND d.id=?"
			args = append(args, dbID)
		}
		queries = append(queries, q)
	}
	return strings.Join(queries, " UNION ALL "), args
}

func (row catalogRow) environment() string {
	// 与查询树一致，登记库首个非空 idc 标签优先于实例 IDC。
	actual := strings.TrimSpace(row.inst.IDC)
	for _, tag := range row.db.Tags {
		key, val, ok := strings.Cut(tag, "=")
		if ok && strings.EqualFold(strings.TrimSpace(key), "idc") && strings.TrimSpace(val) != "" {
			actual = strings.TrimSpace(val)
			break
		}
	}
	return actual
}

func (row catalogRow) matchesGrant(kind, env, domain string) bool {
	if kind == "" || kind == "database" {
		return true
	}
	if row.environment() != strings.TrimSpace(env) {
		return false
	}
	if kind == "instance" {
		return true
	}
	// 域名授权只覆盖显式绑定该地址的库。旧记录可以通过 domain 标签绑定。
	domain = normalizeAccessDomainHost(domain)
	if kind != "domain" || domain == "" {
		return false
	}
	bound := uniqueTrimmed(row.db.Domains)
	if len(bound) == 0 {
		bound = tagDomainValues(row.db.Tags)
	}
	for _, host := range bound {
		if normalizeAccessDomainHost(host) == domain {
			return true
		}
	}
	return false
}

func (d *DB) ListQueryCatalog(tenantID, userID, username, jwtRole string) ([]QueryCatalogDB, []QueryCatalogInstance, error) {
	return d.listQueryCatalog(tenantID, userID, username, jwtRole, false)
}

func (d *DB) listQueryCatalog(tenantID, userID, username, jwtRole string, includeOwnedDomains bool) ([]QueryCatalogDB, []QueryCatalogInstance, error) {
	tenantID = strings.TrimSpace(tenantID)
	userID = strings.TrimSpace(userID)
	if tenantID == "" || (!includeOwnedDomains && userID == "") {
		return []QueryCatalogDB{}, []QueryCatalogInstance{}, nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var owned, dbGrants, instGrants, domainGrants, viaDomain []catalogRow
	var viewer Viewer
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	run := func(fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}()
	}
	run(func() error {
		rows, err := d.listCatalogRows(` FROM tbl_databases d
		JOIN tbl_instances i ON i.id = d.instance_id
		WHERE d.tenant_id=?`+catalogEngineSQL, tenantID)
		owned = rows
		return err
	})
	if !includeOwnedDomains {
		run(func() error {
			rows, err := d.browserGrantRows(tenantID, userID, now, "")
			dbGrants = rows
			return err
		})
	} else {
		// PAT 多租户目录保留原有域名展开规则，与其执行路径一致。
		run(func() error {
			rows, err := d.listCatalogRows(catalogDbGrants+catalogEngineSQL, tenantID, userID, now)
			dbGrants = rows
			return err
		})
		run(func() error {
			rows, err := d.listCatalogRows(catalogInstGrants+catalogEngineSQL, tenantID, tenantID, userID, now)
			instGrants = rows
			return err
		})
		run(func() error {
			rows, err := d.listCatalogRows(catalogDomainGrants+catalogEngineSQL, tenantID, tenantID, userID, now)
			domainGrants = rows
			return err
		})
		run(func() error {
			rows, err := d.listCatalogRows(` FROM tbl_access_domains ad
		JOIN tbl_instances i ON i.id = ad.instance_id
		JOIN tbl_databases d ON d.instance_id = ad.instance_id
		WHERE COALESCE(ad.tenant_id,'')=?
		  AND COALESCE(d.tenant_id,'') <> ''
		  AND COALESCE(d.tenant_id,'') <> ?`+catalogEngineSQL, tenantID, tenantID)
			viaDomain = rows
			return err
		})
	}
	run(func() error {
		viewer = d.ViewerOfInTenant(username, jwtRole, tenantID)
		return nil
	})
	wg.Wait()
	if firstErr != nil {
		return nil, nil, firstErr
	}
	dbs, insts := mergeQueryCatalog(owned, viewer, dbGrants, instGrants, domainGrants, viaDomain)
	return dbs, insts, nil
}

// MemberTenantIDs 按成员列表去重租户，并把本次请求选中的租户补在后面。
func MemberTenantIDs(tenants []Tenant, also string) []string {
	seen := map[string]struct{}{}
	var ids []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for _, t := range tenants {
		add(t.ID)
	}
	add(also)
	return ids
}

// FilterAllowedTenants 授权未填可访问租户时保持原列表。填了之后只留下交集。
func FilterAllowedTenants(ids, allowed []string) []string {
	if len(allowed) == 0 {
		return ids
	}
	set := map[string]struct{}{}
	for _, id := range allowed {
		id = strings.TrimSpace(id)
		if id != "" {
			set[id] = struct{}{}
		}
	}
	if len(set) == 0 {
		return ids
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := set[id]; ok {
			out = append(out, id)
		}
	}
	return out
}

// ListQueryCatalogForMember 合并该用户每个生效租户里可见的查询目录。
// alsoTenant 是本次 PAT 选中的租户，成员列表里没有时也并入。浏览器查询页仍用 ListQueryCatalog。
func (d *DB) ListQueryCatalogForMember(userID, username, jwtRole, alsoTenant string) ([]QueryCatalogDB, []QueryCatalogInstance, error) {
	tenants, err := d.ListUserTenants(userID)
	if err != nil {
		return nil, nil, err
	}
	return d.ListQueryCatalogForTenants(MemberTenantIDs(tenants, alsoTenant), userID, username, jwtRole)
}

// ListQueryCatalogForTenants 合并给定租户里可见的查询目录。调用方已经按授权收过租户。
func (d *DB) ListQueryCatalogForTenants(tenantIDs []string, userID, username, jwtRole string) ([]QueryCatalogDB, []QueryCatalogInstance, error) {
	var dbs []QueryCatalogDB
	instSeen := map[string]QueryCatalogInstance{}
	dbSeen := map[string]struct{}{}
	for _, tid := range tenantIDs {
		partDBs, partInsts, err := d.listQueryCatalog(tid, userID, username, jwtRole, true)
		if err != nil {
			return nil, nil, err
		}
		for _, db := range partDBs {
			if _, ok := dbSeen[db.ID]; ok {
				continue
			}
			dbSeen[db.ID] = struct{}{}
			dbs = append(dbs, db)
		}
		for _, inst := range partInsts {
			if inst.ID != "" {
				instSeen[inst.ID] = inst
			}
		}
	}
	insts := make([]QueryCatalogInstance, 0, len(instSeen))
	for _, inst := range instSeen {
		insts = append(insts, inst)
	}
	if dbs == nil {
		dbs = []QueryCatalogDB{}
	}
	return dbs, insts, nil
}

func (d *DB) listCatalogRows(fromAndWhere string, args ...any) ([]catalogRow, error) {
	return d.scanCatalogRows(catalogSelect+", '', '', ''"+fromAndWhere, args...)
}

func (d *DB) scanCatalogRows(query string, args ...any) ([]catalogRow, error) {
	rows, err := d.Query(query, args...)
	if err != nil {
		return nil, err
	}
	return readCatalogRows(rows)
}

func readCatalogRows(rows *sql.Rows) ([]catalogRow, error) {
	defer rows.Close()
	var out []catalogRow
	for rows.Next() {
		var row catalogRow
		var kind, env, domain string
		var visibility, accessUsers, roleIDs, tags, domains string
		if err := rows.Scan(
			&row.db.ID, &row.db.TenantID, &row.db.InstanceID, &row.db.DBName,
			&visibility, &accessUsers, &roleIDs, &tags, &domains,
			&row.inst.ID, &row.inst.Name, &row.inst.DBType, &row.inst.IDC, &kind, &env, &domain,
		); err != nil {
			return nil, err
		}
		if row.db.TenantID == "" {
			row.db.TenantID = DefaultTenantID
		}
		row.db.Visibility = strings.TrimSpace(visibility)
		if row.db.Visibility == "" {
			row.db.Visibility = "global"
		}
		row.db.AccessUsers = decodeStringSlice(accessUsers)
		row.db.RoleIDs = decodeStringSlice(roleIDs)
		row.db.Tags = decodeStringSlice(tags)
		row.db.Domains = decodeStringSlice(domains)
		if row.db.InstanceID == "" {
			row.db.InstanceID = row.inst.ID
		}
		if row.matchesGrant(kind, env, domain) {
			row.grantKind = kind
			out = append(out, row)
		}
	}
	return out, rows.Err()
}

func mergeQueryCatalog(owned []catalogRow, viewer Viewer, extras ...[]catalogRow) ([]QueryCatalogDB, []QueryCatalogInstance) {
	seen := map[string]struct{}{}
	instSeen := map[string]QueryCatalogInstance{}
	var dbs []QueryCatalogDB
	add := func(row catalogRow) {
		id := strings.TrimSpace(row.db.ID)
		if id == "" || queryCatalogExcludedEngine(row.inst.DBType) {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		tags := row.db.Tags
		if tags == nil {
			tags = []string{}
		}
		domains := row.db.Domains
		if domains == nil {
			domains = []string{}
		}
		dbs = append(dbs, QueryCatalogDB{
			ID: id, DBName: row.db.DBName, InstanceID: row.db.InstanceID, Tags: tags, Domains: domains,
		})
		if row.inst.ID != "" {
			instSeen[row.inst.ID] = row.inst
		}
	}
	for _, row := range owned {
		if row.db.VisibleTo(viewer) {
			add(row)
		}
	}
	for _, extra := range extras {
		for _, row := range extra {
			add(row)
		}
	}
	insts := make([]QueryCatalogInstance, 0, len(instSeen))
	for _, inst := range instSeen {
		insts = append(insts, inst)
	}
	if dbs == nil {
		dbs = []QueryCatalogDB{}
	}
	return dbs, insts
}
