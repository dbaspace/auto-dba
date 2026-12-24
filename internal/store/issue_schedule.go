package store

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strings"
	"time"
)

// 无偏移的旧工单没有记录提交端时区，只能沿用调度进程原来的 time.Local 语义。
// 显式偏移按绝对时刻处理，不能在节点之间重复转换。
func parseIssueSchedule(raw string, local *time.Location) (at time.Time, legacy bool, err error) {
	if t, e := time.Parse(time.RFC3339Nano, raw); e == nil {
		// time.Parse 允许 +24:00 和 +08:60，不能把非法预约悄悄滚动到下一天或下一小时。
		if !strings.HasSuffix(raw, "Z") {
			offset := raw[len(raw)-6:]
			if offset[1:3] > "23" || offset[4:] > "59" {
				return time.Time{}, false, errors.New("预约时间的时区偏移无效")
			}
		}
		return t, false, nil
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, e := time.ParseInLocation(layout, raw, local); e == nil {
			return t, true, nil
		}
	}
	return time.Time{}, false, errors.New("预约时间无效，请使用带时区的日期时间")
}

// NormalizeIssueSchedule 仅规范化带时区的预约，旧客户端提交的无偏移时间留给原调度规则解释。
func NormalizeIssueSchedule(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	at, legacy, err := parseIssueSchedule(raw, time.Local)
	if err != nil {
		return "", err
	}
	if legacy {
		return raw, nil
	}
	return at.UTC().Format(time.RFC3339Nano), nil
}

type IssueScheduleState int

const (
	ScheduleUnset IssueScheduleState = iota
	ScheduleFuture
	ScheduleDue
	ScheduleInvalid
)

func IssueScheduleAt(raw string, now time.Time) IssueScheduleState {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ScheduleUnset
	}
	at, _, err := parseIssueSchedule(raw, time.Local)
	if err != nil {
		return ScheduleInvalid
	}
	if at.After(now) {
		return ScheduleFuture
	}
	return ScheduleDue
}

// AutomaticExecutionDue 仅供审批、预约扫描及建库补执行使用，不限制原有的人工操作。
func (it *Issue) AutomaticExecutionDue(now time.Time) bool {
	if it == nil || it.Status != StatusApproved {
		return false
	}
	switch IssueScheduleAt(it.ScheduledAt, now) {
	case ScheduleUnset, ScheduleDue:
		return true
	case ScheduleInvalid:
		log.Printf("ticket %s: invalid scheduled_at, skipping automatic execution", it.ID)
	}
	return false
}

var ErrScheduleChanged = errors.New("预约工单状态或时间已变更，请刷新后查看")

// ApproveScheduledIssue 防止较晚到达的重复审批把已启动的预约改回已通过。
func (d *DB) ApproveScheduledIssue(ctx context.Context, id, scheduledAt string) error {
	return d.advanceScheduledIssue(ctx, id, scheduledAt, StatusPending, StatusApproved)
}

// ClaimScheduledIssue 让审批、到期扫描和建库补执行中只有一个调用方启动同一预约。
func (d *DB) ClaimScheduledIssue(ctx context.Context, id, scheduledAt string) error {
	return d.advanceScheduledIssue(ctx, id, scheduledAt, StatusApproved, StatusRunning)
}

func (d *DB) advanceScheduledIssue(ctx context.Context, id, scheduledAt, from, to string) error {
	var claimed string
	err := d.QueryRowContext(ctx, `UPDATE tbl_issues SET status=?, reject_reason='', updated_at=?
		WHERE id=? AND status=? AND scheduled_at=? RETURNING id`,
		to, time.Now().UTC().Format(time.RFC3339), id, from, scheduledAt).Scan(&claimed)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrScheduleChanged
	}
	return err
}
