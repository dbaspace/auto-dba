package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const IssueTypeClientAccessApply = "client_access_apply"

// 空类型只覆盖原有四类库工单，不覆盖显式绑定到租户的申请。
func ApproverTemplateIssueTypes() []string {
	return []string{IssueTypeDQL, IssueTypeDDL, IssueTypeDML, IssueTypeFlashback, IssueTypeCloudApply, IssueTypeClientAccessApply}
}

func tenantApplicationLabel(kind string) string {
	switch kind {
	case IssueTypeCloudApply:
		return "云资产申请"
	case IssueTypeClientAccessApply:
		return "客户端访问申请"
	default:
		return ""
	}
}

// NormalizeApproverIssueType 空字符串表示未分类。非法类型返回错误。
func NormalizeApproverIssueType(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", nil
	}
	for _, item := range ApproverTemplateIssueTypes() {
		if s == item {
			return s, nil
		}
	}
	return "", errors.New("适用工单只能是数据导出、DDL、DML、闪回、云资产申请或客户端访问申请")
}

// TemplateAppliesTo 未分类模版适用于数据导出、DDL、DML、闪回。租户申请必须类型完全一致。
func TemplateAppliesTo(templateType, ticketType string) bool {
	templateType = strings.ToLower(strings.TrimSpace(templateType))
	ticketType = strings.ToLower(strings.TrimSpace(ticketType))
	if tenantApplicationLabel(ticketType) != "" {
		return templateType == ticketType
	}
	if !IssueTypeUsesApproverTemplate(ticketType) {
		return false
	}
	return templateType == "" || templateType == ticketType
}

func ParseApproverTemplateByType(raw string) map[string]string {
	out := map[string]string{}
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return out
	}
	var decoded map[string]string
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil || decoded == nil {
		return out
	}
	for _, key := range ApproverTemplateIssueTypes() {
		if id := strings.TrimSpace(decoded[key]); id != "" {
			out[key] = id
		}
	}
	return out
}

func EncodeApproverTemplateByType(m map[string]string) string {
	clean := ParseApproverTemplateByType("")
	if m != nil {
		raw, err := json.Marshal(m)
		if err == nil {
			clean = ParseApproverTemplateByType(string(raw))
		}
	}
	if len(clean) == 0 {
		return "{}"
	}
	b, err := json.Marshal(clean)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// ResolveApproverTemplate 按库、实例、租户解析当前工单类型的模版。
// 显式类型绑定会停止查找，只有该层没有类型绑定时才尝试未分类模版。
func (d *DB) ResolveApproverTemplate(instanceID, dbName, issueType string) (*ApproverTemplate, *Database, string, error) {
	issueType = strings.ToLower(strings.TrimSpace(issueType))
	if d == nil || !IssueTypeUsesApproverTemplate(issueType) {
		return nil, nil, "", nil
	}
	var db *Database
	if strings.TrimSpace(dbName) != "" {
		row, err := d.FindDatabase(instanceID, dbName)
		if err != nil {
			return nil, nil, "", err
		}
		db = row
	}
	inst, err := d.GetInstance(instanceID)
	if err != nil {
		return nil, db, "", err
	}
	tid := ""
	if db != nil {
		tid = strings.TrimSpace(db.TenantID)
	}
	if tid == "" && inst != nil {
		tid = strings.TrimSpace(inst.TenantID)
	}
	if db != nil {
		tpl, stop, err := d.templateFromBinding(issueType, tid, db.ApproverTemplateID, db.ApproverTemplateByType)
		if err != nil || tpl != nil || stop {
			return tpl, db, tid, err
		}
	}
	if inst != nil && strings.TrimSpace(inst.TenantID) == tid {
		tpl, stop, err := d.templateFromBinding(issueType, tid, inst.ApproverTemplateID, inst.ApproverTemplateByType)
		if err != nil || tpl != nil || stop {
			return tpl, db, tid, err
		}
	}
	if tid == "" {
		return nil, db, tid, nil
	}
	tenant, err := d.GetTenant(tid)
	if err != nil {
		return nil, db, tid, err
	}
	if tenant == nil {
		return nil, db, tid, nil
	}
	tpl, _, err := d.templateFromBinding(issueType, tid, tenant.ApproverTemplateID, tenant.ApproverTemplateByType)
	return tpl, db, tid, err
}

func (d *DB) templateFromBinding(issueType, resourceTid, legacyID string, byType map[string]string) (*ApproverTemplate, bool, error) {
	if id := byType[issueType]; id != "" {
		tpl, err := d.usableApproverTemplate(id, resourceTid, issueType)
		if err != nil {
			return nil, false, err
		}
		return tpl, true, nil
	}
	legacyID = strings.TrimSpace(legacyID)
	if legacyID == "" {
		return nil, false, nil
	}
	tpl, err := d.usableApproverTemplate(legacyID, resourceTid, issueType)
	if err != nil || tpl == nil {
		return nil, false, err
	}
	return tpl, true, nil
}

func (d *DB) usableApproverTemplate(id, resourceTid, issueType string) (*ApproverTemplate, error) {
	tpl, err := d.getApproverTemplate(id, false)
	if err != nil || tpl == nil {
		return nil, err
	}
	resourceTid = strings.TrimSpace(resourceTid)
	if tpl.IsGlobal() {
		if resourceTid == "" {
			return nil, errors.New("无法确认全局模版对应的资源租户")
		}
	} else if tpl.Scope != ApproverScopeTenant || (resourceTid != "" && strings.TrimSpace(tpl.TenantID) != resourceTid) {
		return nil, nil
	}
	if !TemplateAppliesTo(tpl.IssueType, issueType) {
		return nil, nil
	}
	return tpl, nil
}

// ActiveMemberUsernames 这些用户名里属于租户活跃成员的，保持传入顺序。不清理孤儿成员。
func (d *DB) ActiveMemberUsernames(tenantID string, names []string) ([]string, error) {
	names = ExpandApproverNames(names)
	tenantID = strings.TrimSpace(tenantID)
	if d == nil || tenantID == "" || len(names) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(names)+2)
	args = append(args, tenantID, MemberStatusActive)
	holders := make([]string, len(names))
	for i, name := range names {
		holders[i] = "?"
		args = append(args, strings.ToLower(name))
	}
	rows, err := d.Query(`SELECT u.username
		FROM tbl_tenant_members m
		INNER JOIN tbl_users u ON u.id = m.user_id
		WHERE m.tenant_id=? AND m.status=? AND LOWER(u.username) IN (`+strings.Join(holders, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	canon := map[string]string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		canon[strings.ToLower(name)] = name
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(names))
	seen := map[string]struct{}{}
	for _, name := range names {
		key := strings.ToLower(name)
		got, ok := canon[key]
		if !ok {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, got)
	}
	return out, nil
}

// PreviewActiveUsernames 只读判断账号是否存在、是否禁止登录。不加载资料和角色，也不改登录冷却。
func (d *DB) PreviewActiveUsernames(names []string) ([]string, error) {
	names = ExpandApproverNames(names)
	if d == nil || len(names) == 0 {
		return nil, nil
	}
	args := make([]any, len(names))
	holders := make([]string, len(names))
	for i, name := range names {
		holders[i] = "?"
		args[i] = strings.ToLower(name)
	}
	rows, err := d.Query(`SELECT u.username, COALESCE(u.login_disabled,0), COALESCE(u.failed_login_count,0), COALESCE(u.locked_at,''), COALESCE(a.cooldown_until,'')
		FROM tbl_users u
		LEFT JOIN tbl_login_attempt a ON a.username = LOWER(u.username)
		WHERE LOWER(u.username) IN (`+strings.Join(holders, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type row struct {
		name     string
		disabled int
		failed   int
		locked   string
		cool     string
	}
	found := map[string]row{}
	for rows.Next() {
		var item row
		if err := rows.Scan(&item.name, &item.disabled, &item.failed, &item.locked, &item.cool); err != nil {
			return nil, err
		}
		found[strings.ToLower(item.name)] = item
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(names))
	seen := map[string]struct{}{}
	now := time.Now().UTC()
	for _, name := range names {
		item, ok := found[strings.ToLower(name)]
		if !ok || previewLoginBlocked(item.disabled, item.failed, item.locked, item.cool, now) {
			continue
		}
		key := strings.ToLower(item.name)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, item.name)
	}
	return out, nil
}

func previewLoginBlocked(disabled, failed int, lockedAt, cooldown string, now time.Time) bool {
	if disabled != 0 {
		return true
	}
	if failed >= MaxFailedLogins || strings.TrimSpace(lockedAt) != "" {
		return true
	}
	raw := strings.TrimSpace(cooldown)
	if raw == "" {
		return false
	}
	until, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return false
	}
	return now.Before(until.UTC())
}

// TenantCloudApplyTemplate 只认当前租户上显式绑定的云资产申请模版。未分类模版不算。
func (d *DB) TenantCloudApplyTemplate(tenantID string) (*ApproverTemplate, error) {
	return d.TenantApplicationTemplate(tenantID, IssueTypeCloudApply)
}

// TenantApplicationTemplate 只读取申请租户对该类型的显式绑定，不走库、实例或未分类模版。
func (d *DB) TenantApplicationTemplate(tenantID, kind string) (*ApproverTemplate, error) {
	tenantID = strings.TrimSpace(tenantID)
	if d == nil || tenantID == "" || tenantApplicationLabel(kind) == "" {
		return nil, nil
	}
	tenant, err := d.GetTenant(tenantID)
	if err != nil || tenant == nil {
		return nil, err
	}
	id := strings.TrimSpace(tenant.ApproverTemplateByType[kind])
	if id == "" {
		return nil, nil
	}
	return d.usableApproverTemplate(id, tenantID, kind)
}

// CloudApplyFlowFromTemplate 按模版自定义级别生成审批快照，不补库审批。
func CloudApplyFlowFromTemplate(tpl *ApproverTemplate, active, picks []string) (*ApprovalFlow, error) {
	if tpl == nil || len(tpl.Stages) == 0 {
		return nil, errors.New("云资产申请模版没有可用级别")
	}
	canon := map[string]string{}
	for _, name := range active {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		canon[strings.ToLower(name)] = name
	}
	stages := make([]ApprovalFlowStage, 0, len(tpl.Stages))
	for _, st := range tpl.Stages {
		names := make([]string, 0, len(st.Approvers))
		seen := map[string]struct{}{}
		for _, name := range st.Approvers {
			got, ok := canon[strings.ToLower(strings.TrimSpace(name))]
			if !ok {
				continue
			}
			if _, dup := seen[strings.ToLower(got)]; dup {
				continue
			}
			seen[strings.ToLower(got)] = struct{}{}
			names = append(names, got)
		}
		if len(names) == 0 {
			return nil, errors.New("级别「" + strings.TrimSpace(st.Title) + "」没有可用审核人")
		}
		stages = append(stages, ApprovalFlowStage{Title: st.Title, Approvers: names})
	}
	clean := make([]string, 0, len(picks))
	for _, pick := range picks {
		if s := strings.TrimSpace(pick); s != "" {
			clean = append(clean, s)
		}
	}
	if len(clean) != len(stages) {
		return nil, errors.New("请为每一级选择审核人")
	}
	for i := range stages {
		assignee := ""
		for _, name := range stages[i].Approvers {
			if strings.EqualFold(name, clean[i]) {
				assignee = name
				break
			}
		}
		if assignee == "" {
			return nil, errors.New(stages[i].Title + "的审核人不在名单中")
		}
		stages[i].Assignee = assignee
	}
	return &ApprovalFlow{
		TemplateID: tpl.ID, TemplateName: tpl.Name, Current: 0, Stages: stages,
	}, nil
}

func clearApproverTemplateReferences(ctx context.Context, tx *sql.Tx, id string) error {
	for _, table := range []string{"tbl_databases", "tbl_instances", "tbl_tenants"} {
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET approver_template_id='' WHERE approver_template_id=$1`, id); err != nil {
			return err
		}
		if err := stripApproverTemplateFromByType(ctx, tx, table, id); err != nil {
			return err
		}
	}
	return nil
}

func stripApproverTemplateFromByType(ctx context.Context, tx *sql.Tx, table, id string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(approver_template_by_type,'') FROM `+table+` WHERE COALESCE(approver_template_by_type,'') LIKE $1 ORDER BY id FOR UPDATE`, "%"+id+"%")
	if err != nil {
		return err
	}
	defer rows.Close()
	type hit struct{ id, raw string }
	var hits []hit
	for rows.Next() {
		var item hit
		if err := rows.Scan(&item.id, &item.raw); err != nil {
			return err
		}
		hits = append(hits, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, item := range hits {
		parsed := ParseApproverTemplateByType(item.raw)
		changed := false
		for key, value := range parsed {
			// 客户端绑定只允许在所属租户核验权限后明确解除。其他类型不得顺带清理异常引用。
			if table == "tbl_tenants" && key == IssueTypeClientAccessApply {
				continue
			}
			if value == id {
				delete(parsed, key)
				changed = true
			}
		}
		if !changed {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET approver_template_by_type=$1, updated_at=$2 WHERE id=$3`, EncodeApproverTemplateByType(parsed), now, item.id); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) SetApproverTemplateColumn(table, id, templateID string) error {
	if !approverBindingTable(table) {
		return errors.New("不支持的资源")
	}
	return d.setApproverTemplateSlot(table, id, "", templateID)
}

func (d *DB) SetApproverTemplateByType(table, id string, byType map[string]string) error {
	if !approverBindingTable(table) {
		return errors.New("不支持的资源")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("id required")
	}
	res, err := d.Exec(`UPDATE `+table+` SET approver_template_by_type=?, updated_at=? WHERE id=?`,
		EncodeApproverTemplateByType(byType), time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return err
	}
	if n, e := res.RowsAffected(); e == nil && n == 0 {
		return errors.New("记录不存在")
	}
	return nil
}

func approverBindingTable(table string) bool {
	switch table {
	case "tbl_databases", "tbl_instances", "tbl_tenants":
		return true
	default:
		return false
	}
}

func (d *DB) setApproverTemplateSlot(table, id, issueType, templateID string) error {
	id = strings.TrimSpace(id)
	templateID = strings.TrimSpace(templateID)
	issueType = strings.ToLower(strings.TrimSpace(issueType))
	if id == "" {
		return errors.New("id required")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if issueType == "" {
		res, err := d.Exec(`UPDATE `+table+` SET approver_template_id=?, updated_at=? WHERE id=?`, templateID, now, id)
		if err != nil {
			return err
		}
		if n, e := res.RowsAffected(); e == nil && n == 0 {
			return errors.New("记录不存在")
		}
		return nil
	}
	row := d.QueryRow(`SELECT COALESCE(approver_template_by_type,'') FROM `+table+` WHERE id=?`, id)
	var raw string
	if err := row.Scan(&raw); err != nil {
		return err
	}
	parsed := ParseApproverTemplateByType(raw)
	if templateID == "" {
		delete(parsed, issueType)
	} else {
		parsed[issueType] = templateID
	}
	res, err := d.Exec(`UPDATE `+table+` SET approver_template_by_type=?, updated_at=? WHERE id=?`, EncodeApproverTemplateByType(parsed), now, id)
	if err != nil {
		return err
	}
	if n, e := res.RowsAffected(); e == nil && n == 0 {
		return errors.New("记录不存在")
	}
	return nil
}
