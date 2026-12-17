package store

import (
	"strings"
	"time"
)

func (d *DB) attachBizService(it *Issue) {
	if d == nil || it == nil {
		return
	}
	ids := splitBizServiceIDs(it.BizServiceID)
	if len(ids) == 0 {
		return
	}
	var names []string
	missing := 0
	for _, id := range ids {
		svc, err := d.GetBizService(id, "")
		if err != nil || svc == nil {
			missing++
			names = append(names, "服务已删除")
			continue
		}
		names = append(names, svc.Name)
	}
	if missing == len(ids) {
		it.BizServiceGone = true
		return
	}
	it.BizServiceName = strings.Join(names, "、")
}

func splitBizServiceIDs(raw string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if _, ok := seen[part]; ok {
			continue
		}
		seen[part] = struct{}{}
		out = append(out, part)
	}
	return out
}

// DDLServiceRow 是已经写下服务号的 DDL，用来按逻辑 SHA 对照。
type DDLServiceRow struct {
	InstanceID, DBName string
	SQL                string
	NeedRollback       string
	ServiceID          string
}

func (d *DB) ListDDLServiceRows(tenantID string) ([]DDLServiceRow, error) {
	rows, err := d.Query(`SELECT COALESCE(sql_content,''), COALESCE(need_rollback,''), COALESCE(biz_service_id,''),COALESCE(instance_id,''),COALESCE(db_name,'')
 FROM tbl_issues WHERE issue_type=? AND COALESCE(biz_service_id,'')<>'' AND tenant_id=?`, IssueTypeDDL, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DDLServiceRow
	for rows.Next() {
		var it DDLServiceRow
		if err := rows.Scan(&it.SQL, &it.NeedRollback, &it.ServiceID, &it.InstanceID, &it.DBName); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ListActiveGrantedBizServices 返回授权给该租户、且仍在用的服务。所属租户为空或授权来源已变的不返回。
func (d *DB) ListActiveGrantedBizServices(toTenantID string) ([]BizService, error) {
	toTenantID = strings.TrimSpace(toTenantID)
	if toTenantID == "" {
		return nil, nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	rows, err := d.Query(`SELECT s.id, s.name FROM tbl_biz_services s
		INNER JOIN tbl_tenant_grants g ON g.resource_id = s.id AND g.resource_type = ?
		WHERE g.to_tenant_id = ?
		  AND COALESCE(g.to_user_id,'') = ''
		  AND g.from_tenant_id = s.tenant_id
		  AND s.tenant_id <> ''
		  AND s.status = ?
		  AND (g.expires_at IS NULL OR g.expires_at = '' OR g.expires_at > ?)
		ORDER BY s.name`, ResourceTypeBizService, toTenantID, BizServiceActive, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BizService
	seen := map[string]struct{}{}
	for rows.Next() {
		var it BizService
		if err := rows.Scan(&it.ID, &it.Name); err != nil {
			return nil, err
		}
		if _, ok := seen[it.ID]; ok {
			continue
		}
		seen[it.ID] = struct{}{}
		out = append(out, it)
	}
	return out, rows.Err()
}

// BizServiceGrantNames 返回这些服务已授权的租户名称。
func (d *DB) BizServiceGrantNames(serviceIDs []string) (map[string][]string, error) {
	out := map[string][]string{}
	if len(serviceIDs) == 0 {
		return out, nil
	}
	names, err := d.tenantNameByID()
	if err != nil {
		return nil, err
	}
	holders := make([]string, len(serviceIDs))
	args := []any{ResourceTypeBizService}
	for i, id := range serviceIDs {
		holders[i] = "?"
		args = append(args, strings.TrimSpace(id))
	}
	rows, err := d.Query(`SELECT resource_id, to_tenant_id FROM tbl_tenant_grants
		WHERE resource_type=? AND COALESCE(to_user_id,'')='' AND resource_id IN (`+strings.Join(holders, ",")+`)
		  AND (expires_at IS NULL OR expires_at='' OR expires_at > ?)
		ORDER BY created_at`, append(args, time.Now().UTC().Format(time.RFC3339))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]map[string]struct{}{}
	for rows.Next() {
		var sid, tid string
		if err := rows.Scan(&sid, &tid); err != nil {
			return nil, err
		}
		name := names[strings.TrimSpace(tid)]
		if name == "" {
			continue
		}
		if seen[sid] == nil {
			seen[sid] = map[string]struct{}{}
		}
		if _, ok := seen[sid][name]; ok {
			continue
		}
		seen[sid][name] = struct{}{}
		out[sid] = append(out[sid], name)
	}
	return out, rows.Err()
}

func (d *DB) tenantNameByID() (map[string]string, error) {
	list, err := d.ListTenants()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, t := range list {
		name := strings.TrimSpace(t.Name)
		if name == "" {
			name = t.Code
		}
		out[t.ID] = name
	}
	return out, nil
}

func (d *DB) BizServiceNames(ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range chunkStrings(uniqueTrimmed(ids), idQueryChunk) {
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		rows, err := d.Query(`SELECT id,name FROM tbl_biz_services WHERE id IN (?`+strings.Repeat(",?", len(part)-1)+")", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, name string
			if err := rows.Scan(&id, &name); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = name
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// RevokeBizServiceGrants 去掉这些服务对指定租户的授权，不删除服务。
func (d *DB) RevokeBizServiceGrants(toTenantID string, serviceIDs []string) (int64, error) {
	toTenantID = strings.TrimSpace(toTenantID)
	var ids []string
	for _, id := range serviceIDs {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	if toTenantID == "" || len(ids) == 0 {
		return 0, nil
	}
	holders := make([]string, len(ids))
	args := []any{ResourceTypeBizService, toTenantID}
	for i, id := range ids {
		holders[i] = "?"
		args = append(args, id)
	}
	res, err := d.Exec(`DELETE FROM tbl_tenant_grants
		WHERE resource_type=? AND to_tenant_id=? AND COALESCE(to_user_id,'')='' AND resource_id IN (`+strings.Join(holders, ",")+`)`, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
