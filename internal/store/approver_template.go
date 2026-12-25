package store

import (
	"context"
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

// ApproverTemplate 的 scope 决定可选范围，实际生效位置由资源绑定决定。
type ApproverTemplate struct {
	// 仅用于客户端申请的预览与提交校验，区分自动回退和历史显式绑定。
	ClientBindingID string                 `json:"-"`
	Scope           string                 `json:"scope"`
	GlobalUsage     *ApproverTemplateUsage `json:"global_usage,omitempty"`
	ID              string                 `json:"id"`
	TenantID        string                 `json:"tenant_id"`
	Name            string                 `json:"name"`
	IssueType       string                 `json:"issue_type,omitempty"`
	Description     string                 `json:"description,omitempty"`
	Stages          []ApproverStage        `json:"stages"`
	DatabaseCount   int                    `json:"database_count"`
	InstanceCount   int                    `json:"instance_count"`
	TenantUsing     bool                   `json:"tenant_using"`
	CreatedBy       string                 `json:"created_by,omitempty"`
	AdminCreated    bool                   `json:"admin_created"`
	CreatedAt       string                 `json:"created_at"`
	UpdatedAt       string                 `json:"updated_at"`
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
		scope TEXT NOT NULL DEFAULT 'tenant',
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
	if err := d.ensureColumnIfMissing("tbl_approver_templates", "scope", "TEXT NOT NULL DEFAULT 'tenant'"); err != nil {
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

const approverTemplateSelectTail = `COALESCE(t.issue_type,''), COALESCE(t.created_by,''), COALESCE(t.admin_created, false), t.scope`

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
	return d.ListApproverTemplatesContext(context.Background(), tenantID, ApproverTemplateListOptions{})
}

// ListApproverTemplatesForAdopt 目标租户自己的模版，加上管理员创建的、以及还没有创建人的其它模版。
func (d *DB) ListApproverTemplatesForAdopt(tenantID string) ([]ApproverTemplate, error) {
	return d.ListApproverTemplatesContext(context.Background(), tenantID, ApproverTemplateListOptions{Adoptable: true})
}

type ApproverTemplateListOptions struct {
	Adoptable, IncludeGlobal, ManageGlobal, OptionsOnly bool
}

const approverTemplateSelect = `SELECT t.id, t.tenant_id, t.name, t.stages, t.description, t.created_at, t.updated_at, ` + approverTemplateSelectTail + ` FROM tbl_approver_templates t`

func (d *DB) ListApproverTemplatesContext(ctx context.Context, tenantID string, opts ApproverTemplateListOptions) ([]ApproverTemplate, error) {
	tenantID = strings.TrimSpace(tenantID)
	where := `t.tenant_id=?`
	if opts.Adoptable {
		where += ` OR COALESCE(t.admin_created, false)=true OR TRIM(COALESCE(t.created_by,''))=''`
	}
	where = `(t.scope='tenant' AND (` + where + `))`
	if opts.IncludeGlobal {
		where += ` OR (t.scope='global' AND t.tenant_id='')`
	}
	rows, err := d.QueryContext(ctx, approverTemplateSelect+` WHERE `+where+` ORDER BY t.name, t.scope DESC, t.id`, tenantID)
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
		// 客户端访问申请禁止将管理员在其他租户创建的模版改归属。
		if it.IssueType == IssueTypeClientAccessApply && !it.IsGlobal() && it.TenantID != tenantID {
			continue
		}
		out = append(out, *it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if opts.OptionsOnly {
		return out, nil
	}
	if err := d.attachApproverTemplateUsage(ctx, out, tenantID, opts.ManageGlobal); err != nil {
		return nil, err
	}
	return out, nil
}

func (d *DB) GetApproverTemplate(id string) (*ApproverTemplate, error) {
	return d.getApproverTemplate(id, true)
}

func (d *DB) getApproverTemplate(id string, withUsage bool) (*ApproverTemplate, error) {
	return d.GetApproverTemplateContext(context.Background(), id, withUsage)
}

func (d *DB) GetApproverTemplateContext(ctx context.Context, id string, withUsage bool) (*ApproverTemplate, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	row := d.QueryRowContext(ctx, approverTemplateSelect+` WHERE t.id=?`, id)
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
	if err := d.attachApproverTemplateUsage(ctx, list, it.TenantID, false); err != nil {
		return nil, err
	}
	return &list[0], nil
}

func scanApproverTemplate(scanner interface{ Scan(dest ...any) error }) (*ApproverTemplate, error) {
	var it ApproverTemplate
	var stages string
	if err := scanner.Scan(
		&it.ID, &it.TenantID, &it.Name, &stages, &it.Description, &it.CreatedAt, &it.UpdatedAt, &it.IssueType, &it.CreatedBy, &it.AdminCreated, &it.Scope,
	); err != nil {
		return nil, err
	}
	it.Stages = parseApproverStages(stages)
	return &it, nil
}

func (d *DB) prepareApproverTemplate(next *ApproverTemplate) ([]byte, error) {
	next.Name = strings.TrimSpace(next.Name)
	next.Description = strings.TrimSpace(next.Description)
	if next.Name == "" {
		return nil, errors.New("模版名称不能为空")
	}
	issueType, err := NormalizeApproverIssueType(next.IssueType)
	if err != nil {
		return nil, err
	}
	next.IssueType = issueType
	if next.IsGlobal() && issueType == "" {
		return nil, errors.New("请选择适用工单")
	}
	if label := tenantApplicationLabel(issueType); label != "" && len(next.Stages) == 0 {
		return nil, errors.New(label + "至少要有一级审核")
	}
	next.Stages, err = d.ValidateApproverStages(next.Stages)
	if err != nil {
		return nil, err
	}
	return json.Marshal(next.Stages)
}

func (d *DB) CreateApproverTemplate(tenantID, name, description, issueType string, stages []ApproverStage, createdBy string, adminCreated bool) (*ApproverTemplate, error) {
	return d.CreateTenantApproverTemplate(context.Background(), tenantID, &ApproverTemplate{Name: name, Description: description, IssueType: issueType, Stages: stages}, createdBy, adminCreated)
}

func (d *DB) CreateTenantApproverTemplate(ctx context.Context, tenantID string, it *ApproverTemplate, createdBy string, adminCreated bool) (*ApproverTemplate, error) {
	return d.CreateTenantApproverTemplateAs(ctx, tenantID, it, ApproverBindingActor{Username: createdBy, Admin: adminCreated})
}

func (d *DB) CreateTenantApproverTemplateAs(ctx context.Context, tenantID string, it *ApproverTemplate, actor ApproverBindingActor) (*ApproverTemplate, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, errors.New("租户必填")
	}
	it.Scope, it.TenantID = ApproverScopeTenant, tenantID
	raw, err := d.prepareApproverTemplate(it)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	it.ID, it.CreatedBy, it.AdminCreated = uuid.NewString(), strings.TrimSpace(actor.Username), actor.Admin
	it.CreatedAt, it.UpdatedAt = now, now
	insert := func(q clientTemplateQuery) error {
		return q.QueryRowContext(ctx, `INSERT INTO tbl_approver_templates(id, tenant_id, name, stages, description, issue_type, created_by, admin_created, created_at, updated_at,scope)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'tenant') RETURNING id`, it.ID, it.TenantID, it.Name, string(raw), it.Description, it.IssueType, it.CreatedBy, it.AdminCreated, it.CreatedAt, it.UpdatedAt).Scan(&it.ID)
	}
	if it.IssueType == IssueTypeClientAccessApply {
		err = d.withApproverTx(ctx, func(tx *sql.Tx) error {
			if err := requireClientTemplateAccess(ctx, tx, tenantID, actor); err != nil {
				return err
			}
			if err := insert(tx); err != nil {
				return err
			}
			return auditClientTemplate(ctx, tx, tenantID, actor.UserID, "create", nil, it)
		})
	} else {
		err = insert(d)
	}
	if err != nil {
		if strings.Contains(err.Error(), "idx_approver_templates_tenant_name") || strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			return nil, errors.New("同一租户内模版名称不能重复")
		}
		return nil, err
	}
	return it, nil
}

func (d *DB) UpdateApproverTemplate(id, tenantID, name, description, issueType string, stages []ApproverStage) (*ApproverTemplate, error) {
	return d.ChangeTenantApproverTemplate(context.Background(), tenantID, id, &ApproverTemplate{Name: name, Description: description, IssueType: issueType, Stages: stages})
}

// DeleteApproverTemplate 解除库、实例、租户上的绑定，不改审核人名单，也不改已提交工单。
func (d *DB) DeleteApproverTemplate(id, tenantID string) error {
	_, err := d.ChangeTenantApproverTemplate(context.Background(), tenantID, id, nil)
	return err
}

// ChangeTenantApproverTemplate 将原有的改类型、删除和解绑放在同一事务，避免回写旧的按类型绑定覆盖全局引用。
func (d *DB) ChangeTenantApproverTemplate(ctx context.Context, tenantID, id string, next *ApproverTemplate) (*ApproverTemplate, error) {
	return d.ChangeTenantApproverTemplateAs(ctx, tenantID, id, next, ApproverBindingActor{})
}

func (d *DB) ChangeTenantApproverTemplateAs(ctx context.Context, tenantID, id string, next *ApproverTemplate, actor ApproverBindingActor) (*ApproverTemplate, error) {
	tenantID = strings.TrimSpace(tenantID)
	id = strings.TrimSpace(id)
	if tenantID == "" || id == "" {
		return nil, ErrApproverTemplateMissing
	}
	var stages []byte
	if next != nil {
		next.Scope, next.TenantID = ApproverScopeTenant, tenantID
		var err error
		stages, err = d.prepareApproverTemplate(next)
		if err != nil {
			return nil, err
		}
	}
	err := d.withApproverTx(ctx, func(tx *sql.Tx) error {
		cur, err := lockApproverTemplate(ctx, tx, id)
		if err != nil {
			return err
		}
		if cur.Scope != ApproverScopeTenant || cur.TenantID != tenantID {
			return ErrApproverTemplateMissing
		}
		if next != nil {
			next.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		}
		if cur.IssueType == IssueTypeClientAccessApply || next != nil && next.IssueType == IssueTypeClientAccessApply {
			if err := requireClientTemplateAccess(ctx, tx, tenantID, actor); err != nil {
				return err
			}
			action := "delete"
			if next != nil {
				action = "update"
				next.ID, next.CreatedAt, next.CreatedBy, next.AdminCreated = cur.ID, cur.CreatedAt, cur.CreatedBy, cur.AdminCreated
			}
			if err := auditClientTemplate(ctx, tx, tenantID, actor.UserID, action, cur, next); err != nil {
				return err
			}
		}
		if next == nil || next.IssueType != strings.ToLower(strings.TrimSpace(cur.IssueType)) {
			if cur.IssueType == IssueTypeClientAccessApply {
				err = clearClientTemplateBinding(ctx, tx, tenantID, actor.UserID, id)
			} else {
				err = clearApproverTemplateReferences(ctx, tx, id)
			}
			if err != nil {
				return err
			}
		}
		if next == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM tbl_approver_templates WHERE id=$1 AND tenant_id=$2 AND scope='tenant'`, id, tenantID)
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE tbl_approver_templates SET name=$1, stages=$2, description=$3, issue_type=$4, updated_at=$5 WHERE id=$6 AND tenant_id=$7 AND scope='tenant'`,
			next.Name, string(stages), next.Description, next.IssueType, next.UpdatedAt, id, tenantID)
		if err != nil && (strings.Contains(err.Error(), "idx_approver_templates_tenant_name") || strings.Contains(strings.ToLower(err.Error()), "duplicate")) {
			return errors.New("同一租户内模版名称不能重复")
		}
		return err
	})
	if err != nil || next == nil {
		return nil, err
	}
	return d.GetApproverTemplateContext(ctx, id, true)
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
