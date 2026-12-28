package handler

import (
	"slices"
	"sort"
	"strconv"
	"strings"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"github.com/gin-gonic/gin"
)

func boardTicketStatus(s string) string {
	switch s {
	case store.StatusPending:
		return "待审批"
	case store.StatusApproved:
		return "待执行"
	case store.StatusScheduled:
		return "定时执行"
	case store.StatusPaused:
		return "已暂停"
	case store.StatusRunning:
		return "执行中"
	case store.StatusRejected:
		return "已拒绝"
	case store.StatusStopped:
		return "已停止"
	case store.StatusCanceled:
		return "已取消"
	case store.StatusFailed:
		return "执行失败"
	case store.StatusExecuted:
		return "执行成功"
	default:
		return s
	}
}

// Keep the release matcher and gate independent of the tracking-only rows.
// For standalone tickets the first side is the row identity, not proof of test execution.
func (b *boardIndex) allGroups(rows []releaseSide) []boardGroup {
	groups := b.groups(rows)
	seen := map[string]bool{}
	for _, g := range groups {
		for _, s := range g.tests {
			seen[s.issue.ID] = true
		}
		for _, s := range g.prods {
			seen[s.issue.ID] = true
		}
	}
	for _, s := range rows {
		if seen[s.issue.ID] {
			continue
		}
		g := boardGroup{releaseGroup: releaseGroup{tests: []releaseSide{s}, sql: s.issue.SQLContent, sha: s.sha}, method: "环境未识别"}
		switch s.group {
		case ticketenv.CodeTest:
			g.method = "测试流程中"
		case ticketenv.CodeProd:
			g.method = "独立生产单"
			g.prods = []releaseSide{s}
		}
		groups = append(groups, g)
	}
	// A new production submission must surface even when its test is years old.
	newest := map[string]releaseSide{}
	for _, g := range groups {
		latest := g.tests[0]
		for _, s := range g.tests {
			if earlierRelease(latest, s) {
				latest = s
			}
		}
		for _, s := range g.prods {
			if earlierRelease(latest, s) {
				latest = s
			}
		}
		newest[g.tests[0].issue.ID] = latest
	}
	sort.SliceStable(groups, func(i, j int) bool {
		return earlierRelease(newest[groups[j].tests[0].issue.ID], newest[groups[i].tests[0].issue.ID])
	})
	return groups
}

func (h *TicketHandler) visibleReleaseBoard(c *gin.Context, tid string) *releaseBoard {
	user, uid := strings.TrimSpace(middleware.Username(c)), middleware.UserID(c)
	audit := auditScope(h.Store, c)
	global := audit || h.canViewPlatformWorkbench(c)
	localAdmin := h.canManageRelease(c)
	changeAdmin := h.changeAdmin(c)
	tenantAdmin, _ := h.Store.UserIsTenantAdmin(uid, tid)
	all := global || localAdmin || tenantAdmin || middleware.IsPrivileged(middleware.Role(c))
	view := c.Query("view")
	if view != "mine" && view != "all" {
		view = "all"
		if !all && c.Query("ticket") == "" {
			view = "mine"
		}
	}
	scope := tid
	if global {
		scope = c.Query("tenant")
	}
	if !global && c.Query("tenant") != "" && c.Query("tenant") != tid {
		c.JSON(403, gin.H{"message": "无权查看该租户"})
		return nil
	}
	source := c.Query("source")
	if source != "" || c.Query("candidate") != "" {
		scope = tid
		view = "all"
	}
	// Resolve associations before filtering so a production submitter retains the matching test.
	keep := func(g boardGroup) bool {
		matches := func(s releaseSide) bool {
			own := user != "" && strings.EqualFold(s.issue.Submitter, user)
			return (view == "mine" && own) || (view == "all" && (all || own || assigneeIs(s.issue.AssignedTo, user)))
		}
		return slices.ContainsFunc(g.tests, matches) || slices.ContainsFunc(g.prods, matches)
	}
	var board *releaseBoard
	var err error
	if source != "" {
		board, err = h.queryReleaseBoard(c.Request.Context(), scope, "", source, c.Query("text"), keep)
	} else {
		key := boardAudience{Tenant: tid, Scope: scope, UserID: uid, Username: user, View: view, Text: c.Query("text"), All: all}
		board, err = h.listReleaseGroups(c.Request.Context(), key, c.Query("refresh") == "1", keep)
	}
	if err != nil {
		c.JSON(500, gin.H{"message": "读取 DDL 版本对照失败"})
		return nil
	}
	board.View = view
	board.Global = global
	board.Manage = localAdmin
	board.Correct = localAdmin || h.canCorrectRelease(c)
	board.Audit = audit

	// A whitelist grants the overview, not cross-tenant SQL access.
	crossDetail := audit || middleware.IsAdminRole(middleware.Role(c)) || h.userInDBATenant(uid)
	if global && !crossDetail {
		crossDetail, _ = h.Store.UserIsPlatformAdmin(uid)
	}
	granted := map[string]string{}
	if !crossDetail && tid != "" {
		direct, err := h.Store.ListGrantedDatabasesContext(c.Request.Context(), tid, uid, "", "")
		if err != nil {
			c.JSON(500, gin.H{"message": "读取库授权失败"})
			return nil
		}
		via, err := h.Store.ListDatabasesViaInstanceAccessContext(c.Request.Context(), tid, uid, "", "")
		if err != nil {
			c.JSON(500, gin.H{"message": "读取实例授权失败"})
			return nil
		}
		for _, db := range append(direct, via...) {
			granted[db.ID] = db.InstanceID + "\x00" + db.DBName
		}
	}
	allowHistory := historyAdmin(c, h.Store)
	mayHandle := forceSession(c, allowHistory) && serviceSession(c)
	board.filterRemoved(tid, c.Query("ticket"), mayHandle && source == "" && c.Query("candidate") == "")
	for i := range board.Data {
		r := &board.Data[i]
		local := tid != "" && r.TenantID == tid

		allowed := map[string]bool{}
		for _, m := range r.members {
			own := user != "" && strings.EqualFold(m.Submitter, user)
			reviewer := assigneeIs(m.AssignedTo, user)

			key := m.InstanceID + "\x00" + m.DBName
			registered := board.registered[key]
			available := registered != "" && board.owners[key] == r.TenantID
			if !available && m.DatabaseID != "" {
				available = granted[m.DatabaseID] == key
			}
			if !available && m.DatabaseID == "" && r.Prefix != "" {
				available = len(r.Databases) > 0 || len(r.Other) > 0
			}
			allowed[m.ID] = crossDetail || (local && available) || (!local && (own || reviewer))
		}

		r.Writable = !r.Removed && !r.Closed && !r.Referenced && local && !audit && (r.Kind == "test" || r.Kind == "prod")
		r.CanCreate = !r.Removed && !r.Closed && local && (r.Writable || changeAdmin) && r.Kind == "test" && r.Override == "" && r.IntentStatus == "" && (changeAdmin || r.TestSubmitter == user)
		for _, refs := range [][]prodTicket{r.TestTickets, r.ProdTickets} {
			for j := range refs {
				if !allowed[refs[j].TicketID] {
					refs[j].Restricted = true
					r.Restricted = true
				}
			}
		}
		if localAdmin && r.Writable && !r.Restricted {
			for j, ref := range r.TestTickets {
				// Tenant-filtered inventories can omit transferred registrations.
				// Resolve the actual owner only when the intent dialog opens.
				r.TestTickets[j].CheckIntent = ref.TargetID == ""
			}
		}
		r.Inspect = mayHandle && len(r.ProdTickets) == 0 && r.singleExecutedTest()
		if allowHistory && !r.Removed && !r.Closed && !r.Restricted && !board.blockedHistory[r.TestTicketID] && len(r.members) > 0 && board.historyOwned(r.members[0], r.TenantID) {
			r.setHistoryActions(tid, uid)
		}
		if r.Restricted {
			r.CanCreate = false
			r.Writable = false
			r.Reasons = append(r.Reasons, "当前仅可查看摘要，请核对工单权限及库授权")
			r.Change = nil
			r.ChangeServices = ""
			r.ChangeInstance = ""
			r.SQLSnippet = ""
			r.LogicalSHA = ""
			r.Events = nil
			r.Snapshot = nil
			r.Basis = ""
			for j := range r.Databases {
				for k, t := range r.Databases[j].Tickets {
					r.Databases[j].Tickets[k].Restricted = !allowed[t.TicketID]
				}
			}
		}
	}

	board.describeHistory(allowHistory)
	h.fillReleaseServiceNames(board.Data)
	targets := board.Targets
	board.Targets = nil
	if localAdmin && !audit {
		for _, t := range targets {
			if t.Tenant == tid {
				board.Targets = append(board.Targets, t)
			}
		}
	}
	if source == "" {
		if mode := c.Query("candidate"); mode != "" {
			instance, name := c.Query("instance"), c.Query("db")
			board.Data = slices.DeleteFunc(board.Data, func(r releaseRow) bool {
				if !r.CanCreate || r.Change == nil || r.Intent != "" || r.Review {
					return true
				}
				if mode == "test" {
					return r.ChangeInstance != instance || r.TestDB != name || len(r.ProdTickets) > 0
				}
				return !r.ReadyToPublish || !slices.ContainsFunc(r.Databases, func(db releaseDB) bool {
					return db.InstanceID == instance && db.DBName == name && !db.Landed && db.Blocked == "" && (len(r.Change.Targets) == 0 || slices.Contains(r.Change.Targets, db.RegisteredID))
				})
			})
		}
		board.paginate(c)
		if global && scope != "" {
			tenants, err := h.Store.ListTenants()
			if err == nil {
				for _, t := range tenants {
					board.Tenants[t.ID] = t.Name
				}
			}
		}
		if err := h.hydrateBoard(c.Request.Context(), board.Data); err != nil {
			c.JSON(409, gin.H{"message": "工单有变化，请刷新后重试"})
			return nil
		}
	}
	if source == "" && c.Query("candidate") == "" {
		if err := h.applyForceRights(c.Request.Context(), board, tid, forceSession(c, allowHistory)); err != nil {
			c.JSON(500, gin.H{"message": "核对历史工单发布范围失败"})
			return nil
		}
		h.applyServiceRights(c, board.Data)
	}
	if err := h.showBoardScopes(c, board.Data, granted); err != nil {
		c.JSON(500, gin.H{"message": "读取生产范围权限失败"})
		return nil
	}
	return board
}

func containsBoard(value, query string) bool {
	return query == "" || strings.Contains(strings.ToLower(value), strings.ToLower(strings.TrimSpace(query)))
}

func (b *releaseBoard) paginate(c *gin.Context) {
	q := c.Request.URL.Query()
	b.Counts = map[string]int{}
	b.CompletenessCounts = map[string]int{}
	status, completeness := q.Get("status"), q.Get("completeness")
	b.Tenants = map[string]string{}
	envs, services := map[string]bool{}, map[string]bool{}
	// Older clients and the production ticket picker keep their original page size.
	b.Limit = 20
	if sizes := q["page_size"]; len(sizes) == 1 && q.Get("source") == "" && q.Get("candidate") == "" {
		switch sizes[0] {
		case "10", "30", "50", "100", "200":
			b.Limit, _ = strconv.Atoi(sizes[0])
		}
	}
	b.Scanned = 0
	ticket := strings.TrimSpace(q.Get("ticket"))
	exact := false
	for _, r := range b.Data {
		for _, m := range r.members {
			if ticket != "" && strings.EqualFold(m.TicketNo, ticket) {
				exact = true
			}
		}
	}
	rows := make([]releaseRow, 0)
	for _, r := range b.Data {
		b.Tenants[r.TenantID] = r.Tenant
		matchTicket, matchDB, matchPerson := ticket == "", containsBoard(r.TestDB, q.Get("db")), false
		if r.Change != nil && !exact {
			matchTicket = matchTicket || containsBoard(r.Change.ID, ticket) || containsBoard(r.Change.Name, ticket)
		}
		for _, refs := range [][]prodTicket{r.TestTickets, r.ProdTickets} {
			for _, t := range refs {
				if t.Env != "" {
					envs[t.Env] = true
				}
				if strings.EqualFold(t.TicketNo, ticket) || (!exact && containsBoard(t.TicketNo, ticket)) {
					matchTicket = true
				}
				date := t.Created[:min(len(t.Created), 10)]
				if containsBoard(t.Submitter, q.Get("creator")) && (q.Get("env") == "" || q.Get("env") == t.Env) && date >= q.Get("start") && (q.Get("end") == "" || date <= q.Get("end")) {
					matchPerson = true
				}
			}
		}
		matchService := q.Get("service") == ""
		for _, s := range r.ServiceNames {
			services[s] = true
			if s == q.Get("service") {
				matchService = true
			}
		}
		for _, m := range r.members {
			matchDB = matchDB || containsBoard(m.DBName, q.Get("db"))
		}
		for _, db := range r.Databases {
			matchDB = matchDB || containsBoard(db.DBName, q.Get("db"))
		}
		if !matchTicket || !matchDB || !matchPerson || !matchService || !containsBoard(r.Version, q.Get("version")) || q.Get("link") != "" && q.Get("link") != r.LinkState || q.Get("text") != "" && (r.Restricted || !r.textMatch) {
			continue
		}
		// Count each filter across all pages with the other filter applied.
		matchStatus := status == "" || status == r.status()
		if matchStatus {
			b.CompletenessCounts[r.Completeness]++
		}
		if completeness != "" && completeness != r.Completeness {
			continue
		}
		b.Counts[r.status()]++
		b.Scanned++
		if matchStatus {
			rows = append(rows, r)
		}
	}
	for env := range envs {
		b.Envs = append(b.Envs, env)
	}
	for s := range services {
		b.Services = append(b.Services, s)
	}
	sort.Strings(b.Envs)
	sort.Strings(b.Services)
	b.Total = len(rows)
	page, _ := strconv.Atoi(q.Get("page"))
	b.Page = max(1, min(page, (len(rows)+b.Limit-1)/b.Limit))
	start := (b.Page - 1) * b.Limit
	b.Data = rows[start:min(start+b.Limit, len(rows))]
}
