package store

import (
	"database/sql"
	"strings"
	"time"

	"github.com/google/uuid"

	"auto-dba/internal/bizservice"
)

const (
	BizServiceActive       = bizservice.StatusActive
	BizServiceRetired      = bizservice.StatusRetired
	ResourceTypeBizService = "biz_service"
)

// BizService 业务服务主数据。
type BizService struct {
	ID             string              `json:"id"`
	TenantID       string              `json:"tenant_id,omitempty"`
	Name           string              `json:"name"`
	Code           string              `json:"code"`
	Owner          string              `json:"owner"`
	Description    string              `json:"description"`
	Status         string              `json:"status"`
	LastSyncedAt   string              `json:"last_synced_at,omitempty"`
	TenantName     string              `json:"tenant_name,omitempty"`
	GrantedTenants []string            `json:"granted_tenants,omitempty"`
	GrantTargets   []BizGrantTenant    `json:"grant_targets,omitempty"`
	Runtimes       []BizServiceRuntime `json:"runtimes"`
	CreatedAt      string              `json:"created_at"`
	UpdatedAt      string              `json:"updated_at"`
}

// BizServiceRuntime 运行位置。对象名是同步下来的 Kubernetes 名称，改业务名称不会改它。
type BizServiceRuntime struct {
	ID           string `json:"id"`
	ServiceID    string `json:"service_id"`
	TenantID     string `json:"tenant_id,omitempty"`
	EnvID        string `json:"env_id"`
	ClusterID    string `json:"cluster_id"`
	Namespace    string `json:"namespace"`
	WorkloadKind string `json:"workload_kind"`
	WorkloadName string `json:"workload_name"`
	Missing      bool   `json:"missing"`
	LastSyncedAt string `json:"last_synced_at"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

func (d *DB) ensureBizServiceTables() error {
	if _, err := d.db.Exec(`CREATE TABLE IF NOT EXISTS tbl_biz_services (
		id TEXT PRIMARY KEY,
		tenant_id TEXT NOT NULL DEFAULT '',
		name TEXT NOT NULL,
		code TEXT NOT NULL DEFAULT '',
		owner TEXT NOT NULL DEFAULT '',
		description TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'active',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`); err != nil {
		return err
	}
	if _, err := d.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS uq_biz_services_tenant_name ON tbl_biz_services(tenant_id, name)`); err != nil {
		return err
	}
	if _, err := d.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS uq_biz_services_tenant_code ON tbl_biz_services(tenant_id, code) WHERE code <> ''`); err != nil {
		return err
	}
	if _, err := d.db.Exec(`CREATE TABLE IF NOT EXISTS tbl_biz_service_runtimes (
		id TEXT PRIMARY KEY,
		service_id TEXT NOT NULL,
		tenant_id TEXT NOT NULL DEFAULT '',
		env_id TEXT NOT NULL DEFAULT '',
		cluster_id TEXT NOT NULL DEFAULT '',
		namespace TEXT NOT NULL DEFAULT '',
		workload_kind TEXT NOT NULL DEFAULT '',
		workload_name TEXT NOT NULL DEFAULT '',
		missing INTEGER NOT NULL DEFAULT 0,
		last_synced_at TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`); err != nil {
		return err
	}
	if _, err := d.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS uq_biz_runtime_identity ON tbl_biz_service_runtimes(tenant_id, cluster_id, namespace, workload_kind, workload_name)`); err != nil {
		return err
	}
	_, err := d.db.Exec(`CREATE INDEX IF NOT EXISTS idx_biz_runtime_service ON tbl_biz_service_runtimes(service_id)`)
	return err
}

type BizGrantTenant struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Code string `json:"code"`
}

type BizGrantFilter struct {
	Status    string
	TenantIDs []string
	AsOf      string
}

// 授权筛选、标签和候选租户共用同一有效期和租户级授权条件。
const bizGrantFrom = ` FROM tbl_tenant_grants g JOIN tbl_tenants t ON t.id=g.to_tenant_id`
const bizGrantWhere = ` WHERE g.resource_type=? AND COALESCE(g.to_user_id,'')=''
 AND (g.expires_at IS NULL OR g.expires_at='' OR g.expires_at > ?)`

func (f BizGrantFilter) predicate() (string, []any) {
	ids := uniqueTrimmed(f.TenantIDs)
	if f.Status == "" && len(ids) == 0 {
		return "", nil
	}
	sql := " AND "
	if f.Status == "ungranted" {
		sql += "NOT "
	}
	sql += "EXISTS (SELECT 1" + bizGrantFrom + bizGrantWhere + " AND g.resource_id=tbl_biz_services.id"
	args := []any{ResourceTypeBizService, f.AsOf}
	if len(ids) > 0 {
		sql += " AND g.to_tenant_id IN (" + strings.Repeat("?,", len(ids)-1) + "?)"
		for _, id := range ids {
			args = append(args, id)
		}
	}
	return sql + ")", args
}

func (d *DB) ListBizServices(tenantID, q, status string, grant BizGrantFilter, page, pageSize int) ([]BizService, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	where := ` WHERE 1=1`
	args := []any{}
	if tenantID != "" {
		where += ` AND tenant_id=?`
		args = append(args, tenantID)
	}
	if q = strings.TrimSpace(q); q != "" {
		where += ` AND POSITION(LOWER(?) IN LOWER(name)) > 0`
		args = append(args, q)
	}
	if status = strings.TrimSpace(status); status != "" {
		where += ` AND status=?`
		args = append(args, status)
	}
	grantSQL, grantArgs := grant.predicate()
	where += grantSQL
	args = append(args, grantArgs...)
	total, err := d.Count(`SELECT COUNT(1) FROM tbl_biz_services`+where, args...)
	if err != nil {
		return nil, 0, err
	}
	qArgs := append(append([]any{}, args...), pageSize, (page-1)*pageSize)
	rows, err := d.Query(`SELECT id, tenant_id, name, code, owner, description, status, created_at, updated_at
		FROM tbl_biz_services`+where+` ORDER BY updated_at DESC, name ASC LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	list := []BizService{}
	ids := []string{}
	for rows.Next() {
		var it BizService
		if err := rows.Scan(&it.ID, &it.TenantID, &it.Name, &it.Code, &it.Owner, &it.Description, &it.Status, &it.CreatedAt, &it.UpdatedAt); err != nil {
			return nil, 0, err
		}
		it.Runtimes = []BizServiceRuntime{}
		list = append(list, it)
		ids = append(ids, it.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if err := d.attachBizRuntimes(list, ids); err != nil {
		return nil, 0, err
	}
	return list, int(total), nil
}

func (d *DB) attachBizRuntimes(list []BizService, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	holders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		holders[i] = "?"
		args[i] = id
	}
	rows, err := d.Query(`SELECT id, service_id, tenant_id, env_id, cluster_id, namespace, workload_kind, workload_name, missing, last_synced_at, created_at, updated_at
		FROM tbl_biz_service_runtimes WHERE service_id IN (`+strings.Join(holders, ",")+`)
		ORDER BY namespace, workload_kind, workload_name`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	byService := map[string][]BizServiceRuntime{}
	for rows.Next() {
		rt, err := scanBizRuntime(rows)
		if err != nil {
			return err
		}
		byService[rt.ServiceID] = append(byService[rt.ServiceID], rt)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range list {
		rts := byService[list[i].ID]
		if rts == nil {
			rts = []BizServiceRuntime{}
		}
		list[i].Runtimes = rts
		for _, rt := range rts {
			if rt.LastSyncedAt > list[i].LastSyncedAt {
				list[i].LastSyncedAt = rt.LastSyncedAt
			}
		}
	}
	return nil
}

func (d *DB) GetBizService(id, tenantID string) (*BizService, error) {
	q := `SELECT id, tenant_id, name, code, owner, description, status, created_at, updated_at FROM tbl_biz_services WHERE id=?`
	args := []any{id}
	if tenantID != "" {
		q += ` AND tenant_id=?`
		args = append(args, tenantID)
	}
	var it BizService
	err := d.QueryRow(q, args...).Scan(&it.ID, &it.TenantID, &it.Name, &it.Code, &it.Owner, &it.Description, &it.Status, &it.CreatedAt, &it.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	it.Runtimes = []BizServiceRuntime{}
	list := []BizService{it}
	if err := d.attachBizRuntimes(list, []string{it.ID}); err != nil {
		return nil, err
	}
	return &list[0], nil
}

func (d *DB) CreateBizService(it *BizService) error {
	if it.ID == "" {
		it.ID = uuid.NewString()
	}
	now := time.Now().UTC().Format(time.RFC3339)
	it.CreatedAt, it.UpdatedAt = now, now
	if it.Status == "" {
		it.Status = BizServiceActive
	}
	if it.Runtimes == nil {
		it.Runtimes = []BizServiceRuntime{}
	}
	return d.withTx(func(tx *sql.Tx) error {
		if _, err := d.txExec(tx, `INSERT INTO tbl_biz_services(
			id, tenant_id, name, code, owner, description, status, created_at, updated_at
		) VALUES(?,?,?,?,?,?,?,?,?)`,
			it.ID, it.TenantID, it.Name, it.Code, it.Owner, it.Description, it.Status, it.CreatedAt, it.UpdatedAt); err != nil {
			return err
		}
		for i := range it.Runtimes {
			rt := &it.Runtimes[i]
			rt.ServiceID = it.ID
			rt.TenantID = it.TenantID
			if err := insertBizRuntime(d, tx, rt, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *DB) UpdateBizService(it *BizService) error {
	now := time.Now().UTC().Format(time.RFC3339)
	it.UpdatedAt = now
	return d.withTx(func(tx *sql.Tx) error {
		res, err := d.txExec(tx, `UPDATE tbl_biz_services SET name=?, code=?, owner=?, description=?, status=?, updated_at=? WHERE id=? AND tenant_id=?`,
			it.Name, it.Code, it.Owner, it.Description, it.Status, it.UpdatedAt, it.ID, it.TenantID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return sql.ErrNoRows
		}
		keep := []string{}
		for i := range it.Runtimes {
			rt := &it.Runtimes[i]
			rt.ServiceID = it.ID
			rt.TenantID = it.TenantID
			if rt.ID == "" {
				if err := insertBizRuntime(d, tx, rt, now); err != nil {
					return err
				}
			} else {
				if _, err := d.txExec(tx, `UPDATE tbl_biz_service_runtimes SET env_id=?, cluster_id=?, namespace=?, workload_kind=?, workload_name=?, updated_at=?
					WHERE id=? AND service_id=?`,
					rt.EnvID, rt.ClusterID, rt.Namespace, rt.WorkloadKind, rt.WorkloadName, now, rt.ID, it.ID); err != nil {
					return err
				}
			}
			keep = append(keep, rt.ID)
		}
		if len(keep) == 0 {
			_, err = d.txExec(tx, `DELETE FROM tbl_biz_service_runtimes WHERE service_id=?`, it.ID)
			return err
		}
		holders := make([]string, len(keep))
		args := []any{it.ID}
		for i, id := range keep {
			holders[i] = "?"
			args = append(args, id)
		}
		_, err = d.txExec(tx, `DELETE FROM tbl_biz_service_runtimes WHERE service_id=? AND id NOT IN (`+strings.Join(holders, ",")+`)`, args...)
		return err
	})
}

func insertBizRuntime(d *DB, tx *sql.Tx, rt *BizServiceRuntime, now string) error {
	if rt.ID == "" {
		rt.ID = uuid.NewString()
	}
	rt.CreatedAt, rt.UpdatedAt = now, now
	missing := 0
	if rt.Missing {
		missing = 1
	}
	_, err := d.txExec(tx, `INSERT INTO tbl_biz_service_runtimes(
		id, service_id, tenant_id, env_id, cluster_id, namespace, workload_kind, workload_name, missing, last_synced_at, created_at, updated_at
	) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		rt.ID, rt.ServiceID, rt.TenantID, rt.EnvID, rt.ClusterID, rt.Namespace, rt.WorkloadKind, rt.WorkloadName, missing, rt.LastSyncedAt, rt.CreatedAt, rt.UpdatedAt)
	return err
}

func (d *DB) DeleteBizService(id, tenantID string) error {
	return d.withTx(func(tx *sql.Tx) error {
		if _, err := d.txExec(tx, `DELETE FROM tbl_biz_service_runtimes WHERE service_id=? AND tenant_id=?`, id, tenantID); err != nil {
			return err
		}
		res, err := d.txExec(tx, `DELETE FROM tbl_biz_services WHERE id=? AND tenant_id=?`, id, tenantID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return sql.ErrNoRows
		}
		// Preserve the owner’s history, but invalidate every live grant atomically.
		now := time.Now().UTC().Format(time.RFC3339)
		_, err = d.txExec(tx, `UPDATE tbl_tenant_grants SET expires_at=? WHERE resource_type=? AND resource_id=?
 AND (expires_at IS NULL OR expires_at='' OR expires_at>?)`, now, ResourceTypeBizService, id, now)
		return err
	})
}

func (d *DB) FindBizServiceByName(tenantID, name, excludeID string) (*BizService, error) {
	q := `SELECT id, tenant_id, name, code, owner, description, status, created_at, updated_at FROM tbl_biz_services WHERE tenant_id=? AND name=?`
	args := []any{tenantID, name}
	if excludeID != "" {
		q += ` AND id<>?`
		args = append(args, excludeID)
	}
	var it BizService
	err := d.QueryRow(q, args...).Scan(&it.ID, &it.TenantID, &it.Name, &it.Code, &it.Owner, &it.Description, &it.Status, &it.CreatedAt, &it.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &it, nil
}

func (d *DB) FindBizServiceByCode(tenantID, code, excludeID string) (*BizService, error) {
	if strings.TrimSpace(code) == "" {
		return nil, nil
	}
	q := `SELECT id FROM tbl_biz_services WHERE tenant_id=? AND code=?`
	args := []any{tenantID, code}
	if excludeID != "" {
		q += ` AND id<>?`
		args = append(args, excludeID)
	}
	var id string
	err := d.QueryRow(q, args...).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &BizService{ID: id, Code: code}, nil
}

func (d *DB) FindBizRuntimeByIdentity(tenantID, clusterID, namespace, kind, name, excludeID string) (*BizServiceRuntime, error) {
	q := `SELECT id, service_id, tenant_id, env_id, cluster_id, namespace, workload_kind, workload_name, missing, last_synced_at, created_at, updated_at
		FROM tbl_biz_service_runtimes WHERE tenant_id=? AND cluster_id=? AND namespace=? AND workload_kind=? AND workload_name=?`
	args := []any{tenantID, clusterID, namespace, kind, name}
	if excludeID != "" {
		q += ` AND id<>?`
		args = append(args, excludeID)
	}
	row := d.QueryRow(q, args...)
	rt, err := scanBizRuntime(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rt, nil
}

// ApplyBizServiceSync 把已经拉全的集群对象写入本地表。调用前列表必须成功。
func (d *DB) ApplyBizServiceSync(tenantID string, scope bizservice.Scope, objects []bizservice.Object, now string) (bizservice.Result, error) {
	services, err := d.listBizServicesAll(tenantID)
	if err != nil {
		return bizservice.Result{}, err
	}
	runtimes, err := d.listBizRuntimesByTenant(tenantID)
	if err != nil {
		return bizservice.Result{}, err
	}
	syncServices := make([]bizservice.Service, len(services))
	for i, it := range services {
		syncServices[i] = bizservice.Service{
			ID: it.ID, TenantID: it.TenantID, Name: it.Name, Code: it.Code,
			Owner: it.Owner, Description: it.Description, Status: it.Status,
		}
	}
	syncRuntimes := make([]bizservice.Runtime, len(runtimes))
	oldRT := map[string]BizServiceRuntime{}
	for i, rt := range runtimes {
		syncRuntimes[i] = bizservice.Runtime{
			ID: rt.ID, ServiceID: rt.ServiceID, TenantID: rt.TenantID, EnvID: rt.EnvID,
			ClusterID: rt.ClusterID, Namespace: rt.Namespace, Kind: rt.WorkloadKind, Name: rt.WorkloadName,
			Missing: rt.Missing, LastSyncedAt: rt.LastSyncedAt,
		}
		oldRT[rt.ID] = rt
	}
	oldSvc := map[string]BizService{}
	for _, it := range services {
		oldSvc[it.ID] = it
	}
	outS, outR, res, folds := bizservice.Apply(syncServices, syncRuntimes, objects, scope, now, uuid.NewString)
	err = d.withTx(func(tx *sql.Tx) error {
		for _, r := range outR {
			old, ok := oldRT[r.ID]
			if !ok {
				continue
			}
			if old.ServiceID == r.ServiceID && old.Missing == r.Missing && old.LastSyncedAt == r.LastSyncedAt {
				continue
			}
			missing := 0
			if r.Missing {
				missing = 1
			}
			if _, err := d.txExec(tx, `UPDATE tbl_biz_service_runtimes SET service_id=?, missing=?, last_synced_at=?, updated_at=? WHERE id=?`,
				r.ServiceID, missing, r.LastSyncedAt, now, r.ID); err != nil {
				return err
			}
		}
		keptRT := map[string]struct{}{}
		for _, r := range outR {
			keptRT[r.ID] = struct{}{}
		}
		for id := range oldRT {
			if _, ok := keptRT[id]; ok {
				continue
			}
			if _, err := d.txExec(tx, `DELETE FROM tbl_biz_service_runtimes WHERE id=? AND tenant_id=?`, id, tenantID); err != nil {
				return err
			}
		}
		for _, fold := range folds {
			if err := d.moveBizServiceGrants(tx, fold.FromID, fold.ToID); err != nil {
				return err
			}
			if _, err := d.txExec(tx, `DELETE FROM tbl_biz_services WHERE id=? AND tenant_id=?`, fold.FromID, tenantID); err != nil {
				return err
			}
		}
		for _, s := range outS {
			old, ok := oldSvc[s.ID]
			if !ok {
				if _, err := d.txExec(tx, `INSERT INTO tbl_biz_services(
					id, tenant_id, name, code, owner, description, status, created_at, updated_at
				) VALUES(?,?,?,?,?,?,?,?,?)`,
					s.ID, s.TenantID, s.Name, s.Code, s.Owner, s.Description, s.Status, now, now); err != nil {
					return err
				}
				continue
			}
			if old.Name == s.Name {
				continue
			}
			if _, err := d.txExec(tx, `UPDATE tbl_biz_services SET name=?, updated_at=? WHERE id=? AND tenant_id=?`,
				s.Name, now, s.ID, tenantID); err != nil {
				return err
			}
		}
		for _, r := range outR {
			if _, ok := oldRT[r.ID]; ok {
				continue
			}
			missing := 0
			if r.Missing {
				missing = 1
			}
			if _, err := d.txExec(tx, `INSERT INTO tbl_biz_service_runtimes(
				id, service_id, tenant_id, env_id, cluster_id, namespace, workload_kind, workload_name, missing, last_synced_at, created_at, updated_at
			) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
				r.ID, r.ServiceID, r.TenantID, r.EnvID, r.ClusterID, r.Namespace, r.Kind, r.Name, missing, r.LastSyncedAt, now, now); err != nil {
				return err
			}
		}
		return nil
	})
	return res, err
}

// moveBizServiceGrants 把被合并服务的授权改挂到保留的服务。目标上已有同一授权则删掉重复的。
func (d *DB) moveBizServiceGrants(tx *sql.Tx, fromID, toID string) error {
	if fromID == "" || fromID == toID {
		return nil
	}
	if toID == "" {
		_, err := d.txExec(tx, `DELETE FROM tbl_tenant_grants WHERE resource_type=? AND resource_id=?`, ResourceTypeBizService, fromID)
		return err
	}
	if _, err := d.txExec(tx, `UPDATE tbl_tenant_grants SET resource_id=?
		WHERE resource_type=? AND resource_id=?
		AND NOT EXISTS (
			SELECT 1 FROM tbl_tenant_grants g2
			WHERE g2.resource_type=? AND g2.resource_id=?
			  AND COALESCE(g2.to_tenant_id,'')=COALESCE(tbl_tenant_grants.to_tenant_id,'')
			  AND COALESCE(g2.to_user_id,'')=COALESCE(tbl_tenant_grants.to_user_id,'')
		)`, toID, ResourceTypeBizService, fromID, ResourceTypeBizService, toID); err != nil {
		return err
	}
	_, err := d.txExec(tx, `DELETE FROM tbl_tenant_grants WHERE resource_type=? AND resource_id=?`, ResourceTypeBizService, fromID)
	return err
}

func (d *DB) listBizServicesAll(tenantID string) ([]BizService, error) {
	rows, err := d.Query(`SELECT id, tenant_id, name, code, owner, description, status, created_at, updated_at
		FROM tbl_biz_services WHERE tenant_id=?`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []BizService
	for rows.Next() {
		var it BizService
		if err := rows.Scan(&it.ID, &it.TenantID, &it.Name, &it.Code, &it.Owner, &it.Description, &it.Status, &it.CreatedAt, &it.UpdatedAt); err != nil {
			return nil, err
		}
		list = append(list, it)
	}
	return list, rows.Err()
}

func (d *DB) listBizRuntimesByTenant(tenantID string) ([]BizServiceRuntime, error) {
	rows, err := d.Query(`SELECT id, service_id, tenant_id, env_id, cluster_id, namespace, workload_kind, workload_name, missing, last_synced_at, created_at, updated_at
		FROM tbl_biz_service_runtimes WHERE tenant_id=?`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []BizServiceRuntime
	for rows.Next() {
		rt, err := scanBizRuntime(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, rt)
	}
	return list, rows.Err()
}

type bizRuntimeScanner interface {
	Scan(dest ...any) error
}

func scanBizRuntime(row bizRuntimeScanner) (BizServiceRuntime, error) {
	var rt BizServiceRuntime
	var missing int
	err := row.Scan(&rt.ID, &rt.ServiceID, &rt.TenantID, &rt.EnvID, &rt.ClusterID, &rt.Namespace, &rt.WorkloadKind, &rt.WorkloadName, &missing, &rt.LastSyncedAt, &rt.CreatedAt, &rt.UpdatedAt)
	rt.Missing = missing != 0
	return rt, err
}

// ImportBizServices 按模版写入当前租户。同名跳过，不覆盖已有字段，不写运行位置。
func (d *DB) ImportBizServices(tenantID, filename, text string) (bizservice.ImportResult, error) {
	items, failed := bizservice.ParseImport(filename, text)
	existing, err := d.listBizServicesAll(tenantID)
	if err != nil {
		return bizservice.ImportResult{}, err
	}
	names := map[string]struct{}{}
	codes := map[string]struct{}{}
	for _, it := range existing {
		names[it.Name] = struct{}{}
		if strings.TrimSpace(it.Code) != "" {
			codes[it.Code] = struct{}{}
		}
	}
	create, res := bizservice.TakeImports(items, names, codes)
	if len(failed) > 0 {
		res.Failed = append(failed, res.Failed...)
	}
	if res.Failed == nil {
		res.Failed = []bizservice.ImportFailure{}
	}
	for _, s := range create {
		it := &BizService{
			TenantID: tenantID, Name: s.Name, Code: s.Code, Owner: s.Owner,
			Description: s.Description, Status: s.Status,
		}
		if err := d.CreateBizService(it); err != nil {
			return res, err
		}
	}
	return res, nil
}
