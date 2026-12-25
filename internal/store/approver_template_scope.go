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

const (
	ApproverScopeTenant = "tenant"
	ApproverScopeGlobal = "global"
)

var (
	ErrApproverTemplateBound   = errors.New("全局模版仍有绑定，请全部改绑或解绑后再删除或修改适用工单")
	ErrApproverTemplateMissing = errors.New("审核人模版不存在")
)

func (t *ApproverTemplate) IsGlobal() bool {
	return t != nil && t.Scope == ApproverScopeGlobal && t.TenantID == ""
}

// 全平台直接引用数，仅向管理全局模版的平台管理员返回。
type ApproverTemplateUsage struct {
	Databases       int `json:"databases"`
	Instances       int `json:"instances"`
	Tenants         int `json:"tenants"`
	AffectedTenants int `json:"affected_tenants"`
}

type approverReferenceQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// 列表按表一次汇总，写操作在模版行锁内按 ID 复查，LIKE 只用于粗筛。
func walkApproverReferences(ctx context.Context, q approverReferenceQuery, onlyID string, visit func(table, owner, id string)) error {
	for _, source := range []struct{ table, owner string }{
		{"tbl_databases", "tenant_id"}, {"tbl_instances", "tenant_id"}, {"tbl_tenants", "id"},
	} {
		query := `SELECT COALESCE(` + source.owner + `,''), COALESCE(approver_template_id,''), COALESCE(approver_template_by_type,'') FROM ` + source.table
		var args []any
		if onlyID != "" {
			query += ` WHERE approver_template_id=$1 OR approver_template_by_type LIKE $2`
			args = []any{onlyID, "%" + onlyID + "%"}
		} else {
			query += ` WHERE approver_template_id<>'' OR approver_template_by_type NOT IN ('','{}')`
		}
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var owner, legacy, raw string
			if err := rows.Scan(&owner, &legacy, &raw); err != nil {
				rows.Close()
				return err
			}
			for id := range approverIDsReferenced(legacy, raw) {
				if onlyID == "" || onlyID == id {
					visit(source.table, strings.TrimSpace(owner), id)
				}
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) attachApproverTemplateUsage(ctx context.Context, list []ApproverTemplate, tenantID string, manageGlobal bool) error {
	if len(list) == 0 {
		return nil
	}
	byID := make(map[string]*ApproverTemplate, len(list))
	owners := map[string]map[string]bool{}
	for i := range list {
		t := &list[i]
		byID[t.ID] = t
		t.DatabaseCount, t.InstanceCount, t.TenantUsing, t.GlobalUsage = 0, 0, false, nil
		if manageGlobal && t.IsGlobal() {
			t.GlobalUsage = &ApproverTemplateUsage{}
			owners[t.ID] = map[string]bool{}
		}
	}
	return walkApproverReferences(ctx, d, "", func(table, owner, id string) {
		t := byID[id]
		if t == nil {
			return
		}
		if u := t.GlobalUsage; u != nil {
			u.add(table)
			if owner != "" {
				owners[id][owner] = true
				u.AffectedTenants = len(owners[id])
			}
		}
		tid := t.TenantID
		if t.IsGlobal() {
			if owner == "" || owner != tenantID {
				return
			}
			tid = tenantID
		}
		switch table {
		case "tbl_databases":
			t.DatabaseCount++
		case "tbl_instances":
			t.InstanceCount++
		case "tbl_tenants":
			if owner == tid {
				t.TenantUsing = true
			}
		}
	})
}

func (u *ApproverTemplateUsage) add(table string) {
	switch table {
	case "tbl_databases":
		u.Databases++
	case "tbl_instances":
		u.Instances++
	case "tbl_tenants":
		u.Tenants++
	}
}

func (d *DB) withApproverTx(ctx context.Context, fn func(*sql.Tx) error) error {
	d.mu.RLock()
	db := d.db
	d.mu.RUnlock()
	if db == nil {
		return errors.New("存储不可用")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func lockApproverTemplate(ctx context.Context, tx *sql.Tx, id string) (*ApproverTemplate, error) {
	t, err := scanApproverTemplate(tx.QueryRowContext(ctx, approverTemplateSelect+` WHERE t.id=$1 FOR UPDATE`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrApproverTemplateMissing
	}
	return t, err
}

// ChangeGlobalApproverTemplate 在同一事务中检查在用状态、保存和审计。id 为空时新建，next 为空时删除。
// 调用方已校验模版管理权限和平台管理员身份。
func (d *DB) ChangeGlobalApproverTemplate(ctx context.Context, actorID, username, id string, next *ApproverTemplate) (*ApproverTemplate, error) {
	if actorID == "" || (id == "" && next == nil) {
		return nil, errors.New("全局模版操作参数无效")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var stages []byte
	if next != nil {
		next.Scope, next.TenantID, next.UpdatedAt = ApproverScopeGlobal, "", now
		var err error
		stages, err = d.prepareApproverTemplate(next)
		if err != nil {
			return nil, err
		}
	}
	err := d.withApproverTx(ctx, func(tx *sql.Tx) error {
		if next != nil && next.IssueType == IssueTypeClientAccessApply {
			if err := lockClientTemplate(ctx, tx); err != nil {
				return err
			}
			var duplicate bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tbl_approver_templates WHERE scope='global' AND tenant_id='' AND issue_type=$1 AND id<>$2)`, IssueTypeClientAccessApply, id).Scan(&duplicate); err != nil {
				return err
			}
			if duplicate {
				return errors.New("客户端访问申请已有全局审核人模版，请编辑现有模版")
			}
		}
		action := "create"
		usage := ApproverTemplateUsage{}
		var err error
		if id == "" {
			id = uuid.NewString()
			next.ID, next.CreatedAt, next.CreatedBy, next.AdminCreated = id, now, username, true
			_, err = tx.ExecContext(ctx, `INSERT INTO tbl_approver_templates(id,scope,tenant_id,name,stages,description,issue_type,created_by,admin_created,created_at,updated_at)
				VALUES($1,'global','',$2,$3,$4,$5,$6,true,$7,$7)`, id, next.Name, string(stages), next.Description, next.IssueType, username, now)
		} else {
			cur, e := lockApproverTemplate(ctx, tx, id)
			if e != nil {
				return e
			}
			if !cur.IsGlobal() {
				return ErrApproverTemplateMissing
			}
			owners := map[string]bool{}
			e = walkApproverReferences(ctx, tx, id, func(table, owner, _ string) {
				usage.add(table)
				if owner != "" {
					owners[owner] = true
				}
			})
			if e != nil {
				return e
			}
			usage.AffectedTenants = len(owners)
			if (next == nil || next.IssueType != cur.IssueType) && usage.Databases+usage.Instances+usage.Tenants > 0 {
				return ErrApproverTemplateBound
			}
			if next == nil {
				action = "delete"
				_, err = tx.ExecContext(ctx, `DELETE FROM tbl_approver_templates WHERE id=$1 AND scope='global' AND tenant_id=''`, id)
			} else {
				action = "update"
				next.ID, next.CreatedAt, next.CreatedBy, next.AdminCreated = id, cur.CreatedAt, cur.CreatedBy, cur.AdminCreated
				_, err = tx.ExecContext(ctx, `UPDATE tbl_approver_templates SET name=$1,stages=$2,description=$3,issue_type=$4,updated_at=$5 WHERE id=$6 AND scope='global' AND tenant_id=''`,
					next.Name, string(stages), next.Description, next.IssueType, now, id)
			}
		}
		if err != nil {
			if strings.Contains(err.Error(), "idx_approver_templates_tenant_name") {
				return errors.New("全局或历史未归属模版中已有同名模版，请更换名称")
			}
			return err
		}
		detail := fmt.Sprintf("scope=global id=%s affected_tenants=%d databases=%d instances=%d tenants=%d", id, usage.AffectedTenants, usage.Databases, usage.Instances, usage.Tenants)
		_, err = tx.ExecContext(ctx, `INSERT INTO tbl_tenant_audit_logs(id,tenant_id,actor_user_id,action,detail,created_at) VALUES($1,'',$2,$3,$4,$5)`,
			uuid.NewString(), actorID, "approver_template."+action, detail, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return next, nil
}
