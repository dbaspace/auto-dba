package handler

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/config"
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
	LogicalSHA    string       `json:"logical_sha"`
	Conclusion    string       `json:"conclusion"`
	TestTicketNo  string       `json:"test_ticket_no"`
	TestTicketID  string       `json:"test_ticket_id"`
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
	TicketNo string `json:"ticket_no"`
	TicketID string `json:"ticket_id"`
}

type releaseDB struct {
	InstanceID   string `json:"instance_id"`
	InstanceName string `json:"instance_name"`
	DBName       string `json:"db_name"`
	Landed       bool   `json:"landed"`
	Historical   bool   `json:"historical,omitempty"`
}

func (h *TicketHandler) DDLReleaseCheck(c *gin.Context) {
	if h == nil || h.Store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "存储未就绪"})
		return
	}
	tid := effectiveListTenantID(h.Store, c)
	issues, err := h.Store.ListDDLForRelease(tid)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	insts, err := h.Store.ListInstancesInTenant(tid, "", "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	byID := map[string]*store.Instance{}
	for i := range insts {
		byID[insts[i].ID] = &insts[i]
	}
	groupOf := h.envGroupOf(c)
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
	var out []releaseRow
	seen := map[string]struct{}{}
	for _, test := range rows {
		if test.group != ticketenv.CodeTest || test.issue.Status != store.StatusExecuted || test.sha == "" {
			continue
		}
		if _, ok := seen[test.sha]; ok {
			continue
		}
		seen[test.sha] = struct{}{}
		var prods []*releaseSide
		for i := range rows {
			p := &rows[i]
			if p.group != ticketenv.CodeProd || p.sha != test.sha || p.engine != test.engine {
				continue
			}
			prods = append(prods, p)
		}
		prodTicket := len(prods) > 0
		historicalProd := prodTicket && test.issue.CurrentVersionNo == 0 && allHistoricalProd(prods)
		scope := h.prodScope(insts, groupOf, test, prods)
		done := 0
		dbs := make([]releaseDB, 0, len(scope))
		for _, db := range scope {
			landed := h.Store.HasDBRevision(db.InstanceID, db.DBName, test.sha)
			if landed {
				done++
			}
			dbs = append(dbs, releaseDB{InstanceID: db.InstanceID, InstanceName: db.InstName, DBName: db.DBName, Landed: landed})
		}
		names := prodInstNames(scope)
		conclusion := ticketver.ReleaseConclusion(prodTicket, done, len(scope), historicalProd && done == 0)
		snippet := strings.TrimSpace(test.issue.SQLContent)
		item := releaseRow{
			LogicalSHA: test.sha, Conclusion: conclusion,
			TestTicketNo: test.issue.TicketNo, TestTicketID: test.issue.ID,
			TestSubmitter: strings.TrimSpace(test.issue.Submitter),
			TestCreatedAt: strings.TrimSpace(test.issue.CreatedAt),
			SQLSnippet:    snippet, ProdInstances: names, ProdScope: len(scope), ProdDone: done,
			Databases: dbs, ProdTickets: prodTicketRefs(prods),
		}
		if len(prods) > 0 {
			item.ProdTicketNo = prods[0].issue.TicketNo
			item.ProdTicketID = prods[0].issue.ID
		}
		item.serviceIDs = []string{test.issue.BizServiceID}
		for _, p := range prods {
			item.serviceIDs = append(item.serviceIDs, p.issue.BizServiceID)
		}
		if conclusion == ticketver.ConclusionHistoryDone && len(prods) > 0 {
			item.HistoryNote = "无逐库落地记录"
			ids := make([]string, 0, len(prods))
			for _, p := range prods {
				ids = append(ids, p.issue.ID)
			}
			if !h.useHistoricalTargetsMany(ids, insts, &item.Databases, &item.ProdInstances) {
				markHistoricalDBs(item.Databases)
			}
		}
		out = append(out, item)
	}
	if out == nil {
		out = []releaseRow{}
	}
	h.fillReleaseServiceNames(out)
	c.JSON(http.StatusOK, gin.H{"data": out})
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
					continue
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
		out = append(out, prodTicket{TicketNo: p.issue.TicketNo, TicketID: p.issue.ID})
	}
	return out
}

func (h *TicketHandler) prodScope(insts []store.Instance, groupOf func(*store.Instance) string, test releaseSide, prods []*releaseSide) []prodDB {
	prefix := ""
	var extra struct {
		ShardDB       bool   `json:"shard_db"`
		ShardDBPrefix string `json:"shard_db_prefix"`
	}
	_ = json.Unmarshal([]byte(test.issue.NeedRollback), &extra)
	if extra.ShardDB {
		prefix = strings.TrimSpace(extra.ShardDBPrefix)
	}
	wantName := strings.TrimSpace(test.issue.DBName)
	var out []prodDB
	seenDB := map[string]struct{}{}
	consider := func(inst *store.Instance) {
		if inst == nil || groupOf(inst) != ticketenv.CodeProd {
			return
		}
		if strings.ToLower(strings.TrimSpace(inst.DBType)) != test.engine {
			return
		}
		dbs, err := h.Store.ListDatabases(inst.ID, "")
		if err != nil {
			return
		}
		label := strings.TrimSpace(inst.Name)
		if label == "" {
			label = inst.ID
		}
		for _, db := range dbs {
			name := strings.TrimSpace(db.DBName)
			if prefix != "" {
				if !strings.HasPrefix(strings.ToLower(name), strings.ToLower(prefix)) {
					continue
				}
			} else if !strings.EqualFold(name, wantName) {
				continue
			}
			key := inst.ID + "\x00" + strings.ToLower(name)
			if _, ok := seenDB[key]; ok {
				continue
			}
			seenDB[key] = struct{}{}
			out = append(out, prodDB{InstanceID: inst.ID, DBName: name, InstName: label})
		}
	}
	for _, prod := range prods {
		if prod == nil {
			continue
		}
		for _, id := range ddlDataSourceIDs(prod.issue.NeedRollback, prod.issue.InstanceID) {
			consider(findInst(insts, id))
		}
	}
	if len(out) == 0 {
		for i := range insts {
			consider(&insts[i])
		}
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
