package handler

import (
	"auto-dba/internal/notify"
	"auto-dba/internal/store"
)

// NotifyIssueCreatedAsync 工单创建成功后异步通知审批人（失败不影响创建结果）。
func NotifyIssueCreatedAsync(db *store.DB, encKey string, issue *store.Issue) {
	if db == nil || issue == nil {
		return
	}
	cp := *issue
	go notify.IssueCreated(db, encKey, &cp)
}

// NotifyIssueAssigneeChangedAsync 手工更换审核人后异步通知新人。
func NotifyIssueAssigneeChangedAsync(db *store.DB, encKey string, issue *store.Issue) {
	if db == nil || issue == nil {
		return
	}
	cp := *issue
	go notify.IssueAssigneeChanged(db, encKey, &cp)
}

// NotifyIssueStageAdvancedAsync 上一级通过后异步通知下一级选定的人。
func NotifyIssueStageAdvancedAsync(db *store.DB, encKey string, issue *store.Issue, passedTitle, nextTitle string) {
	if db == nil || issue == nil {
		return
	}
	cp := *issue
	passed, next := passedTitle, nextTitle
	go notify.IssueStageAdvanced(db, encKey, &cp, passed, next)
}

// NotifyIssueRejectedAsync 驳回后异步通知提交人。
func NotifyIssueRejectedAsync(db *store.DB, encKey string, issue *store.Issue, stage, reason string) {
	if db == nil || issue == nil {
		return
	}
	cp := *issue
	stageName, why := stage, reason
	go notify.IssueRejected(db, encKey, &cp, stageName, why)
}

// NotifyIssueExecFailedAsync 执行失败后异步通知提交人。
func NotifyIssueExecFailedAsync(db *store.DB, encKey string, issue *store.Issue, errMsg string) {
	if db == nil || issue == nil {
		return
	}
	cp := *issue
	msg := errMsg
	go notify.IssueExecFailed(db, encKey, &cp, msg)
}

// NotifyIssueAwaitExecAsync 审批后仍待执行时异步通知提交人。
func NotifyIssueAwaitExecAsync(db *store.DB, encKey string, issue *store.Issue) {
	if db == nil || issue == nil {
		return
	}
	cp := *issue
	reason := notify.AwaitExecNotifyReason(&cp)
	go notify.IssueAwaitExec(db, encKey, &cp, reason)
}

// NotifyIssueAwaitExecStuckAsync 待执行超时告警提交人。
func NotifyIssueAwaitExecStuckAsync(db *store.DB, encKey string, issue *store.Issue) {
	if db == nil || issue == nil {
		return
	}
	cp := *issue
	go notify.IssueAwaitExecStuck(db, encKey, &cp)
}
