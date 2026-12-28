package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"github.com/gin-gonic/gin"
)

type matchChoice struct {
	Basis  string   `json:"basis"`
	IDs    []string `json:"ids"`
	Mode   string   `json:"mode"`
	Reason string   `json:"reason"`
}
type matchItem struct {
	ID         string               `json:"id"`
	No         string               `json:"no"`
	Grade      string               `json:"grade"`
	Why        string               `json:"why"`
	At         string               `json:"at"`
	User       string               `json:"user"`
	Version    int                  `json:"version"`
	DB         string               `json:"db"`
	Statements []ddlmatch.Statement `json:"statements"`
	Targets    []string             `json:"targets,omitempty"`
	issue      store.ReleaseDDL
}
type matchResult struct {
	Items  []matchItem `json:"items"`
	Basis  string      `json:"basis"`
	Policy string      `json:"policy"`
	stamp  string
}

func singleDDL(extra, instance string) bool {
	var e struct {
		DB    bool `json:"shard_db"`
		Table bool `json:"shard_table"`
	}
	return json.Unmarshal([]byte(extra), &e) == nil && !e.DB && !e.Table && slices.Equal(ddlDataSourceIDs(extra, instance), []string{instance})
}

func (h *TicketHandler) matchPolicy(tid string) (string, bool, error) {
	var mode string
	err := h.Store.QueryRow(`SELECT COALESCE((SELECT payload::json->>'value' FROM tbl_ddl_release_events
 WHERE tenant_id=? AND test_id='@match' AND payload::json->>'kind'='match_policy' ORDER BY seq DESC LIMIT 1),'recommend')`, tid).Scan(&mode)
	return strings.TrimSuffix(mode, "+required"), strings.HasSuffix(mode, "+required"), err
}
func (h *TicketHandler) DDLMatchPolicy(c *gin.Context) {
	if !h.changeAdmin(c) || middleware.UserID(c) == "" {
		c.JSON(403, gin.H{"message": "仅当前工作租户管理员可调整匹配模式"})
		return
	}
	tid := middleware.TenantID(c)
	if c.Request.Method == "POST" {
		var req struct {
			Mode, Reason, Tenant string
			Required             bool
		}
		if c.ShouldBindJSON(&req) != nil || req.Tenant != tid || req.Mode == "simulate" && req.Required || !slices.Contains([]string{"recommend", "simulate", "auto"}, req.Mode) || strings.TrimSpace(req.Reason) == "" || len(req.Reason) > 500 {
			c.JSON(400, gin.H{"message": "请填写模式和变更依据"})
			return
		}
		if req.Required {
			req.Mode += "+required"
		}
		if err := h.Store.SaveDDLEvent(store.DDLEvent{TenantID: tid, TestID: "@match", Kind: "match_policy", Actor: middleware.Username(c), Value: req.Mode, Reason: req.Reason}); err != nil {
			c.JSON(500, gin.H{"message": "保存策略失败"})
			return
		}
	}
	mode, required, err := h.matchPolicy(tid)
	if err != nil {
		c.JSON(500, gin.H{"message": "读取策略失败"})
		return
	}
	tenant, err := h.Store.GetTenant(tid)
	if err != nil || tenant == nil {
		c.JSON(403, gin.H{"message": "工作租户无效"})
		return
	}
	c.JSON(200, gin.H{"mode": mode, "tenant": tenant.Name, "id": tid, "required": required})
}

func (h *TicketHandler) PreviewDDLMatch(c *gin.Context) {
	var req ticketSubmitReq
	if !h.changeSession(c) || middleware.UserID(c) == "" || c.ShouldBindJSON(&req) != nil || strings.TrimSpace(req.SQLContent) == "" || req.DatabaseID == "" {
		c.JSON(400, gin.H{"message": "请指定当前租户的数据库和 SQL"})
		return
	}
	it := &store.Issue{TenantID: middleware.TenantID(c), InstanceID: req.InstanceID, DatabaseID: req.DatabaseID, DBName: req.DBName, SQLContent: strings.TrimSpace(req.SQLContent), BizServiceID: string(req.BizServiceID), Submitter: middleware.Username(c), NeedRollback: req.NeedRollback}
	r, err := h.matchCandidates(c, it, time.Now())
	if err != nil {
		c.JSON(400, gin.H{"message": "无法核对当前库的变更，请检查工作租户、实例和登记库"})
		return
	}
	if r.Policy == "simulate" && !h.changeAdmin(c) {
		r.Items = nil
	}
	c.JSON(200, r)
}

func (h *TicketHandler) matchCandidates(c *gin.Context, it *store.Issue, cutoff time.Time) (matchResult, error) {
	var result matchResult
	tid := middleware.TenantID(c)
	ctx := c.Request.Context()
	if tid == "" || it.TenantID != tid || !singleDDL(it.NeedRollback, it.InstanceID) {
		return result, store.ErrChangeConflict
	}
	stamp, err := h.Store.BoardRevision(ctx, tid)
	if err != nil {
		return result, err
	}
	result.stamp = stamp
	result.Policy, _, err = h.matchPolicy(tid)
	if err != nil {
		return result, err
	}
	db, err := h.Store.GetDatabaseInTenant(it.DatabaseID, tid)
	if err != nil || db == nil || db.InstanceID != it.InstanceID || db.DBName != it.DBName || resourceTenantID(h.Store, it.InstanceID, it.DBName) != tid {
		return result, store.ErrChangeConflict
	}
	inst, err := h.Store.GetInstance(it.InstanceID)
	if err != nil || inst == nil {
		return result, store.ErrChangeConflict
	}
	env := h.tenantEnvGroup(tid)(inst)
	if env != ticketenv.CodeProd && env != ticketenv.CodeTest {
		return result, store.ErrChangeConflict
	}
	// Resolve all groups before filtering. Skip loading production evidence for
	// unrelated engines and test databases, without filtering on user visibility.
	board, err := h.queryReleaseBoard(ctx, tid, "", "", "", func(g boardGroup) bool {
		if len(g.tests) != 1 || !executedTest(g.tests[0]) || !strings.EqualFold(g.tests[0].engine, inst.DBType) {
			return false
		}
		t := g.tests[0].issue
		return env == ticketenv.CodeProd || (t.InstanceID == it.InstanceID && t.DBName == it.DBName)
	})
	if err != nil {
		return result, err
	}
	times, err := h.Store.MatchExecutionTimes(ctx, tid)
	if err != nil {
		return result, err
	}
	logical, err := h.Store.LogicalDatabases(tid)
	if err != nil {
		return result, err
	}
	var members []string
	for _, l := range logical {
		if l.Engine == strings.ToLower(inst.DBType) && slices.Contains(l.Members, it.DatabaseID) {
			members = l.Members
		}
	}
	admin := h.changeAdmin(c)
	query := ddlmatch.Parse(it.SQLContent)
	var pool []releaseRow
	for _, r := range board.Data {
		if r.Removed || r.Kind != "test" || r.Engine != strings.ToLower(inst.DBType) || len(r.TestTickets) != 1 || len(r.members) == 0 {
			continue
		}
		t := r.members[0]
		if t.Status != store.StatusExecuted || t.TenantID != tid || r.TestTickets[0].TargetID == "" || !singleDDL(t.NeedRollback, t.InstanceID) {
			continue
		}
		if env == ticketenv.CodeTest {
			if t.InstanceID != it.InstanceID || t.DBName != it.DBName {
				continue
			}
		} else if !slices.ContainsFunc(r.Databases, func(d releaseDB) bool {
			return d.RegisteredID == it.DatabaseID && d.InstanceID == it.InstanceID && d.DBName == it.DBName
		}) {
			continue
		}
		pool = append(pool, r)
	}
	if err = h.hydrateBoard(ctx, pool); err != nil {
		return result, err
	}
	related := 0
	for _, r := range pool {
		t := r.members[0]
		t.SQLContent = r.SQLSnippet
		stmts := ddlmatch.Parse(t.SQLContent)
		grade := ddlmatch.Grade(stmts, query)
		if grade == "D" {
			continue
		}
		related++ // Count before any visibility or history filters.
		if !admin && t.Submitter != middleware.Username(c) {
			continue
		}
		replayPair := it.ID != "" && len(r.ProdTickets) == 1 && r.ProdTickets[0].TicketID == it.ID
		if r.Change != nil || r.Intent != "" || r.Override != "" || r.Review || (len(r.ProdTickets) > 0 && !replayPair) {
			continue
		}
		if slices.ContainsFunc(r.Events, func(e store.DDLEvent) bool { return e.Kind == "unlink" || e.Kind == "change_remove" }) {
			continue
		}
		if ddlsvc.NormalizeServiceSet(t.BizServiceID) != ddlsvc.NormalizeServiceSet(it.BizServiceID) {
			continue
		}
		at := times[t.ID]
		when, e := time.Parse(time.RFC3339, at)
		if e == nil && !when.Before(cutoff) {
			continue
		}
		why := "同表或字段相关，需核对语句差异"
		switch {
		case env != ticketenv.CodeProd:
			why = "同库测试历史，可继续变更"
		case e != nil:
			why = "缺少当前版本逐库执行时间"
		case !slices.Contains(members, r.TestTickets[0].TargetID) || len(r.Mapping) > 0:
			why = "缺少唯一可信的逻辑库映射"
		case r.ProdScope != 1 || len(r.Databases) != 1:
			why = "存在多个生产目标，请确认全部目标均在发布计划内"
		case len(r.Events) > 0:
			why = "已有人工维护记录"
		case !sameDDLText(it.SQLContent, t.SQLContent):
			why = "SQL 存在差异，请逐条核对"
		case t.DatabaseID != r.TestTickets[0].TargetID:
			why = "执行版本的登记库标识已变化"
		case !ddlmatch.EligibleFor(inst.DBType, it.SQLContent):
			why = "当前语法需要人工确认"
		default:
			grade = "A"
			why = "逻辑库、执行版本、目标和 SQL 一致，唯一候选"
		}
		var targets []string
		if env == ticketenv.CodeProd {
			for _, d := range r.Databases {
				if d.RegisteredID != "" && !slices.Contains(targets, d.RegisteredID) {
					targets = append(targets, d.RegisteredID)
				}
			}
			slices.Sort(targets)
			if len(targets) != r.ProdScope || !slices.Contains(targets, it.DatabaseID) {
				continue
			}
		}
		result.Items = append(result.Items, matchItem{Targets: targets, ID: t.ID, No: t.TicketNo, User: t.Submitter, At: at, Version: t.CurrentVersionNo, Grade: grade, Why: why, DB: t.DBName, Statements: stmts, issue: t})
	}
	for i := range result.Items {
		m := &result.Items[i]
		if m.Grade != "A" {
			continue
		}
		unique, err := h.Store.UniqueDDLExecution(ctx, tid, inst.DBType, strings.TrimSpace(strings.ReplaceAll(it.SQLContent, "\r\n", "\n")))
		if err != nil {
			return result, err
		}
		if !unique || related != 1 {
			m.Grade = "B"
			m.Why = "存在其他相关记录，不能唯一确定来源"
		}
	}
	slices.SortFunc(result.Items, func(a, b matchItem) int {
		if a.At == b.At {
			return strings.Compare(a.ID, b.ID)
		}
		return strings.Compare(a.At, b.At)
	})
	result.Basis = releaseHash([]any{ddlmatch.Rule, tid, env, inst.DBType, related, it.InstanceID, it.DatabaseID, it.DBName, it.SQLContent, it.BizServiceID, result.Items, result.Policy})
	return result, nil
}

func (h *TicketHandler) prepareMatch(c *gin.Context, it *store.Issue, choice *matchChoice) error {
	if it.IssueType != store.IssueTypeDDL || it.ChangeEdit != nil || it.ReleaseSource != "" {
		return nil
	}
	if it.TenantID == "" {
		return store.ErrChangeConflict
	}
	if choice != nil && (!h.changeSession(c) || it.TenantID != middleware.TenantID(c)) {
		return store.ErrChangeConflict
	}
	inst, err := h.Store.GetInstance(it.InstanceID)
	if err != nil || inst == nil {
		return store.ErrChangeConflict
	}
	prod := h.tenantEnvGroup(it.TenantID)(inst) == ticketenv.CodeProd
	if prod && (choice == nil || choice.Mode == "skip") {
		_, required, err := h.matchPolicy(it.TenantID)
		if err != nil {
			return errors.New("读取生产关联策略失败")
		}
		if required {
			return errors.New("当前租户要求关联测试工单，请选择测试记录或从变更组创建生产单")
		}
	}
	if choice == nil {
		// API clients without an explicit match intent must not silently bind.
		if prod && singleDDL(it.NeedRollback, it.InstanceID) {
			it.MatchDecision = "未指定测试来源，保留独立生产记录"
		}
		return nil
	}
	if prod {
		it.MatchDecision = "独立提交，不自动归组"
	}
	if choice.Mode == "skip" {
		return nil
	}
	if len(choice.IDs) == 0 || len(choice.IDs) > 99 || choice.Basis == "" {
		return store.ErrChangeConflict
	}
	r, err := h.matchCandidates(c, it, time.Now())
	if err != nil || r.Basis != choice.Basis || r.Policy == "simulate" {
		return store.ErrChangeConflict
	}
	reason := strings.TrimSpace(choice.Reason)
	if choice.Mode == "auto" {
		if !prod || r.Policy != "auto" || len(r.Items) != 1 || r.Items[0].Grade != "A" {
			return store.ErrChangeConflict
		}
		reason = r.Items[0].Why
	} else if choice.Mode != "manual" || reason == "" || len(reason) > 500 {
		return errors.New("请填写关联依据")
	}
	g := newChange("关联 "+it.DBName, it.TenantID)
	g.MatchRule = ddlmatch.Rule + "/" + choice.Mode
	g.MatchReason = reason
	g.Counts = map[string]int{}
	g.Covered = map[string][]int{}
	var anchor store.ReleaseDDL
	var all []ddlmatch.Statement
	for _, m := range r.Items {
		if !slices.Contains(choice.IDs, m.ID) {
			continue
		}
		t := m.issue
		if len(g.Tests) == 0 {
			anchor = t
			g.Targets = m.Targets
			g.Name = "关联 " + t.TicketNo
		} else if t.InstanceID != anchor.InstanceID || t.DBName != anchor.DBName || !slices.Equal(g.Targets, m.Targets) {
			return errors.New("请只选择同一测试库的工单")
		}
		g.Tests = append(g.Tests, m.ID)
		if prod {
			original, err := h.Store.GetIssueInTenant(t.ID, it.TenantID)
			if err != nil || original == nil || original.TenantID != it.TenantID || original.Status != store.StatusExecuted || !sameDDLText(original.SQLContent, t.SQLContent) {
				return store.ErrChangeConflict
			}
			t.SQLContent = original.SQLContent
			g.Frozen[m.ID] = changeKey(releaseSide{issue: t})
			g.Counts[m.ID] = len(m.Statements)
			all = append(all, m.Statements...)
		}
	}
	if len(g.Tests) != len(choice.IDs) {
		return store.ErrChangeConflict
	}
	if prod {
		matched := ddlmatch.Coverage(all, ddlmatch.Parse(it.SQLContent))
		offset := 0
		for _, id := range g.Tests {
			for _, idx := range matched {
				if idx > offset && idx <= offset+g.Counts[id] {
					g.Covered[id] = append(g.Covered[id], idx-offset)
				}
			}
			offset += g.Counts[id]
		}
		if len(matched) != len(all) {
			g.Remaining = fmt.Sprintf("测试语句原文匹配 %d/%d，剩余语句需核对或另行发布", len(matched), len(all))
		}

		g.Ready = true
		it.ReleaseSource = anchor.ID
		it.MatchDecision = g.MatchRule + " " + reason
	}
	it.MatchStamp = r.stamp
	it.ChangeEdit = &store.DDLChangeEdit{Change: g, Production: prod, Reason: reason, Actor: middleware.Username(c)}
	return nil
}

// Replay uses today's mappings and the production order's creation time.
// It never executes submitted SQL or issues a usable confirmation token.
func (h *TicketHandler) ReplayDDLMatch(c *gin.Context) {
	tid := middleware.TenantID(c)
	if !h.changeAdmin(c) || middleware.UserID(c) == "" {
		c.JSON(403, gin.H{"message": "仅当前工作租户管理员可模拟匹配"})
		return
	}
	it, err := h.Store.GetIssueByTicketNo(c.Query("ticket"))
	if err != nil || it == nil || it.TenantID != tid || it.IssueType != store.IssueTypeDDL {
		c.JSON(400, gin.H{"message": "请选择本租户生产 DDL 工单"})
		return
	}
	inst, err := h.Store.GetInstance(it.InstanceID)
	at, e := time.Parse(time.RFC3339, it.CreatedAt)
	if err != nil || inst == nil || h.tenantEnvGroup(tid)(inst) != ticketenv.CodeProd || e != nil {
		c.JSON(400, gin.H{"message": "无法确认生产环境或提交时间"})
		return
	}
	r, err := h.matchCandidates(c, it, at)
	if err != nil {
		c.JSON(400, gin.H{"message": "无法确认历史工单的目标范围"})
		return
	}
	r.Basis = ""
	r.Policy = "simulate"
	c.JSON(200, r)
}
