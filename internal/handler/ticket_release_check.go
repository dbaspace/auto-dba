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
	LogicalSHA    string      `json:"logical_sha"`
	Conclusion    string      `json:"conclusion"`
	TestTicketNo  string      `json:"test_ticket_no"`
	TestTicketID  string      `json:"test_ticket_id"`
	ProdTicketNo  string      `json:"prod_ticket_no,omitempty"`
	ProdTicketID  string      `json:"prod_ticket_id,omitempty"`
	SQLSnippet    string      `json:"sql_snippet"`
	ProdInstances []string    `json:"prod_instances"`
	ProdScope     int         `json:"prod_scope"`
	ProdDone      int         `json:"prod_done"`
	Databases     []releaseDB `json:"databases"`
	HistoryNote   string      `json:"history_note,omitempty"`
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
		var prod *releaseSide
		historicalProd := false
		for i := range rows {
			p := &rows[i]
			if p.group != ticketenv.CodeProd || p.sha != test.sha || p.engine != test.engine {
				continue
			}
			if prod == nil || p.issue.CreatedAt > prod.issue.CreatedAt {
				prod = p
			}
		}
		prodTicket := prod != nil
		if prodTicket && prod.issue.Status == store.StatusExecuted && prod.issue.CurrentVersionNo == 0 && test.issue.CurrentVersionNo == 0 {
			historicalProd = true
		}
		scope := h.prodScope(insts, groupOf, test, prod)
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
			SQLSnippet: snippet, ProdInstances: names, ProdScope: len(scope), ProdDone: done,
			Databases: dbs,
		}
		if prod != nil {
			item.ProdTicketNo = prod.issue.TicketNo
			item.ProdTicketID = prod.issue.ID
		}
		if conclusion == ticketver.ConclusionHistoryDone && prod != nil {
			item.HistoryNote = "无逐库落地记录"
			if !h.useHistoricalTargets(prod.issue.ID, insts, &item.Databases, &item.ProdInstances) {
				markHistoricalDBs(item.Databases)
			}
		}
		out = append(out, item)
	}
	if out == nil {
		out = []releaseRow{}
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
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

func (h *TicketHandler) prodScope(insts []store.Instance, groupOf func(*store.Instance) string, test releaseSide, prod *releaseSide) []prodDB {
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
			out = append(out, prodDB{InstanceID: inst.ID, DBName: name, InstName: label})
		}
	}
	if prod != nil {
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
