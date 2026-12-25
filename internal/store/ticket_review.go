package store

import (
	"context"
	"strings"
	"time"
)

// TicketReviewRole 仅用于工单查看和审批，不代表资源、执行或模版管理权限。
type TicketReviewRole string

const (
	ReviewBuiltinAdmin TicketReviewRole = "builtin_admin"
	ReviewWhitelist    TicketReviewRole = "whitelist"
	ReviewDBA          TicketReviewRole = "dba_tenant"
)

type TicketReviewActor struct {
	UserID, Username, TenantID string
	Impersonating              bool
}

func reviewRole(name, whitelist string, dba bool) TicketReviewRole {
	if IsBuiltinAdminUser(&User{Username: name}) {
		return ReviewBuiltinAdmin
	}
	for _, n := range ParseApproverWhitelist(whitelist) {
		if strings.EqualFold(name, n) {
			return ReviewWhitelist
		}
	}
	if dba {
		return ReviewDBA
	}
	return ""
}

// 同时核对登录账号、有效工作租户与实时权限。不能用工作租户代替 DBA 成员所属租户。
func lookupReviewRole(ctx context.Context, q clientTemplateQuery, actor TicketReviewActor) TicketReviewRole {
	if actor.UserID == "" || actor.Username == "" || actor.TenantID == "" {
		return ""
	}
	var disabled, failed int
	var locked, cooldown, whitelist string
	var dba bool
	err := q.QueryRowContext(ctx, `SELECT COALESCE(u.login_disabled,0),COALESCE(u.failed_login_count,0),
        COALESCE(u.locked_at,''),COALESCE(a.cooldown_until,''),
        COALESCE((SELECT value FROM tbl_global_args WHERE key=$3),''),
        EXISTS(SELECT 1 FROM tbl_tenant_members m JOIN tbl_tenants t ON t.id=m.tenant_id
            WHERE m.user_id=u.id AND t.code=$4 AND t.status=$5 AND m.status=$6)
        FROM tbl_users u JOIN tbl_tenants w ON w.id=$7 AND w.status=$5
        LEFT JOIN tbl_login_attempt a ON a.username=LOWER(u.username)
        WHERE u.id=$1 AND u.username=$2`, actor.UserID, actor.Username, ArgIssueGlobalApproverWhitelist, DBATenantCode, TenantStatusActive, MemberStatusActive, actor.TenantID).
		Scan(&disabled, &failed, &locked, &cooldown, &whitelist, &dba)
	if err != nil || previewLoginBlocked(disabled, failed, locked, cooldown, time.Now().UTC()) {
		return ""
	}
	return reviewRole(actor.Username, whitelist, dba)
}

func (d *DB) TicketReviewRole(ctx context.Context, actor TicketReviewActor) TicketReviewRole {
	if d == nil {
		return ""
	}
	return lookupReviewRole(ctx, d, actor)
}

func (r TicketReviewRole) CanViewClients() bool {
	return r == ReviewBuiltinAdmin || r == ReviewWhitelist || r == ReviewDBA
}

func (r TicketReviewRole) CanReviewClient(actor TicketReviewActor, applicantID, submitter string) bool {
	if actor.UserID == "" || actor.Username == "" || applicantID == "" || submitter == "" {
		return false
	}
	return r == ReviewBuiltinAdmin || r.CanViewClients() && actor.UserID != applicantID && !strings.EqualFold(actor.Username, submitter)
}
