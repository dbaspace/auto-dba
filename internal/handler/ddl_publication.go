package handler

import (
	"auto-dba/internal/cdc"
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
	ID     string          `json:"id"`
	No     string          `json:"no"`
	User   string          `json:"user"`
	DB     string          `json:"db"`
	At     string          `json:"at"`
	Parts  []ddlmatch.Part `json:"parts"`
	ticket store.ReleaseDDL
	Score  int  `json:"score"`
	Mine   bool `json:"mine"`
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
			if prefix == "" && it.DBName == d.DBName || prefix != "" && len(cdc.FilterNumericShardNames([]string{d.DBName}, prefix)) > 0 {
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
	allowed, err := h.publicationSources(tid, engine, targets, events)
	if err != nil {
		return nil, err
	}
	times, err := h.publicationTimes(ctx, tid)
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
	err = h.Store.VisitBoardDDL(ctx, tid, func(t store.ReleaseDDL, meta store.Instance) {
		states[t.ID] = t.Status
		d, ok := allowed[t.DatabaseID]
		if intents[t.ID] != "" || !ok || t.InstanceID != d.InstanceID || t.DBName != d.DBName || times[t.ID] == "" || env(&meta) != ticketenv.CodeTest || !admin && !grants[t.DatabaseID] && (user == "" || t.Submitter != user && !assigneeIs(t.AssignedTo, user)) || ddlsvc.NormalizeServiceSet(t.BizServiceID) != ddlsvc.NormalizeServiceSet(it.BizServiceID) {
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
		if inst := byID[t.InstanceID]; historical[t.ID] || pending[t.ID] || inst == nil || inst.DBType != engine {
			continue
		}
		parts, e := ddlmatch.Proof(t.SQLContent)
		if e != nil {
			continue
		}
		for i := range parts {
			parts[i].Used = used[t.ID][i+1]
		}
		if !slices.ContainsFunc(parts, func(p ddlmatch.Part) bool { return !p.Used }) {
			continue
		}
		items = append(items, publicationCandidate{t.ID, t.TicketNo, t.Submitter, t.DBName, times[t.ID], parts, t, 0, t.Submitter == user})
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
			items[i].Score = score(t.Parts, configs[t.ID])
		}
	}
	if preview != nil && !cfg.Table {
		preview["suggestion"] = ddlmatch.Suggest(prodParts)
	}
	if len(ids) == 0 {
		return items, errors.New("生产 DDL 必须选择已执行成功的测试工单")
	}
	var sources []ddlmatch.Source
	for _, t := range items {
		if slices.Contains(ids, t.ID) {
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
	allowed, err := h.publicationSources(it.TenantID, engine, targets, events)
	if err != nil {
		return nil, err
	}
	env := h.tenantEnvGroup(it.TenantID)
	frozen := map[string]bool{}
	times, err := h.publicationTimes(context.Background(), it.TenantID)
	if err != nil {
		return nil, err
	}
	var sources []ddlmatch.Source
	configs := map[string]ddlmatch.Shards{}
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
		if e.Publication.Rule == "logical-v2" {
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

func (h *TicketHandler) publicationSources(tid, engine string, targets []store.Database, events []store.DDLEvent) (map[string]store.Database, error) {
	logical, err := h.Store.LogicalDatabases(tid)
	if err != nil {
		return nil, err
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
		return nil, err
	}
	mapping := map[string][]string{}
	for _, e := range events {
		if e.Kind == "map" && e.Source != "" {
			mapping[e.Source] = e.Targets
		}
	}
	allowed := map[string]store.Database{}
	for _, d := range dbs {
		mapped := mapping[mapKey(releaseSide{engine: strings.ToLower(engine), issue: store.ReleaseDDL{TenantID: tid, InstanceID: d.InstanceID, DBName: d.DBName}})]
		ok := true
		for _, target := range targets {
			if len(mapped) > 0 {
				if !slices.Contains(mapped, target.ID) {
					ok = false
					break
				}
				continue
			}
			if groups[d.ID] != groups[target.ID] || groups[d.ID] == "" && d.DBName != target.DBName {
				ok = false
				break
			}
		}
		if ok {
			allowed[d.ID] = d
		}
	}

	return allowed, nil
}

func canRepublish(status string) bool {
	switch status {
	case store.StatusFailed, store.StatusRejected, store.StatusCanceled, store.StatusStopped:
		return true
	}
	return false
}

// A pre-version ticket needs successful per-statement records for this exact
// database. An aggregate status alone cannot establish the executed SQL.
func (h *TicketHandler) publicationTimes(ctx context.Context, tid string) (map[string]string, error) {
	times, err := h.Store.MatchExecutionTimes(ctx, tid)
	if err != nil {
		return nil, err
	}
	rows, err := h.Store.QueryContext(ctx, `SELECT id,instance_id,db_name,sql_content,execute_result FROM tbl_issues
 WHERE tenant_id=? AND issue_type='ddl' AND status='executed' AND COALESCE(current_version_no,0)=0 AND COALESCE(execute_result,'')<>''`, tid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, inst, db, raw, result string
		if err := rows.Scan(&id, &inst, &db, &raw, &result); err != nil {
			return nil, err
		}
		times[id] = legacyDDLTime(inst, db, raw, result)
	}
	return times, rows.Err()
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
