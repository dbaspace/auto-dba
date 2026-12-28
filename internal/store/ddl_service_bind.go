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

func (d *DB) ListDDLServiceRows(tenantID, dbName string) ([]DDLServiceRow, error) {
	rows, err := d.Query(`SELECT COALESCE(t.sql_content,''),COALESCE(t.need_rollback,''),COALESCE(edit.ids,t.biz_service_id,''),COALESCE(t.instance_id,''),t.db_name
 FROM tbl_issues t `+serviceCorrectionSQL+` WHERE t.issue_type=? AND COALESCE(edit.ids,t.biz_service_id,'')<>'' AND t.tenant_id=? AND t.db_name=?`, IssueTypeDDL, tenantID, dbName)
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
	return d.ListCommonGrantedBizServices(toTenantID)
}

// ListCommonGrantedBizServices 在同一次查询中校验所有指定租户的有效授权，按服务 ID 取交集。
func (d *DB) ListCommonGrantedBizServices(tenantIDs ...string) ([]BizService, error) {
	if len(tenantIDs) == 0 {
		return nil, nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	const granted = ` AND EXISTS (SELECT 1 FROM tbl_tenant_grants g
		WHERE g.resource_id = s.id AND g.resource_type = ? AND g.to_tenant_id = ?
		  AND COALESCE(g.to_user_id,'') = ''
		  AND g.from_tenant_id = s.tenant_id
		  AND (g.expires_at IS NULL OR g.expires_at = '' OR g.expires_at > ?))`
	query := `SELECT s.id, s.name, s.tenant_id, s.code FROM tbl_biz_services s
		WHERE s.tenant_id <> '' AND s.status = ?`
	args := []any{BizServiceActive}
	for _, id := range tenantIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, nil
		}
		query += granted
		args = append(args, ResourceTypeBizService, id, now)
	}
	rows, err := d.Query(query+" ORDER BY s.name", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BizService
	for rows.Next() {
		var it BizService
		if err := rows.Scan(&it.ID, &it.Name, &it.TenantID, &it.Code); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// BizServiceGrantOptions 仅列出当前可见服务的授权目标，不受当前分页和筛选限制。
func (d *DB) BizServiceGrantOptions(tenantID, asOf string) ([]BizGrantTenant, error) {
	query := `SELECT DISTINCT t.id,t.name,t.code` + bizGrantFrom + ` JOIN tbl_biz_services s ON s.id=g.resource_id` + bizGrantWhere
	args := []any{ResourceTypeBizService, asOf}
	if tenantID != "" {
		query += " AND s.tenant_id=?"
		args = append(args, tenantID)
	}
	rows, err := d.Query(query+" ORDER BY t.code", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BizGrantTenant{}
	for rows.Next() {
		var t BizGrantTenant
		if err := rows.Scan(&t.ID, &t.Name, &t.Code); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (d *DB) DecorateBizServices(list []BizService, asOf string) error {
	if len(list) == 0 {
		return nil
	}
	tenants, err := d.ListTenants()
	if err != nil {
		return err
	}
	names := map[string]string{}
	for _, t := range tenants {
		name := strings.TrimSpace(t.Name)
		if name == "" {
			name = t.Code
		}
		names[t.ID] = name
	}
	byID := make(map[string]*BizService, len(list))
	args := []any{ResourceTypeBizService, asOf}
	for i := range list {
		it := &list[i]
		it.TenantName = names[it.TenantID]
		byID[it.ID] = it
		args = append(args, it.ID)
	}
	rows, err := d.Query(`SELECT DISTINCT g.resource_id,t.id,t.name,t.code`+bizGrantFrom+bizGrantWhere+
		" AND g.resource_id IN ("+strings.Repeat("?,", len(list)-1)+"?) ORDER BY t.code", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var sid string
		var t BizGrantTenant
		if err := rows.Scan(&sid, &t.ID, &t.Name, &t.Code); err != nil {
			return err
		}
		if strings.TrimSpace(t.Name) == "" {
			t.Name = t.Code
		}
		it := byID[sid]
		it.GrantedTenants = append(it.GrantedTenants, t.Name)
		it.GrantTargets = append(it.GrantTargets, t)
	}
	return rows.Err()
}

func (d *DB) BizServiceNames(ids []string) (map[string]string, error) {
	return d.serviceLabels(ids, false)
}

func (d *DB) DDLServiceLabels(ids []string) (map[string]string, error) {
	return d.serviceLabels(ids, true)
}

func (d *DB) serviceLabels(ids []string, distinguish bool) (map[string]string, error) {
	out := map[string]string{}
	codes := map[string]string{}
	counts := map[string]int{}
	for _, part := range chunkStrings(uniqueTrimmed(ids), idQueryChunk) {
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		columns := "id,name"
		if distinguish {
			columns += ",COALESCE(code,'')"
		}
		rows, err := d.Query(`SELECT `+columns+` FROM tbl_biz_services WHERE id IN (?`+strings.Repeat(",?", len(part)-1)+")", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, name, code string
			dest := []any{&id, &name}
			if distinguish {
				dest = append(dest, &code)
			}
			if err := rows.Scan(dest...); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = name
			counts[name]++
			codes[id] = code
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	for id, name := range out {
		if counts[name] > 1 && codes[id] != "" {
			out[id] = name + "（" + codes[id] + "）"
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

// The same per-version lookup serves historical service locks and foreign
// reference discovery. Keep the original service in the version fingerprint.
const serviceCorrectionSQL = ` LEFT JOIN LATERAL (
 SELECT e.seq,e.payload::jsonb->>'value' AS ids FROM tbl_ddl_release_events e
 WHERE e.tenant_id=t.tenant_id AND e.test_id=t.id AND e.payload::jsonb->>'kind'='service_edit'
 AND e.payload::jsonb->'service_edit'->>'original'=COALESCE(t.biz_service_id,'')
 AND (e.payload::jsonb->'service_edit'->>'version')::int=COALESCE(t.current_version_no,0)
 ORDER BY e.seq DESC LIMIT 1) edit ON true `
