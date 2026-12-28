package handler

import (
	"auto-dba/internal/middleware"
	"context"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/config"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"auto-dba/internal/ticketver"
)

type releaseSide struct {
	fingerprint       string
	textKey, evidence string
	textMatch         bool
	issue             store.ReleaseDDL
	engine            string
	group             string
	sha               string
}

type prodDB struct {
	InstanceID string
	DBName     string
	InstName   string
}

type releaseRow struct {
	IntentStatus                           string   `json:"intent_status,omitempty"`
	Inspect                                bool     `json:"inspect_handling,omitempty"`
	Tracking                               string   `json:"tracking,omitempty"`
	Closed                                 bool     `json:"tracking_closed,omitempty"`
	Removed                                bool     `json:"removed,omitempty"`
	HistoryHint                            string   `json:"history_hint,omitempty"`
	HistoryMatches                         []string `json:"history_matches,omitempty"`
	independent                            bool
	unlinked                               map[string]bool
	leads, mappedProduction                []string
	handling                               *store.DDLHandling
	activeLink                             bool
	ForceProtected                         bool   `json:"force_status_protected,omitempty"`
	CanForceStatus                         bool   `json:"can_force_status,omitempty"`
	CanResetForceStatus                    bool   `json:"can_reset_force_status,omitempty"`
	ForceSwitch                            bool   `json:"force_status_switch,omitempty"`
	ResetAuto                              string `json:"reset_auto_status,omitempty"`
	lastOverride, lastForced, forceBlocked bool
	forceEvidence                          string

	Referenced             bool     `json:"referenced,omitempty"`
	HistoryLink            bool     `json:"history_link,omitempty"`
	HistoryUndo            []string `json:"history_undo,omitempty"`
	HistorySwitch          bool     `json:"history_switch,omitempty"`
	historyOwners          map[string]string
	Plan                   *publicationProgressSummary `json:"release_plan,omitempty"`
	ScopeHistory           []scopeSummary              `json:"release_scopes,omitempty"`
	scopeEvents            []store.DDLEvent
	StatementDone          int              `json:"statement_done,omitempty"`
	StatementTotal         int              `json:"statement_total,omitempty"`
	Change                 *store.DDLChange `json:"change,omitempty"`
	ChangeInstance         string           `json:"change_instance,omitempty"`
	ChangeServices         string           `json:"change_services,omitempty"`
	ReadyToPublish         bool             `json:"ready_to_publish,omitempty"`
	PlannedDone            int              `json:"planned_done"`
	fingerprints, textKeys map[string]string
	textMatch              bool
	sqlKey                 string
	TenantID               string `json:"tenant_id"`
	Kind                   string `json:"kind"`
	LinkState              string `json:"link_state"`
	Completeness           string `json:"completeness"`
	CompletenessReason     string `json:"completeness_reason"`
	Writable               bool   `json:"writable"`
	Restricted             bool   `json:"restricted,omitempty"`
	members                []store.ReleaseDDL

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

	LogicalSHA          string       `json:"logical_sha"`
	Conclusion          string       `json:"conclusion"`
	TestTicketNo        string       `json:"test_ticket_no"`
	TestTicketID        string       `json:"test_ticket_id"`
	TestTickets         []prodTicket `json:"test_tickets"`
	ProdTicketNo        string       `json:"prod_ticket_no,omitempty"`
	ProdTicketID        string       `json:"prod_ticket_id,omitempty"`
	ProdTickets         []prodTicket `json:"prod_tickets,omitempty"`
	TestSubmitter       string       `json:"test_submitter,omitempty"`
	TestCreatedAt       string       `json:"test_created_at,omitempty"`
	SQLSnippet          string       `json:"sql_snippet"`
	ProdInstances       []string     `json:"prod_instances"`
	ProdScope           int          `json:"prod_scope"`
	ProdDone            int          `json:"prod_done"`
	Databases           []releaseDB  `json:"databases"`
	HistoryNote         string       `json:"history_note,omitempty"`
	ServiceNames        []string     `json:"service_names,omitempty"`
	serviceTenantActive bool
	serviceLabels       map[string]string
	serviceIDs          []string `json:"-"`
}

type prodTicket struct {
	CheckIntent    bool      `json:"check_intent,omitempty"`
	ServiceIDs     *[]string `json:"service_ids,omitempty"`
	CanEditService bool      `json:"can_edit_service,omitempty"`
	Ambiguous      bool      `json:"ambiguous,omitempty"`
	TargetID       string    `json:"target_id,omitempty"`
	Env            string    `json:"env,omitempty"`
	Submitter      string    `json:"submitter,omitempty"`
	Created        string    `json:"created,omitempty"`
	Restricted     bool      `json:"restricted,omitempty"`
	Status         string    `json:"status,omitempty"`
	TicketNo       string    `json:"ticket_no"`
	TicketID       string    `json:"ticket_id"`
}

type releaseDB struct {
	OutsidePlan  bool         `json:"outside_plan,omitempty"`
	Done         int          `json:"statement_done,omitempty"`
	Total        int          `json:"statement_total,omitempty"`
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
	CompletenessCounts map[string]int    `json:"completeness_counts"`
	Counts             map[string]int    `json:"counts"`
	Tenants            map[string]string `json:"tenants"`
	Envs               []string          `json:"envs"`
	Services           []string          `json:"services"`
	Total              int               `json:"total"`
	Page               int               `json:"page"`

	instanceOwners map[string]string
	blockedHistory map[string]bool
	registered     map[string]string
	owners         map[string]string
	Global         bool   `json:"global"`
	View           string `json:"view"`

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
		sendReleasePage(c, result)
	}
}
func (h *TicketHandler) loadReleaseBoard(c *gin.Context) *releaseBoard {
	if h == nil || h.Store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "存储未就绪"})
		return nil
	}
	tid := middleware.TenantID(c)
	if tid == "" && !auditScope(h.Store, c) {
		c.JSON(403, gin.H{"message": "请选择租户"})
		return nil
	}
	return h.visibleReleaseBoard(c, tid)
}

func (h *TicketHandler) buildReleaseBoard(ctx context.Context, tid, prodID, testID string) (*releaseBoard, error) {
	return h.queryReleaseBoard(ctx, tid, prodID, testID, "", nil)
}

type releaseInventory struct {
	targets, other     []releaseTarget
	owners, registered map[string]string
	envOf              func(*store.Instance) string
}

func buildReleaseInventory(dbs []store.Database, byID map[string]*store.Instance, envs []store.Environment, groupOf func(*store.Instance) string) releaseInventory {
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
	return releaseInventory{targets: targets, other: other, owners: owners, registered: registered, envOf: envOf}
}

func (h *TicketHandler) queryReleaseBoard(ctx context.Context, tid, prodID, testID, text string, include func(boardGroup) bool, simulate ...store.DDLEvent) (*releaseBoard, error) {
	var rows []releaseSide
	groupOf := h.tenantEnvGroup(tid)
	insts, err := h.Store.ListInstancesPageContext(ctx, tid, "", "")
	if err != nil {
		return nil, err
	}
	byID := map[string]*store.Instance{}
	for i := range insts {
		byID[insts[i].ID] = &insts[i]
	}
	dbs, err := h.Store.ReleaseDatabasesContext(ctx, tid)
	if err != nil {
		return nil, err
	}
	var missing []string
	err = h.Store.VisitBoardDDL(ctx, tid, func(it store.ReleaseDDL, meta store.Instance) {
		if byID[it.InstanceID] == nil {
			missing = append(missing, it.InstanceID)
		}
		side := releaseSide{issue: it, group: groupOf(&meta), sha: ticketver.LogicalSHA(store.IssueTypeDDL, it.SQLContent, it.NeedRollback)}
		side.fingerprint = changeKey(side)
		side.textKey = boardTextKey(it.SQLContent)
		side.textMatch = text != "" && containsBoard(it.SQLContent, text)
		side.evidence = side.evidenceHash()
		side.issue.SQLContent = ""
		rows = append(rows, side)
	})
	if err != nil {
		return nil, err
	}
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
	inventory := buildReleaseInventory(dbs, byID, envs, groupOf)
	targets, other := inventory.targets, inventory.other
	owners, registered, envOf := inventory.owners, inventory.registered, inventory.envOf
	events, err := h.Store.DDLEvents(tid)
	if err != nil {
		return nil, err
	}
	events = append(events, simulate...)
	corrections := store.ServiceCorrections(events)
	for i := range rows {
		side := &rows[i]
		if inst := byID[side.issue.InstanceID]; inst != nil {
			side.group = groupOf(inst)
			side.engine = strings.ToLower(strings.TrimSpace(inst.DBType))
		}
	}
	sort.Slice(rows, func(i, j int) bool { return earlierRelease(rows[j], rows[i]) })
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
	indexTargets := func(dbs []releaseTarget) map[[2]string][]releaseTarget {
		buckets := map[[2]string][]releaseTarget{}
		for _, db := range dbs {
			k := [2]string{db.Tenant, db.Engine}
			buckets[k] = append(buckets[k], db)
		}
		return buckets
	}
	board.targetBuckets = indexTargets(targets)
	logical, err := h.Store.LogicalDatabases(tid)
	if err != nil {
		return nil, err
	}
	if len(logical) > 0 {
		board.applyLogical(rows, logical, other)
	}
	nonProd := indexTargets(other)
	board.fetchSQL = func(ids []string) (map[string]string, error) { return h.releaseScripts(ctx, board.byID, ids) }
	changes, err := h.Store.DDLChanges(tid)
	if err != nil {
		return nil, err
	}
	leads := productionLeads(rows)
	active := board.currentHandling()
	live, err := h.Store.LiveDDLHandling(ctx, active)
	if err != nil {
		return nil, err
	}
	intents := board.historicalIntents()
	liveIntents, err := h.Store.LiveDDLHandling(ctx, intents)
	if err != nil {
		return nil, err
	}
	normal, isolated := separateRemoved(rows, active)
	for _, g := range isolated {
		delete(board.byID, g.tests[0].issue.ID)
	}
	published, remaining := board.publicationGroups(normal, events)
	// A newly selected source is now tracked individually. Keep the original
	// membership in storage, but never return two rows with the same test ID.
	if len(published) > 0 {
		linked := map[string]bool{}
		for _, g := range published {
			linked[g.tests[0].issue.ID] = true
		}
		for i := range changes {
			changes[i].Tests = slices.DeleteFunc(changes[i].Tests, func(id string) bool { return linked[id] })
		}
	}
	explicit, remaining := board.explicitGroups(remaining, changes)
	explicit = append(explicit, published...)
	groups := board.allGroups(remaining)
	groups = append(groups, explicit...)
	for _, g := range isolated {
		board.byID[g.tests[0].issue.ID] = g.tests[0]
	}
	groups = append(groups, isolated...)
	if len(explicit) > 0 {
		sort.SliceStable(groups, func(i, j int) bool { return earlierRelease(latestChange(groups[j]), latestChange(groups[i])) })
	}
	if board.err != nil {
		return nil, board.err
	}
	groups = slices.DeleteFunc(groups, func(g boardGroup) bool {
		return (include != nil && !include(g)) || (testID != "" && g.tests[0].issue.ID != testID) || (prodID != "" && !slices.ContainsFunc(g.prods, func(p releaseSide) bool { return p.issue.ID == prodID }))
	})
	var prodIDs []string
	for _, g := range groups {
		for _, p := range g.prods {
			prodIDs = append(prodIDs, p.issue.ID)
		}
	}
	evidence, err := h.loadBoardEvidence(ctx, board.byID, prodIDs)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		test := g.tests[0].issue
		scope, problem := board.scope(g.tests[0], g.prods)
		if g.method == referenceMethod {
			scope, problem = referenceBoardScope(g, targets)
		}
		if g.method == "环境未识别" {
			scope = nil
			problem = "实例或环境信息不完整，保留原工单记录"
		}
		item := evidence.releaseRowFromGroup(g.releaseGroup, scope)
		item.sqlKey = g.tests[0].textKey
		item.Method = g.method
		if _, ok := board.logical[mapKey(g.tests[0])]; ok {
			item.Method += " · 逻辑库映射"
		}
		item.TenantID = test.TenantID
		item.Kind = "test"
		item.independent = board.independent[test.ID]
		item.unlinked = map[string]bool{}
		for id, on := range board.links[test.ID] {
			item.unlinked[id] = !on
			item.activeLink = item.activeLink || on
		}
		item.LinkState = "未关联生产"
		members := append(append([]releaseSide{}, g.tests...), g.prods...)
		switch g.method {
		case "独立生产单", referenceMethod:
			item.Kind = "prod"
			item.LinkState = "未关联测试"
			if g.method == referenceMethod {
				item.Referenced = true
				item.LinkState = referenceMethod
				for _, link := range g.links {
					item.addBoardEvent(link)
				}
			}
			item.TestTickets = []prodTicket{}
			members = g.prods
		case "环境未识别":
			item.Kind = "other"
			item.LinkState = "环境未识别"
		case "测试流程中":
			item.Kind = "process"
			item.LinkState = "未关联生产"
		default:
			if len(g.prods) > 0 {
				item.LinkState = "已关联"
			}
		}
		refs := map[string]prodTicket{}
		if g.change != nil {
			item.fingerprints = map[string]string{}
			item.textKeys = map[string]string{}
			for _, m := range members {
				item.fingerprints[m.issue.ID] = m.fingerprint
				item.textKeys[m.issue.ID] = m.textKey
			}
		}
		for _, m := range members {
			t := m.issue
			item.textMatch = item.textMatch || m.textMatch
			t.SQLContent = ""
			item.members = append(item.members, t)
			refs[t.ID] = prodTicket{TicketID: t.ID, TicketNo: t.TicketNo, Status: t.Status, Submitter: t.Submitter, Created: t.CreatedAt, Env: envOf(byID[t.InstanceID])}
		}
		for i, t := range item.TestTickets {
			ref := refs[t.TicketID]
			src := board.byID[t.TicketID].issue
			key := src.InstanceID + "\x00" + src.DBName
			if owners[key] == src.TenantID {
				ref.TargetID = registered[key]
			}
			item.TestTickets[i] = ref
		}
		for i, t := range item.ProdTickets {
			ref := refs[t.TicketID]
			ref.Ambiguous = slices.Contains(g.ambiguous, t.TicketID)
			item.ProdTickets[i] = ref
			if ref.Ambiguous {
				item.LinkState = "关联待确认"
			}
		}

		item.Review = g.review || problem != ""
		item.forceBlocked = problem != "" || g.pendingMismatch
		for _, active := range board.links[test.ID] {
			item.forceBlocked = item.forceBlocked || active
		}
		item.Reasons = append(item.Reasons, g.reasons...)
		if problem != "" {
			item.Reasons = append(item.Reasons, problem)
		}
		item.Prefix, _ = boardPrefix(g.tests[0])
		if item.ProdScope == 0 && problem == "" {
			reason := legacyNoProdReason
			if len(g.prods) > 0 {
				reason = "生产工单目标未匹配已登记生产库，请核对库归属和环境分组"
			}
			item.Reasons = append(item.Reasons, reason)
		}
		for _, db := range nonProd[[2]string{test.TenantID, item.Engine}] {
			if targetMatches(db, g.tests[0]) {
				item.Other = append(item.Other, db)
			}
		}
		item.Mapping = board.mappings[mapKey(g.tests[0])]
		item.serviceIDs = nil
		item.serviceTenantActive = policies[test.TenantID].Status == store.TenantStatusActive
		item.serviceLabels = map[string]string{}
		for index, m := range members {
			issue := m.issue
			edit := corrections[issue.ID]
			issue.ApplyCorrection(edit)
			item.members[index].Correction = issue.Correction
			if issue.Correction != nil {
				for id, label := range edit.Services {
					item.serviceLabels[id] = label
				}
			}
			item.serviceIDs = append(item.serviceIDs, issue.EffectiveServices())
		}
		for _, t := range members {
			for _, event := range board.history[t.issue.ID] {
				if t.issue.ID == test.ID {
					switch event.Kind {
					case "map":
						item.mappedProduction = event.Targets
					case "intent":
						item.Intent = event.Value
					case "version":
						item.Version = event.Value
					}
				}
				item.addBoardEvent(event)
			}
		}
		owner := owners[test.InstanceID+"\x00"+test.DBName]
		if owner == "" {
			owner = test.TenantID
		}
		policy := policies[owner]
		item.RequireService = policy.DDLRequireService != 0
		item.Tenant = policies[test.TenantID].Name
		if item.Tenant == "" {
			item.Tenant = test.TenantID
		}
		for i := range item.Databases {
			db := &item.Databases[i]
			db.RegisteredID = registered[db.InstanceID+"\x00"+db.DBName]
			db.Env = envOf(byID[db.InstanceID])
			for _, p := range g.prods {
				if coversTarget(p, releaseTarget{Tenant: test.TenantID, Engine: item.Engine, Instance: db.InstanceID, DB: db.DBName}) {
					db.Tickets = append(db.Tickets, refs[p.issue.ID])
					switch p.issue.Status {
					case store.StatusPending, store.StatusApproved, store.StatusScheduled, store.StatusPaused, store.StatusRunning:
						db.Blocked = "已有在途生产工单"
					case store.StatusExecuted:
						if !db.Landed {
							db.Blocked = "已有成功工单，请核对逐库记录"
						}
					}
				}
			}
		}
		item.publicationProgress(g, evidence)
		item.setChange(g)
		item.resolveStatus(g)
		item.resolveCompleteness()
		if item.Kind == "test" && len(item.ProdTickets) == 0 {
			item.leads = leads.find(item)
		}
		item.applyHandling(active[test.ID], live[test.ID])
		item.applyHistoricalIntent(intents[test.ID], liveIntents[test.ID])
		out = append(out, item)
	}
	if testID != "" {
		if err := h.hydrateBoard(ctx, out); err != nil {
			return nil, err
		}
	}
	if out == nil {
		out = []releaseRow{}
	}
	instanceOwners := map[string]string{}
	for id, inst := range byID {
		instanceOwners[id] = inst.TenantID
	}
	return &releaseBoard{Data: out, Targets: targets, instanceOwners: instanceOwners, blockedHistory: historyBlocks(events, changes), registered: registered, owners: owners, Scanned: len(rows)}, nil
}

func (e *boardEvidence) releaseRowFromGroup(g releaseGroup, scope []prodDB) releaseRow {
	rep := groupRep(g)
	prods := g.prodPtrs()

	var matched []*releaseSide
	for _, p := range prods {
		if g.confirmed || !g.explicit && p.sha == g.sha && groupMatchesSQL(g, *p) {
			matched = append(matched, p)
		}
	}
	counted := landScope(scope, func(instanceID, dbName string) bool {
		for _, p := range matched {
			if e.revisions[[4]string{p.issue.ID, instanceID, dbName, p.sha}] {
				return true
			}
		}
		return false
	}, e.hits(matched), true)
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
	names, err := h.Store.DDLServiceLabels(ids)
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
					if old := rows[i].serviceLabels[id]; old != "" && !rows[i].Restricted {
						name = old + "（历史）"
					}
					if name == "" {
						name = "服务已删除"
					}
				}
				if _, ok := seen[id]; ok {
					continue
				}
				seen[id] = struct{}{}
				rows[i].ServiceNames = append(rows[i].ServiceNames, name)
			}
		}
	}
}

func (h *TicketHandler) envGroupOf(c *gin.Context) func(*store.Instance) string {
	return h.tenantEnvGroup(effectiveListTenantID(h.Store, c))
}
func (h *TicketHandler) tenantEnvGroup(tid string) func(*store.Instance) string {
	configured := config.Snapshot().Ticket.EnvGroups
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
