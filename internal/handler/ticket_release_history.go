package handler

import (
	"strings"
	"unicode"

	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
	"auto-dba/internal/ticketver"
)

// useHistoricalTargets 用生产工单执行结果里已经成功的目标替换库列表。
// 读不到执行结果时保持原来的范围列表。不把这些库写成已落地。

func landKey(instanceID, dbName string) string {
	return strings.TrimSpace(instanceID) + "\x00" + strings.ToLower(strings.TrimSpace(dbName))
}

// execSuccessKeys 取出一份执行结果里已经成功的实例和库。失败目标不进入。
func execSuccessKeys(raw string) map[string]struct{} {
	out := map[string]struct{}{}
	for _, t := range historicalExecTargets(raw, nil, nil) {
		if strings.TrimSpace(t.InstanceID) == "" || strings.TrimSpace(t.DBName) == "" {
			continue
		}
		out[landKey(t.InstanceID, t.DBName)] = struct{}{}
	}
	return out
}

func mergeExecSuccess(dst map[string]struct{}, raw string) {
	if dst == nil {
		return
	}
	for k := range execSuccessKeys(raw) {
		dst[k] = struct{}{}
	}
}

type scopeLanding struct {
	Databases    []releaseDB
	Done         int
	RevisionDone int
}

// landScope 统计范围内每个库是否落地。落地表命中，或已执行工单的成功目标命中，都算落地。
// countExec 为 false 时只看落地表，供全部版本号为 0 的历史已执行使用。
func landScope(scope []prodDB, hasRevision func(instanceID, dbName string) bool, hits map[string]struct{}, countExec bool) scopeLanding {
	out := scopeLanding{Databases: make([]releaseDB, 0, len(scope))}
	for _, db := range scope {
		rev := hasRevision != nil && hasRevision(db.InstanceID, db.DBName)
		if rev {
			out.RevisionDone++
		}
		landed := rev
		if countExec {
			if _, ok := hits[landKey(db.InstanceID, db.DBName)]; ok {
				landed = true
			}
		}
		if landed {
			out.Done++
		}
		out.Databases = append(out.Databases, releaseDB{
			InstanceID: db.InstanceID, InstanceName: db.InstName, DBName: db.DBName, Landed: landed,
		})
	}
	return out
}

// finishReleaseLanding 在全部是版本号 0 的已执行、且没有落地记录时保持历史已执行。
// 其它情况用覆盖数：全部覆盖为已执行，一部分为部分执行，都没有为已提交未执行。
func finishReleaseLanding(hasProd bool, scopeN int, historicalSet bool, counted scopeLanding) (conclusion string, dbs []releaseDB, done int) {
	if historicalSet && counted.RevisionDone == 0 {
		dbs = append([]releaseDB(nil), counted.Databases...)
		for i := range dbs {
			dbs[i].Landed = false
		}
		return ticketver.ReleaseConclusion(hasProd, 0, scopeN, true), dbs, 0
	}
	return ticketver.ReleaseConclusion(hasProd, counted.Done, scopeN, false), counted.Databases, counted.Done
}

func (h *TicketHandler) prodExecHits(prods []*releaseSide) map[string]struct{} {
	hits := map[string]struct{}{}
	if h == nil || h.Store == nil {
		return hits
	}
	for _, p := range prods {
		if p == nil || p.issue.Status != store.StatusExecuted {
			continue
		}
		raw, err := h.Store.IssueExecuteResult(p.issue.ID)
		if err != nil {
			continue
		}
		mergeExecSuccess(hits, raw)
	}
	return hits
}

func historicalReleaseSet(test *releaseSide, prods []*releaseSide) bool {
	if !allHistoricalProd(prods) {
		return false
	}
	if test != nil && test.issue.CurrentVersionNo != 0 {
		return false
	}
	return true
}
func (h *TicketHandler) useHistoricalTargetsMany(issueIDs []string, insts []store.Instance, dbs *[]releaseDB, names *[]string) bool {
	if dbs == nil || names == nil {
		return false
	}
	seen := map[string]struct{}{}
	var all []prodDB
	loaded := false
	for _, id := range issueIDs {
		targets, ok := h.loadHistoricalTargets(id, insts)
		if !ok {
			continue
		}
		loaded = true
		for _, t := range targets {
			key := t.InstanceID + "\x00" + strings.ToLower(t.DBName) + "\x00" + t.InstName
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			all = append(all, t)
		}
	}
	if !loaded || len(all) == 0 {
		return false
	}
	*dbs = historicalReleaseDBs(all)
	*names = prodInstNames(all)
	return true
}

func (h *TicketHandler) useHistoricalTargets(issueID string, insts []store.Instance, dbs *[]releaseDB, names *[]string) bool {
	targets, ok := h.loadHistoricalTargets(issueID, insts)
	if !ok || len(targets) == 0 || dbs == nil || names == nil {
		return false
	}
	*dbs = historicalReleaseDBs(targets)
	*names = prodInstNames(targets)
	return true
}

func (h *TicketHandler) loadHistoricalTargets(issueID string, insts []store.Instance) ([]prodDB, bool) {
	if h == nil || h.Store == nil {
		return nil, false
	}
	raw, err := h.Store.IssueExecuteResult(issueID)
	if err != nil {
		return nil, false
	}
	byID := map[string]*store.Instance{}
	for i := range insts {
		byID[insts[i].ID] = &insts[i]
	}
	cache := map[string][]store.AccessDomain{}
	return historicalExecTargets(raw, byID, func(instanceID, host string) string {
		return h.lookupExecEnv(instanceID, host, cache)
	}), true
}

func markHistoricalDBs(dbs []releaseDB) {
	for i := range dbs {
		dbs[i].Historical = true
		dbs[i].Landed = false
	}
}

func historicalReleaseDBs(rows []prodDB) []releaseDB {
	out := make([]releaseDB, 0, len(rows))
	for _, db := range rows {
		out = append(out, releaseDB{
			InstanceID: db.InstanceID, InstanceName: db.InstName, DBName: db.DBName,
			Historical: true,
		})
	}
	return out
}

func (h *TicketHandler) lookupExecEnv(instanceID, host string, cache map[string][]store.AccessDomain) string {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" || h == nil || h.Store == nil {
		return ""
	}
	domains, ok := cache[instanceID]
	if !ok {
		list, err := h.Store.ListAccessDomainsByInstance(instanceID, "")
		if err != nil {
			list = nil
		}
		cache[instanceID] = list
		domains = list
	}
	host = execHost(host)
	fallback := ""
	for _, d := range domains {
		code := strings.TrimSpace(d.EnvCode)
		if code == "" {
			continue
		}
		if host != "" && strings.EqualFold(execHost(d.Domain), host) {
			return code
		}
		if fallback == "" {
			fallback = code
		}
	}
	return fallback
}

// historicalExecTargets 从执行结果里取出每个已经成功的实例和库。
// 名称优先用域名上的环境编码，其次实例 IDC，与工单详情「执行 SQL 影响」一致。
func historicalExecTargets(raw string, instByID map[string]*store.Instance, envCode func(instanceID, host string) string) []prodDB {
	res := ticketexec.Parse(raw)
	if res == nil {
		return nil
	}
	type acc struct {
		instID string
		db     string
		label  string
		bad    bool
	}
	var order []string
	groups := map[string]*acc{}
	touch := func(instID, db, host, instName string, bad bool) {
		instID = strings.TrimSpace(instID)
		db = strings.TrimSpace(db)
		host = strings.TrimSpace(host)
		if instID == "" && db == "" && host == "" {
			return
		}
		key := instID + "\x00" + db
		if instID == "" {
			key = host + "\x00" + db
		}
		g := groups[key]
		if g == nil {
			g = &acc{instID: instID, db: db, label: execTargetLabel(instByID[instID], instName, host, instID, envCode)}
			groups[key] = g
			order = append(order, key)
		}
		if bad {
			g.bad = true
		}
	}
	if len(res.Records) > 0 {
		for _, rec := range res.Records {
			st := strings.ToLower(strings.TrimSpace(rec.Status))
			touch(rec.InstanceID, rec.DB, rec.Host, rec.InstanceName, st != "success")
		}
	} else {
		for _, s := range res.SuccessSQLs {
			touch("", s.DB, s.Host, "", false)
		}
		for _, st := range res.TargetStats {
			if st.Failed > 0 || st.Success <= 0 {
				continue
			}
			touch("", st.DB, st.Host, "", false)
		}
	}
	var out []prodDB
	for _, key := range order {
		g := groups[key]
		if g == nil || g.bad {
			continue
		}
		out = append(out, prodDB{InstanceID: g.instID, DBName: g.db, InstName: g.label})
	}
	return out
}

func execTargetLabel(inst *store.Instance, instName, host, instID string, envCode func(instanceID, host string) string) string {
	env := ""
	if envCode != nil && inst != nil {
		env = strings.TrimSpace(envCode(inst.ID, host))
	} else if envCode != nil {
		env = strings.TrimSpace(envCode(instID, host))
	}
	if env != "" {
		return env
	}
	if inst != nil && strings.TrimSpace(inst.IDC) != "" {
		return strings.TrimSpace(inst.IDC)
	}
	if inst != nil && strings.TrimSpace(inst.Name) != "" {
		return strings.TrimSpace(inst.Name)
	}
	if strings.TrimSpace(instName) != "" {
		return strings.TrimSpace(instName)
	}
	if strings.TrimSpace(host) != "" {
		return strings.TrimSpace(host)
	}
	return strings.TrimSpace(instID)
}

func execHost(host string) string {
	host = strings.TrimSpace(host)
	i := strings.LastIndex(host, ":")
	if i <= 0 {
		return host
	}
	port := host[i+1:]
	if port == "" {
		return host
	}
	for _, r := range port {
		if !unicode.IsDigit(r) {
			return host
		}
	}
	return host[:i]
}
