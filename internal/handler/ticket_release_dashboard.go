package handler

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"auto-dba/internal/cdc"
	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"auto-dba/internal/ticketver"
	"github.com/gin-gonic/gin"
)

// 页面采用更保守的匹配。原有逻辑 SHA 忽略字面量大小写，不能单独证明 SQL 一致。
func sameDDLText(a, b string) bool {
	clean := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }
	return clean(a) == clean(b)
}

type releaseTarget struct {
	Env      string `json:"env"`
	ID       string `json:"id"`
	Instance string `json:"instance"`
	Name     string `json:"name"`
	DB       string `json:"db"`
	Engine   string `json:"engine"`
	Tenant   string `json:"-"`
}
type boardIndex struct {
	independent   map[string]bool
	logical       map[string][]string
	targetBuckets map[[2]string][]releaseTarget

	fetchSQL func([]string) (map[string]string, error)
	err      error
	targets  []releaseTarget
	byID     map[string]releaseSide
	mappings map[string][]string
	history  map[string][]store.DDLEvent
	links    map[string]map[string]bool
}

func mapKey(s releaseSide) string {
	raw, _ := json.Marshal([4]string{s.issue.TenantID, s.engine, s.issue.InstanceID, s.issue.DBName})
	return string(raw)
}
func newBoardIndex(rows []releaseSide, targets []releaseTarget, events []store.DDLEvent) *boardIndex {
	b := &boardIndex{independent: map[string]bool{}, targets: targets, byID: map[string]releaseSide{}, mappings: map[string][]string{}, history: map[string][]store.DDLEvent{}, links: map[string]map[string]bool{}}
	for _, s := range rows {
		b.byID[s.issue.ID] = s
	}
	for _, e := range events {
		if e.Kind == "map" && e.Source != "" {
			var parts [4]string
			if json.Unmarshal([]byte(e.Source), &parts) == nil && parts[0] == e.TenantID {
				b.mappings[e.Source] = e.Targets
			}
		}
		t := b.byID[e.TestID]
		if t.issue.TenantID != e.TenantID || e.TenantID == "" {
			continue
		}
		b.history[e.TestID] = append(b.history[e.TestID], e)
		switch e.Kind {
		case "match_decision":
			b.independent[e.TestID] = true
		case "change_remove":
			for _, id := range e.Tickets {
				if b.byID[id].group == ticketenv.CodeProd && b.byID[id].issue.TenantID == e.TenantID {
					b.independent[id] = true
				}
			}
		case "map":
			if e.Source == "" {
				b.mappings[mapKey(t)] = e.Targets
			}
		case "link", "unlink", "create":
			if b.links[e.TestID] == nil {
				b.links[e.TestID] = map[string]bool{}
			}
			b.links[e.TestID][e.ProdID] = e.Kind != "unlink"
		}
	}
	return b
}

func boardPrefix(s releaseSide) (string, bool) {
	var extra struct {
		Shard  bool   `json:"shard_db"`
		Prefix string `json:"shard_db_prefix"`
	}
	_ = json.Unmarshal([]byte(s.issue.NeedRollback), &extra)
	if !extra.Shard {
		return "", false
	}
	return strings.TrimSpace(extra.Prefix), true
}
func targetMatches(t releaseTarget, s releaseSide) bool {
	if t.Tenant == "" || t.Tenant != s.issue.TenantID || t.Engine != s.engine {
		return false
	}
	name := strings.TrimSpace(t.DB)
	if prefix, shard := boardPrefix(s); shard {
		return prefix != "" && strings.HasPrefix(strings.ToLower(name), strings.ToLower(prefix))
	}
	return name != "" && strings.EqualFold(name, strings.TrimSpace(s.issue.DBName))
}
func coversTarget(s releaseSide, t releaseTarget) bool {
	if !targetMatches(t, s) {
		return false
	}
	for _, id := range ddlDataSourceIDs(s.issue.NeedRollback, s.issue.InstanceID) {
		if id == t.Instance {
			return true
		}
	}
	return false
}
func (b *boardIndex) targetsFor(s releaseSide) []releaseTarget {
	if b.targetBuckets == nil {
		return b.targets
	}
	return b.targetBuckets[[2]string{s.issue.TenantID, s.engine}]
}

const invalidProductionMapping = "生产库映射已失效，请重新选择目标"

func (b *boardIndex) scope(t releaseSide, prods []releaseSide) ([]prodDB, string) {
	targets, problem := b.scopeTargets(t, prods)
	var out []prodDB
	for _, db := range targets {
		out = append(out, prodDB{InstanceID: db.Instance, InstName: db.Name, DBName: db.DB})
	}
	return out, problem
}

// Preserve registration and environment identity for submission previews.
func (b *boardIndex) scopeTargets(t releaseSide, prods []releaseSide) ([]releaseTarget, string) {
	return b.releaseTargets(t, prods, nil)
}

// Legacy estimates retain their original prefix behavior. In mixed groups
// only count numeric shards, never similarly named ancillary databases.
func (b *boardIndex) releaseTargets(t releaseSide, prods []releaseSide, current *store.DDLEvent) ([]releaseTarget, string) {
	if current != nil && current.Publication == nil {
		return nil, errScopeChanged.Error()
	}
	mixed := (current != nil && current.Publication.MixedBasis != "") || slices.ContainsFunc(b.history[t.issue.ID], func(e store.DDLEvent) bool {
		return e.Kind == store.PublicationKind && e.Publication != nil && e.Publication.MixedBasis != ""
	})
	matches := func(db releaseTarget, s releaseSide) bool {
		if mixed {
			if prefix, shard := boardPrefix(s); shard {
				return db.Tenant == s.issue.TenantID && db.Engine == s.engine && cdc.MatchNumericShardName(db.DB, prefix)
			}
		}
		return targetMatches(db, s)
	}
	selected := map[string]bool{}
	mapping := b.mappings[mapKey(t)]
	if ids, ok := b.logical[mapKey(t)]; ok && len(mapping) == 0 {
		if len(ids) == 0 {
			return nil, "逻辑库尚未绑定生产库"
		}
		mapping = ids
	}
	if prefix, shard := boardPrefix(t); len(mapping) == 0 && shard && (prefix == "" || prefix == t.issue.DBName) {
		mapping = traceScopeTargets(t, b.history[t.issue.ID], current)
		if len(mapping) == 0 && prefix == "" {
			return nil, "分库规则不完整，请核对分库前缀"
		}
	}
	for _, id := range mapping {
		selected[id] = true
	}
	var out []releaseTarget
	seen := map[string]string{}
	found := 0
	for _, db := range b.targetsFor(t) {
		if db.Tenant == "" || db.Tenant != t.issue.TenantID || db.Engine != t.engine {
			continue
		}
		if len(selected) > 0 {
			if !selected[db.ID] {
				continue
			}
			found++
		} else if !matches(db, t) {
			linked := false
			for _, p := range prods {
				if matches(db, p) && slices.Contains(ddlDataSourceIDs(p.issue.NeedRollback, p.issue.InstanceID), db.Instance) {
					linked = true
					break
				}
			}
			if !linked {
				continue
			}
		}
		key := landKey(db.Instance, db.DB)
		if old, ok := seen[key]; ok {
			if old != db.DB {
				return nil, "同一实例有多个大小写相近的库，请明确映射"
			}
			continue
		}
		seen[key] = db.DB
		out = append(out, db)
	}
	if found != len(selected) {
		return out, invalidProductionMapping
	}
	return out, ""
}

func (b *boardIndex) compatible(t, p releaseSide) bool {
	if t.issue.TenantID == "" || t.issue.TenantID != p.issue.TenantID || t.engine != p.engine {
		return false
	}
	ids := b.mappings[mapKey(t)]
	if logical, ok := b.logical[mapKey(t)]; ok && len(ids) == 0 {
		if len(logical) == 0 {
			return false
		}
		ids = logical
	}
	if len(ids) == 0 {
		tp, ts := boardPrefix(t)
		pp, ps := boardPrefix(p)
		if ts || ps {
			return ts && ps && tp != "" && strings.EqualFold(tp, pp) && releaseTargetKey(t.issue) == releaseTargetKey(p.issue)
		}
		return t.issue.DBName != "" && strings.EqualFold(strings.TrimSpace(t.issue.DBName), strings.TrimSpace(p.issue.DBName)) && releaseTargetKey(t.issue) == releaseTargetKey(p.issue)
	}
	for _, db := range b.targetsFor(t) {
		if !coversTarget(p, db) {
			continue
		}
		for _, id := range ids {
			if id == db.ID {
				return true
			}
		}
	}
	return false
}

func boardJoinKey(s releaseSide) string {
	name := strings.ToLower(strings.TrimSpace(s.issue.DBName))
	if prefix, shard := boardPrefix(s); shard && prefix != "" {
		name = ""
	}
	return s.issue.TenantID + "\x00" + name + "\x00" + releaseJoinKey(s)
}

type boardGroup struct {
	links  []store.DDLEvent
	change *store.DDLChange
	releaseGroup
	method          string
	ambiguous       []string
	review          bool
	pendingMismatch bool
	reasons         []string
}

// 分租户、目标、服务集处理多单拼接。重复提交保留为独立记录，不按 SHA 吞掉。
func (b *boardIndex) groups(rows []releaseSide) []boardGroup {
	var out []boardGroup
	pools := map[string][]releaseSide{}
	used := map[string]bool{}
	var prods []releaseSide
	bySHA := map[[3]string][]releaseSide{}
	for _, p := range rows {
		if p.group == ticketenv.CodeProd {
			prods = append(prods, p)
			key := [3]string{p.issue.TenantID, p.engine, p.sha}
			if !b.independent[p.issue.ID] {
				bySHA[key] = append(bySHA[key], p)
			}
		}
	}
	for _, t := range rows {
		if !executedTest(t) {
			continue
		}
		g := boardGroup{releaseGroup: releaseGroup{tests: []releaseSide{t}, sha: t.sha, sql: t.issue.SQLContent}, method: "未匹配"}
		manual := b.links[t.issue.ID]
		for id, on := range manual {
			if on && b.byID[id].group != ticketenv.CodeProd {
				g.flag("已关联的生产单不在当前可核对范围")
			}
		}
		candidates := bySHA[[3]string{t.issue.TenantID, t.engine, t.sha}]
		if len(manual) > 0 {
			candidates = prods
		}
		for _, p := range candidates {
			if t.issue.TenantID != p.issue.TenantID || t.engine != p.engine {
				continue
			}
			if on, ok := manual[p.issue.ID]; ok {
				if on {
					g.method = "明确关联"
					g.prods = append(g.prods, p)
					if !groupMatchesSQL(g.releaseGroup, p) || t.sha != p.sha {
						g.flag("测试与生产 SQL 或分库规则不一致，请对比工单")
					}
				}
				continue
			}
			if b.independent[p.issue.ID] || t.sha != p.sha || !b.compatible(t, p) {
				continue
			}
			a, c := ddlsvc.NormalizeServiceSet(t.issue.BizServiceID), ddlsvc.NormalizeServiceSet(p.issue.BizServiceID)
			if a != "" && c != "" && a != c {
				continue
			}
			if !groupMatchesSQL(g.releaseGroup, p) {
				// An in-flight candidate must not be treated as an offline release.
				switch p.issue.Status {
				case store.StatusPending, store.StatusApproved, store.StatusRunning, store.StatusScheduled, store.StatusPaused:
					g.pendingMismatch = true
				}
				g.flag("测试与生产 SQL 或分库规则不一致，请对比工单")
				continue
			}
			g.prods = append(g.prods, p)
			if g.method != "明确关联" {
				g.method = "自动匹配"
			}
		}
		_, logical := b.logical[mapKey(t)]
		if logical || len(g.prods) > 0 || len(manual) > 0 || len(b.mappings[mapKey(t)]) > 0 || g.review {
			for _, p := range g.prods {
				used[p.issue.ID] = true
			}
			out = append(out, g)
		} else {
			k := boardJoinKey(t)
			pools[k] = append(pools[k], t)
		}
	}
	for _, p := range prods {
		k := boardJoinKey(p)
		if !b.independent[p.issue.ID] && !used[p.issue.ID] && len(pools[k]) > 0 {
			pools[k] = append(pools[k], p)
		}
	}
	for _, pool := range pools {
		seen := map[string]bool{}
		canJoin := len(pool) <= 64
		hasProd := false
		for _, s := range pool {
			if !executedTest(s) {
				hasProd = true
				continue
			}
			if seen[s.sha] || s.issue.DBName == "" || s.issue.TenantID == "" {
				canJoin = false
			}
			seen[s.sha] = true
		}
		if !canJoin || !hasProd {
			for _, s := range pool {
				if executedTest(s) {
					r := boardGroup{releaseGroup: releaseGroup{tests: []releaseSide{s}, sha: s.sha, sql: s.issue.SQLContent}, method: "未匹配"}
					if hasProd && !canJoin {
						r.flag("候选重复或超出合并上限，请明确关联")
					}
					out = append(out, r)
				}
			}
			continue
		}
		if b.fetchSQL != nil {
			ids := make([]string, 0, len(pool))
			for _, s := range pool {
				ids = append(ids, s.issue.ID)
			}
			scripts, err := b.fetchSQL(ids)
			if err != nil {
				b.err = err
				return nil
			}
			for i := range pool {
				pool[i].issue.SQLContent = scripts[pool[i].issue.ID]
			}
		}
		for _, g := range assembleReleaseGroups(pool) {
			r := boardGroup{releaseGroup: g, method: "未匹配"}
			if len(g.prods) > 0 {
				r.method = "合并匹配"
				for _, p := range g.prods {
					if !sameDDLText(g.sql, p.issue.SQLContent) {
						r.flag("合并测试 SQL 与生产 SQL 不一致")
					}
				}
			}
			out = append(out, r)
		}
	}
	// 一张生产单对应多个独立测试候选时，不把多条记录同时判为已上线。
	counts := map[string]int{}
	for _, g := range out {
		for _, p := range g.prods {
			counts[p.issue.ID]++
		}
	}
	for i, g := range out {
		for _, p := range g.prods {
			if counts[p.issue.ID] > 1 && !b.links[g.tests[0].issue.ID][p.issue.ID] {
				out[i].ambiguous = append(out[i].ambiguous, p.issue.ID)
				out[i].flag("同一生产工单匹配多条测试变更，请明确关联")
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return earlierRelease(out[j].tests[0], out[i].tests[0]) })
	return out
}

func (g *boardGroup) flag(reason string) {
	g.review = true
	for _, r := range g.reasons {
		if r == reason {
			return
		}
	}
	g.reasons = append(g.reasons, reason)
}

func (h *TicketHandler) canManageRelease(c *gin.Context) bool {
	if middleware.TenantID(c) == "" || auditScope(h.Store, c) {
		return false
	}
	if middleware.IsAdminRole(middleware.Role(c)) {
		return true
	}
	ok, err := h.Store.UserIsAdmin(middleware.UserID(c))
	return err == nil && ok
}

func (h *TicketHandler) canCorrectRelease(c *gin.Context) bool {
	tid := middleware.TenantID(c)
	if tid == "" || auditScope(h.Store, c) || middleware.UserID(c) == "" {
		return false
	}
	ok, err := h.Store.UserHasURNInTenant(middleware.UserID(c), tid, store.URNReleaseCorrect)
	return err == nil && ok
}

// Both legacy write kinds must pass this check, even with the correction URN.
func prepareOrdinaryCorrection(row *releaseRow, req releaseEditRequest, e *store.DDLEvent) (int, string) {
	if row == nil || (row.Kind != "test" && row.Kind != "prod") || row.Basis != req.Basis {
		return 409, "变更依据已更新，请刷新后重新核实"
	}
	if row.statusProtected() {
		return 403, "该历史状态仅允许内置 admin 在原租户强制修正或恢复"
	}
	if req.Kind == "status_reset" {
		e.Value = row.autoBeforeReview
	} else {
		switch req.Value {
		case "已上线", "部分执行", "未上线", "待核实":
			e.Value = req.Value
		default:
			return 400, "无效的上线状态"
		}
	}
	row.annotateEvent(e)
	return 0, ""
}

func (h *TicketHandler) EditDDLRelease(c *gin.Context) {
	var req releaseEditRequest
	if c.ShouldBindJSON(&req) != nil || strings.TrimSpace(req.Reason) == "" || len(req.Reason) > 1000 || len(req.Targets) > 1000 {
		c.JSON(400, gin.H{"message": "请填写操作原因并检查目标数量"})
		return
	}
	if req.Kind == "force_status" || req.Kind == "force_status_reset" {
		h.editForcedStatus(c, req)
		return
	}
	if !h.canManageRelease(c) && !((req.Kind == "status_override" || req.Kind == "status_reset") && h.canCorrectRelease(c)) {
		c.JSON(403, gin.H{"message": "需要当前租户管理权限"})
		return
	}
	tid := middleware.TenantID(c)
	if req.Kind == "reverse_link" {
		test, err := h.Store.GetIssueByTicketNo(strings.TrimSpace(req.Prod))
		prod, perr := h.Store.GetIssueInTenant(req.Test, tid)
		if err != nil || perr != nil || test == nil || prod == nil || test.TenantID != tid || prod.TenantID != tid {
			c.JSON(400, gin.H{"message": "请选择本租户测试工单"})
			return
		}
		req.Test, req.Prod, req.Kind = test.ID, prod.TicketNo, "link"
	}
	t, err := h.Store.GetIssueInTenant(req.Test, tid)
	if err != nil || t == nil || t.TenantID != tid || t.IssueType != store.IssueTypeDDL || t.Status != store.StatusExecuted {
		c.JSON(400, gin.H{"message": "请选择已执行的测试 DDL"})
		return
	}
	group := h.envGroupOf(c)
	inst, err := h.Store.GetInstance(t.InstanceID)
	production := (req.Kind == "status_override" || req.Kind == "status_reset") && inst != nil && group(inst) == ticketenv.CodeProd
	if req.Kind == "intent" {
		if err != nil || inst == nil {
			c.JSON(400, gin.H{"message": "原测试实例不存在或无法读取"})
			return
		}
		if h.checkDDLIntent(c, req, t, inst, group(inst)) {
			return
		}
	} else if err != nil || inst == nil || (!production && group(inst) != ticketenv.CodeTest) || resourceTenantID(h.Store, t.InstanceID, t.DBName) != tid {
		c.JSON(400, gin.H{"message": "测试目标归属不匹配"})
		return
	}
	e := store.DDLEvent{TenantID: tid, TestID: t.ID, Kind: req.Kind, Actor: middleware.Username(c), Reason: strings.TrimSpace(req.Reason)}
	switch req.Kind {
	case "status_override", "status_reset":
		board, err := h.buildReleaseBoard(c.Request.Context(), tid, "", t.ID)
		if err != nil {
			c.JSON(500, gin.H{"message": "重新读取变更失败"})
			return
		}
		var row *releaseRow
		for i := range board.Data {
			if board.Data[i].TestTicketID == t.ID {
				row = &board.Data[i]
				break
			}
		}
		if code, msg := prepareOrdinaryCorrection(row, req, &e); code != 0 {
			c.JSON(code, gin.H{"message": msg})
			return
		}
		if err := h.Store.SaveReleaseCorrection(e, row.seq); err != nil {
			if err == store.ErrReleaseChanged {
				c.JSON(409, gin.H{"message": err.Error()})
			} else {
				c.JSON(500, gin.H{"message": "保存核实记录失败"})
			}
			return
		}
		c.JSON(200, gin.H{"ok": true})
		return
	case "version":
		e.Value = strings.TrimSpace(req.Value)
		if len(e.Value) > 120 {
			c.JSON(400, gin.H{"message": "发布版本过长"})
			return
		}
	case "intent":
		switch req.Value {
		case "仅测试", "暂缓", "已废弃", "已替代", "":
			e.Value = req.Value
		default:
			c.JSON(400, gin.H{"message": "未知发布意图"})
			return
		}
	case "map":
		for _, id := range req.Targets {
			db, err := h.Store.GetDatabase(id)
			if err != nil || db == nil || resourceTenantID(h.Store, db.InstanceID, db.DBName) != tid {
				c.JSON(400, gin.H{"message": "生产库不可用"})
				return
			}
			dst, err := h.Store.GetInstance(db.InstanceID)
			if err != nil || dst == nil || group(dst) != ticketenv.CodeProd || !strings.EqualFold(inst.DBType, dst.DBType) {
				c.JSON(400, gin.H{"message": "请选择同类型生产库"})
				return
			}
		}
		e.Targets = req.Targets
		e.Source = mapKey(releaseSide{engine: strings.ToLower(inst.DBType), issue: store.ReleaseDDL{TenantID: tid, InstanceID: t.InstanceID, DBName: t.DBName}})
	case "link", "unlink":
		changes, err := h.Store.DDLChanges(tid)
		if err != nil {
			c.JSON(500, gin.H{"message": "查询变更组失败"})
			return
		}
		for _, ch := range changes {
			if slices.Contains(ch.Tests, t.ID) {
				c.JSON(400, gin.H{"message": "请在变更组中维护关联"})
				return
			}
		}
		p, err := h.Store.GetIssueByTicketNo(strings.TrimSpace(req.Prod))
		if err != nil || p == nil || p.TenantID != tid || p.IssueType != store.IssueTypeDDL {
			c.JSON(400, gin.H{"message": "生产工单不可用"})
			return
		}
		history, err := h.Store.DDLEvents(tid)
		if err != nil || slices.ContainsFunc(history, func(link store.DDLEvent) bool {
			return link.Kind == store.PublicationKind && (link.TestID == t.ID || link.ProdID == p.ID)
		}) {
			c.JSON(409, gin.H{"message": "生产提交时已绑定测试语句，不可手工改绑"})
			return
		}
		for _, ch := range changes {
			if slices.Contains(ch.Prods, p.ID) {
				c.JSON(400, gin.H{"message": "该生产单已纳入变更组"})
				return
			}
		}
		dst, err := h.Store.GetInstance(p.InstanceID)
		if err != nil || dst == nil || group(dst) != ticketenv.CodeProd || !strings.EqualFold(inst.DBType, dst.DBType) || resourceTenantID(h.Store, p.InstanceID, p.DBName) != tid {
			c.JSON(400, gin.H{"message": "生产工单目标不匹配"})
			return
		}
		e.ProdID = p.ID
		e.Value = p.TicketNo
	default:
		c.JSON(400, gin.H{"message": "未知操作"})
		return
	}
	if err := h.Store.SaveDDLEvent(e); err != nil {
		if err == store.ErrReleaseChanged || err == store.ErrChangeConflict {
			c.JSON(409, gin.H{"message": "工单已移出或关联依据已变化，请刷新再核对"})
			return
		}
		c.JSON(500, gin.H{"message": "保存失败"})
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

// 来源只用于建立关联。提交仍经过原有工单权限、检测、审批和生产租户服务规则。
func (h *TicketHandler) validateReleaseSource(c *gin.Context, it *store.Issue, source string, confirmed bool, changeID ...string) bool {
	reject := func(msg string) bool { c.JSON(400, gin.H{"message": msg}); return false }
	if it.IssueType != store.IssueTypeDDL || it.TenantID == "" || !h.changeSession(c) || it.TenantID != middleware.TenantID(c) {
		return reject("请在当前租户创建生产 DDL")
	}
	var extra struct {
		Shard bool `json:"shard_db"`
	}
	if json.Unmarshal([]byte(it.NeedRollback), &extra) != nil || extra.Shard {
		return reject("关联补单需逐库确认，不能批量展开分库")
	}
	ids := ddlDataSourceIDs(it.NeedRollback, it.InstanceID)
	if len(ids) != 1 || ids[0] != it.InstanceID {
		return reject("请只选择一个生产目标")
	}
	board, err := h.buildReleaseBoard(c.Request.Context(), it.TenantID, "", source)
	if err != nil {
		c.JSON(500, gin.H{"message": "核对变更失败"})
		return false
	}
	for _, r := range board.Data {
		if r.TestTicketID != source {
			continue
		}
		if !h.changeAdmin(c) && r.TestSubmitter != middleware.Username(c) {
			return reject("仅测试工单提交人或管理员可以关联创建")
		}
		if r.Removed || r.Kind != "test" || r.Override != "" || r.Intent != "" || r.Review || (r.Change == nil && len(r.TestTickets) != 1) || (r.Change != nil && !r.ReadyToPublish) || r.Conclusion == ticketver.ConclusionHistoryDone {
			return reject("请先核实变更状态")
		}
		if r.Change != nil && (len(changeID) != 1 || changeID[0] != r.Change.ID) {
			return reject("请从变更组确认发布范围")
		}
		if !confirmed && !sameDDLText(r.SQLSnippet, it.SQLContent) {
			return reject("SQL 与测试版本不同，请确认差异后再提交")
		}
		for _, db := range r.Databases {
			if db.InstanceID == it.InstanceID && db.DBName == it.DBName && !db.Landed && !db.Historical && db.Blocked == "" {
				return true
			}
		}
	}
	return reject("目标已执行、存在在途工单或不在可用生产范围，请刷新版本对照")
}
