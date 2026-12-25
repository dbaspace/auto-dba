package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ApproverBinding 保留旧的未分类列。批量设置仅替换一类，单个资源可同时提交两列。
type ApproverBinding struct {
	TemplateID            string            `json:"template_id"`
	ByType                map[string]string `json:"by_type"`
	WriteByType           bool              `json:"write_by_type"`
	ExpectedClientBinding *string           `json:"expected_client_binding,omitempty"`
	Batch                 bool              `json:"-"`
}

type ApproverBindingActor struct {
	UserID        string
	TemplateEntry bool
	Username      string
	Admin         bool
}

func (b ApproverBinding) slots() (map[string]string, error) {
	slots := map[string]string{"": strings.TrimSpace(b.TemplateID)}
	if b.WriteByType {
		if b.Batch {
			if len(b.ByType) != 1 {
				return nil, errors.New("请选择一类工单")
			}
			delete(slots, "")
		}
		for key, v := range b.ByType {
			kind, err := NormalizeApproverIssueType(key)
			if err != nil || kind == "" || kind != key {
				return nil, errors.New("适用工单类型无效")
			}
			slots[key] = strings.TrimSpace(v)
		}
	}
	return slots, nil
}

func checkApproverSlot(t *ApproverTemplate, table, slot string) error {
	if label := tenantApplicationLabel(t.IssueType); label != "" && (table != "tbl_tenants" || slot != t.IssueType) {
		return errors.New(label + "模版只能按类型绑定在租户上")
	}
	// 旧客户端可把已分类的租户模版写入旧列，解析时仍按类型匹配。
	if slot != t.IssueType && (slot != "" || t.IsGlobal()) {
		return errors.New("模版适用工单与绑定类型不一致，请刷新后重试")
	}
	return nil
}

// 调用方已锁定模版。全局模版始终只引用，保留旧模版的管理员改归属行为。
func prepareApproverBinding(ctx context.Context, tx *sql.Tx, t *ApproverTemplate, tenantID string, actor ApproverBindingActor) error {
	if t.IssueType == IssueTypeClientAccessApply && (t.Scope != ApproverScopeTenant || t.TenantID != tenantID) {
		return errors.New("客户端访问申请只能绑定本租户的租户模版，使用全局默认请解除绑定")
	}
	if t.IsGlobal() {
		return nil
	}
	if t.Scope != ApproverScopeTenant {
		return ErrApproverTemplateMissing
	}
	if t.TenantID == tenantID {
		return nil
	}
	fill := strings.TrimSpace(t.CreatedBy) == ""
	if !actor.Admin || (!t.AdminCreated && !fill) {
		return errors.New("模版必须属于该资源所在的租户")
	}
	var taken bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tbl_approver_templates WHERE tenant_id=$1 AND name=$2 AND id<>$3)`, tenantID, t.Name, t.ID).Scan(&taken)
	if err != nil {
		return err
	}
	if taken {
		return fmt.Errorf("目标租户已有同名模版「%s」", t.Name)
	}
	outside := false
	if err := walkApproverReferences(ctx, tx, t.ID, func(_, owner, _ string) {
		if owner != tenantID {
			outside = true
		}
	}); err != nil {
		return err
	}
	if outside {
		return errors.New("这份模版已绑在其它租户，请先解开再改归属")
	}
	if fill {
		t.CreatedBy, t.AdminCreated = actor.Username, true
	}
	_, err = tx.ExecContext(ctx, `UPDATE tbl_approver_templates SET tenant_id=$1,created_by=$2,admin_created=$3,updated_at=$4 WHERE id=$5 AND scope='tenant'`,
		tenantID, t.CreatedBy, t.AdminCreated, time.Now().UTC().Format(time.RFC3339), t.ID)
	if err != nil && strings.Contains(err.Error(), "idx_approver_templates_tenant_name") {
		return errors.New("目标租户已有同名模版")
	}
	return err
}

// SaveApproverBindings 按固定顺序锁定模版和资源，防止并发删除、改类型或划拨造成错误绑定。
func (d *DB) SaveApproverBindings(ctx context.Context, table, tenantID string, ids []string, b ApproverBinding, actor ApproverBindingActor) error {
	if !approverBindingTable(table) || (b.Batch && table != "tbl_databases") {
		return errors.New("不支持的资源")
	}
	tenantID = strings.TrimSpace(tenantID)
	ids = uniqueTrimmed(ids)
	if tenantID == "" || len(ids) == 0 {
		return errors.New("资源或所属租户不存在")
	}
	sort.Strings(ids)
	slots, err := b.slots()
	if err != nil {
		return err
	}
	if _, supplied := b.ByType[IssueTypeClientAccessApply]; supplied && (table != "tbl_tenants" || !b.WriteByType) {
		return errors.New("客户端访问申请只能按类型绑定在租户上")
	}
	// 旧页面会原样回传隐藏的云申请项。库和实例只能保留原值，不能新绑。
	var hiddenCloud string
	if table != "tbl_tenants" && !b.Batch {
		hiddenCloud = slots[IssueTypeCloudApply]
		delete(slots, IssueTypeCloudApply)
	}
	var templates []string
	for _, id := range slots {
		templates = append(templates, id)
	}
	templates = uniqueTrimmed(templates)
	sort.Strings(templates)
	return d.withApproverTx(ctx, func(tx *sql.Tx) error {
		for _, id := range templates {
			t, err := lockApproverTemplate(ctx, tx, id)
			if err != nil {
				return err
			}
			for slot, v := range slots {
				if id == v {
					if err := checkApproverSlot(t, table, slot); err != nil {
						return err
					}
				}
			}
			if err := prepareApproverBinding(ctx, tx, t, tenantID, actor); err != nil {
				return err
			}
		}
		owner := "tenant_id"
		if table == "tbl_tenants" {
			owner = "id"
		}
		for _, id := range ids {
			var tid, raw string
			err := tx.QueryRowContext(ctx, `SELECT COALESCE(`+owner+`,''),COALESCE(approver_template_by_type,'') FROM `+table+` WHERE id=$1 FOR UPDATE`, id).Scan(&tid, &raw)
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("记录不存在")
			}
			if err != nil {
				return err
			}
			if strings.TrimSpace(tid) != tenantID {
				return errors.New("资源所属租户已变更，请刷新后重试")
			}
			if table == "tbl_tenants" && b.WriteByType {
				old, err := clientBindingID(raw)
				if err != nil {
					return err
				}
				if next, supplied := slots[IssueTypeClientAccessApply]; supplied {
					if err := requireClientTemplateAccess(ctx, tx, tenantID, actor); err != nil {
						return err
					}
					if b.ExpectedClientBinding == nil || *b.ExpectedClientBinding != old {
						return ErrClientBindingChanged
					}
					if old != next {
						if err := auditClientTemplate(ctx, tx, tenantID, actor.UserID, "bind", old, next); err != nil {
							return err
						}
					}
				}
			}
			if hiddenCloud != "" {
				if ParseApproverTemplateByType(raw)[IssueTypeCloudApply] != hiddenCloud {
					return errors.New("云资产申请模版只能按类型绑定在租户上")
				}
				slots[IssueTypeCloudApply] = hiddenCloud
			}
			if err := b.write(ctx, tx, table, id, raw, slots); err != nil {
				return err
			}
		}
		return nil
	})
}

func (b ApproverBinding) write(ctx context.Context, tx *sql.Tx, table, id, raw string, slots map[string]string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	if !b.WriteByType {
		_, err := tx.ExecContext(ctx, `UPDATE `+table+` SET approver_template_id=$1,updated_at=$2 WHERE id=$3`, slots[""], now, id)
		return err
	}
	if b.Batch {
		byType := ParseApproverTemplateByType(raw)
		for key, v := range slots {
			byType[key] = v
		}
		_, err := tx.ExecContext(ctx, `UPDATE `+table+` SET approver_template_by_type=$1,updated_at=$2 WHERE id=$3`, EncodeApproverTemplateByType(byType), now, id)
		return err
	}
	// 旧页面编辑其他类型时可能漏传新类型。显式空值才解除客户端访问申请的绑定。
	if _, sent := slots[IssueTypeClientAccessApply]; table == "tbl_tenants" && !sent {
		slots[IssueTypeClientAccessApply] = ParseApproverTemplateByType(raw)[IssueTypeClientAccessApply]
	}
	_, err := tx.ExecContext(ctx, `UPDATE `+table+` SET approver_template_id=$1,approver_template_by_type=$2,updated_at=$3 WHERE id=$4`,
		slots[""], EncodeApproverTemplateByType(slots), now, id)
	return err
}
