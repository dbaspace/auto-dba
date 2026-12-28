package handler

import (
	"errors"
	"slices"
	"strings"

	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func changeKey(s releaseSide) string {
	t := s.issue
	return store.ChangeFingerprint(t.SQLContent, t.InstanceID, t.DBName, t.NeedRollback, t.BizServiceID, t.CurrentVersionNo)
}
func (b *boardIndex) explicitGroups(rows []releaseSide, changes []store.DDLChange) ([]boardGroup, []releaseSide) {
	var groups []boardGroup
	used := map[string]bool{}
	for _, change := range changes {
		g := boardGroup{method: "变更组", change: &change}
		for _, id := range append(slices.Clone(change.Tests), change.Prods...) {
			s, ok := b.byID[id]
			if !ok || s.issue.TenantID != change.Tenant {
				g.flag("关联工单不可用，请核对变更组")
				continue
			}
			test := slices.Contains(change.Tests, id)
			if test && s.group != ticketenv.CodeTest || !test && s.group != ticketenv.CodeProd {
				g.flag("工单环境已变化，请核实")
			}
			if len(change.Prods) > 0 && (s.fingerprint != change.Frozen[id] || test && !executedTest(s) && change.Dispositions[id] == "") {
				g.flag("发布后工单版本或目标已变化，请重新核实")
			}
			if test {
				g.tests = append(g.tests, s)
			} else {
				g.prods = append(g.prods, s)
			}
		}
		if len(g.tests) == 0 {
			continue
		}
		for _, s := range append(slices.Clone(g.tests), g.prods...) {
			used[s.issue.ID] = true
		}
		g.sha = g.tests[0].sha
		g.explicit = true
		g.confirmed = !g.review && len(g.prods) > 0
		groups = append(groups, g)
	}
	remaining := slices.DeleteFunc(slices.Clone(rows), func(s releaseSide) bool { return used[s.issue.ID] })
	return groups, remaining
}
func (r *releaseRow) setChange(g boardGroup) {
	ch := g.change
	if ch == nil {
		return
	}
	r.Change = ch
	r.ChangeInstance = g.tests[0].issue.InstanceID
	r.ChangeServices = g.tests[0].issue.BizServiceID
	r.ReadyToPublish = true
	for _, t := range g.tests {
		if ch.Dispositions[t.issue.ID] == "" && !executedTest(t) {
			r.ReadyToPublish = false
		}
	}
	for _, db := range r.Databases {
		if db.Landed && slices.Contains(ch.Targets, db.RegisteredID) {
			r.PlannedDone++
		}
	}
	if len(ch.Targets) > 0 {
		for _, id := range ch.Targets {
			if !slices.ContainsFunc(r.Databases, func(db releaseDB) bool { return db.RegisteredID == id }) {
				r.Review = true
				r.Reasons = append(r.Reasons, "计划内生产库映射已变化，请核实")
				break
			}
		}
	}
}
func newChange(name, tenant string) store.DDLChange {
	return store.DDLChange{ID: "DDL-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12], Tenant: tenant, Name: strings.TrimSpace(name), Frozen: map[string]string{}}
}
func (h *TicketHandler) changeFor(c *gin.Context, id string, rev int) (store.DDLChange, error) {
	tid := middleware.TenantID(c)
	if tid == "" || !h.changeSession(c) {
		return store.DDLChange{}, store.ErrChangeConflict
	}
	groups, err := h.Store.DDLChanges(tid)
	if err != nil {
		return store.DDLChange{}, err
	}
	for _, g := range groups {
		if g.ID == id && g.Revision == rev {
			return g, nil
		}
	}
	return store.DDLChange{}, store.ErrChangeConflict
}
func (h *TicketHandler) prepareChange(c *gin.Context, it *store.Issue, req ticketSubmitReq) error {
	if req.ChangeID == "" && req.ChangeName == "" {
		return nil
	}
	tid := middleware.TenantID(c)
	if it.IssueType != store.IssueTypeDDL || tid == "" || tid != it.TenantID || !h.changeSession(c) || resourceTenantID(h.Store, it.InstanceID, it.DBName) != tid {
		return store.ErrChangeConflict
	}
	inst, err := h.Store.GetInstance(it.InstanceID)
	if err != nil || inst == nil {
		return store.ErrChangeConflict
	}
	group := h.tenantEnvGroup(tid)
	production := it.ReleaseSource != ""
	if !production && group(inst) != ticketenv.CodeTest || production && group(inst) != ticketenv.CodeProd {
		return errors.New("请核对变更组的测试或生产环境")
	}
	g := newChange(req.ChangeName, tid)
	reason := "新建测试变更"
	if req.ChangeID != "" {
		g, err = h.changeFor(c, req.ChangeID, req.ChangeRevision)
		if err != nil {
			return err
		}
		anchor, err := h.Store.GetIssueInTenant(g.Tests[0], tid)
		if err != nil || anchor == nil || (!h.changeAdmin(c) && anchor.Submitter != it.Submitter) {
			return store.ErrChangeConflict
		}
		if ddlsvc.NormalizeServiceSet(anchor.BizServiceID) != ddlsvc.NormalizeServiceSet(it.BizServiceID) {
			return errors.New("关联服务与变更组不一致")
		}
		if production {
			if g.Tests[0] != it.ReleaseSource {
				return store.ErrChangeConflict
			}
			reason = strings.TrimSpace(req.ChangeReason)
			if reason == "" || len(reason) > 1000 {
				return errors.New("请说明本次发布的合并依据")
			}
			board, err := h.buildReleaseBoard(c.Request.Context(), tid, "", g.Tests[0])
			if err != nil || len(board.Data) != 1 {
				return store.ErrChangeConflict
			}
			r := board.Data[0]
			if r.Change == nil || r.Change.Revision != g.Revision || !r.ReadyToPublish || r.Review {
				return store.ErrChangeConflict
			}
			if len(g.Prods) == 0 {
				g.Frozen = map[string]string{}
				for _, m := range r.members {
					g.Frozen[m.ID] = r.fingerprints[m.ID]
				}
				g.Targets = slices.Clone(req.ChangeTargets)
				g.Remaining = strings.TrimSpace(req.ChangeRemaining)
				if len(g.Remaining) > 1000 {
					return errors.New("待发布内容说明过长")
				}
			} else if len(g.Prods) > 0 {
				for _, p := range r.ProdTickets {
					if p.Status != store.StatusFailed && p.Status != store.StatusRejected && p.Status != store.StatusCanceled && r.textKeys[p.TicketID] != boardTextKey(it.SQLContent) {
						return errors.New("同一批次的生产 SQL 必须一致")
					}
				}
			}
			seen := map[string]bool{}
			selected := false
			for _, id := range g.Targets {
				if id == "" || seen[id] {
					return store.ErrChangeConflict
				}
				seen[id] = true
				found := false
				for _, db := range r.Databases {
					if db.RegisteredID == id {
						found = true
						if db.InstanceID == it.InstanceID && db.DBName == it.DBName {
							selected = true
						}
					}
				}
				if !found {
					return store.ErrChangeConflict
				}
			}
			if !selected {
				return errors.New("请确认本次发布范围并包含当前生产库")
			}
		} else {
			if it.InstanceID != anchor.InstanceID || it.DBName != anchor.DBName || releaseTargetKey(store.ReleaseDDL{DBName: it.DBName, NeedRollback: it.NeedRollback}) != releaseTargetKey(store.ReleaseDDL{DBName: anchor.DBName, NeedRollback: anchor.NeedRollback}) {
				return errors.New("测试库或分库规则与变更组不一致")
			}
			reason = "继续测试变更"
			if len(g.Prods) > 0 {
				prev := g.ID
				g = newChange(g.Name, tid)
				g.Previous = prev
				reason = "继续测试，新建发布批次 " + prev
			}
		}
	} else if production || g.Name == "" || len(g.Name) > 240 {
		return errors.New("请检查变更名称或发布批次")
	}
	it.ChangeEdit = &store.DDLChangeEdit{Change: g, Reason: reason, Actor: it.Submitter, Production: production}
	return nil
}
func latestChange(g boardGroup) releaseSide {
	latest := g.tests[0]
	for _, set := range [][]releaseSide{g.tests, g.prods} {
		for _, s := range set {
			if earlierRelease(latest, s) {
				latest = s
			}
		}
	}
	return latest
}

// Explicit historical associations require a preview of the exact versions.
// A changed candidate set invalidates the confirmation.
func (h *TicketHandler) EditDDLChange(c *gin.Context) {
	var req struct {
		ID, Name, Reason, Action, Basis string
		Revision                        int
		Tests, Prods                    []string
		Dispositions                    map[string]string
	}
	tid := middleware.TenantID(c)
	fail := func(s string) { c.JSON(400, gin.H{"message": s}) }
	admin := h.changeAdmin(c)
	if c.ShouldBindJSON(&req) != nil || len(req.Tests)+len(req.Prods) > 100 || len(req.Name) > 240 || len(req.Reason) > 1000 {
		fail("请检查工单和变更信息")
		return
	}
	if !admin && (req.ID == "" || req.Action != "ready" || middleware.Username(c) == "") {
		c.JSON(403, gin.H{"message": "需要当前租户变更管理权限"})
		return
	}
	if req.ID != "" && req.Action != "ready" && req.Action != "remove" && req.Action != "attach" {
		fail("无效的变更操作")
		return
	}
	g := newChange(req.Name, tid)
	if req.ID != "" {
		old, err := h.changeFor(c, req.ID, req.Revision)
		if err != nil {
			fail("变更组已更新，请刷新")
			return
		}
		g = old
		if req.Action != "remove" {
			if len(g.Prods) > 0 {
				fail("已发布批次不能修改成员")
				return
			}
			if req.Action == "attach" {
				if len(req.Prods) == 0 {
					fail("请填写生产工单号")
					return
				}
			} else {
				g.Ready = true
				g.Dispositions = req.Dispositions
			}
		}
	} else {
		if g.Name == "" || len(req.Tests) == 0 || req.Action != "merge" {
			fail("请输入变更名称和测试工单")
			return
		}
		g.Dispositions = req.Dispositions
	}
	if strings.TrimSpace(req.Reason) == "" {
		fail("请填写原因")
		return
	}
	edit := store.DDLChangeEdit{Actor: middleware.Username(c), Reason: req.Reason, Remove: req.Action == "remove"}
	if !edit.Remove {
		board, err := h.buildReleaseBoard(c.Request.Context(), tid, "", "")
		if err != nil {
			fail("获取工单失败")
			return
		}
		byNo := map[string]store.ReleaseDDL{}
		for _, row := range board.Data {
			if row.Removed {
				continue
			}
			for _, m := range row.members {
				byNo[m.TicketNo] = m
			}
		}
		if req.ID == "" {
			for _, n := range req.Tests {
				g.Tests = append(g.Tests, byNo[n].ID)
			}
		}
		if req.ID == "" || req.Action == "attach" {
			for _, n := range req.Prods {
				g.Prods = append(g.Prods, byNo[n].ID)
			}
		}
		if len(g.Tests) == 0 {
			fail("请选择测试工单")
			return
		}
		all := append(slices.Clone(g.Tests), g.Prods...)
		seen := map[string]bool{}
		var anchor *store.Issue
		var preview []map[string]string
		var expected []string
		var finalSQL string
		group := h.tenantEnvGroup(tid)
		active := 0
		for i, id := range all {
			if id == "" || seen[id] {
				fail("工单不存在或重复")
				return
			}
			seen[id] = true
			it, err := h.Store.GetIssueInTenant(id, tid)
			if err != nil || it == nil || (!admin && it.Submitter != middleware.Username(c)) || it.TenantID != tid || it.IssueType != store.IssueTypeDDL || resourceTenantID(h.Store, it.InstanceID, it.DBName) != tid {
				fail("工单或数据库不属于当前租户")
				return
			}
			inst, err := h.Store.GetInstance(it.InstanceID)
			if err != nil || inst == nil {
				fail("实例失效")
				return
			}
			if i == 0 {
				if it.Status != store.StatusExecuted {
					fail("首张测试工单必须已执行")
					return
				}
				anchor = it
			}
			if ddlsvc.NormalizeServiceSet(it.BizServiceID) != ddlsvc.NormalizeServiceSet(anchor.BizServiceID) {
				fail("工单服务不一致")
				return
			}
			if i < len(g.Tests) {
				d := g.Dispositions[id]
				if d != "" && d != "已替代" && d != "已抵消" && d != "仅测试" {
					fail("无效的处理方式")
					return
				}
				if d == "" {
					active++
				}
				if group(inst) != ticketenv.CodeTest || it.Status != store.StatusExecuted && d == "" || it.InstanceID != anchor.InstanceID || it.DBName != anchor.DBName || releaseTargetKey(store.ReleaseDDL{DBName: it.DBName, NeedRollback: it.NeedRollback}) != releaseTargetKey(store.ReleaseDDL{DBName: anchor.DBName, NeedRollback: anchor.NeedRollback}) {
					fail("请选择同一测试库、相同分库规则下的已执行工单")
					return
				}
			} else {
				if group(inst) != ticketenv.CodeProd || it.Status != store.StatusExecuted && it.Status != store.StatusFailed {
					fail("请选择已执行或失败的生产单")
					return
				}
				if it.Status == store.StatusExecuted {
					if finalSQL != "" && !sameDDLText(finalSQL, it.SQLContent) {
						fail("不同生产 SQL 请分批核实")
						return
					}
					finalSQL = it.SQLContent
				}
				target := ""
				for _, r := range board.Data {
					if slices.ContainsFunc(r.TestTickets, func(t prodTicket) bool { return t.TicketID == anchor.ID }) {
						for _, db := range r.Databases {
							if db.InstanceID == it.InstanceID && db.DBName == it.DBName {
								target = db.RegisteredID
							}
						}
					}
				}
				if target == "" {
					fail("生产目标未匹配，请先维护生产库映射")
					return
				}
				if !slices.Contains(g.Targets, target) {
					g.Targets = append(g.Targets, target)
				}
			}
			fingerprint := store.ChangeFingerprint(it.SQLContent, it.InstanceID, it.DBName, it.NeedRollback, it.BizServiceID, it.CurrentVersionNo)
			if len(g.Prods) > 0 {
				if g.Frozen == nil {
					g.Frozen = map[string]string{}
				}
				g.Frozen[id] = fingerprint
			}
			expected = append(expected, fingerprint, it.Status)
			preview = append(preview, map[string]string{"ticket": it.TicketNo, "sql": it.SQLContent, "db": it.DBName, "status": it.Status})
		}
		if active == 0 {
			fail("需保留至少一张测试单")
			return
		}
		for id := range g.Dispositions {
			if !slices.Contains(g.Tests, id) {
				fail("非本组测试单")
				return
			}
		}
		basis := releaseHash([]any{expected, all, g.Targets, g.Dispositions, req.Revision, req.Reason, g.Name, g.Ready})
		if req.Basis == "" {
			c.JSON(200, gin.H{"preview": preview, "basis": basis})
			return
		}
		if req.Basis != basis {
			fail("预览已失效，请重新核对")
			return
		}
	}
	edit.Change = g
	if err := h.Store.SaveDDLChange(edit); err != nil {
		c.JSON(409, gin.H{"message": "工单已归组或记录已变化，请刷新"})
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

// Scope change maintenance separately from global release corrections.
func (h *TicketHandler) changeSession(c *gin.Context) bool {
	if middleware.TenantID(c) == "" {
		return false
	}
	if !middleware.IsImpersonating(c) {
		return true
	}
	ok, err := h.Store.UserIsPlatformAdmin(middleware.UserID(c))
	return err == nil && ok
}
func (h *TicketHandler) changeAdmin(c *gin.Context) bool {
	return h.changeSession(c) && (middleware.IsImpersonating(c) || h.canManageRelease(c))
}
