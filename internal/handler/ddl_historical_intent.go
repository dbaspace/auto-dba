package handler

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"github.com/gin-gonic/gin"
)

type intentPolicy struct {
	Ordinary bool     `json:"ordinary,omitempty"`
	Values   []string `json:"values,omitempty"`
	Notice   string   `json:"notice"`
	Basis    string   `json:"basis,omitempty"`
}

// The existing dialog checks only the selected ticket. Never use a supplied
// tenant, target ID or client-side admin flag to select an issue.
func (h *TicketHandler) previewDDLIntent(c *gin.Context) {
	if !h.canManageRelease(c) {
		c.JSON(403, gin.H{"message": "需要原租户管理权限"})
		return
	}
	tid, id := middleware.TenantID(c), c.Param("id")
	t, err := h.Store.GetIssueInTenant(id, tid)
	if err != nil || t == nil || t.TenantID != tid || t.IssueType != store.IssueTypeDDL || t.Status != store.StatusExecuted {
		c.JSON(400, gin.H{"message": "请选择已执行的测试 DDL"})
		return
	}
	inst, err := h.Store.GetInstance(t.InstanceID)
	if err != nil || inst == nil {
		c.JSON(400, gin.H{"message": "原测试实例不存在或无法读取"})
		return
	}
	if !h.checkDDLIntent(c, releaseEditRequest{Kind: "intent", Test: id}, t, inst, h.envGroupOf(c)(inst)) {
		c.JSON(200, intentPolicy{Ordinary: true})
	}
}

func historicalIntentAccess(c *gin.Context, db historyAuthority, original string) bool {
	a := middleware.ReviewActor(c)
	return serviceSession(c) && !a.Impersonating && a.TenantID == original && historyAdmin(c, db)
}

func intentTargetOwner(inst *store.Instance, db *store.Database, group string) (string, string) {
	if inst == nil {
		return "", "原测试实例不存在或无法读取"
	}
	if group != ticketenv.CodeTest {
		return "", "原实例不属于测试环境，无法设置发布意图"
	}
	owner := strings.TrimSpace(inst.TenantID)
	if db != nil && strings.TrimSpace(db.TenantID) != "" {
		owner = strings.TrimSpace(db.TenantID)
	}
	if owner == "" {
		return "", "测试库当前归属不明，请核对登记信息"
	}
	return owner, ""
}

// Return false solely for a normal, same-tenant write. Keep the original
// resource checks for mapping, linking, version and status changes.
func (h *TicketHandler) checkDDLIntent(c *gin.Context, req releaseEditRequest, t *store.Issue, inst *store.Instance, group string) bool {
	var db *store.Database
	if strings.TrimSpace(t.DBName) != "" {
		var err error
		db, err = h.Store.FindDatabase(t.InstanceID, t.DBName)
		if err != nil {
			c.JSON(409, gin.H{"message": "无法读取测试库归属，请刷新重试"})
			return true
		}
	}
	owner, problem := intentTargetOwner(inst, db, group)
	if problem != "" {
		c.JSON(400, gin.H{"message": problem})
		return true
	}
	if owner == t.TenantID {
		if req.Basis != "" || req.RequestID != "" {
			c.JSON(409, gin.H{"message": "库归属已变化，请刷新后重新核实"})
			return true
		}
		return false
	}
	if !historicalIntentAccess(c, h.Store, t.TenantID) {
		c.JSON(403, gin.H{"message": "测试库归属已变化，仅原租户内置 admin 可核实历史发布意图"})
		return true
	}
	if c.Request.Method == http.MethodPost && !req.validIntentPreview() {
		c.JSON(409, gin.H{"message": "缺少有效的历史单核验依据，请刷新页面后重新设置发布意图"})
		return true
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	h.handleDDLCase(ctx, c, middleware.ReviewActor(c), &req)
	return true
}

func (req releaseEditRequest) validIntentPreview() bool {
	return req.Kind == "intent" && len(req.Basis) == 64 && len(req.RequestID) >= 12 && len(req.RequestID) <= 100 &&
		!strings.ContainsRune(req.RequestID+req.Reason, 0) && strings.TrimSpace(req.Reason) != ""
}

// A review warning alone is not an active production claim. Check the same
// concrete conflicts both on submission and when projecting the saved intent.
func (r releaseRow) intentConflict() bool {
	return r.activeLink || r.Change != nil || r.StatementTotal > 0 || r.Plan != nil || r.Snapshot != nil ||
		len(r.ProdTickets) > 0 || r.ProdDone > 0 || len(r.leads) > 0 || r.forceBlocked
}

func (b *releaseBoard) historicalIntentPolicy(r releaseRow, o store.DDLOwnership, used bool) intentPolicy {
	switch {
	case !r.singleExecutedTest() || !r.serviceTenantActive:
		return intentPolicy{Notice: "仅支持原租户下单张已执行成功的测试 DDL"}
	case r.Removed || r.Closed || r.Override != "" || r.lastForced:
		return intentPolicy{Notice: "已有移出、交接结束或人工结论，请先核对原处理记录"}
	case len(r.members) != 1 || r.intentConflict() || used || b.blockedHistory[r.TestTicketID]:
		return intentPolicy{Notice: "存在生产关联、发布占用、变更组或待核实的目标冲突，不能设置发布意图"}
	case o.Problem != "":
		return intentPolicy{Notice: o.Problem}
	case !o.TransferredTest(r.TenantID, r.members[0].CurrentVersionNo):
		return intentPolicy{Notice: "缺少可核实的测试库划拨记录，请核对全部实际执行库"}
	}
	notice := "登记库已划转，仅调整原工单发布意图。保留原工单、执行记录及差异，不执行 SQL。"
	if r.members[0].CurrentVersionNo == 0 {
		notice = "无版本号，已核对原 SQL 和逐库执行记录。" + notice
	}
	return intentPolicy{Notice: notice, Values: store.HistoricalIntentValues(r.Intent)}
}

func (p *intentPolicy) bind(a store.TicketReviewActor, r releaseRow, o store.DDLOwnership, rev string) {
	if len(p.Values) > 0 {
		p.Basis = releaseHash([]any{store.HistoricalIntent, rev, a, r.TestTicketID, r.Basis, r.handlingKey(), o, p.Values})
	}
}

func (p intentPolicy) accepts(q caseRequest) bool {
	return p.Basis != "" && q.Action == store.HistoricalIntent && q.Basis == p.Basis && slices.Contains(p.Values, q.Intent)
}

func (h *TicketHandler) finishDDLIntent(ctx context.Context, c *gin.Context, a store.TicketReviewActor, b *releaseBoard, r releaseRow, o store.DDLOwnership, used bool, rev string, q caseRequest, write bool) {
	policy := b.historicalIntentPolicy(r, o, used)
	now, err := h.Store.BoardRevision(ctx, r.TenantID)
	if err != nil || now != rev {
		c.JSON(409, gin.H{"message": "工单或登记信息已变化，请重新核实"})
		return
	}
	policy.bind(a, r, o, rev)
	if !write {
		c.JSON(200, policy)
		return
	}
	if len(policy.Values) == 0 {
		c.JSON(409, gin.H{"message": policy.Notice})
		return
	}
	if !policy.accepts(q) {
		c.JSON(409, gin.H{"message": "核验依据已变化或意图不可选，请重新打开弹窗"})
		return
	}
	e := r.handlingEvent(a, q, o)
	if err := h.Store.SaveDDLHandling(ctx, a, r.members[0], r.mappedProduction, rev, r.seq, e); err != nil {
		c.JSON(409, gin.H{"message": "保存未确认，请刷新核对权限、库归属及发布占用"})
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

// Ordinary intent changes and restored records retain their original status
// precedence. Only the current explicit historical decision is projected.
func (b *boardIndex) historicalIntents() map[string]*store.DDLHandling {
	result := make(map[string]*store.DDLHandling)
	for id, events := range b.history {
		for _, e := range events {
			if e.Kind != "intent" {
				continue
			}
			delete(result, id)
			if v := e.Handling; v != nil && v.Action == store.HistoricalIntent && v.Original == e.TenantID && e.Value != "" {
				result[id] = v
			}
		}
	}
	return result
}

func (r releaseRow) intentEvidence() string {
	t := r.members[0]
	return releaseHash([]any{t.ID, t.TenantID, t.CurrentVersionNo, t.DatabaseID, t.InstanceID, t.DBName, t.NeedRollback, r.sqlKey, r.LogicalSHA, r.mappedProduction})
}

func (r *releaseRow) applyHistoricalIntent(v *store.DDLHandling, live bool) {
	if v == nil || r.Intent == "" || r.Removed || r.Closed || r.Override != "" || len(r.ProdTickets) > 0 {
		return
	}
	// Preserve the original automatic judgment and all SQL warnings.
	base := *r
	base.Intent = ""
	r.Auto = base.automaticStatus()
	if !live || !r.serviceTenantActive || !r.singleExecutedTest() || len(r.members) != 1 ||
		v.Evidence != r.intentEvidence() || r.intentConflict() {
		r.IntentStatus = "待核实"
		r.Review = true
		r.Completeness = "待核实"
		r.LinkState = "关联待确认"
		r.CompletenessReason = "历史发布意图的依据已变化，请核对当前归属与生产记录"
		r.Reasons = append(r.Reasons, r.CompletenessReason)
		return
	}
	r.IntentStatus = r.Intent
	if r.Intent == "暂缓" && r.Completeness == "完整" {
		r.Completeness, r.CompletenessReason = "不完整", "发布已暂缓，仍需跟进生产范围和发布安排"
		r.LinkState = "未关联生产"
	}
}
