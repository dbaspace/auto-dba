package handler

import (
	"encoding/json"
	"sort"
	"strings"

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
	ID       string `json:"id"`
	Instance string `json:"instance"`
	Name     string `json:"name"`
	DB       string `json:"db"`
	Engine   string `json:"engine"`
	Tenant   string `json:"-"`
}
type boardIndex struct {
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
	b := &boardIndex{targets: targets, byID: map[string]releaseSide{}, mappings: map[string][]string{}, history: map[string][]store.DDLEvent{}, links: map[string]map[string]bool{}}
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

func targetMatches(t releaseTarget, s releaseSide) bool {
	if t.Tenant != s.issue.TenantID || t.Engine != s.engine {
		return false
	}
	var extra struct {
		Shard  bool   `json:"shard_db"`
		Prefix string `json:"shard_db_prefix"`
	}
	_ = json.Unmarshal([]byte(s.issue.NeedRollback), &extra)
	if extra.Shard && extra.Prefix != "" {
		return strings.HasPrefix(t.DB, extra.Prefix)
	}
	return t.DB == s.issue.DBName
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
func (b *boardIndex) scope(t releaseSide, prods []releaseSide) ([]prodDB, bool) {
	ids := b.mappings[mapKey(t)]
	selected := map[string]bool{}
	for _, id := range ids {
		selected[id] = true
	}
	var out []prodDB
	for _, db := range b.targets {
		if db.Tenant != t.issue.TenantID || db.Engine != t.engine {
			continue
		}
		include := selected[db.ID]
		if len(ids) == 0 {
			include = targetMatches(db, t)
			for _, p := range prods {
				if coversTarget(p, db) {
					include = true
					break
				}
			}
		}
		if include {
			out = append(out, prodDB{InstanceID: db.Instance, InstName: db.Name, DBName: db.DB})
		}
	}
	return out, len(ids) > 0 && len(out) != len(selected)
}

func (b *boardIndex) compatible(t, p releaseSide) bool {
	if t.issue.TenantID == "" || t.issue.TenantID != p.issue.TenantID || t.engine != p.engine {
		return false
	}
	ids := b.mappings[mapKey(t)]
	if len(ids) == 0 {
		return t.issue.DBName != "" && t.issue.DBName == p.issue.DBName && releaseTargetKey(t.issue) == releaseTargetKey(p.issue)
	}
	for _, db := range b.targets {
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

type boardGroup struct {
	releaseGroup
	method string
	review bool
}

// 分租户、目标、服务集处理多单拼接。重复提交保留为独立记录，不按 SHA 吞掉。
func (b *boardIndex) groups(rows []releaseSide) []boardGroup {
	var out []boardGroup
	pools := map[string][]releaseSide{}
	used := map[string]bool{}
	var prods []releaseSide
	for _, p := range rows {
		if p.group == ticketenv.CodeProd {
			prods = append(prods, p)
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
				g.review = true
			}
		}
		for _, p := range prods {
			if t.issue.TenantID != p.issue.TenantID || t.engine != p.engine {
				continue
			}
			if on, ok := manual[p.issue.ID]; ok {
				if on {
					g.method = "明确关联"
					g.prods = append(g.prods, p)
					if !sameDDLText(g.sql, p.issue.SQLContent) || t.sha != p.sha {
						g.review = true
					}
				}
				continue
			}
			if t.sha != p.sha || !b.compatible(t, p) {
				continue
			}
			a, c := ddlsvc.NormalizeServiceSet(t.issue.BizServiceID), ddlsvc.NormalizeServiceSet(p.issue.BizServiceID)
			if a != "" && c != "" && a != c {
				continue
			}
			if !sameDDLText(g.sql, p.issue.SQLContent) {
				g.review = true
				continue
			}
			g.prods = append(g.prods, p)
			if g.method != "明确关联" {
				g.method = "自动匹配"
			}
		}
		if len(g.prods) > 0 || len(manual) > 0 || len(b.mappings[mapKey(t)]) > 0 || g.review {
			for _, p := range g.prods {
				used[p.issue.ID] = true
			}
			out = append(out, g)
		} else {
			k := t.issue.TenantID + "\x00" + t.issue.DBName + "\x00" + releaseJoinKey(t)
			pools[k] = append(pools[k], t)
		}
	}
	for _, p := range prods {
		k := p.issue.TenantID + "\x00" + p.issue.DBName + "\x00" + releaseJoinKey(p)
		if !used[p.issue.ID] && len(pools[k]) > 0 {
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
					out = append(out, boardGroup{releaseGroup{tests: []releaseSide{s}, sha: s.sha, sql: s.issue.SQLContent}, "未匹配", hasProd && !canJoin})
				}
			}
			continue
		}
		for _, g := range assembleReleaseGroups(pool) {
			r := boardGroup{releaseGroup: g, method: "未匹配"}
			if len(g.prods) > 0 {
				r.method = "合并匹配"
				for _, p := range g.prods {
					if !sameDDLText(g.sql, p.issue.SQLContent) {
						r.review = true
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
				out[i].review = true
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return earlierRelease(out[j].tests[0], out[i].tests[0]) })
	return out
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

func (h *TicketHandler) EditDDLRelease(c *gin.Context) {
	var req struct {
		Test    string   `json:"test"`
		Kind    string   `json:"kind"`
		Prod    string   `json:"prod"`
		Targets []string `json:"targets"`
		Reason  string   `json:"reason"`
		Value   string   `json:"value"`
	}
	if c.ShouldBindJSON(&req) != nil || strings.TrimSpace(req.Reason) == "" || len(req.Reason) > 1000 || len(req.Targets) > 1000 {
		c.JSON(400, gin.H{"message": "请填写操作原因并检查目标数量"})
		return
	}
	if !h.canManageRelease(c) {
		c.JSON(403, gin.H{"message": "需要当前租户管理权限"})
		return
	}
	tid := middleware.TenantID(c)
	t, err := h.Store.GetIssueInTenant(req.Test, tid)
	if err != nil || t == nil || t.TenantID != tid || t.IssueType != store.IssueTypeDDL || t.Status != store.StatusExecuted {
		c.JSON(400, gin.H{"message": "请选择已执行的测试 DDL"})
		return
	}
	group := h.envGroupOf(c)
	inst, err := h.Store.GetInstanceInTenant(t.InstanceID, tid)
	if err != nil || inst == nil || group(inst) != ticketenv.CodeTest || resourceTenantID(h.Store, t.InstanceID, t.DBName) != tid {
		c.JSON(400, gin.H{"message": "测试目标归属不匹配"})
		return
	}
	e := store.DDLEvent{TenantID: tid, TestID: t.ID, Kind: req.Kind, Actor: middleware.Username(c), Reason: strings.TrimSpace(req.Reason)}
	switch req.Kind {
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
			db, err := h.Store.GetDatabaseInTenant(id, tid)
			if err != nil || db == nil || db.TenantID != tid {
				c.JSON(400, gin.H{"message": "生产库不可用"})
				return
			}
			dst, err := h.Store.GetInstanceInTenant(db.InstanceID, tid)
			if err != nil || dst == nil || group(dst) != ticketenv.CodeProd || !strings.EqualFold(inst.DBType, dst.DBType) {
				c.JSON(400, gin.H{"message": "请选择同类型生产库"})
				return
			}
		}
		e.Targets = req.Targets
		e.Source = mapKey(releaseSide{engine: strings.ToLower(inst.DBType), issue: store.ReleaseDDL{TenantID: tid, InstanceID: t.InstanceID, DBName: t.DBName}})
	case "link", "unlink":
		p, err := h.Store.GetIssueByTicketNo(strings.TrimSpace(req.Prod))
		if err != nil || p == nil || p.TenantID != tid || p.IssueType != store.IssueTypeDDL {
			c.JSON(400, gin.H{"message": "生产工单不可用"})
			return
		}
		dst, err := h.Store.GetInstanceInTenant(p.InstanceID, tid)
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
		c.JSON(500, gin.H{"message": "保存失败"})
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

// 来源只用于建立关联。提交仍经过原有工单权限、检测、审批和生产租户服务规则。
func (h *TicketHandler) validateReleaseSource(c *gin.Context, it *store.Issue, source string, confirmed bool) bool {
	reject := func(msg string) bool { c.JSON(400, gin.H{"message": msg}); return false }
	if it.IssueType != store.IssueTypeDDL || it.TenantID == "" || auditScope(h.Store, c) || it.TenantID != middleware.TenantID(c) {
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
	board := h.loadReleaseBoard(c)
	if board == nil {
		return false
	}
	for _, r := range board.Data {
		if r.TestTicketID != source {
			continue
		}
		if !board.Manage && r.TestSubmitter != middleware.Username(c) {
			return reject("仅测试工单提交人或管理员可以关联创建")
		}
		if r.Intent != "" || r.Review || len(r.TestTickets) != 1 || r.Conclusion == ticketver.ConclusionHistoryDone {
			return reject("请先核实变更状态")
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
