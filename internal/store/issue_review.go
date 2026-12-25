package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrIssueReviewChanged = errors.New("工单状态、内容或审批级别已变化，请刷新后重试")

// SaveIssueReview 一次条件更新落下审批结果和代审记录。工单入口和关联任务入口
// 竞争同一个 pending 状态，仅获胜方继续通知和调度。客户端申请另走签发事务。
func (d *DB) SaveIssueReview(ctx context.Context, before, next *Issue, status, reason string) error {
	return d.saveIssueReview(ctx, d, before, next, status, reason)
}

func (d *DB) saveIssueReview(ctx context.Context, q clientTemplateQuery, before, next *Issue, status, reason string) error {
	if before == nil || next == nil || before.ID != next.ID || before.Status != StatusPending ||
		before.IssueType == IssueTypeClientAccessApply || (status != StatusPending && status != StatusApproved && status != StatusRejected) {
		return ErrIssueReviewChanged
	}
	query := `UPDATE tbl_issues SET status=?,reject_reason=?,assigned_to=?,approval_flow=?,assignee_transfer_history=?,need_rollback=?,updated_at=?`
	args := []any{status, reason, next.AssignedTo, next.ApprovalFlow, next.AssigneeTransferHistory, next.NeedRollback, time.Now().UTC().Format(time.RFC3339)}
	if before.SQLContent != next.SQLContent {
		if !IsCloudIssueType(before.IssueType) {
			return ErrIssueReviewChanged
		}
		query += ",sql_content=?"
		args = append(args, next.SQLContent)
	}
	query += ` WHERE id=? AND status='pending' AND issue_type=? AND assigned_to=? AND COALESCE(approval_flow,'')=?
        AND COALESCE(NULLIF(assignee_transfer_history,''),'[]')=? AND need_rollback=? AND scheduled_at=?
        AND COALESCE(current_version_no,0)=? AND updated_at=? RETURNING id`
	args = append(args, before.ID, before.IssueType, before.AssignedTo, before.ApprovalFlow, before.AssigneeTransferHistory, before.NeedRollback, before.ScheduledAt, before.CurrentVersionNo, before.UpdatedAt)
	var id string
	err := q.QueryRowContext(ctx, d.rewrite(query), args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrIssueReviewChanged
	}
	return err
}

// SaveMigrationReview 将任务和已关联工单一起提交。独立任务依靠自身的待审状态防止重复调度。
func (d *DB) SaveMigrationReview(ctx context.Context, t *MigrationTask, before, next *Issue) error {
	if t == nil || (t.ApprovalStatus != StatusRejected && t.ApprovalStatus != StatusApproved) {
		return ErrIssueReviewChanged
	}
	return d.withApproverTx(ctx, func(tx *sql.Tx) error {
		if t.IssueID != "" {
			if before == nil || before.ID != t.IssueID || before.IssueType != IssueTypeMigration {
				return ErrIssueReviewChanged
			}
			if err := d.saveIssueReview(ctx, tx, before, next, t.ApprovalStatus, t.ApprovalComment); err != nil {
				return err
			}
		}
		var id string
		err := tx.QueryRowContext(ctx, `UPDATE tbl_migration_tasks SET status=$1, approval_status=$2, approved_by=$3,
            approval_comment=$4, error_message=$5, finished_at=$6, updated_at=$7
            WHERE id=$8 AND status IN ('pending','init') AND approval_status='pending'
              AND assigned_approver=$9 AND issue_id=$10 AND updated_at=$11 RETURNING id`,
			t.Status, t.ApprovalStatus, t.ApprovedBy, t.ApprovalComment, t.ErrorMessage, t.FinishedAt, time.Now().UTC().Format(time.RFC3339),
			t.ID, t.AssignedApprover, t.IssueID, t.UpdatedAt).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrIssueReviewChanged
		}
		return err
	})
}
