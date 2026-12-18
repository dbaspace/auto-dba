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
		if r.Change != nil {
			if r.ReadyToPublish && r.Change.Ready {
				return "待发布"
			}
			return "测试中"
		}
		return "未关联生产单"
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
	r.evidenceKey = releaseHash([]any{evidence, targets, r.Mapping, r.Auto, r.Intent, r.Reasons})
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
	if last == nil {
		return
	}
	if last.Kind == "status_override" {
		if last.Basis == r.evidenceKey {
			r.Override = last.Value
		} else {
			r.Review = true
			r.Auto = "待核实"
			r.Reasons = append(r.Reasons, "人工确认后工单、执行记录或目标已变化，请重新核实")
		}
	}
}

func (r releaseRow) status() string {
	if r.Override != "" {
		return r.Override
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
	if len(r.NewTargets) > 0 && !r.Review && snap.Value == "已上线" && snap.Done == len(original) && done == len(original) {
		r.Auto = "已上线"
	}
}
