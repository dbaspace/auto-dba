package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ApproverStage 模版里第一级之后的自定义级别。第一级库审批不写在这里。
type ApproverStage struct {
	Title     string   `json:"title"`
	Approvers []string `json:"approvers"`
}

// ApproverTemplate 本租户的审核人模版。
type ApproverTemplate struct {
	ID            string          `json:"id"`
	TenantID      string          `json:"tenant_id"`
	Name          string          `json:"name"`
	IssueType     string          `json:"issue_type,omitempty"`
	Description   string          `json:"description,omitempty"`
	Stages        []ApproverStage `json:"stages"`
	DatabaseCount int             `json:"database_count"`
	InstanceCount int             `json:"instance_count"`
	TenantUsing   bool            `json:"tenant_using"`
	CreatedBy     string          `json:"created_by,omitempty"`
	AdminCreated  bool            `json:"admin_created"`
	CreatedAt     string          `json:"created_at"`
	UpdatedAt     string          `json:"updated_at"`
}

// ApprovalFlowStage 提交时写入工单的一级快照。
type ApprovalFlowStage struct {
	Title      string   `json:"title"`
	Approvers  []string `json:"approvers"`
	Assignee   string   `json:"assignee"`
	ApprovedBy string   `json:"approved_by,omitempty"`
}

// ApprovalFlow 工单上的多级审批快照。空字符串表示没有这份流程。
type ApprovalFlow struct {
	TemplateID    string              `json:"template_id"`
	TemplateName  string              `json:"template_name"`
	Current       int                 `json:"current"`
	Stages        []ApprovalFlowStage `json:"stages"`
	RejectedTitle string              `json:"rejected_title,omitempty"`
	RejectedBy    string              `json:"rejected_by,omitempty"`
}

// IssueTypeUsesApproverTemplate 只有这几类工单读取审核人模版。
func IssueTypeUsesApproverTemplate(issueType string) bool {
	switch strings.ToLower(strings.TrimSpace(issueType)) {
	case IssueTypeDDL, IssueTypeDML, IssueTypeDQL, IssueTypeFlashback:
		return true
	default:
		return false
	}
}

func (d *DB) ensureApproverTemplateSchema() error {
	if d == nil || d.db == nil {
		return nil
	}
	if _, err := d.db.Exec(`CREATE TABLE IF NOT EXISTS tbl_approver_templates (
		id TEXT PRIMARY KEY,
		tenant_id TEXT NOT NULL DEFAULT '',
		name TEXT NOT NULL DEFAULT '',
		stages TEXT NOT NULL DEFAULT '[]',
		description TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		return err
	}
	if _, err := d.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_approver_templates_tenant_name ON tbl_approver_templates(tenant_id, name)`); err != nil {
		return err
	}
	if err := d.ensureColumnIfMissing("tbl_approver_templates", "issue_type", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := d.ensureColumnIfMissing("tbl_approver_templates", "created_by", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := d.ensureColumnIfMissing("tbl_approver_templates", "admin_created", "BOOLEAN NOT NULL DEFAULT FALSE"); err != nil {
		return err
	}
	if err := d.ensureColumnIfMissing("tbl_databases", "approver_template_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := d.ensureColumnIfMissing("tbl_databases", "approver_template_by_type", "TEXT NOT NULL DEFAULT '{}'"); err != nil {
		return err
	}
	if err := d.ensureColumnIfMissing("tbl_instances", "approver_template_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := d.ensureColumnIfMissing("tbl_instances", "approver_template_by_type", "TEXT NOT NULL DEFAULT '{}'"); err != nil {
		return err
	}
	if err := d.ensureColumnIfMissing("tbl_tenants", "approver_template_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := d.ensureColumnIfMissing("tbl_tenants", "approver_template_by_type", "TEXT NOT NULL DEFAULT '{}'"); err != nil {
		return err
	}
	return d.ensureColumnIfMissing("tbl_issues", "approval_flow", "TEXT NOT NULL DEFAULT ''")
}

const approverTemplateSelectTail = `COALESCE(t.issue_type,''), COALESCE(t.created_by,''), COALESCE(t.admin_created, false)`

// approverIDsReferenced 一行绑定引用到的模版 id。未分类列和类型 JSON 指向同一个 id 时只算一次。
func approverIDsReferenced(legacy, byTypeRaw string) map[string]struct{} {
	hit := map[string]struct{}{}
	if id := strings.TrimSpace(legacy); id != "" {
		hit[id] = struct{}{}
	}
	for _, id := range ParseApproverTemplateByType(byTypeRaw) {
		if id = strings.TrimSpace(id); id != "" {
			hit[id] = struct{}{}
		}
	}
	return hit
}

func parseApproverStages(raw string) []ApproverStage {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []ApproverStage{}
	}
	var stages []ApproverStage
	if err := json.Unmarshal([]byte(raw), &stages); err != nil || stages == nil {
		return []ApproverStage{}
	}
	return stages
}

func (d *DB) ValidateApproverStages(stages []ApproverStage) ([]ApproverStage, error) {
	if stages == nil {
		stages = []ApproverStage{}
	}
	seenTitle := map[string]struct{}{}
	out := make([]ApproverStage, 0, len(stages))
	for _, st := range stages {
		title := strings.TrimSpace(st.Title)
		if title == "" {
			return nil, errors.New("自定义级别名称不能为空")
		}
		if title == "库审批" {
			return nil, errors.New("库审批是固定的第一级，不能写进自定义级别")
		}
		key := strings.ToLower(title)
		if _, ok := seenTitle[key]; ok {
			return nil, errors.New("级别名称重复：" + title)
		}
		seenTitle[key] = struct{}{}
		names := ExpandApproverNames(st.Approvers)
		if len(names) == 0 {
			return nil, errors.New("级别「" + title + "」至少要有一名审核人")
		}
		if err := d.requireActiveUsernames(names); err != nil {
			return nil, err
		}
		out = append(out, ApproverStage{Title: title, Approvers: names})
	}
	return out, nil
}

func (d *DB) ListApproverTemplates(tenantID string) ([]ApproverTemplate, error) {
	return d.listApproverTemplates(tenantID, false)
}

// ListApproverTemplatesForAdopt 目标租户自己的模版，加上管理员创建的、以及还没有创建人的其它模版。
func (d *DB) ListApproverTemplatesForAdopt(tenantID string) ([]ApproverTemplate, error) {
	return d.listApproverTemplates(tenantID, true)
}

func (d *DB) listApproverTemplates(tenantID string, adoptable bool) ([]ApproverTemplate, error) {
	tenantID = strings.TrimSpace(tenantID)
	where := `t.tenant_id=?`
	if adoptable {
		where = `t.tenant_id=? OR COALESCE(t.admin_created, false)=true OR TRIM(COALESCE(t.created_by,''))=''`
	}
	rows, err := d.Query(`
SELECT t.id, t.tenant_id, t.name, t.stages, t.description, t.created_at, t.updated_at, `+approverTemplateSelectTail+`
FROM tbl_approver_templates t
WHERE `+where+`
ORDER BY t.name`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ApproverTemplate{}
	for rows.Next() {
		it, err := scanApproverTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := d.attachApproverTemplateUsage(out); err != nil {
		return nil, err
	}
	return out, nil
}

func (d *DB) GetApproverTemplate(id string) (*ApproverTemplate, error) {
	return d.getApproverTemplate(id, true)
}

func (d *DB) getApproverTemplate(id string, withUsage bool) (*ApproverTemplate, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	row := d.QueryRow(`
SELECT t.id, t.tenant_id, t.name, t.stages, t.description, t.created_at, t.updated_at, `+approverTemplateSelectTail+`
FROM tbl_approver_templates t WHERE t.id=?`, id)
	it, err := scanApproverTemplate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil || it == nil {
		return it, err
	}
	if !withUsage {
		return it, nil
	}
	list := []ApproverTemplate{*it}
	if err := d.attachApproverTemplateUsage(list); err != nil {
		return nil, err
	}
	return &list[0], nil
}

func scanApproverTemplate(scanner interface{ Scan(dest ...any) error }) (*ApproverTemplate, error) {
	var it ApproverTemplate
	var stages string
	if err := scanner.Scan(
		&it.ID, &it.TenantID, &it.Name, &stages, &it.Description, &it.CreatedAt, &it.UpdatedAt, &it.IssueType, &it.CreatedBy, &it.AdminCreated,
	); err != nil {
		return nil, err
	}
	it.Stages = parseApproverStages(stages)
	return &it, nil
}

func (d *DB) attachApproverTemplateUsage(list []ApproverTemplate) error {
	if d == nil || len(list) == 0 {
		return nil
	}
	dbCounts, err := d.approverTemplateRefCounts("tbl_databases")
	if err != nil {
		return err
	}
	instCounts, err := d.approverTemplateRefCounts("tbl_instances")
	if err != nil {
		return err
	}
	tenantRefs, err := d.tenantApproverTemplateRefs()
	if err != nil {
		return err
	}
	for i := range list {
		id := strings.TrimSpace(list[i].ID)
		list[i].DatabaseCount = dbCounts[id]
		list[i].InstanceCount = instCounts[id]
		if set := tenantRefs[strings.TrimSpace(list[i].TenantID)]; set != nil {
			_, list[i].TenantUsing = set[id]
		}
	}
	return nil
}

func (d *DB) approverTemplateRefCounts(table string) (map[string]int, error) {
	switch table {
	case "tbl_databases", "tbl_instances":
	default:
		return nil, errors.New("不支持的模版引用表")
	}
	rows, err := d.Query(`SELECT COALESCE(approver_template_id,''), COALESCE(approver_template_by_type,'') FROM ` + table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var legacy, byType string
		if err := rows.Scan(&legacy, &byType); err != nil {
			return nil, err
		}
		for id := range approverIDsReferenced(legacy, byType) {
			counts[id]++
		}
	}
	return counts, rows.Err()
}

func (d *DB) tenantApproverTemplateRefs() (map[string]map[string]struct{}, error) {
	rows, err := d.Query(`SELECT id, COALESCE(approver_template_id,''), COALESCE(approver_template_by_type,'') FROM tbl_tenants`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]struct{}{}
	for rows.Next() {
		var id, legacy, byType string
		if err := rows.Scan(&id, &legacy, &byType); err != nil {
			return nil, err
		}
		out[strings.TrimSpace(id)] = approverIDsReferenced(legacy, byType)
	}
	return out, rows.Err()
}

func (d *DB) CreateApproverTemplate(tenantID, name, description, issueType string, stages []ApproverStage, createdBy string, adminCreated bool) (*ApproverTemplate, error) {
	tenantID = strings.TrimSpace(tenantID)
	name = strings.TrimSpace(name)
	if tenantID == "" {
		return nil, errors.New("租户必填")
	}
	if name == "" {
		return nil, errors.New("模版名称不能为空")
	}
	issueType, err := NormalizeApproverIssueType(issueType)
	if err != nil {
		return nil, err
	}
	clean, err := d.ValidateApproverStages(stages)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	it := &ApproverTemplate{
		ID: uuid.NewString(), TenantID: tenantID, Name: name, IssueType: issueType,
		Description: strings.TrimSpace(description), Stages: clean,
		CreatedBy: strings.TrimSpace(createdBy), AdminCreated: adminCreated,
		CreatedAt: now, UpdatedAt: now,
	}
	_, err = d.Exec(`INSERT INTO tbl_approver_templates(id, tenant_id, name, stages, description, issue_type, created_by, admin_created, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, it.ID, it.TenantID, it.Name, string(raw), it.Description, it.IssueType, it.CreatedBy, it.AdminCreated, it.CreatedAt, it.UpdatedAt)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "idx_approver_templates_tenant_name") || strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			return nil, errors.New("同一租户内模版名称不能重复")
		}
		return nil, err
	}
	return d.GetApproverTemplate(it.ID)
}

func (d *DB) UpdateApproverTemplate(id, tenantID, name, description, issueType string, stages []ApproverStage) (*ApproverTemplate, error) {
	cur, err := d.GetApproverTemplate(id)
	if err != nil {
		return nil, err
	}
	if cur == nil || strings.TrimSpace(cur.TenantID) != strings.TrimSpace(tenantID) {
		return nil, errors.New("模版不存在")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("模版名称不能为空")
	}
	issueType, err = NormalizeApproverIssueType(issueType)
	if err != nil {
		return nil, err
	}
	clean, err := d.ValidateApproverStages(stages)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = d.Exec(`UPDATE tbl_approver_templates SET name=?, stages=?, description=?, issue_type=?, updated_at=? WHERE id=? AND tenant_id=?`,
		name, string(raw), strings.TrimSpace(description), issueType, now, cur.ID, cur.TenantID)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "idx_approver_templates_tenant_name") || strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			return nil, errors.New("同一租户内模版名称不能重复")
		}
		return nil, err
	}
	if issueType != strings.ToLower(strings.TrimSpace(cur.IssueType)) {
		if err := d.clearApproverTemplateReferences(cur.ID); err != nil {
			return nil, err
		}
	}
	return d.GetApproverTemplate(cur.ID)
}

// DeleteApproverTemplate 解除库、实例、租户上的绑定，不改审核人名单，也不改已提交工单。
func (d *DB) DeleteApproverTemplate(id, tenantID string) error {
	cur, err := d.GetApproverTemplate(id)
	if err != nil {
		return err
	}
	if cur == nil || strings.TrimSpace(cur.TenantID) != strings.TrimSpace(tenantID) {
		return errors.New("模版不存在")
	}
	if err := d.clearApproverTemplateReferences(cur.ID); err != nil {
		return err
	}
	_, err = d.Exec(`DELETE FROM tbl_approver_templates WHERE id=? AND tenant_id=?`, cur.ID, cur.TenantID)
	return err
}

// ApproverTemplateNameTaken 目标租户里是否已有同名的另一份模版。
func (d *DB) ApproverTemplateNameTaken(tenantID, name, exceptID string) (bool, error) {
	if d == nil {
		return false, nil
	}
	var n int
	err := d.QueryRow(`SELECT COUNT(1) FROM tbl_approver_templates WHERE tenant_id=? AND name=? AND id<>?`,
		strings.TrimSpace(tenantID), strings.TrimSpace(name), strings.TrimSpace(exceptID)).Scan(&n)
	return n > 0, err
}

// ApproverTemplateBoundOutside 模版是否已经绑在其它租户的租户、库或实例上。
func (d *DB) ApproverTemplateBoundOutside(id, tenantID string) (bool, error) {
	id = strings.TrimSpace(id)
	tenantID = strings.TrimSpace(tenantID)
	if d == nil || id == "" {
		return false, nil
	}
	for _, item := range []struct{ table, tenantCol string }{
		{"tbl_databases", "tenant_id"},
		{"tbl_instances", "tenant_id"},
		{"tbl_tenants", "id"},
	} {
		hit, err := d.approverTemplateBoundOutside(item.table, item.tenantCol, id, tenantID)
		if err != nil || hit {
			return hit, err
		}
	}
	return false, nil
}

func (d *DB) approverTemplateBoundOutside(table, tenantCol, id, tenantID string) (bool, error) {
	rows, err := d.Query(`SELECT COALESCE(`+tenantCol+`,''), COALESCE(approver_template_id,''), COALESCE(approver_template_by_type,'') FROM `+table+` WHERE approver_template_id=? OR approver_template_by_type LIKE ?`, id, "%"+id+"%")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var owner, legacy, raw string
		if err := rows.Scan(&owner, &legacy, &raw); err != nil {
			return false, err
		}
		if strings.TrimSpace(owner) == tenantID {
			continue
		}
		if strings.TrimSpace(legacy) == id {
			return true, nil
		}
		for _, bound := range ParseApproverTemplateByType(raw) {
			if strings.TrimSpace(bound) == id {
				return true, nil
			}
		}
	}
	return false, rows.Err()
}

// AdoptApproverTemplate 把模版归属改到目标租户。fillCreator 时补上创建人，并把管理员创建标记记为真。
func (d *DB) AdoptApproverTemplate(id, tenantID, createdBy string, fillCreator bool) error {
	if d == nil {
		return errors.New("存储不可用")
	}
	id = strings.TrimSpace(id)
	tenantID = strings.TrimSpace(tenantID)
	now := time.Now().UTC().Format(time.RFC3339)
	var err error
	if fillCreator {
		_, err = d.Exec(`UPDATE tbl_approver_templates SET tenant_id=?, created_by=?, admin_created=?, updated_at=? WHERE id=?`,
			tenantID, strings.TrimSpace(createdBy), true, now, id)
	} else {
		_, err = d.Exec(`UPDATE tbl_approver_templates SET tenant_id=?, updated_at=? WHERE id=?`, tenantID, now, id)
	}
	if err != nil && (strings.Contains(strings.ToLower(err.Error()), "idx_approver_templates_tenant_name") || strings.Contains(strings.ToLower(err.Error()), "duplicate")) {
		return errors.New("目标租户已有同名模版")
	}
	return err
}

func (d *DB) SetDatabaseApproverTemplate(id, templateID string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("database id required")
	}
	res, err := d.Exec(`UPDATE tbl_databases SET approver_template_id=?, updated_at=? WHERE id=?`,
		strings.TrimSpace(templateID), time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return err
	}
	if n, e := res.RowsAffected(); e == nil && n == 0 {
		return errors.New("库不存在")
	}
	return nil
}

func (d *DB) BatchSetDatabaseApproverTemplate(ids []string, templateID, issueType string) error {
	issueType = strings.ToLower(strings.TrimSpace(issueType))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if err := d.setApproverTemplateSlot("tbl_databases", id, issueType, templateID); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) SetInstanceApproverTemplate(id, templateID string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("instance id required")
	}
	res, err := d.Exec(`UPDATE tbl_instances SET approver_template_id=?, updated_at=? WHERE id=?`,
		strings.TrimSpace(templateID), time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return err
	}
	if n, e := res.RowsAffected(); e == nil && n == 0 {
		return errors.New("实例不存在")
	}
	return nil
}

func (d *DB) SetTenantApproverTemplate(id, templateID string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("tenant id required")
	}
	res, err := d.Exec(`UPDATE tbl_tenants SET approver_template_id=?, updated_at=? WHERE id=?`,
		strings.TrimSpace(templateID), time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return err
	}
	if n, e := res.RowsAffected(); e == nil && n == 0 {
		return errors.New("租户不存在")
	}
	return nil
}

// ActiveUsernames 去掉不存在或已禁止登录的账号，不看租户成员。
func (d *DB) ActiveUsernames(names []string) ([]string, error) {
	return d.filterActiveUsernames(names)
}

// ActivePlatformUsers 未禁止登录的平台用户，不按租户过滤。
func (d *DB) ActivePlatformUsers() ([]User, error) {
	list, err := d.ListUsers()
	if err != nil {
		return nil, err
	}
	out := make([]User, 0, len(list))
	for _, u := range list {
		if u.IsLoginBlocked() || strings.TrimSpace(u.Username) == "" {
			continue
		}
		u.PasswordHash = ""
		out = append(out, u)
	}
	return out, nil
}

func EncodeApprovalFlow(flow *ApprovalFlow) (string, error) {
	if flow == nil {
		return "", nil
	}
	b, err := json.Marshal(flow)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func ParseApprovalFlow(raw string) *ApprovalFlow {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return nil
	}
	var flow ApprovalFlow
	if err := json.Unmarshal([]byte(raw), &flow); err != nil || len(flow.Stages) == 0 {
		return nil
	}
	return &flow
}

func (d *DB) UpdateIssueApprovalFlow(id, assignedTo, historyJSON, flow string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	if strings.TrimSpace(historyJSON) == "" {
		historyJSON = "[]"
	}
	_, err := d.Exec(
		`UPDATE tbl_issues SET assigned_to=?, assignee_transfer_history=?, approval_flow=?, updated_at=? WHERE id=?`,
		assignedTo, historyJSON, flow, now, id,
	)
	return err
}
