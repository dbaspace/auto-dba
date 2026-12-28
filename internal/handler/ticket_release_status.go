package handler

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"time"

	"auto-dba/internal/store"
	"auto-dba/internal/ticketver"
)

const (
	legacyNoProdReason = "未匹配生产库，请核对库名、登记信息和生产环境分组"
	testCompleted      = "测试已完成"
	awaitingProdTicket = "待提交生产单"
)

// Completeness describes submitted tickets, independently of their execution
// results. Resolve it before viewer redaction, after mapping and link checks.
func (r *releaseRow) resolveCompleteness() {
	switch {
	case r.Referenced && r.Review:
		r.Completeness, r.CompletenessReason = "待核实", "请核对已引用测试单的生产范围。"
	case r.Referenced:
		r.Completeness, r.CompletenessReason = "完整", "已引用跨租户测试单，仅统计当前租户的生产执行记录。"
	case r.Kind == "prod":
		r.Completeness, r.CompletenessReason = "独立生产单", "仅有生产工单，不计入测试工单的完整性判断。"
	case r.Kind == "other":
		r.Completeness, r.CompletenessReason = "待核实", "未识别工单环境，请核对实例和环境分组。"
	case len(r.ProdTickets) == 0 && (r.Intent == "仅测试" || r.Intent == "已废弃" || r.Intent == "已替代"):
		r.Completeness, r.CompletenessReason = "完整", "发布意图为「"+r.Intent+"」，无需提交生产工单。"
	case r.Review || r.LinkState == "关联待确认":
		r.Completeness, r.CompletenessReason = "待核实", "生产范围或工单关联尚未确认，请在详情中核对原因。"
	case len(r.ProdTickets) > 0:
		r.Completeness, r.CompletenessReason = "完整", "测试和生产工单均已提交，执行结果请查看状态和生产覆盖。"
	case r.ProdScope == 0:
		r.Completeness, r.CompletenessReason = "完整", "当前未匹配到生产库，提交测试工单即完整。新增生产库或调整映射后会重新判断。"
	default:
		r.Completeness, r.CompletenessReason = "不完整", fmt.Sprintf("已匹配 %d 个生产库，尚无对应生产工单。", r.ProdScope)
	}
	if r.Completeness == "完整" && len(r.ProdTickets) == 0 {
		r.LinkState = "无需关联生产"
	}
}

func (r releaseRow) automaticStatus() string {
	if r.Kind == "other" && len(r.TestTickets) > 0 {
		return boardTicketStatus(r.TestTickets[0].Status)
	}
	if r.Review {
		return "待核实"
	}
	if r.Kind == "process" && len(r.TestTickets) > 0 {
		return boardTicketStatus(r.TestTickets[0].Status)
	}
	if len(r.ProdTickets) == 0 {
		if r.Intent != "" {
			return r.Intent
		}
		if r.ProdScope == 0 && (r.Change == nil || r.ReadyToPublish) {
			return testCompleted
		}
		if r.Change != nil {
			return r.changeStatus()
		}
		return awaitingProdTicket
	}
	// This method receives a copy. Leave the row's full coverage intact.
	if p := r.Plan; p != nil {
		r.StatementDone, r.StatementTotal = p.StatementDone, p.StatementTotal
		r.ProdDone, r.ProdScope = p.Done, p.Total
	}
	if r.StatementDone > 0 && r.StatementDone < r.StatementTotal {
		return "部分发布"
	}
	if r.Conclusion == ticketver.ConclusionHistoryDone {
		return "历史已执行"
	}
	if r.Change != nil && len(r.Change.Targets) > 0 {
		if r.PlannedDone == len(r.Change.Targets) {
			if r.Change.Remaining != "" {
				return "部分发布"
			}
			return "已上线"
		}
		if r.PlannedDone > 0 {
			return "部分执行"
		}
	}
	if r.ProdScope > 0 && r.ProdDone == r.ProdScope {
		return "已上线"
	}
	states := map[string]bool{}
	for _, p := range r.ProdTickets {
		states[p.Status] = true
	}
	// A failed attempt does not cancel another successful production ticket.
	if r.Change != nil && (states[store.StatusRunning] || states[store.StatusApproved] || states[store.StatusScheduled]) {
		return "发布中"
	}
	if states[store.StatusFailed] && states[store.StatusExecuted] {
		return "生产已执行"
	}
	if states[store.StatusFailed] {
		return "执行失败"
	}
	if r.ProdDone > 0 {
		return "部分执行"
	}
	for _, pair := range [][2]string{{"running", "执行中"}, {"scheduled", "定时执行"}, {"paused", "已暂停"}, {"canceled", "已取消"}, {"pending", "待审批"}, {"approved", "待执行"}, {"rejected", "已拒绝"}, {"stopped", "已停止"}} {
		if states[pair[0]] {
			return pair[1]
		}
	}
	if states[store.StatusExecuted] {
		return "生产已执行"
	}
	return "待核实"
}

func (r releaseRow) changeStatus() string {
	if r.ReadyToPublish && r.Change.Ready {
		return "待发布"
	}
	return "测试中"
}

func releaseHash(v any) string {
	data, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (r *releaseRow) resolveStatus(g boardGroup) {
	r.Auto = r.automaticStatus()
	if r.Auto == "生产已执行" && r.ProdDone > 0 {
		r.Reasons = append(r.Reasons, fmt.Sprintf("生产工单有成功和失败记录，当前覆盖 %d/%d，请核对未覆盖的目标", r.ProdDone, r.ProdScope))
	} else if r.Auto == "生产已执行" && r.ProdScope > 0 {
		r.Reasons = append(r.Reasons, "生产工单已执行，缺少逐库成功记录")
	}
	var evidence []string
	for _, side := range append(append([]releaseSide{}, g.tests...), g.prods...) {
		evidence = append(evidence, side.evidenceHash())
	}
	if r.Change != nil {
		evidence = append(evidence, releaseHash(r.Change))
	}
	for _, link := range g.links {
		if link.Publication != nil && link.Publication.ReleaseScope != nil {
			evidence = append(evidence, releaseHash([]any{link.ProdID, link.Publication.ReleaseScope}))
		}
	}
	sort.Strings(evidence)
	r.snapshotKey = releaseHash([]any{evidence, r.Mapping})
	r.useSnapshot()
	r.autoBeforeReview = r.Auto
	// Presentation-only ticket fields must not invalidate earlier confirmations.
	targets := slices.Clone(r.Databases)
	for i, db := range targets {
		targets[i].Tickets = nil
		for _, ref := range db.Tickets {
			targets[i].Tickets = append(targets[i].Tickets, prodTicket{Status: ref.Status, TicketID: ref.TicketID, TicketNo: ref.TicketNo})
		}
	}
	// Preserve the original evidence for existing manual confirmations. The
	// renamed labels and removal of the no-target warning are display changes.
	evidenceStatus := r.Auto
	if evidenceStatus == testCompleted || evidenceStatus == awaitingProdTicket {
		evidenceStatus = "未关联生产单"
		if r.Change != nil {
			evidenceStatus = r.changeStatus()
		}
	}
	r.evidenceKey = releaseHash([]any{evidence, targets, r.Mapping, evidenceStatus, r.Intent, r.Reasons})
	// Keep the legacy event basis for older readers. For a forced decision,
	// compare target identities without treating a display name as a new target.
	r.forceEvidence = ""
	if r.missingProduction() && len(r.members) == 1 {
		for i := range targets {
			targets[i].InstanceName = ""
		}
		t := r.members[0]
		r.forceEvidence = releaseHash([]any{evidence, targets, r.Mapping, r.Auto, r.Reasons, t.TenantID, t.DatabaseID, t.CurrentVersionNo})
	}
	r.Reasons = slices.DeleteFunc(r.Reasons, func(reason string) bool { return reason == legacyNoProdReason })
	var last *store.DDLEvent
	for i := range r.Events {
		e := &r.Events[i]
		if e.TestID == r.TestTicketID {
			r.seq = max(r.seq, e.Seq)
		}
		if e.TestID == r.TestTicketID && (e.Kind == "status_override" || e.Kind == "status_reset") {
			last = e
		}
	}
	r.Basis = releaseHash([]any{r.evidenceKey, r.seq})
	if last != nil && last.Kind == "status_override" {
		r.lastOverride, r.lastForced = true, last.ForceStatus != nil
		valid := last.Basis == r.evidenceKey
		if r.lastForced {
			valid = !r.forceBlocked && r.forceEvidence != "" && last.ForceStatus.StableBasis == r.forceEvidence
		}
		if valid {
			r.Override = last.Value
		} else {
			r.Review = true
			r.Auto = "待核实"
			r.Reasons = append(r.Reasons, "人工确认后工单、执行记录或目标已变化，请重新核实")
		}
	}
	// Bind the preview to the original test even if a new version has identical SQL.
	// Keep the persisted evidence key compatible with ordinary corrections.
	if r.statusProtected() && len(r.members) > 0 {
		t := r.members[0]
		r.Basis = releaseHash([]any{r.Basis, t.TenantID, t.DatabaseID, t.CurrentVersionNo})
	}
}

func (r releaseRow) status() string {
	if r.Removed || r.Closed {
		return r.Tracking
	}
	if r.Override != "" {
		return r.Override
	}
	if r.IntentStatus != "" {
		return r.IntentStatus
	}
	return r.Auto
}

func (r releaseRow) annotateEvent(e *store.DDLEvent) {
	e.Previous = r.status()
	e.Basis = r.evidenceKey
	for _, t := range append(append([]prodTicket{}, r.TestTickets...), r.ProdTickets...) {
		e.Tickets = append(e.Tickets, t.TicketNo)
	}
	for _, db := range r.Databases {
		e.Scope = append(e.Scope, db.Env+" / "+db.InstanceName+" / "+db.DBName)
		e.ScopeKeys = append(e.ScopeKeys, db.targetKey())
	}
}

func (db releaseDB) targetKey() string {
	return releaseHash([]string{db.Env, db.InstanceID, db.DBName, db.RegisteredID})
}

// Capture only at execution time. Reading a historical board must never fabricate
// a release-time scope from today's inventory.
func (h *TicketHandler) snapshotRelease(tenant, prodID string) error {
	if tenant == "" || prodID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	board, err := h.buildReleaseBoard(ctx, tenant, prodID, "")
	if err != nil {
		return err
	}
	for _, r := range board.Data {
		if r.Review || r.ProdScope == 0 || r.Conclusion == ticketver.ConclusionHistoryDone {
			continue
		}
		e := store.DDLEvent{TenantID: tenant, TestID: r.TestTicketID, ProdID: prodID, Kind: "scope_snapshot", Actor: "system", Reason: "生产执行完成时记录", Done: r.ProdDone, Value: r.autoBeforeReview}
		r.annotateEvent(&e)
		e.Basis = r.snapshotKey
		e.Previous = ""
		if err := h.Store.SaveDDLEvent(e); err != nil {
			return err
		}
	}
	return nil
}

func (r *releaseRow) useSnapshot() {
	for i := len(r.Events) - 1; i >= 0; i-- {
		e := &r.Events[i]
		if e.TestID == r.TestTicketID && e.Kind == "scope_snapshot" && e.Basis == r.snapshotKey {
			r.Snapshot = e
			break
		}
	}
	snap := r.Snapshot
	if snap == nil || len(snap.ScopeKeys) == 0 {
		return
	}
	original := map[string]bool{}
	for _, key := range snap.ScopeKeys {
		original[key] = true
	}
	done := 0
	for _, db := range r.Databases {
		if !original[db.targetKey()] {
			r.NewTargets = append(r.NewTargets, db.Env+" / "+db.InstanceName+" / "+db.DBName)
		} else if db.Landed {
			done++
		}
	}
	// Only preserve a proven completed release on a pure expansion. The live
	// numerator and denominator are never changed.
	if r.Plan == nil && len(r.NewTargets) > 0 && !r.Review && snap.Value == "已上线" && snap.Done == len(original) && done == len(original) {
		r.Auto = "已上线"
	}
}
