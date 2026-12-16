package handler

import (
	"net/http"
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
	Blocked      string `json:"blocked,omitempty"`
	InstanceID   string `json:"instance_id"`
	InstanceName string `json:"instance_name"`
	DBName       string `json:"db_name"`
	Landed       bool   `json:"landed"`
	Historical   bool   `json:"historical,omitempty"`
}

type releaseBoard struct {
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
	issues, err := h.Store.ListDDLForRelease(tid)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return nil
	}
	insts, err := h.Store.ListInstancesInTenant(tid, "", "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return nil
	}
	byID := map[string]*store.Instance{}
	for i := range insts {
		byID[insts[i].ID] = &insts[i]
	}
	groupOf := h.envGroupOf(c)
	dbs, err := h.Store.ListDatabasesInTenant(tid, "", "")
	if err != nil {
		c.JSON(500, gin.H{"message": "读取生产库失败"})
		return nil
	}
	var targets []releaseTarget
	owners := map[string]string{}
	for _, db := range dbs {
		inst := byID[db.InstanceID]
		if inst == nil {
			continue
		}
		owner := db.TenantID
		if owner == "" {
			owner = inst.TenantID
		}
		owners[landKey(db.InstanceID, db.DBName)] = owner
		if groupOf(inst) == ticketenv.CodeProd && owner == inst.TenantID {
			targets = append(targets, releaseTarget{db.ID, inst.ID, inst.Name, db.DBName, strings.ToLower(inst.DBType), owner})
		}
	}
	events, err := h.Store.DDLEvents(tid)
	if err != nil {
		c.JSON(500, gin.H{"message": "读取变更关联失败"})
		return nil
	}
	var rows []releaseSide
	for _, it := range issues {
		inst := byID[it.InstanceID]
		if inst == nil {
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
	tenants, err := h.Store.ListTenants()
	if err != nil {
		c.JSON(500, gin.H{"message": "读取租户策略失败"})
		return nil
	}
	policies := map[string]store.Tenant{}
	for _, t := range tenants {
		policies[t.ID] = t
	}
	var out []releaseRow
	board := newBoardIndex(rows, targets, events)
	for _, g := range board.groups(rows) {
		test := g.tests[0].issue
		scope, stale := board.scope(g.tests[0], g.prods)
		item := h.releaseRowFromGroup(g.releaseGroup, scope)
		item.Method = g.method
		item.Review = g.review || stale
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
		owner := owners[landKey(test.InstanceID, test.DBName)]
		if owner == "" {
			owner = byID[test.InstanceID].TenantID
		}
		policy := policies[owner]
		item.RequireService = policy.DDLRequireService != 0
		item.Tenant = policies[test.TenantID].Name
		for i := range item.Databases {
			db := &item.Databases[i]
			for _, p := range g.prods {
				if coversTarget(p, releaseTarget{Tenant: test.TenantID, Engine: item.Engine, Instance: db.InstanceID, DB: db.DBName}) {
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
		out = append(out, item)
	}
	if out == nil {
		out = []releaseRow{}
	}
	h.fillReleaseServiceNames(out)
	manage := h.canManageRelease(c)
	for i := range out {
		out[i].CanCreate = !auditScope(h.Store, c) && (manage || out[i].TestSubmitter == middleware.Username(c))
	}
	if !manage {
		targets = nil
	}
	return &releaseBoard{Data: out, Targets: targets, Manage: manage, Audit: auditScope(h.Store, c), Scanned: len(issues), Limit: 1000}
}

func (h *TicketHandler) releaseRowFromGroup(g releaseGroup, scope []prodDB) releaseRow {
	rep := groupRep(g)
	prods := g.prodPtrs()

	counted := landScope(scope, func(instanceID, dbName string) bool {
		for _, p := range prods {
			if p.sha == g.sha && sameDDLText(g.sql, p.issue.SQLContent) && h.Store.HasReleaseRevision(p.issue.TenantID, p.issue.ID, instanceID, dbName, g.sha) {
				return true
			}
		}
		return false
	}, h.prodExecHits(prods), true)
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
	var configured []config.TicketEnvGroup
	if live := config.Live(); live != nil {
		configured = live.Ticket.EnvGroups
	}
	resolved := ticketenv.Resolve(configured, h.knownTicketEnvCodes(c))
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
