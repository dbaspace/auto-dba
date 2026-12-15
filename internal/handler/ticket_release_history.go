package handler

import (
	"strings"
	"unicode"

	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
)

// useHistoricalTargets 用生产工单执行结果里已经成功的目标替换库列表。
// 读不到执行结果时保持原来的范围列表。不把这些库写成已落地。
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
