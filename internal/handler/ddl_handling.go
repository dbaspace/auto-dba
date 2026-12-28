package handler

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"github.com/gin-gonic/gin"
)

const (
	transferredLabel = "已划转 · 原租户无需跟进"
	removedLabel     = "已移出版本管理"
	verifiedLabel    = "已核实库划转"
)

func (b *boardIndex) currentHandling() map[string]*store.DDLHandling {
	result := map[string]*store.DDLHandling{}
	for id, events := range b.history {
		for _, e := range events {
			v := e.Handling
			if v == nil || v.Original != e.TenantID {
				continue
			}
			switch v.Action {
			case "remove", "verify", "close":
				result[id] = v
			case "restore", "undo":
				delete(result, id)
			}
		}
	}
	return result
}

func separateRemoved(rows []releaseSide, active map[string]*store.DDLHandling) ([]releaseSide, []boardGroup) {
	if len(active) == 0 {
		return rows, nil
	}
	var normal []releaseSide
	var removed []boardGroup
	for _, s := range rows {
		v := active[s.issue.ID]
		if v != nil && v.Original == s.issue.TenantID && v.Action == "remove" {
			removed = append(removed, boardGroup{releaseGroup: releaseGroup{tests: []releaseSide{s}, sha: s.sha, sql: s.issue.SQLContent}, method: removedLabel})
		} else {
			normal = append(normal, s)
		}
	}
	return normal, removed
}

func (b *releaseBoard) filterRemoved(tid, ticket string, admin bool) {
	ticket = strings.TrimSpace(ticket)
	b.Data = slices.DeleteFunc(b.Data, func(r releaseRow) bool {
		return r.Removed && !(admin && !r.Restricted && tid == r.TenantID && ticket != "" && strings.EqualFold(ticket, r.TestTicketNo))
	})
}

func (r releaseRow) singleExecutedTest() bool {
	if r.Restricted || r.Kind != "test" || r.Referenced || len(r.TestTickets) != 1 || len(r.members) == 0 {
		return false
	}
	test, member := r.TestTickets[0], r.members[0]
	return test.TicketID == r.TestTicketID && !test.Restricted && test.Status == store.StatusExecuted &&
		member.Status == store.StatusExecuted && member.ID == r.TestTicketID && member.TenantID == r.TenantID
}

func (r releaseRow) handlingKey() string {
	return releaseHash([]any{r.TenantID, r.TestTicketID, r.evidenceKey, r.Auto, r.LogicalSHA, r.serviceIDs, r.mappedProduction, r.Override, r.leads})
}

func (r *releaseRow) applyHandling(v *store.DDLHandling, live bool) {
	if v == nil {
		return
	}
	r.handling = v
	if v.Action == "remove" {
		r.Removed = true
		r.Tracking = removedLabel
		return
	}
	if !live || !r.singleExecutedTest() || v.Version != r.members[0].CurrentVersionNo || v.Evidence != r.handlingKey() || r.activeLink || len(r.ProdTickets) > 0 || r.Change != nil || r.StatementTotal > 0 {
		r.Tracking = "划转依据已变化，请重新核实"
		return
	}
	r.Tracking = verifiedLabel
	if v.Action == "close" && len(r.leads) == 0 && r.Override == "" {
		r.Closed = true
		r.Tracking = transferredLabel
	}
}

type caseView struct {
	Executed  string   `json:"executed,omitempty"`
	Working   string   `json:"working"`
	Owners    string   `json:"owners"`
	Resources []string `json:"resources"`
	Actions   []string `json:"actions"`
	Notice    string   `json:"notice"`
	Basis     string   `json:"basis"`
}

func (b *releaseBoard) caseActions(r releaseRow, working string, o store.DDLOwnership, used bool) ([]string, string) {
	if !r.singleExecutedTest() || !r.serviceTenantActive || len(r.members) != 1 ||
		r.activeLink || r.Change != nil || r.StatementTotal > 0 || len(r.ProdTickets) > 0 || r.ProdDone > 0 ||
		r.Override != "" || used || b.blockedHistory[r.TestTicketID] {
		return nil, "存在生产关联、发布占用、变更组或人工结论，请先核对"
	}
	if o.Problem != "" {
		return nil, o.Problem
	}
	if len(o.Targets) == 0 {
		return nil, "缺少可核实的实际测试目标"
	}
	if r.members[0].CurrentVersionNo < 1 {
		if o.TransferredTest(r.TenantID, 0) {
			return nil, "历史单无版本号，已核对逐库成功记录。仅原租户内置 admin 可维护发布意图，不能据此办理划转或移出"
		}
		return nil, "历史单无版本号，无法核实划转或移出依据"
	}
	if r.Removed {
		if working != r.TenantID {
			return nil, "仅原租户内置 admin 可恢复"
		}
		if r.handling == nil || r.handling.Version != r.members[0].CurrentVersionNo || !o.SameRegistrations(r.handling.Ownership) {
			return nil, "登记库或版本已变化，需核实后恢复"
		}
		return []string{"restore"}, "按原发布意图和当前执行证据重算"
	}
	if r.Intent != "" && r.Intent != "已废弃" {
		return nil, "请先核实已有发布意图"
	}
	if o.Recipient != "" {
		if working != o.Recipient {
			return nil, "已找到库划转凭证，请在接收租户工作会话中核实"
		}
		if r.Closed {
			return []string{"undo"}, "已结束原租户跟踪，执行证据和原判断仍保留"
		}
		actions := []string{"verify"}
		if r.Tracking == verifiedLabel {
			actions = append(actions, "undo")
		}
		// A verified explicit production mapping may now be absent from the original tenant.
		mappedTransfer := slices.ContainsFunc(o.Targets, func(d store.DDLRegistration) bool { return d.Production && d.Owner == working && d.AuditID != "" }) && len(r.Reasons) == 1 && r.Reasons[0] == invalidProductionMapping
		if len(r.leads) > 0 || r.forceBlocked && !mappedTransfer || r.Intent != "" {
			return actions, "存在生产线索、范围冲突或特殊发布意图，只能核实划转"
		}
		return append(actions, "close"), "默认保留原租户待办。结束前须核实交接与所有差异"
	}
	if working != r.TenantID {
		return nil, "当前没有核实到库划转，切换工作租户不会改变原工单归属"
	}
	if len(r.leads) > 0 || r.forceBlocked || !b.historyOwned(r.members[0], r.TenantID) || slices.ContainsFunc(o.Targets, func(d store.DDLRegistration) bool { return d.Owner != r.TenantID || d.InstanceOwner != r.TenantID }) {
		return nil, "存在生产线索、目标冲突或归属变化，请先核实"
	}
	if !slices.Contains([]string{awaitingProdTicket, "待核实", testCompleted, "已废弃"}, r.Auto) {
		return nil, "当前状态不支持移出"
	}
	return []string{"remove"}, "仅适用于整张测试工单选错库，部分分库出错不能移出"
}

type caseRequest struct {
	Intent       string `json:"intent,omitempty"`
	Action       string `json:"action"`
	Basis        string `json:"basis"`
	Request      string `json:"request_id"`
	Reason       string `json:"reason"`
	Handoff      string `json:"handoff"`
	Difference   string `json:"difference"`
	Confirmed    bool   `json:"confirmed"`
	AllTargets   bool   `json:"all_targets"`
	EndConfirmed bool   `json:"end_confirmed"`
}

func (q *caseRequest) valid() bool {
	q.Reason = strings.TrimSpace(q.Reason)
	q.Difference = strings.TrimSpace(q.Difference)
	q.Handoff = strings.TrimSpace(q.Handoff)
	return q.Action != store.HistoricalIntent && q.Confirmed && q.AllTargets && len(q.Basis) == 64 && len(q.Request) >= 12 && len(q.Request) <= 100 && q.Reason != "" && len(q.Reason) <= 1000 && len(q.Difference) <= 1000 && len(q.Handoff) <= 1000 && !strings.ContainsRune(q.Request+q.Reason+q.Handoff+q.Difference, 0) &&
		(q.Action != "close" || q.EndConfirmed && q.Handoff != "" && q.Difference != "")
}

func (r releaseRow) handlingEvent(a store.TicketReviewActor, q caseRequest, o store.DDLOwnership) store.DDLEvent {
	v := &store.DDLHandling{Action: q.Action, ActorID: a.UserID, Working: a.TenantID, Original: r.TenantID, RequestID: q.Request, Digest: releaseHash([]any{q, a.UserID, a.TenantID, r.TenantID, r.TestTicketID}), PreviousIntent: r.Intent, Evidence: r.handlingKey(), Version: r.members[0].CurrentVersionNo, Ownership: o, Handoff: q.Handoff, Difference: q.Difference}
	e := store.DDLEvent{TenantID: r.TenantID, TestID: r.TestTicketID, Actor: a.Username, Kind: "transfer_review", Handling: v, Reason: q.Reason, Previous: r.status(), Tickets: []string{r.TestTicketNo}, Basis: q.Basis}
	switch q.Action {
	case store.HistoricalIntent:
		e.Kind, e.Value, e.Previous = "intent", q.Intent, r.Intent
		v.Evidence = r.intentEvidence()
	case "remove":
		e.Kind = "intent"
		e.Value = "已废弃"
	case "restore":
		e.Kind = "intent"
		v.PreviousIntent = r.handling.PreviousIntent
		e.Value = v.PreviousIntent
	case "verify":
		e.Value = verifiedLabel
	case "close":
		e.Value = transferredLabel
	case "undo":
		e.Value = "已撤销划转处理"
	}
	return e
}

func (h *TicketHandler) handleDDLCase(ctx context.Context, c *gin.Context, a store.TicketReviewActor, intent *releaseEditRequest) {
	tid, id := strings.TrimSpace(c.Query("tenant_id")), c.Param("id")
	if intent != nil {
		tid, id = a.TenantID, intent.Test
	}
	if !serviceSession(c) || !forceSession(c, true) || tid == "" || id == "" || tid != a.TenantID && !auditScope(h.Store, c) && !h.canViewPlatformWorkbench(c) {
		c.JSON(403, gin.H{"message": "请使用有权查看该工单的内置 admin 工作会话"})
		return
	}
	fail := func() {
		c.JSON(409, gin.H{"message": "权限、执行版本、登记库或发布依据已变化，请刷新后重新核实"})
	}
	write := c.Request.Method == http.MethodPost
	var q caseRequest
	if intent != nil {
		q = caseRequest{Action: store.HistoricalIntent, Intent: intent.Value, Request: intent.RequestID, Basis: intent.Basis, Reason: strings.TrimSpace(intent.Reason)}
	} else if write && (c.ShouldBindJSON(&q) != nil || !q.valid()) {
		c.JSON(400, gin.H{"message": "请确认全部执行目标，补全原因及交接依据"})
		return
	}
	rev, err := h.Store.BoardRevision(ctx, tid)
	if err != nil {
		fail()
		return
	}
	b, err := h.listReleaseGroups(ctx, boardAudience{Tenant: tid, Scope: tid, UserID: a.UserID, View: "history-repair"}, write, nil)
	if err != nil {
		fail()
		return
	}
	for _, r := range b.Data {
		if r.TenantID != tid || r.TestTicketID != id || !r.singleExecutedTest() {
			continue
		}
		t := r.members[0]
		if write {
			events, err := h.Store.DDLEvents(tid)
			if err != nil {
				fail()
				return
			}
			for _, e := range events {
				v := e.Handling
				if e.TestID == id && v != nil && v.ActorID == a.UserID && v.RequestID == q.Request {
					if v.Digest == releaseHash([]any{q, a.UserID, a.TenantID, tid, id}) && v.Working == a.TenantID {
						c.JSON(200, gin.H{"saved": true, "replayed": true})
					} else {
						fail()
					}
					return
				}
			}
		}
		if r.Removed && tid != a.TenantID {
			break
		}
		o, err := h.Store.DDLCaseOwnership(ctx, t, r.mappedProduction)
		if errors.Is(err, store.ErrServiceTarget) {
			o.Problem = store.ErrServiceTarget.Error()
		} else if err != nil {
			fail()
			return
		}
		work, err := h.Store.GetTenant(a.TenantID)
		if err != nil || work == nil || work.Status != store.TenantStatusActive {
			fail()
			return
		}
		used, err := h.Store.PublishedDDLTests(ctx, []string{id})
		if err != nil {
			fail()
			return
		}
		groupOf := h.tenantEnvGroup(tid)
		view := caseView{Executed: o.Executed, Working: work.Name, Owners: o.Summary(tid, a.TenantID, true)}
		for _, d := range o.Targets {
			side := "测试"
			if d.Production {
				side = "生产映射"
			}
			expected := ticketenv.CodeTest
			if d.Production {
				expected = ticketenv.CodeProd
			}
			if groupOf(&store.Instance{EnvID: d.Env, IDC: d.Env}) != expected {
				o.Problem = "原执行环境或生产映射的环境分组不符"
			}
			view.Resources = append(view.Resources, side+" · "+d.InstanceName+" / "+d.Name+" · "+d.OwnerName+"（实例属"+d.InstanceTenant+"）")
			if !strings.EqualFold(d.Engine, r.Engine) {
				o.Problem = "引擎与原工单不一致，需核实登记信息"
			}
		}
		if intent != nil {
			h.finishDDLIntent(ctx, c, a, b, r, o, used[id], rev, q, write)
			return
		}
		view.Actions, view.Notice = b.caseActions(r, a.TenantID, o, used[id])
		current, err := h.Store.BoardRevision(ctx, tid)
		if err != nil || current != rev {
			fail()
			return
		}
		view.Basis = releaseHash([]any{rev, r.Basis, id, tid, a, o, view.Actions, r.handlingKey()})
		if !write {
			c.JSON(200, view)
			return
		}
		if q.Basis != view.Basis || !slices.Contains(view.Actions, q.Action) {
			fail()
			return
		}
		e := r.handlingEvent(a, q, o)
		if err := h.Store.SaveDDLHandling(ctx, a, t, r.mappedProduction, rev, r.seq, e); err != nil {
			fail()
			return
		}
		c.JSON(200, gin.H{"saved": true})
		return
	}
	if intent != nil {
		c.JSON(409, gin.H{"message": "仅支持单张独立的已执行测试单，请先核对工单归组和生产关联"})
		return
	}
	c.JSON(404, gin.H{"message": "未找到可核实的历史测试单"})
}
