package handler

import (
	"auto-dba/internal/cdc"
	"auto-dba/internal/dbmig"
	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"auto-dba/internal/ticketexec"
	"auto-dba/internal/ticketver"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gin-gonic/gin"
	"slices"
	"strings"
)

type publicationCandidate struct {
	ID         string          `json:"id"`
	No         string          `json:"no"`
	User       string          `json:"user"`
	DB         string          `json:"db"`
	At         string          `json:"at"`
	Parts      []ddlmatch.Part `json:"parts"`
	ticket     store.ReleaseDDL
	Score      int    `json:"score"`
	Matched    int    `json:"matched"`
	Production int    `json:"production"`
	Mine       bool   `json:"mine"`
	Basis      string `json:"basis"`
	Reason     string `json:"reason,omitempty"`
	Published  bool   `json:"published,omitempty"`
}

func (h *TicketHandler) productionDDL(it *store.Issue) (bool, error) {
	ids := ddlDataSourceIDs(it.NeedRollback, it.InstanceID)
	if !slices.Contains(ids, it.InstanceID) {
		return false, errors.New("数据源缺少主实例")
	}
	env := h.tenantEnvGroup(it.TenantID)
	var group string
	for _, id := range ids {
		inst, err := h.Store.GetInstance(id)
		if err != nil || inst == nil || env(inst) == "" || group != "" && group != env(inst) {
			return false, errors.New("请核对实例环境，不能跨环境提交")
		}
		group = env(inst)
	}
	return group == ticketenv.CodeProd, nil
}
func (h *TicketHandler) publicationTargets(it *store.Issue) ([]store.Database, string, error) {
	dbs, err := h.Store.ReleaseDatabases(it.TenantID)
	if err != nil {
		return nil, "", err
	}
	var targets []store.Database
	prefix := ddlShardDBPrefix(it.NeedRollback)
	engine := ""
	primary := false
	for _, id := range ddlDataSourceIDs(it.NeedRollback, it.InstanceID) {
		inst, e := h.Store.GetInstance(id)
		if e != nil || inst == nil || engine != "" && engine != inst.DBType {
			return nil, "", errors.New("实例类型不一致")
		}
		engine = inst.DBType
		before := len(targets)
		for _, d := range dbs {
			if d.InstanceID != id {
				continue
			}
			if d.DBName == it.DBName && id == it.InstanceID && d.ID == it.DatabaseID {
				primary = true
			}
			if prefix == "" && it.DBName == d.DBName || prefix != "" && cdc.MatchNumericShardName(d.DBName, prefix) {
				targets = append(targets, d)
			}
		}
		if len(targets) == before {
			return nil, "", errors.New("请先在当前租户登记所有目标库")
		}
	}
	if !primary {
		return nil, "", errors.New("请选择已登记的生产库")
	}
	return targets, engine, nil
}
func (h *TicketHandler) PreviewPublication(c *gin.Context) {
	var req ticketSubmitReq
	if c.ShouldBindJSON(&req) != nil {
		c.JSON(400, gin.H{"message": "请检查参数"})
		return
	}
	it := &store.Issue{TenantID: middleware.TenantID(c), InstanceID: req.InstanceID, DatabaseID: req.DatabaseID, DBName: req.DBName, SQLContent: strings.TrimSpace(req.SQLContent), Domain: req.Domain, NeedRollback: req.NeedRollback, BizServiceID: string(req.BizServiceID)}
	preview := gin.H{}
	items, err := h.analyzePublication(c, it, req.TestTicketIDs, "", preview)
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	preview["items"] = items
	preview["message"] = msg
	preview["valid"] = len(it.Publications) > 0 && err == nil
	c.JSON(200, preview)
}
func (h *TicketHandler) publication(c *gin.Context, it *store.Issue, ids []string) ([]publicationCandidate, error) {
	return h.analyzePublication(c, it, ids, "", nil)
}
func (h *TicketHandler) analyzePublication(c *gin.Context, it *store.Issue, ids []string, confirmation string, preview gin.H) ([]publicationCandidate, error) {
	it.Publications = nil
	it.MatchStamp = ""
	prod, err := h.productionDDL(it)
	if err != nil {
		return nil, err
	}
	if !prod {
		if len(ids) > 0 {
			return nil, errors.New("非生产工单不能关联测试工单")
		}
		return nil, nil
	}
	tid := it.TenantID
	if tid == "" || tid != middleware.TenantID(c) || !h.changeSession(c) || middleware.UserID(c) == "" {
		return nil, errors.New("请在目标租户选择测试工单")
	}
	ctx := c.Request.Context()
	it.MatchStamp, err = h.Store.BoardRevision(ctx, tid)
	if err != nil {
		return nil, err
	}
	targets, engine, err := h.publicationTargets(it)
	if err != nil {
		return nil, err
	}
	events, err := h.Store.DDLEvents(tid)
	if err != nil {
		return nil, err
	}
	allowed, basis, err := h.publicationSources(tid, engine, targets, events, ddlShardDBPrefix(it.NeedRollback))
	if err != nil {
		return nil, err
	}
	times, fallback, err := h.publicationTimes(ctx, tid)
	if err != nil {
		return nil, err
	}
	admin, user := h.changeAdmin(c), middleware.Username(c)
	grants := map[string]bool{}
	if !admin {
		direct, e := h.Store.ListGrantedDatabasesContext(ctx, tid, middleware.UserID(c), "", "")
		if e != nil {
			return nil, e
		}
		via, e := h.Store.ListDatabasesViaInstanceAccessContext(ctx, tid, middleware.UserID(c), "", "")
		if e != nil {
			return nil, e
		}
		for _, d := range append(direct, via...) {
			grants[d.ID] = true
		}
	}
	env := h.tenantEnvGroup(tid)
	intents := map[string]string{}
	for _, e := range events {
		if e.Kind == "intent" {
			intents[e.TestID] = e.Value
		}
	}
	changes, err := h.Store.DDLChanges(tid)
	if err != nil {
		return nil, err
	}
	states := map[string]string{}
	var tests []store.ReleaseDDL
	strict, err := h.publicationServiceStrict(tid)
	if err != nil {
		return nil, err
	}
	var excluded []publicationCandidate
	lookup := ""
	if preview != nil {
		lookup = strings.TrimSpace(c.Query("ticket_no"))
	}
	reject := func(t store.ReleaseDDL, reason string, published bool) {
		if preview != nil {
			excluded = append(excluded, publicationCandidate{ID: t.ID, No: t.TicketNo, User: t.Submitter, DB: t.DBName, At: times[t.ID], Mine: t.Submitter == user, Basis: basis[t.DatabaseID], Reason: reason, Published: published})
		}
	}
	err = h.Store.VisitBoardDDL(ctx, tid, func(t store.ReleaseDDL, meta store.Instance) {
		states[t.ID] = t.Status
		d, ok := allowed[t.DatabaseID]
		if env(&meta) != ticketenv.CodeTest || !admin && !grants[t.DatabaseID] && (user == "" || t.Submitter != user && !assigneeIs(t.AssignedTo, user)) {
			return
		}
		// An exact lookup only adds diagnostics for an already visible test ticket.
		requested := lookup != "" && strings.EqualFold(lookup, t.TicketNo)
		if !ok || t.InstanceID != d.InstanceID || t.DBName != d.DBName {
			if preview == nil || !requested && t.DBName != it.DBName && !sameHistoryShard(t.DBName, it.DBName) {
				return
			}
			switch {
			case !ok && basis[t.DatabaseID] == "人工映射":
				reject(t, "人工映射未覆盖全部已选生产库", false)
			case !ok && basis[t.DatabaseID] == "逻辑库":
				reject(t, "测试库与已选生产库未全部归入同一逻辑库", false)
			case !ok && basis[t.DatabaseID] == "库名":
				reject(t, "库名或分库前缀不匹配，且没有可用映射", false)
			default:
				reject(t, "工单记录与当前登记库不一致，请核对测试实例和库名", false)
			}
			return
		}
		if t.Status != store.StatusExecuted {
			if t.Status == store.StatusFailed {
				reject(t, "测试执行失败", false)
			} else if requested {
				reject(t, "测试工单尚未成功执行", false)
			}
			return
		}
		if times[t.ID] == "" {
			reject(t, "缺少可核验的执行明细，或版本与落地记录不一致", false)
			return
		}
		if intents[t.ID] != "" {
			reject(t, "存在特殊发布意图", false)
			return
		}
		if strict && serviceDiff(t.BizServiceID, it.BizServiceID) {
			reject(t, "服务不一致，请核实服务绑定", false)
			return
		}
		tests = append(tests, t)
	})
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, d := range targets {
		keys = append(keys, d.ID)
	}
	// Do not reuse a legacy association on a target that already has a live release.
	historical := map[string]bool{}
	for _, ch := range changes {
		if len(ch.Targets) > 0 && !slices.ContainsFunc(keys, func(id string) bool { return slices.Contains(ch.Targets, id) }) {
			continue
		}
		for _, id := range ch.Tests {
			if ch.Dispositions[id] != "" || slices.ContainsFunc(ch.Prods, func(p string) bool { return !canRepublish(states[p]) }) {
				historical[id] = true
			}
		}
	}
	var retries []string
	for _, e := range events {
		if e.Kind == store.PublicationKind && canRepublish(states[e.ProdID]) {
			retries = append(retries, e.ProdID)
		}
	}
	landed := map[[3]string]bool{}
	if err := h.Store.BoardRevisions(ctx, uniqueTrimmedIDs(retries), func(tenant, id, instance, name, sha string) {
		if tenant == tid {
			landed[[3]string{id, instance, name}] = true
		}
	}); err != nil {
		return nil, err
	}
	used := map[string]map[int]bool{}
	pending := map[string]bool{}
	for _, e := range events {
		if e.Kind != store.PublicationKind || e.Publication == nil || !slices.ContainsFunc(e.Targets, func(k string) bool { return slices.Contains(keys, k) }) {
			continue
		}
		if canRepublish(states[e.ProdID]) {
			// A multi-target job may have succeeded on a subset before failing.
			if !slices.ContainsFunc(targets, func(d store.Database) bool {
				return slices.Contains(e.Targets, d.ID) && landed[[3]string{e.ProdID, d.InstanceID, d.DBName}]
			}) {
				continue
			}
		} else if states[e.ProdID] != store.StatusExecuted {
			pending[e.TestID] = true
		}
		if used[e.TestID] == nil {
			used[e.TestID] = map[int]bool{}
		}
		for _, n := range e.Publication.Ordinals {
			used[e.TestID][n] = true
		}
	}
	var items []publicationCandidate
	var instances []string
	for _, t := range tests {
		instances = append(instances, t.InstanceID)
	}
	byID, err := h.Store.GetInstancesByIDsPageContext(ctx, uniqueTrimmedIDs(instances))
	if err != nil {
		return nil, err
	}
	for _, t := range tests {
		if inst := byID[t.InstanceID]; inst == nil || inst.DBType != engine {
			reject(t, "实例不可用或数据库类型不一致", false)
			continue
		}
		if historical[t.ID] || pending[t.ID] {
			reject(t, "已有生产关联或处置记录，请核对发布进度", false)
			continue
		}
		parts, e := ddlmatch.Proof(t.SQLContent)
		if e != nil {
			reject(t, e.Error(), false)
			continue
		}
		for i := range parts {
			parts[i].Used = used[t.ID][i+1]
		}
		if !slices.ContainsFunc(parts, func(p ddlmatch.Part) bool { return !p.Used }) {
			reject(t, "全部语句已发布", true)
			continue
		}
		items = append(items, publicationCandidate{ID: t.ID, No: t.TicketNo, User: t.Submitter, DB: t.DBName, At: times[t.ID], Parts: parts, ticket: t, Mine: t.Submitter == user, Basis: publicationBasis(basis[t.DatabaseID], fallback[t.ID])})
	}
	if preview != nil {
		preview["excluded"] = excluded
	}
	slices.SortFunc(items, func(a, b publicationCandidate) int {
		if a.At == b.At {
			return strings.Compare(a.No, b.No)
		}
		return strings.Compare(a.At, b.At)
	})
	prodParts, parseErr := ddlmatch.Proof(it.SQLContent)
	cfg := ddlmatch.Config(it.NeedRollback)
	configs := map[string]ddlmatch.Shards{}
	score := ddlmatch.Scorer(prodParts, cfg)
	for i, t := range items {
		configs[t.ID] = ddlmatch.Config(t.ticket.NeedRollback)
		if preview != nil && parseErr == nil {
			items[i].Score, items[i].Matched, items[i].Production = score(t.Parts, configs[t.ID])
		}
	}
	if preview != nil && !cfg.Table {
		preview["suggestion"] = ddlmatch.Suggest(prodParts)
	}
	if len(ids) == 0 {
		return items, errors.New("生产 DDL 必须选择已执行成功的测试工单")
	}
	var sources []ddlmatch.Source
	var warnings []string
	for _, t := range items {
		if slices.Contains(ids, t.ID) {
			warnings = publicationWarnings(warnings, t.No, t.ticket.BizServiceID, it.BizServiceID, basis[t.ticket.DatabaseID], t.DB, it.DBName)
			sources = append(sources, ddlmatch.Source{ID: t.ID, Parts: t.Parts})
		}
	}
	if len(sources) != len(ids) {
		return items, errors.New("测试工单重复、无权限、目标不匹配或已发布，请重新选择")
	}
	if parseErr != nil {
		return items, parseErr
	}
	analysis, err := ddlmatch.Analyze(sources, configs, prodParts, cfg)
	analysis.Warnings = append(analysis.Warnings, warnings...)
	analysis.Minimum = publicationMinimum(events)
	if analysis.Matched*100 < analysis.Tests*analysis.Minimum {
		err = fmt.Errorf("工单关联性低，关联度不足 %d%%，请核对所选测试工单", analysis.Minimum)
	}
	if preview != nil {
		preview["analysis"] = analysis
	}
	if err != nil {
		return items, err
	}
	hits := analysis.Hits
	for _, t := range items {
		if len(hits[t.ID]) == 0 {
			continue
		}
		link := &store.Publication{TestVersion: t.ticket.CurrentVersionNo, Total: len(t.Parts), TestHash: changeKey(releaseSide{issue: t.ticket})}
		for _, part := range t.Parts {
			if part.Used {
				link.Used = append(link.Used, part.Ord)
			}
		}
		for _, hit := range hits[t.ID] {
			link.Ordinals = append(link.Ordinals, hit.Test)
			link.Production = append(link.Production, hit.Prod)
		}
		it.Publications = append(it.Publications, store.DDLEvent{TenantID: tid, TestID: t.ID, Kind: store.PublicationKind, Targets: keys, Publication: link, Actor: user, Reason: "按所选测试工单核对生产 SQL", Basis: publicationHash(it, 1)})
	}
	const rule = "logical-v2"
	if len(analysis.Extra) > 0 || len(analysis.Warnings) > 0 || analysis.Matched*5 < analysis.Tests*4 {
		var versions []string
		for _, e := range it.Publications {
			versions = append(versions, e.TestID, e.Publication.TestHash)
		}
		token := releaseHash([]any{rule, tid, user, versions, keys, it.SQLContent, ticketver.CanonicalTarget(it.InstanceID, it.Domain, it.DatabaseID, it.DBName, it.NeedRollback), it.BizServiceID, analysis})
		if preview != nil {
			preview["confirmation"] = token
		} else if token != confirmation {
			return items, errors.New("请重新核对生产差异并确认提交")
		}
		if preview == nil {
			it.Publications[0].Publication.Confirmation = token
		}
	}
	snapshot, err := json.Marshal(analysis)
	if err != nil {
		return items, err
	}
	it.Publications[0].Publication.Analysis = snapshot
	for _, e := range it.Publications {
		e.Publication.Rule = rule
	}
	return items, nil
}
func publicationHash(it *store.Issue, v int) string {
	return releaseHash([]string{it.DatabaseID, it.Domain, store.ChangeFingerprint(it.SQLContent, it.InstanceID, it.DBName, it.NeedRollback, it.BizServiceID, v)})
}
func (h *TicketHandler) checkPublication(it *store.Issue) (map[string]bool, error) {
	prod, err := h.productionDDL(it)
	if err != nil {
		return nil, err
	}
	events, err := h.Store.DDLEvents(it.TenantID)
	if err != nil {
		return nil, err
	}
	var links []store.DDLEvent
	for _, e := range events {
		if e.Kind == store.PublicationKind && e.ProdID == it.ID {
			links = append(links, e)
		}
	}
	if !prod && len(links) == 0 {
		return nil, nil
	}
	if !prod || len(links) == 0 {
		return nil, errors.New("生产工单缺少有效测试关联或环境已变化，请重新提交")
	}
	targets, engine, err := h.publicationTargets(it)
	if err != nil {
		return nil, err
	}
	allowed, basis, err := h.publicationSources(it.TenantID, engine, targets, events, ddlShardDBPrefix(it.NeedRollback))
	if err != nil {
		return nil, err
	}
	env := h.tenantEnvGroup(it.TenantID)
	frozen := map[string]bool{}
	times, _, err := h.publicationTimes(context.Background(), it.TenantID)
	if err != nil {
		return nil, err
	}
	var sources []ddlmatch.Source
	var warnings []string
	configs := map[string]ddlmatch.Shards{}
	strict, err := h.publicationServiceStrict(it.TenantID)
	if err != nil {
		return nil, err
	}
	for _, e := range links {
		if e.Publication == nil || e.Basis != publicationHash(it, it.CurrentVersionNo) || len(targets) != len(e.Targets) || times[e.TestID] == "" {
			return nil, store.ErrChangeConflict
		}
		for _, d := range targets {
			if !slices.Contains(e.Targets, d.ID) {
				return nil, store.ErrChangeConflict
			}
			frozen[d.InstanceID+"\x00"+d.DBName] = true
		}
		for _, other := range events {
			if other.ProdID == it.ID || other.TestID != e.TestID || other.Publication == nil || !slices.ContainsFunc(e.Targets, func(k string) bool { return slices.Contains(other.Targets, k) }) || !slices.ContainsFunc(e.Publication.Ordinals, func(n int) bool { return slices.Contains(other.Publication.Ordinals, n) }) {
				continue
			}
			prior, err := h.Store.GetIssue(other.ProdID)
			if err != nil || prior == nil || !canRepublish(prior.Status) {
				return nil, errors.New("另有生产工单已占用该测试语句，不能重复执行")
			}
		}
		t, err := h.Store.GetIssue(e.TestID)
		if err != nil || t == nil || t.TenantID != it.TenantID || allowed[t.DatabaseID].InstanceID != t.InstanceID || allowed[t.DatabaseID].DBName != t.DBName || store.ChangeFingerprint(t.SQLContent, t.InstanceID, t.DBName, t.NeedRollback, t.BizServiceID, t.CurrentVersionNo) != e.Publication.TestHash {
			return nil, store.ErrChangeConflict
		}
		if strict && serviceDiff(t.BizServiceID, it.BizServiceID) {
			return nil, store.ErrChangeConflict
		}
		if basis[t.DatabaseID] == historyShardBasis && e.Publication.Rule != "logical-v2" {
			// Older links have no signed-off analysis for an inferred shard match.
			return nil, store.ErrChangeConflict
		}
		if e.Publication.Rule == "logical-v2" {
			warnings = publicationWarnings(warnings, t.TicketNo, t.BizServiceID, it.BizServiceID, basis[t.DatabaseID], t.DBName, it.DBName)
			parts, err := ddlmatch.Proof(t.SQLContent)
			if err != nil {
				return nil, err
			}
			for _, n := range e.Publication.Used {
				if n < 1 || n > len(parts) {
					return nil, store.ErrChangeConflict
				}
				parts[n-1].Used = true
			}
			sources = append(sources, ddlmatch.Source{ID: t.ID, Parts: parts})
			configs[t.ID] = ddlmatch.Config(t.NeedRollback)
		}
		inst, err := h.Store.GetInstance(t.InstanceID)
		if err != nil || inst == nil || env(inst) != ticketenv.CodeTest || inst.DBType != engine {
			return nil, store.ErrChangeConflict
		}
	}
	if len(sources) > 0 {
		prodParts, err := ddlmatch.Proof(it.SQLContent)
		if err != nil {
			return nil, err
		}
		a, err := ddlmatch.Analyze(sources, configs, prodParts, ddlmatch.Config(it.NeedRollback))
		if err != nil {
			return nil, err
		}
		snap := links[0].Publication
		var approved ddlmatch.Analysis
		if json.Unmarshal(snap.Analysis, &approved) != nil {
			return nil, store.ErrChangeConflict
		}
		a.Warnings = append(a.Warnings, warnings...)
		a.Minimum = approved.Minimum
		if a.Matched*100 < a.Tests*max(50, a.Minimum) || releaseHash(a) != releaseHash(approved) || len(sources) != len(links) {
			return nil, store.ErrChangeConflict
		}
		if (len(a.Extra) > 0 || len(a.Warnings) > 0 || a.Matched*5 < a.Tests*4) && snap.Confirmation == "" {
			return nil, errors.New("缺少差异确认，请重新提交")
		}
	}
	return frozen, nil
}

const historyShardBasis = "同前缀分库"

// Use the schema comparison naming rules only to find historical evidence.
// Never pass a derived prefix to publicationTargets or the execution planner.
func sameHistoryShard(a, b string) bool {
	left, shard := dbmig.ShardLogicalName(a)
	if !shard || left == "_" {
		return false
	}
	right, shard := dbmig.ShardLogicalName(b)
	return shard && left == right
}

func publicationSourceBasis(d store.Database, targets []store.Database, groups map[string]string, mapped []string, prefix string) (string, bool) {
	if len(targets) == 0 {
		return "", false
	}
	method := "同名库"
	for _, target := range targets {
		switch {
		case len(mapped) > 0:
			if !slices.Contains(mapped, target.ID) {
				return "人工映射", false
			}
			method = "人工映射"
		case groups[d.ID] != "" || groups[target.ID] != "":
			if groups[d.ID] != groups[target.ID] {
				return "逻辑库", false
			}
			method = "逻辑库"
		case prefix != "" && cdc.MatchNumericShardName(d.DBName, prefix):
			method = "分库前缀"
		case d.DBName == target.DBName:
			continue
		case prefix == "" && sameHistoryShard(d.DBName, target.DBName):
			method = historyShardBasis
		default:
			return "库名", false
		}
	}
	return method, true
}

func (h *TicketHandler) publicationSources(tid, engine string, targets []store.Database, events []store.DDLEvent, prefix string) (map[string]store.Database, map[string]string, error) {
	logical, err := h.Store.LogicalDatabases(tid)
	if err != nil {
		return nil, nil, err
	}
	groups := map[string]string{}
	for _, g := range logical {
		if g.Engine == engine {
			for _, id := range g.Members {
				groups[id] = g.ID
			}
		}
	}
	dbs, err := h.Store.ReleaseDatabases(tid)
	if err != nil {
		return nil, nil, err
	}
	mapping := map[string][]string{}
	for _, e := range events {
		if e.Kind == "map" && e.Source != "" {
			mapping[e.Source] = e.Targets
		}
	}
	basis := map[string]string{}
	allowed := map[string]store.Database{}
	for _, d := range dbs {
		mapped := mapping[mapKey(releaseSide{engine: strings.ToLower(engine), issue: store.ReleaseDDL{TenantID: tid, InstanceID: d.InstanceID, DBName: d.DBName}})]
		method, ok := publicationSourceBasis(d, targets, groups, mapped, prefix)
		basis[d.ID] = method
		if ok {
			allowed[d.ID] = d
		}
	}

	return allowed, basis, nil
}

func canRepublish(status string) bool {
	switch status {
	case store.StatusFailed, store.StatusRejected, store.StatusCanceled, store.StatusStopped:
		return true
	}
	return false
}

// Recover missing revision evidence only from a complete statement trace.
// Never substitute another ticket's revision or write synthetic history.
func (h *TicketHandler) publicationTimes(ctx context.Context, tid string) (map[string]string, map[string]bool, error) {
	times, err := h.Store.MatchExecutionTimes(ctx, tid)
	if err != nil {
		return nil, nil, err
	}
	fallback := map[string]bool{}
	rows, err := h.Store.QueryContext(ctx, `SELECT t.id,t.instance_id,t.db_name,t.sql_content,t.execute_result
 FROM tbl_issues t LEFT JOIN tbl_issue_sql_versions v ON v.issue_id=t.id AND v.version_no=t.current_version_no
 WHERE t.tenant_id=? AND t.issue_type='ddl' AND t.status='executed' AND COALESCE(t.execute_result,'')<>''
 AND t.instance_id IS NOT NULL AND t.db_name IS NOT NULL AND t.sql_content IS NOT NULL
 AND (COALESCE(t.current_version_no,0)=0 OR ((v.issue_id IS NULL OR (v.sql_content=t.sql_content AND v.land_status='done' AND v.logical_sha<>'')) AND NOT EXISTS (
 SELECT 1 FROM tbl_db_revisions r WHERE r.issue_id=t.id AND r.version_no=t.current_version_no AND r.instance_id=t.instance_id AND r.db_name=t.db_name)))`, tid)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, inst, db, raw, result string
		if err := rows.Scan(&id, &inst, &db, &raw, &result); err != nil {
			return nil, nil, err
		}
		if at := legacyDDLTime(inst, db, raw, result); at != "" && times[id] == "" {
			times[id] = at
			fallback[id] = true
		}
	}
	return times, fallback, rows.Err()
}

func legacyDDLTime(inst, db, raw, result string) string {
	r := ticketexec.Parse(result)
	if r == nil || !r.Success || r.Skipped || r.RolledBack || r.Compacted || r.FailCount != 0 || r.EndedAt == "" {
		return ""
	}
	parts, err := ddlmatch.Proof(raw)
	if err != nil {
		return ""
	}
	n := 0
	for _, rec := range r.Records {
		if rec.InstanceID != inst || rec.DB != db {
			continue
		}
		p, e := ddlmatch.Proof(rec.SQL)
		if rec.Status != "success" || e != nil || len(p) != 1 || n >= len(parts) || p[0].Key != parts[n].Key {
			return ""
		}
		n++
	}
	if n != len(parts) {
		return ""
	}
	return r.EndedAt
}

func publicationBasis(method string, fallback bool) string {
	if fallback {
		return method + " · 逐条明细核验"
	}
	return method
}
func serviceDiff(a, b string) bool {
	return ddlsvc.NormalizeServiceSet(a) != ddlsvc.NormalizeServiceSet(b)
}
func (h *TicketHandler) publicationServiceStrict(tid string) (bool, error) {
	t, err := h.Store.GetTenant(tid)
	if err != nil {
		return false, err
	}
	if t == nil {
		return false, store.ErrChangeConflict
	}
	if t.DDLRequireService != 0 {
		return true, nil
	}
	return h.Store.StrictDDLBindings(tid)
}
func publicationWarnings(w []string, no, test, prod, basis, testDB, prodDB string) []string {
	if serviceDiff(test, prod) {
		w = append(w, no+" 与生产工单的服务信息不同，请核对业务归属")
	}
	if basis == "分库前缀" {
		w = append(w, no+" 按分库前缀匹配，请核对目标库范围")
	}
	if basis == historyShardBasis {
		w = append(w, fmt.Sprintf("%s 按数字后缀匹配，请确认测试库 %s 与生产库 %s 属于同一业务。关联不会扩大生产执行范围。", no, testDB, prodDB))
	}
	return w
}
