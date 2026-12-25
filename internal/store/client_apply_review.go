package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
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
	GrantID   string                  `json:"grant_id"`
	TokenID   string                  `json:"token_id"`
	IssuedAt  string                  `json:"issued_at"`
	ExpiresAt string                  `json:"expires_at"`
	Delivery  string                  `json:"delivery"`
	Attempts  []ClientDeliveryAttempt `json:"attempts,omitempty"`
}

const ErrClientReviewChanged = ClientApplyError("工单状态或审核级别已变化，请刷新后重试")

// SaveClientReview 对比锁定行和原始快照，避免同一人连续两级时重复推进。
// 仅首次终审事务提交成功才把明文交给调用者，所有回滚和重放均返回空串。
func (d *DB) SaveClientReview(ctx context.Context, it *Issue, actorID string, next *ApprovalFlow, reason string) (ClientApplyResult, string, error) {
	var result ClientApplyResult
	var raw string
	a, old, err := ParseClientApplication(it)
	if err != nil {
		return result, "", err
	}
	idx := old.Current
	if a.ReviewerIDs[idx] != actorID || !ValidClientReviewer(a.UserID, it.Submitter, actorID, it.AssignedTo, a.AdminSelfReview) ||
		next == nil || next.Current < 0 || next.Current >= len(old.Stages) || len(next.Stages) != len(old.Stages) {
		return result, "", ErrClientReviewChanged
	}
	status := StatusPending
	switch {
	case next.RejectedBy == it.AssignedTo && reason != "":
		status = StatusRejected
	case next.Stages[idx].ApprovedBy != it.AssignedTo || it.AssignedTo == "":
		return result, "", ErrClientReviewChanged
	case idx == len(old.Stages)-1 && next.Current == idx:
		status = StatusExecuted
	case next.Current != idx+1:
		return result, "", ErrClientReviewChanged
	}
	encoded, err := EncodeApprovalFlow(next)
	if err != nil {
		return result, "", err
	}
	err = d.withApproverTx(ctx, func(tx *sql.Tx) error {
		var state, flow, assigned, snapshot, previous string
		err := tx.QueryRowContext(ctx, `SELECT status,approval_flow,assigned_to,sql_content,COALESCE(execute_result,'') FROM tbl_issues
 WHERE id=$1 AND issue_type=$2 AND tenant_id=$3 AND submitter=$4 FOR UPDATE`, it.ID, IssueTypeClientAccessApply, it.TenantID, it.Submitter).Scan(&state, &flow, &assigned, &snapshot, &previous)
		if err != nil {
			return err
		}
		if state == StatusExecuted && status == StatusExecuted && assigned == it.AssignedTo {
			return json.Unmarshal([]byte(previous), &result)
		}
		if state != StatusPending || assigned != it.AssignedTo || flow != it.ApprovalFlow || snapshot != it.SQLContent {
			return ErrClientReviewChanged
		}
		if err := lockClientAccount(ctx, tx, actorID, it.AssignedTo); err != nil {
			return err
		}
		if status == StatusExecuted {
			if err := checkClientEligibility(ctx, tx, it, a); err != nil {
				return err
			}
		}
		now := time.Now().UTC()
		at := now.Format(time.RFC3339)
		a.ReviewedAt[idx] = at
		data, err := json.Marshal(a)
		if err != nil {
			return err
		}
		exec := ""
		if status == StatusExecuted {
			result, raw, err = d.issueClientGrant(ctx, tx, it, a, now)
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

func (d *DB) issueClientGrant(ctx context.Context, tx *sql.Tx, it *Issue, a *ClientApplication, now time.Time) (ClientApplyResult, string, error) {
	var zero ClientApplyResult
	defaults, custom, err := ClientApplySettings(a.CustomSources)
	if err != nil || custom != a.CustomSources || defaults.Sources != a.Defaults.Sources || defaults.Scopes != a.Defaults.Scopes {
		return zero, "", ClientApplyError("授权默认设置已变更，请重新申请")
	}
	at := now.Format(time.RFC3339)
	expires := ClampNewPATExpiry("", a.Days, now)
	g := &ClientAccessGrant{ID: clientGrantPrefix + it.ID, UserID: a.UserID, TenantID: it.TenantID, CreatedBy: it.AssignedTo, Remark: "客户端访问申请-" + it.TicketNo,
		Status: ClientAccessStatusActive, Scopes: defaults.Scopes, SourceCIDRs: defaults.Sources, CreatedAt: at, UpdatedAt: at, ExpiresAt: expires}
	if err := insertClientGrant(ctx, tx, g); err != nil {
		return zero, "", err
	}
	raw, prefix, err := GenerateClientPATRaw()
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

// ClientApplyStatus 只查本单的授权和自动令牌，不以同用户其它授权或手工补签的令牌替代。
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
		if json.Unmarshal([]byte(snapshot), &a) != nil || a.UserID == "" || json.Unmarshal([]byte(previous), &r) != nil || r.TokenID != "client-pat-"+id || r.GrantID != clientGrantPrefix+id {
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
