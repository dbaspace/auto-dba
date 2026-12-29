package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"auto-dba/internal/hostlog"
)

const (
	ClientDeliveryPending = "pending"
	ClientDeliverySent    = "sent"
	ClientDeliveryFailed  = "failed"
	ClientDeliveryUnknown = "unknown"
	ClientDeliveryWindow  = 10 * time.Minute
)

type ClientDeliveryAttempt struct {
	Channel string `json:"channel"`
	At      string `json:"at"`
	Code    string `json:"code"`
}

type ClientApplyResult struct {
	Mode       string                  `json:"mode,omitempty"`
	LogGrantID string                  `json:"log_grant_id,omitempty"`
	GrantID    string                  `json:"grant_id"`
	TokenID    string                  `json:"token_id"`
	IssuedAt   string                  `json:"issued_at,omitempty"`
	ExpiresAt  string                  `json:"expires_at"`
	Delivery   string                  `json:"delivery,omitempty"`
	Attempts   []ClientDeliveryAttempt `json:"attempts,omitempty"`
}

const ErrClientReviewChanged = ClientApplyError("工单状态或审核级别已变化，请刷新后重试")

const ErrClientReviewForbidden = ClientApplyError("当前账号已无审批权限，请刷新后重试")

// 与审批流同一事务写入，详情接口只返回流程上的实际操作人，不暴露内部账号 ID。
type ClientReviewAudit struct {
	ResourceVersion string `json:"resource_version,omitempty"`
	ActorID         string `json:"actor_id"`
	Actor           string `json:"actor"`
	AssignedID      string `json:"assigned_id"`
	Assigned        string `json:"assigned"`
	Source          string `json:"source"`
	WorkingTenant   string `json:"working_tenant"`
	IssueTenant     string `json:"issue_tenant"`
	Impersonating   bool   `json:"impersonating"`
	Stage           int    `json:"stage"`
	Action          string `json:"action"`
	At              string `json:"at"`
	Reason          string `json:"reason,omitempty"`
}

// SaveClientReview 对比锁定行和原始快照，避免同一人连续两级时重复推进。
// 仅首次终审事务提交成功才把明文交给调用者，所有回滚和重放均返回空串。
func (d *DB) SaveClientReview(ctx context.Context, it *Issue, actor TicketReviewActor, next *ApprovalFlow, reason string, policy ...LogPolicyReader) (ClientApplyResult, string, error) {
	var result ClientApplyResult
	var raw string
	a, old, err := ParseClientApplication(it)
	if err != nil {
		return result, "", err
	}
	idx := old.Current
	if next == nil || old.Stages[idx].ApprovedBy != "" || old.RejectedBy != "" {
		return result, "", ErrClientReviewChanged
	}
	designated := a.ReviewerIDs[idx] == actor.UserID && it.AssignedTo == actor.Username && !actor.Impersonating
	status, action := StatusPending, "approved"
	if strings.TrimSpace(reason) != "" {
		status, action = StatusRejected, "rejected"
		old.RejectedBy, old.RejectedTitle = actor.Username, old.Stages[idx].Title
	} else {
		old.Stages[idx].ApprovedBy = actor.Username
		if idx == len(old.Stages)-1 {
			status = StatusExecuted
		} else {
			old.Current++
		}
	}
	// 仅允许当前一级的结果变化，禁止改写原指定人、候选或后续级别。
	if !reflect.DeepEqual(old, next) {
		return result, "", ErrClientReviewChanged
	}
	encoded, err := EncodeApprovalFlow(next)
	if err != nil {
		return result, "", err
	}
	err = d.withApproverTx(ctx, func(tx *sql.Tx) error {
		var state, flow, assigned, snapshot string
		err := tx.QueryRowContext(ctx, `SELECT status,approval_flow,assigned_to,sql_content FROM tbl_issues
 WHERE id=$1 AND issue_type=$2 AND tenant_id=$3 AND submitter=$4 FOR UPDATE`, it.ID, IssueTypeClientAccessApply, it.TenantID, it.Submitter).Scan(&state, &flow, &assigned, &snapshot)
		if err != nil {
			return err
		}
		if state != StatusPending || assigned != it.AssignedTo || flow != it.ApprovalFlow || snapshot != it.SQLContent {
			return ErrClientReviewChanged
		}
		if err := lockClientAccount(ctx, tx, actor.UserID, actor.Username); err != nil {
			return ErrClientReviewForbidden
		}
		source := "designated"
		if a.Binding != nil && actor.Impersonating {
			return ErrClientReviewForbidden
		}
		if !designated {
			role := lookupReviewRole(ctx, tx, actor)
			if !role.CanReviewClient(actor, a.UserID, it.Submitter) {
				return ErrClientReviewForbidden
			}
			source = string(role)
		}
		if status == StatusExecuted {
			if err := checkClientEligibility(ctx, tx, it, a, policy); err != nil {
				return err
			}
		}
		now := time.Now().UTC()
		at := now.Format(time.RFC3339)
		a.ReviewedAt[idx] = at
		a.Reviews = append(a.Reviews, ClientReviewAudit{ActorID: actor.UserID, Actor: actor.Username, AssignedID: a.ReviewerIDs[idx], Assigned: it.AssignedTo, Source: source,
			WorkingTenant: actor.TenantID, IssueTenant: it.TenantID, Impersonating: actor.Impersonating, Stage: idx, Action: action, At: at, Reason: reason})
		if a.Binding != nil {
			a.Reviews[len(a.Reviews)-1].ResourceVersion = a.Binding.ResourceVersion
		}
		data, err := json.Marshal(a)
		if err != nil {
			return err
		}
		exec := ""
		if status == StatusExecuted {
			if a.Binding != nil {
				result, err = issueLogBinding(ctx, tx, it, a, actor.Username, now)
			} else {
				result, raw, err = d.issueClientGrant(ctx, tx, it, a, actor.Username, now)
			}
			if err != nil {
				return err
			}
			b, err := json.Marshal(result)
			if err != nil {
				return err
			}
			exec = string(b)
		}
		r, err := tx.ExecContext(ctx, `UPDATE tbl_issues SET status=$1,assigned_to=$2,approval_flow=$3,sql_content=$4,updated_at=$5,reject_reason=$6,execute_result=$7 WHERE id=$8 AND status='pending'`,
			status, next.Stages[next.Current].Assignee, encoded, string(data), at, reason, exec, it.ID)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return ErrClientReviewChanged
		}
		return nil
	})
	if err != nil {
		return ClientApplyResult{}, "", err
	}
	return result, raw, nil
}

func (d *DB) issueClientGrant(ctx context.Context, tx *sql.Tx, it *Issue, a *ClientApplication, reviewer string, now time.Time) (ClientApplyResult, string, error) {
	var zero ClientApplyResult
	if a.Version != 1 || a.Binding != nil || a.Mode != "" {
		return zero, "", ErrClientReviewChanged
	}
	defaults, custom, err := ClientApplySettings(a.CustomSources)
	if a.Defaults.Scopes == ClientScopeHostLog {
		defaults.Scopes = ClientScopeHostLog
	}
	if err != nil || custom != a.CustomSources || defaults.Sources != a.Defaults.Sources || defaults.Scopes != a.Defaults.Scopes {
		return zero, "", ClientApplyError("授权默认设置已变更，请重新申请")
	}
	at := now.Format(time.RFC3339)
	expires := ClampNewPATExpiry("", a.Days, now)
	g := &ClientAccessGrant{ID: clientGrantPrefix + it.ID, UserID: a.UserID, TenantID: it.TenantID, CreatedBy: reviewer, Remark: "客户端访问申请-" + it.TicketNo,
		Status: ClientAccessStatusActive, Scopes: defaults.Scopes, SourceCIDRs: defaults.Sources, CreatedAt: at, UpdatedAt: at, ExpiresAt: expires}
	if err := insertClientGrant(ctx, tx, g); err != nil {
		return zero, "", err
	}
	raw, prefix, err := GenerateScopedPAT(g.Scopes)
	if err != nil {
		return zero, "", err
	}
	pat := &ClientPAT{ID: "client-pat-" + it.ID, UserID: g.UserID, GrantID: g.ID, Name: g.Remark, Scopes: g.Scopes, ClientType: "mcp", CreatedAt: at, ExpiresAt: expires, TokenPrefix: prefix}
	exec := func(q string, args ...any) (sql.Result, error) { return tx.ExecContext(ctx, d.rewrite(q), args...) }
	if err := insertClientPAT(exec, pat, raw); err != nil {
		return zero, "", err
	}
	return ClientApplyResult{GrantID: g.ID, TokenID: pat.ID, IssuedAt: at, ExpiresAt: expires, Delivery: ClientDeliveryPending}, raw, nil
}

// ClientApplyStatus 按本单记录的授权与令牌核对。附加授权失效不改变原令牌状态。
func (d *DB) ClientApplyStatus(ctx context.Context, uid string, result ClientApplyResult) (string, string, error) {
	var gs, ge, pr, pe string
	err := d.QueryRowContext(ctx, `SELECT g.status,g.expires_at,p.revoked_at,p.expires_at FROM tbl_client_access_grants g
 JOIN tbl_client_pats p ON p.grant_id=g.id AND p.user_id=g.user_id WHERE g.user_id=? AND g.id=? AND p.id=?`, uid, result.GrantID, result.TokenID).Scan(&gs, &ge, &pr, &pe)
	if err != nil {
		return "", "", err
	}
	if gs == ClientAccessStatusActive && grantExpired(ge) {
		gs = "expired"
	}
	ps := PATDisplayStatus(pr, pe, time.Now())
	if gs != ClientAccessStatusActive && ps == "active" {
		ps = "inactive"
	}
	if result.Mode == hostlog.BindMode {
		if !bindingGrant(result.LogGrantID) {
			return "", "", ErrLogForbidden
		}
		err = d.QueryRowContext(ctx, `SELECT status,expires_at FROM tbl_client_access_grants WHERE id=? AND user_id=? AND scopes=?`,
			result.LogGrantID, uid, ClientScopeHostLog).Scan(&gs, &ge)
		if err != nil {
			return "", "", err
		}
		if gs == ClientAccessStatusActive && grantExpired(ge) {
			gs = "expired"
		}
	}
	return gs, ps, nil
}

func (d *DB) FinishClientDelivery(ctx context.Context, id, state string, attempts []ClientDeliveryAttempt) error {
	return d.withApproverTx(ctx, func(tx *sql.Tx) error {
		var snapshot, previous string
		err := tx.QueryRowContext(ctx, `SELECT sql_content,execute_result FROM tbl_issues WHERE id=$1 AND issue_type=$2 AND status='executed' FOR UPDATE`, id, IssueTypeClientAccessApply).Scan(&snapshot, &previous)
		if err != nil {
			return err
		}
		var a ClientApplication
		var r ClientApplyResult
		if json.Unmarshal([]byte(snapshot), &a) != nil || a.Binding != nil || a.Mode != "" || a.UserID == "" || json.Unmarshal([]byte(previous), &r) != nil || r.Mode != "" || r.LogGrantID != "" || r.TokenID != "client-pat-"+id || r.GrantID != clientGrantPrefix+id {
			return errors.New("自动签发记录异常")
		}
		if r.Delivery == ClientDeliverySent || r.Delivery == ClientDeliveryFailed {
			return nil
		}
		now := time.Now().UTC()
		at := now.Format(time.RFC3339)
		if state == "timeout" {
			issued, err := time.Parse(time.RFC3339, r.IssuedAt)
			if err != nil {
				return err
			}
			if now.Before(issued.Add(ClientDeliveryWindow)) {
				return nil
			}
			state = ClientDeliveryFailed
			attempts = []ClientDeliveryAttempt{{At: at, Code: "confirmation_timeout"}}
		}
		if state != ClientDeliverySent && state != ClientDeliveryFailed && state != ClientDeliveryUnknown {
			return errors.New("通知状态无效")
		}
		if state == ClientDeliveryFailed {
			res, err := tx.ExecContext(ctx, `UPDATE tbl_client_pats SET revoked_at=COALESCE(NULLIF(revoked_at,''),$1)
 WHERE id=$2 AND grant_id=$3 AND user_id=$4`, at, r.TokenID, r.GrantID, a.UserID)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return errors.New("待吊销的自动令牌不存在")
			}
		}
		r.Delivery = state
		r.Attempts = append(r.Attempts, attempts...)
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE tbl_issues SET execute_result=$1,updated_at=$2 WHERE id=$3`, string(b), at, id)
		return err
	})
}

// RecoverClientDeliveries 不存储、不重发明文。超时后再锁行复核，失败留给下一轮。
func (d *DB) RecoverClientDeliveries(ctx context.Context) error {
	rows, err := d.QueryContext(ctx, `SELECT i.id FROM tbl_issues i JOIN tbl_client_pats p ON p.id='client-pat-'||i.id
 WHERE i.issue_type=? AND i.status='executed' AND p.created_at<=?
 AND (i.execute_result LIKE '%"delivery":"pending"%' OR i.execute_result LIKE '%"delivery":"unknown"%')
 ORDER BY p.created_at LIMIT 200`,
		IssueTypeClientAccessApply, time.Now().UTC().Add(-ClientDeliveryWindow).Format(time.RFC3339))
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var first error
	for _, id := range ids {
		if err := d.FinishClientDelivery(ctx, id, "timeout", nil); err != nil && first == nil {
			first = err
		}
	}
	return first
}
