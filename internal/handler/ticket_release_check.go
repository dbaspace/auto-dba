package handler

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/config"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"auto-dba/internal/ticketver"
)

type releaseSide struct {
	issue  store.ReleaseDDL
	engine string
	group  string
	sha    string
}

type prodDB struct {
	InstanceID string
	DBName     string
	InstName   string
}

type releaseRow struct {
	seq              int64
	evidenceKey      string
	Snapshot         *store.DDLEvent `json:"snapshot,omitempty"`
	NewTargets       []string        `json:"new_targets,omitempty"`
	snapshotKey      string
	autoBeforeReview string

	Reasons  []string        `json:"reasons,omitempty"`
	Other    []releaseTarget `json:"other,omitempty"`
	Basis    string          `json:"basis"`
	Override string          `json:"override,omitempty"`
	Auto     string          `json:"auto_status"`
	Prefix   string          `json:"prefix,omitempty"`

	CanCreate bool   `json:"can_create"`
	Intent    string `json:"intent,omitempty"`
	Version   string `json:"release_version,omitempty"`

	Method  string           `json:"method"`
	Review  bool             `json:"review"`
	Mapping []string         `json:"mapping,omitempty"`
	Events  []store.DDLEvent `json:"events,omitempty"`

	TestDB         string `json:"test_db"`
	Engine         string `json:"engine"`
	Tenant         string `json:"tenant"`
	RequireService bool   `json:"require_service"`

	LogicalSHA    string       `json:"logical_sha"`
	Conclusion    string       `json:"conclusion"`
	TestTicketNo  string       `json:"test_ticket_no"`
	TestTicketID  string       `json:"test_ticket_id"`
	TestTickets   []prodTicket `json:"test_tickets,omitempty"`
	ProdTicketNo  string       `json:"prod_ticket_no,omitempty"`
	ProdTicketID  string       `json:"prod_ticket_id,omitempty"`
	ProdTickets   []prodTicket `json:"prod_tickets,omitempty"`
	TestSubmitter string       `json:"test_submitter,omitempty"`
	TestCreatedAt string       `json:"test_created_at,omitempty"`
	SQLSnippet    string       `json:"sql_snippet"`
	ProdInstances []string     `json:"prod_instances"`
	ProdScope     int          `json:"prod_scope"`
	ProdDone      int          `json:"prod_done"`
	Databases     []releaseDB  `json:"databases"`
	HistoryNote   string       `json:"history_note,omitempty"`
	ServiceNames  []string     `json:"service_names,omitempty"`
	serviceIDs    []string     `json:"-"`
}

type prodTicket struct {
	Status   string `json:"status,omitempty"`
	TicketNo string `json:"ticket_no"`
	TicketID string `json:"ticket_id"`
}

type releaseDB struct {
	RegisteredID string       `json:"registered_id,omitempty"`
	Env          string       `json:"env,omitempty"`
	Tickets      []prodTicket `json:"tickets,omitempty"`
	Blocked      string       `json:"blocked,omitempty"`
	InstanceID   string       `json:"instance_id"`
	InstanceName string       `json:"instance_name"`
	DBName       string       `json:"db_name"`
	Landed       bool         `json:"landed"`
	Historical   bool         `json:"historical,omitempty"`
}

type releaseBoard struct {
	Correct bool            `json:"correct"`
	Data    []releaseRow    `json:"data"`
	Targets []releaseTarget `json:"targets"`
	Manage  bool            `json:"manage"`
	Audit   bool            `json:"audit"`
	Scanned int             `json:"scanned"`
	Limit   int             `json:"limit"`
}

func (h *TicketHandler) DDLReleaseCheck(c *gin.Context) {
	if result := h.loadReleaseBoard(c); result != nil {
		c.JSON(http.StatusOK, result)
	}
}
func (h *TicketHandler) loadReleaseBoard(c *gin.Context) *releaseBoard {
	if h == nil || h.Store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "存储未就绪"})
		return nil
	}
	tid := effectiveListTenantID(h.Store, c)
	if tid == "" && !auditScope(h.Store, c) {
		c.JSON(403, gin.H{"message": "请选择租户"})
		return nil
	}
	board, err := h.buildReleaseBoard(c.Request.Context(), tid, "", "")
	if err != nil {
		c.JSON(500, gin.H{"message": "读取 DDL 版本对照失败"})
		return nil
	}
	out := board.Data
	h.fillReleaseServiceNames(out)
	manage := h.canManageRelease(c)
	for i := range out {
		out[i].CanCreate = out[i].Override == "" && !auditScope(h.Store, c) && (manage || out[i].TestSubmitter == middleware.Username(c))
	}
	if !manage {
		board.Targets = nil
	}
	board.Manage = manage
	board.Correct = manage || h.canCorrectRelease(c)
	board.Audit = auditScope(h.Store, c)
	return board
}

func (h *TicketHandler) buildReleaseBoard(ctx context.Context, tid, prodID, testID string) (*releaseBoard, error) {
	issues, err := h.Store.ListDDLForRelease(tid)
	if err != nil {
		return nil, err
	}
	insts, err := h.Store.ListInstancesPageContext(ctx, tid, "", "")
	if err != nil {
		return nil, err
	}
	byID := map[string]*store.Instance{}
	for i := range insts {
		byID[insts[i].ID] = &insts[i]
	}
	groupOf := h.tenantEnvGroup(tid)
	dbs, err := h.Store.ReleaseDatabases(tid)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, db := range dbs {
		if byID[db.InstanceID] == nil {
			missing = append(missing, db.InstanceID)
		}
	}
	shared, err := h.Store.GetInstancesByIDsPageContext(ctx, missing)
	if err != nil {
		return nil, err
	}
	for id, inst := range shared {
		byID[id] = inst
	}
	envs, err := h.Store.ListEnvironments()
	if err != nil {
		return nil, err
	}
	codes := map[string]string{}
	for _, env := range envs {
		codes[env.ID] = env.Code
	}
	envOf := func(inst *store.Instance) string {
		if inst == nil {
			return ""
		}
		if code := strings.TrimSpace(codes[inst.EnvID]); code != "" {
			return code
		}
		return strings.TrimSpace(inst.IDC)
	}
	var targets, other []releaseTarget
	owners := map[string]string{}
	registered := map[string]string{}
	for _, db := range dbs {
		inst := byID[db.InstanceID]
		if inst == nil {
			continue
		}
		owner := db.TenantID
		if owner == "" {
			owner = inst.TenantID
		}
		registered[db.InstanceID+"\x00"+db.DBName] = db.ID
		owners[db.InstanceID+"\x00"+db.DBName] = owner
		if owner == "" {
			continue
		}
		target := releaseTarget{ID: db.ID, Instance: inst.ID, Name: inst.Name, DB: db.DBName, Engine: strings.ToLower(strings.TrimSpace(inst.DBType)), Tenant: owner, Env: envOf(inst)}
		if groupOf(inst) == ticketenv.CodeProd {
			targets = append(targets, target)
		} else {
			other = append(other, target)
		}
	}
	events, err := h.Store.DDLEvents(tid)
	if err != nil {
		return nil, err
	}
	var rows []releaseSide
	for _, it := range issues {
		inst := byID[it.InstanceID]
		if inst == nil || (inst.TenantID != it.TenantID && owners[it.InstanceID+"\x00"+it.DBName] != it.TenantID) {
			continue
		}
		group := groupOf(inst)
		if group != ticketenv.CodeTest && group != ticketenv.CodeProd {
			continue
		}
		rows = append(rows, releaseSide{
			issue: it, engine: strings.ToLower(strings.TrimSpace(inst.DBType)), group: group,
			sha: ticketver.LogicalSHA(store.IssueTypeDDL, it.SQLContent, it.NeedRollback),
		})
	}
	if prodID != "" && !slices.ContainsFunc(rows, func(s releaseSide) bool {
		return s.issue.ID == prodID && s.group == ticketenv.CodeProd && s.issue.Status == store.StatusExecuted
	}) {
		return &releaseBoard{}, nil
	}
	tenants, err := h.Store.ListTenants()
	if err != nil {
		return nil, err
	}
	policies := map[string]store.Tenant{}
	for _, t := range tenants {
		policies[t.ID] = t
	}
	var out []releaseRow
	board := newBoardIndex(rows, targets, events)
	for _, g := range board.groups(rows) {
		if prodID != "" && !slices.ContainsFunc(g.prods, func(p releaseSide) bool { return p.issue.ID == prodID }) {
			continue
		}
		test := g.tests[0].issue
		if testID != "" && test.ID != testID {
			continue
		}
		scope, problem := board.scope(g.tests[0], g.prods)
		item := h.releaseRowFromGroup(g.releaseGroup, scope)
		item.Method = g.method
		item.Review = g.review || problem != ""
		item.Reasons = append(item.Reasons, g.reasons...)
		if problem != "" {
			item.Reasons = append(item.Reasons, problem)
		}
		item.Prefix, _ = boardPrefix(g.tests[0])
		if item.ProdScope == 0 && problem == "" {
			reason := "未匹配生产库，请核对库名、登记信息和生产环境分组"
			if len(g.prods) > 0 {
				reason = "生产工单目标未匹配已登记生产库，请核对库归属和环境分组"
			}
			item.Reasons = append(item.Reasons, reason)
		}
		for _, db := range other {
			if targetMatches(db, g.tests[0]) {
				item.Other = append(item.Other, db)
			}
		}
		item.Mapping = board.mappings[mapKey(g.tests[0])]
		for _, t := range append(append([]releaseSide{}, g.tests...), g.prods...) {
			for _, event := range board.history[t.issue.ID] {
				if t.issue.ID == test.ID {
					switch event.Kind {
					case "intent":
						item.Intent = event.Value
					case "version":
						item.Version = event.Value
					}
				}
				event.Source = ""
				item.Events = append(item.Events, event)
			}
		}
		owner := owners[test.InstanceID+"\x00"+test.DBName]
		if owner == "" {
			owner = byID[test.InstanceID].TenantID
		}
		policy := policies[owner]
		item.RequireService = policy.DDLRequireService != 0
		item.Tenant = policies[test.TenantID].Name
		for i := range item.Databases {
			db := &item.Databases[i]
			db.RegisteredID = registered[db.InstanceID+"\x00"+db.DBName]
			db.Env = envOf(byID[db.InstanceID])
			for _, p := range g.prods {
				if coversTarget(p, releaseTarget{Tenant: test.TenantID, Engine: item.Engine, Instance: db.InstanceID, DB: db.DBName}) {
					db.Tickets = append(db.Tickets, prodTicket{TicketID: p.issue.ID, TicketNo: p.issue.TicketNo, Status: p.issue.Status})
					switch p.issue.Status {
					case store.StatusPending, store.StatusApproved, store.StatusRunning:
						db.Blocked = "已有在途生产工单"
					case store.StatusExecuted:
						if !db.Landed {
							db.Blocked = "已有成功工单，请核对逐库记录"
						}
					}
				}
			}
		}
		item.resolveStatus(g)
		out = append(out, item)
	}
	if out == nil {
		out = []releaseRow{}
	}
	return &releaseBoard{Data: out, Targets: targets, Scanned: len(issues), Limit: 1000}, nil
}

func (h *TicketHandler) releaseRowFromGroup(g releaseGroup, scope []prodDB) releaseRow {
	rep := groupRep(g)
	prods := g.prodPtrs()

	var matched []*releaseSide
	for _, p := range prods {
		if p.sha == g.sha && sameDDLText(g.sql, p.issue.SQLContent) {
			matched = append(matched, p)
		}
	}
	counted := landScope(scope, func(instanceID, dbName string) bool {
		for _, p := range matched {
			if h.Store.HasReleaseRevision(p.issue.TenantID, p.issue.ID, instanceID, dbName, g.sha) {
				return true
			}
		}
		return false
	}, h.prodExecHits(matched), true)
	conclusion, dbs, done := finishReleaseLanding(len(prods) > 0, len(scope), historicalReleaseSet(&rep, prods), counted)
	item := releaseRow{
		TestDB: rep.issue.DBName, Engine: rep.engine, LogicalSHA: g.sha, Conclusion: conclusion,
		TestTicketNo: g.tests[0].issue.TicketNo, TestTicketID: g.tests[0].issue.ID,
		TestTickets:   testTicketRefs(g.tests),
		TestSubmitter: distinctSubmitters(g.tests),
		TestCreatedAt: strings.TrimSpace(g.tests[0].issue.CreatedAt),
		SQLSnippet:    strings.TrimSpace(g.sql), ProdInstances: prodInstNames(scope),
		ProdScope: len(scope), ProdDone: done, Databases: dbs, ProdTickets: prodTicketRefs(prods),
	}
	if len(prods) > 0 {
		item.ProdTicketNo = prods[0].issue.TicketNo
		item.ProdTicketID = prods[0].issue.ID
	}
	for _, t := range g.tests {
		item.serviceIDs = append(item.serviceIDs, t.issue.BizServiceID)
	}
	for _, p := range prods {
		item.serviceIDs = append(item.serviceIDs, p.issue.BizServiceID)
	}
	if conclusion == ticketver.ConclusionHistoryDone && len(prods) > 0 {
		item.HistoryNote = "无逐库落地记录"
		markHistoricalDBs(item.Databases)
	}
	return item
}

func (h *TicketHandler) fillReleaseServiceNames(rows []releaseRow) {
	if h == nil || h.Store == nil {
		return
	}
	var ids []string
	for _, row := range rows {
		for _, raw := range row.serviceIDs {
			ids = append(ids, strings.Split(raw, ",")...)
		}
	}
	names, err := h.Store.BizServiceNames(ids)
	if err != nil {
		return
	}
	for i := range rows {
		seen := map[string]struct{}{}
		for _, raw := range rows[i].serviceIDs {
			for _, id := range strings.Split(raw, ",") {
				id = strings.TrimSpace(id)
				if id == "" {
					continue
				}
				name := strings.TrimSpace(names[id])
				if name == "" {
					for _, event := range rows[i].Events {
						if old := event.Services[id]; old != "" {
							name = old + "（历史）"
						}
					}
					if name == "" {
						name = "服务已删除"
					}
				}
				if _, ok := seen[name]; ok {
					continue
				}
				seen[name] = struct{}{}
				rows[i].ServiceNames = append(rows[i].ServiceNames, name)
			}
		}
	}
}

func (h *TicketHandler) envGroupOf(c *gin.Context) func(*store.Instance) string {
	return h.tenantEnvGroup(effectiveListTenantID(h.Store, c))
}
func (h *TicketHandler) tenantEnvGroup(tid string) func(*store.Instance) string {
	var configured []config.TicketEnvGroup
	if live := config.Live(); live != nil {
		configured = live.Ticket.EnvGroups
	}
	resolved := ticketenv.Resolve(configured, h.tenantEnvCodes(tid))
	envs, _ := h.Store.ListEnvironments()
	codeByID := map[string]string{}
	for _, e := range envs {
		codeByID[e.ID] = e.Code
	}
	return func(inst *store.Instance) string {
		if inst == nil {
			return ""
		}
		code := strings.TrimSpace(codeByID[inst.EnvID])
		if code == "" {
			code = strings.TrimSpace(inst.IDC)
		}
		for _, g := range resolved.Groups {
			for _, c := range g.Codes {
				if strings.EqualFold(c, code) {
					return g.Code
				}
			}
		}
		return ""
	}
}

func allHistoricalProd(prods []*releaseSide) bool {
	if len(prods) == 0 {
		return false
	}
	for _, p := range prods {
		if p.issue.Status != store.StatusExecuted || p.issue.CurrentVersionNo != 0 {
			return false
		}
	}
	return true
}

func prodTicketRefs(prods []*releaseSide) []prodTicket {
	out := make([]prodTicket, 0, len(prods))
	for _, p := range prods {
		if p == nil || strings.TrimSpace(p.issue.TicketNo) == "" {
			continue
		}
		out = append(out, prodTicket{TicketNo: p.issue.TicketNo, TicketID: p.issue.ID, Status: p.issue.Status})
	}
	return out
}

func prodInstNames(rows []prodDB) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, r := range rows {
		if _, ok := seen[r.InstName]; ok {
			continue
		}
		seen[r.InstName] = struct{}{}
		out = append(out, r.InstName)
	}
	if out == nil {
		out = []string{}
	}
	return out
}

func findInst(insts []store.Instance, id string) *store.Instance {
	for i := range insts {
		if insts[i].ID == id {
			return &insts[i]
		}
	}
	return nil
}
