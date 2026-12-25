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

var (
	ErrClientTemplateForbidden = errors.New("无权配置该租户的客户端访问申请模版")
	ErrClientBindingChanged    = errors.New("客户端访问申请绑定已变化，请刷新后重新确认")
)

// TemplateEntry 来自当前会话的菜单鉴权。按实际操作的租户读取管理员角色，
// 不接受前端传入的用户名、角色、管理员名单或权限标志。
func (d *DB) CanConfigureClientTemplate(ctx context.Context, tenantID string, actor ApproverBindingActor) (bool, error) {
	return canConfigureClientTemplate(ctx, d, tenantID, actor)
}

func canConfigureClientTemplate(ctx context.Context, q clientTemplateQuery, tenantID string, actor ApproverBindingActor) (bool, error) {
	if !actor.TemplateEntry || actor.UserID == "" || actor.Username == "" || tenantID == "" {
		return false, nil
	}
	// 直接读取白名单，避免撤销权限后命中全局参数缓存。
	var name, locked, cooldown, whitelist, roles string
	var disabled, failed int
	var dba bool
	err := q.QueryRowContext(ctx, `SELECT u.username, COALESCE(u.login_disabled,0), COALESCE(u.failed_login_count,0),
		COALESCE(u.locked_at,''), COALESCE(a.cooldown_until,''),
		COALESCE((SELECT value FROM tbl_global_args WHERE key=$3),''),
		EXISTS(SELECT 1 FROM tbl_tenant_members m JOIN tbl_tenants t ON t.id=m.tenant_id
			WHERE m.user_id=u.id AND t.code=$4 AND t.status=$5 AND m.status=$6),
		COALESCE(local_member.role_ids,'[]')
		FROM tbl_users u
		JOIN tbl_tenants target ON target.id=$2 AND target.status=$5
		LEFT JOIN tbl_tenant_members local_member ON local_member.tenant_id=target.id AND local_member.user_id=u.id AND local_member.status=$6
		LEFT JOIN tbl_login_attempt a ON a.username=LOWER(u.username)
		WHERE u.id=$1 AND EXISTS(SELECT 1 FROM tbl_menus WHERE urn=$7 AND enabled=1)`,
		actor.UserID, tenantID, ArgIssueGlobalApproverWhitelist, DBATenantCode, TenantStatusActive, MemberStatusActive, URNSidebarApproverTemplates).
		Scan(&name, &disabled, &failed, &locked, &cooldown, &whitelist, &dba, &roles)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if name != actor.Username || previewLoginBlocked(disabled, failed, locked, cooldown, time.Now().UTC()) {
		return false, nil
	}
	if IsBuiltinAdminUser(&User{Username: name}) || dba {
		return true, nil
	}
	for _, n := range ParseApproverWhitelist(whitelist) {
		if strings.EqualFold(name, n) {
			return true, nil
		}
	}
	// 与 AttachTenantAdminNames 和 UserIsTenantAdmin 使用相同的有效成员角色判断。
	for _, roleID := range decodeRoleIDs(roles) {
		var code string
		err := q.QueryRowContext(ctx, "SELECT code FROM tbl_roles WHERE id=$1", roleID).Scan(&code)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, err
		}
		if isAdminRoleCode(code) {
			return true, nil
		}
	}
	return false, nil
}

func requireClientTemplateAccess(ctx context.Context, tx *sql.Tx, tenantID string, actor ApproverBindingActor) error {
	ok, err := canConfigureClientTemplate(ctx, tx, tenantID, actor)
	if err != nil {
		return errors.New("无法核验客户端访问申请模版权限，请稍后重试")
	}
	if !ok {
		return ErrClientTemplateForbidden
	}
	return nil
}

// 删除或改类型时，只解除所属租户对这一份模版的直接绑定。
// 其他租户的异常引用仍需由其管理员明确修复，不能静默切换审批流程。
func clearClientTemplateBinding(ctx context.Context, tx *sql.Tx, tenantID, userID, templateID string) error {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(approver_template_by_type,'') FROM tbl_tenants WHERE id=$1 FOR UPDATE`, tenantID).Scan(&raw)
	if err != nil {
		return err
	}
	bound, err := clientBindingID(raw)
	if err != nil || bound != templateID {
		return err
	}
	var slots map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &slots); err != nil {
		return err
	}
	delete(slots, IssueTypeClientAccessApply)
	next, err := json.Marshal(slots)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tbl_tenants SET approver_template_by_type=$1, updated_at=$2 WHERE id=$3`,
		string(next), time.Now().UTC().Format(time.RFC3339), tenantID)
	if err != nil {
		return err
	}
	return auditClientTemplate(ctx, tx, tenantID, userID, "bind", bound, "")
}

func auditClientTemplate(ctx context.Context, tx *sql.Tx, tid, uid, action string, before, after any) error {
	detail, err := json.Marshal(map[string]any{"before": before, "after": after})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO tbl_tenant_audit_logs(id,tenant_id,actor_user_id,action,detail,created_at)
		VALUES($1,$2,$3,$4,$5,$6)`, uuid.NewString(), tid, uid, "client_access_template."+action, string(detail), time.Now().UTC().Format(time.RFC3339))
	return err
}
