package handler

import (
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/config"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"auto-dba/internal/ticketver"
)

const gateDatabaseLimit = 50

type gateReleaseBody struct {
	Blocking       bool       `json:"blocking"`
	ReleaseVersion string     `json:"release_version"`
	Expect         string     `json:"expect"`
	CheckedAt      string     `json:"checked_at"`
	Message        string     `json:"message"`
	Items          []gateItem `json:"items"`
}

type gateItem struct {
	Conclusion       string      `json:"conclusion"`
	Blocking         bool        `json:"blocking"`
	Message          string      `json:"message"`
	LogicalSHA       string      `json:"logical_sha"`
	TestTicketNo     string      `json:"test_ticket_no"`
	TestStatus       string      `json:"test_status"`
	ProdTicketNo     string      `json:"prod_ticket_no"`
	ProdStatus       string      `json:"prod_status"`
	ReviewStatus     string      `json:"review_status"`
	LandStatus       string      `json:"land_status"`
	SourceShape      string      `json:"source_shape"`
	TargetShape      string      `json:"target_shape"`
	ProdDone         int         `json:"prod_done"`
	ProdScope        int         `json:"prod_scope"`
	ProdInstances    []string    `json:"prod_instances"`
	Databases        []releaseDB `json:"databases"`
	DatabasesOmitted int         `json:"databases_omitted,omitempty"`
}

type gateTicketBody struct {
	Blocking         bool   `json:"blocking"`
	TicketNo         string `json:"ticket_no"`
	IssueType        string `json:"issue_type"`
	Status           string `json:"status"`
	CurrentVersionNo int    `json:"current_version_no"`
	ReviewStatus     string `json:"review_status"`
	LandStatus       string `json:"land_status"`
	LogicalSHA       string `json:"logical_sha"`
	Message          string `json:"message"`
	ReleaseVersion   string `json:"release_version"`
	Expect           string `json:"expect"`
	CheckedAt        string `json:"checked_at"`
}

// GateDDLRelease GET /api/v1/gates/ddl-release
// 给 Git 仓库的只读上线对照。成功时 HTTP 200，由 blocking 表示挡不挡。
func (h *TicketHandler) GateDDLRelease(c *gin.Context) {
	q := parseGateRequest(c)
	if early, ok := ticketver.EarlyGate(q); ok {
		body := gateReleaseBody{
			Blocking: early.Blocking, ReleaseVersion: strings.TrimSpace(q.ReleaseVersion), Expect: q.Expect,
			Message: early.Message,
			Items: []gateItem{{
				Conclusion: early.Conclusion, Blocking: early.Blocking, Message: early.Message,
				SourceShape: q.Source.Kind, TargetShape: q.Target.Kind,
				ProdInstances: []string{}, Databases: []releaseDB{},
			}},
		}
		h.finishGateRelease(c, q, body)
		return
	}
	if h == nil || h.Store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "存储未就绪"})
		return
	}
	body, err := h.buildGateRelease(q)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	h.finishGateRelease(c, q, body)
}

// GateTicket GET /api/v1/gates/tickets/:ticket_no
// 返回工单状态和当前 SQL 版本的审定、落地。不返回 SQL 正文。
func (h *TicketHandler) GateTicket(c *gin.Context) {
	q := parseGateRequest(c)
	q.TicketNo = strings.TrimSpace(c.Param("ticket_no"))
	q.Expect = ticketver.NormalizeExpect(q.Expect)
	body := gateTicketBody{
		TicketNo: q.TicketNo, ReleaseVersion: strings.TrimSpace(q.ReleaseVersion), Expect: q.Expect,
	}
	if h == nil || h.Store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "存储未就绪"})
		return
	}
	it, err := h.Store.GetIssueByTicketNo(q.TicketNo)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if it == nil {
		body.Blocking = true
		body.Message = "工单不存在"
		h.finishGateTicket(c, body)
		return
	}
	body.IssueType = it.IssueType
	body.Status = it.Status
	body.CurrentVersionNo = it.CurrentVersionNo
	review, land, logical, err := h.Store.IssueVersionState(it.ID, it.CurrentVersionNo)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if logical == "" && it.IssueType == store.IssueTypeDDL {
		logical = ticketver.LogicalSHA(it.IssueType, it.SQLContent, it.NeedRollback)
	}
	body.ReviewStatus = review
	body.LandStatus = land
	body.LogicalSHA = logical
	if it.IssueType != store.IssueTypeDDL {
		body.Blocking = false
		body.Message = strings.ToUpper(it.IssueType) + " 不挡发布"
		h.finishGateTicket(c, body)
		return
	}
	conclusion := ticketver.ConclusionPending
	switch {
	case it.Status == store.StatusExecuted && it.CurrentVersionNo == 0 && land != store.VersionLandDone:
		conclusion = ticketver.ConclusionHistoryDone
	case it.Status == store.StatusExecuted || land == store.VersionLandDone:
		conclusion = ticketver.ConclusionDone
	}
	body.Blocking = ticketver.ItemBlocking(q.Expect, conclusion, review, it.Status, true)
	rejected := it.Status == store.StatusRejected
	unreviewed := body.Blocking && q.Expect == ticketver.ExpectApproved && !strings.EqualFold(review, store.VersionReviewApproved)
	body.Message = ticketver.GateMessage(conclusion, it.TicketNo, "", 0, 0, false, rejected, unreviewed)
	if !body.Blocking && q.Expect == ticketver.ExpectApproved && conclusion != ticketver.ConclusionDone && conclusion != ticketver.ConclusionHistoryDone {
		body.Message = "SQL 版本已审：" + it.TicketNo
	}
	h.finishGateTicket(c, body)
}

func (h *TicketHandler) finishGateRelease(c *gin.Context, q ticketver.GateRequest, body gateReleaseBody) {
	body.CheckedAt = h.noteGateCall(c, q.ReleaseVersion, q.Expect, body.Blocking, body.Message)
	body.ReleaseVersion = strings.TrimSpace(q.ReleaseVersion)
	body.Expect = q.Expect
	if body.Items == nil {
		body.Items = []gateItem{}
	}
	c.JSON(http.StatusOK, body)
}

func (h *TicketHandler) finishGateTicket(c *gin.Context, body gateTicketBody) {
	body.CheckedAt = h.noteGateCall(c, body.ReleaseVersion, body.Expect, body.Blocking, body.Message)
	c.JSON(http.StatusOK, body)
}

func (h *TicketHandler) noteGateCall(c *gin.Context, version, expect string, blocking bool, message string) string {
	checked := time.Now().UTC().Format(time.RFC3339)
	if h == nil || h.Store == nil {
		return checked
	}
	path := ""
	if c != nil && c.Request != nil && c.Request.URL != nil {
		path = c.Request.URL.Path
	}
	at, err := h.Store.InsertGateCallAudit(version, expect, blocking, message, path)
	if err != nil {
		log.Printf("gate audit: %v", err)
		return checked
	}
	if at != "" {
		return at
	}
	return checked
}

func parseGateRequest(c *gin.Context) ticketver.GateRequest {
	first := func(k string) string {
		if c == nil || c.Request == nil {
			return ""
		}
		return strings.TrimSpace(c.Query(k))
	}
	var envs []string
	for _, p := range strings.Split(first("env_codes"), ",") {
		if s := strings.TrimSpace(p); s != "" {
			envs = append(envs, s)
		}
	}
	dbPrefix := first("db_prefix")
	tablePrefix := first("table_prefix")
	dbName := first("db_name")
	targetDB := first("target_db")
	targetTable := first("target_table")
	src := ticketver.QueryShape{
		Kind: ticketver.NormalizeShape(first("source_shape")), DBPrefix: dbPrefix, TablePrefix: tablePrefix, DBName: dbName,
	}
	dstPrefix := first("target_db_prefix")
	if dstPrefix == "" {
		dstPrefix = dbPrefix
	}
	dstTable := first("target_table_prefix")
	if dstTable == "" {
		dstTable = tablePrefix
	}
	dst := ticketver.QueryShape{
		Kind: ticketver.NormalizeShape(first("target_shape")), DBPrefix: dstPrefix, TablePrefix: dstTable,
		FixedTable: targetTable, DBName: targetDB,
	}
	if dst.DBName == "" {
		dst.DBName = dbName
	}
	return ticketver.GateRequest{
		TicketNo: first("ticket_no"), LogicalSHA: first("logical_sha"), DBName: dbName, DBPrefix: dbPrefix,
		TablePrefix: tablePrefix, TargetDB: targetDB, TargetTable: targetTable,
		ReleaseVersion: first("release_version"), Expect: ticketver.NormalizeExpect(first("expect")),
		Source: src, Target: dst, EnvCodes: envs,
	}
}

func (h *TicketHandler) buildGateRelease(q ticketver.GateRequest) (gateReleaseBody, error) {
	issues, err := h.Store.ListDDLForRelease("")
	if err != nil {
		return gateReleaseBody{}, err
	}
	insts, err := h.Store.ListInstances("", "")
	if err != nil {
		return gateReleaseBody{}, err
	}
	groupOf, codeOf := h.gateEnvFns()
	rows := gateRows(issues, insts, groupOf)
	groups := assembleReleaseGroups(rows)
	if q.TicketNo != "" {
		return h.gateByTicket(q, rows, groups, insts, groupOf, codeOf)
	}
	var items []gateItem
	for _, g := range groups {
		if !groupVisible(g, q) {
			continue
		}
		rep := groupRep(g)
		mismatch := gateShapeMismatch(&rep, q)
		var prods []*releaseSide
		if !mismatch {
			prods = g.prodPtrs()
		}
		items = append(items, h.gateItem(&rep, prods, q, insts, groupOf, codeOf, mismatch))
	}
	if len(items) == 0 {
		item := h.gateItem(nil, nil, q, insts, groupOf, codeOf, false)
		item.Conclusion = ticketver.ConclusionMissing
		item.Blocking = true
		item.Message = "生产未提交"
		return summarizeGate([]gateItem{item}, q), nil
	}
	return summarizeGate(items, q), nil
}

func (h *TicketHandler) gateByTicket(q ticketver.GateRequest, rows []releaseSide, groups []releaseGroup, insts []store.Instance, groupOf func(*store.Instance) string, codeOf func(*store.Instance) string) (gateReleaseBody, error) {
	for _, g := range groups {
		if !groupHasTicket(g, q.TicketNo) {
			continue
		}
		rep := groupRep(g)
		mismatch := gateShapeMismatch(&rep, q)
		var prods []*releaseSide
		if !mismatch {
			prods = g.prodPtrs()
		}
		return summarizeGate([]gateItem{h.gateItem(&rep, prods, q, insts, groupOf, codeOf, mismatch)}, q), nil
	}
	var side *releaseSide
	for i := range rows {
		if strings.EqualFold(rows[i].issue.TicketNo, q.TicketNo) {
			side = &rows[i]
			break
		}
	}
	if side == nil {
		it, err := h.Store.GetIssueByTicketNo(q.TicketNo)
		if err != nil {
			return gateReleaseBody{}, err
		}
		if it == nil || it.IssueType != store.IssueTypeDDL {
			if it == nil {
				item := gateItem{
					Conclusion: ticketver.ConclusionMissing, Blocking: true, Message: "工单不存在",
					ProdInstances: []string{}, Databases: []releaseDB{},
				}
				return summarizeGate([]gateItem{item}, q), nil
			}
			item := gateItem{
				Blocking: false, Message: strings.ToUpper(it.IssueType) + " 不挡发布",
				TestTicketNo: it.TicketNo, TestStatus: it.Status,
				ProdInstances: []string{}, Databases: []releaseDB{},
			}
			return summarizeGate([]gateItem{item}, q), nil
		}
		item := h.gateItem(nil, nil, q, insts, groupOf, codeOf, false)
		item.TestTicketNo = it.TicketNo
		item.TestStatus = it.Status
		item.Conclusion = ticketver.ConclusionMissing
		review, land, logical, err := h.Store.IssueVersionState(it.ID, it.CurrentVersionNo)
		if err != nil {
			return gateReleaseBody{}, err
		}
		item.ReviewStatus = review
		item.LandStatus = land
		item.LogicalSHA = logical
		item.Blocking = ticketver.ItemBlocking(q.Expect, item.Conclusion, review, it.Status, true)
		item.Message = ticketver.GateMessage(item.Conclusion, it.TicketNo, q.ReleaseVersion, 0, 0, false, it.Status == store.StatusRejected, item.Blocking && q.Expect == ticketver.ExpectApproved)
		if !item.Blocking && q.Expect == ticketver.ExpectApproved {
			item.Message = "SQL 版本已审：" + it.TicketNo
		}
		return summarizeGate([]gateItem{item}, q), nil
	}
	var testSide *releaseSide
	var prods []*releaseSide
	if side.group == ticketenv.CodeProd {
		if t := matchTest(*side, rows, q); t != nil {
			testSide = t
			prods = matchProds(*testSide, rows, q)
		}
		if len(prods) == 0 {
			prods = sameSHAProds(side, rows)
		}
	} else {
		testSide = side
		if !gateShapeMismatch(side, q) {
			prods = matchProds(*side, rows, q)
		}
	}
	mismatch := testSide != nil && gateShapeMismatch(testSide, q)
	if mismatch {
		prods = nil
	}
	return summarizeGate([]gateItem{h.gateItem(testSide, prods, q, insts, groupOf, codeOf, mismatch)}, q), nil
}

func (h *TicketHandler) gateItem(test *releaseSide, prods []*releaseSide, q ticketver.GateRequest, insts []store.Instance, groupOf func(*store.Instance) string, codeOf func(*store.Instance) string, shapeMismatch bool) gateItem {
	prod := preferExecutedProd(prods)
	item := gateItem{
		SourceShape: q.Source.Kind, TargetShape: q.Target.Kind,
		ProdInstances: []string{}, Databases: []releaseDB{},
	}
	if test == nil && prod == nil {
		item.Conclusion = ticketver.ConclusionMissing
		item.Blocking = true
		item.Message = "生产未提交"
		return item
	}
	if test != nil {
		item.TestTicketNo = test.issue.TicketNo
		item.TestStatus = test.issue.Status
		item.LogicalSHA = test.sha
	}
	if prod != nil {
		item.ProdTicketNo = prod.issue.TicketNo
		item.ProdStatus = prod.issue.Status
		if item.LogicalSHA == "" {
			item.LogicalSHA = prod.sha
		}
	}
	scope := h.gateProdScope(insts, groupOf, codeOf, test, prods, q)
	sha := item.LogicalSHA
	counted := landScope(scope, func(instanceID, dbName string) bool {
		return sha != "" && h.Store.HasDBRevision(instanceID, dbName, sha)
	}, h.prodExecHits(prods), true)
	conclusion, dbs, done := finishReleaseLanding(len(prods) > 0, len(scope), historicalReleaseSet(test, prods), counted)
	item.ProdDone = done
	item.ProdScope = len(scope)
	item.ProdInstances = prodInstNames(scope)
	if len(dbs) > gateDatabaseLimit {
		item.DatabasesOmitted = len(dbs) - gateDatabaseLimit
		dbs = dbs[:gateDatabaseLimit]
	}
	item.Databases = dbs
	item.Conclusion = conclusion
	reviewSide := prod
	if reviewSide == nil {
		reviewSide = test
	}
	status := ""
	if reviewSide != nil {
		status = reviewSide.issue.Status
		review, land, logical, _ := h.Store.IssueVersionState(reviewSide.issue.ID, reviewSide.issue.CurrentVersionNo)
		item.ReviewStatus = review
		item.LandStatus = land
		if item.LogicalSHA == "" {
			item.LogicalSHA = logical
		}
	}
	found := test != nil || prod != nil
	if shapeMismatch {
		item.Conclusion = ticketver.ConclusionMissing
		item.Blocking = true
		item.Message = ticketver.GateMessage(item.Conclusion, firstTicket(test, prod), q.ReleaseVersion, done, len(scope), true, false, false)
		return item
	}
	item.Blocking = ticketver.ItemBlocking(q.Expect, item.Conclusion, item.ReviewStatus, status, found)
	rejected := status == store.StatusRejected
	unreviewed := item.Blocking && q.Expect == ticketver.ExpectApproved && found && !strings.EqualFold(item.ReviewStatus, store.VersionReviewApproved)
	item.Message = ticketver.GateMessage(item.Conclusion, firstTicket(test, prod), q.ReleaseVersion, done, len(scope), false, rejected, unreviewed)
	if !item.Blocking && q.Expect == ticketver.ExpectApproved && found && item.Conclusion != ticketver.ConclusionDone && item.Conclusion != ticketver.ConclusionHistoryDone {
		item.Message = "SQL 版本已审：" + firstTicket(test, prod)
	}
	if item.Conclusion == ticketver.ConclusionHistoryDone && len(prods) > 0 {
		dbs := item.Databases
		names := item.ProdInstances
		ids := make([]string, 0, len(prods))
		for _, p := range prods {
			if p != nil {
				ids = append(ids, p.issue.ID)
			}
		}
		if h.useHistoricalTargetsMany(ids, insts, &dbs, &names) {
			if len(dbs) > gateDatabaseLimit {
				item.DatabasesOmitted = len(dbs) - gateDatabaseLimit
				dbs = dbs[:gateDatabaseLimit]
			} else {
				item.DatabasesOmitted = 0
			}
			item.Databases = dbs
			item.ProdInstances = names
		} else {
			markHistoricalDBs(item.Databases)
		}
	}
	return item
}

func summarizeGate(items []gateItem, q ticketver.GateRequest) gateReleaseBody {
	blocking := false
	var msgs []string
	for _, it := range items {
		if it.Blocking {
			blocking = true
			if it.Message != "" && len(msgs) < 3 {
				msgs = append(msgs, it.Message)
			}
		}
	}
	msg := ""
	if blocking {
		msg = strings.Join(msgs, "；")
	} else if len(items) > 0 {
		msg = items[0].Message
	}
	if len(items) > 100 {
		items = items[:100]
	}
	if items == nil {
		items = []gateItem{}
	}
	return gateReleaseBody{
		Blocking: blocking, Message: msg, Items: items,
		ReleaseVersion: strings.TrimSpace(q.ReleaseVersion), Expect: q.Expect,
	}
}

func (h *TicketHandler) gateEnvFns() (func(*store.Instance) string, func(*store.Instance) string) {
	var configured []config.TicketEnvGroup
	if live := config.Live(); live != nil {
		configured = live.Ticket.EnvGroups
	}
	envs, _ := h.Store.ListEnvironments()
	var codes []string
	codeByID := map[string]string{}
	for _, e := range envs {
		codes = append(codes, e.Code)
		codeByID[e.ID] = e.Code
	}
	resolved := ticketenv.Resolve(configured, codes)
	codeOf := func(inst *store.Instance) string {
		if inst == nil {
			return ""
		}
		code := strings.TrimSpace(codeByID[inst.EnvID])
		if code == "" {
			code = strings.TrimSpace(inst.IDC)
		}
		return code
	}
	groupOf := func(inst *store.Instance) string {
		code := codeOf(inst)
		for _, g := range resolved.Groups {
			for _, c := range g.Codes {
				if strings.EqualFold(c, code) {
					return g.Code
				}
			}
		}
		return ""
	}
	return groupOf, codeOf
}

func (h *TicketHandler) gateProdScope(insts []store.Instance, groupOf func(*store.Instance) string, codeOf func(*store.Instance) string, test *releaseSide, prods []*releaseSide, q ticketver.GateRequest) []prodDB {
	allow := map[string]struct{}{}
	for _, c := range q.EnvCodes {
		c = strings.ToLower(strings.TrimSpace(c))
		if c != "" {
			allow[c] = struct{}{}
		}
	}
	engine := ""
	if test != nil {
		engine = test.engine
	} else if p := preferExecutedProd(prods); p != nil {
		engine = p.engine
	}
	var out []prodDB
	seen := map[string]struct{}{}
	consider := func(inst *store.Instance) {
		if inst == nil || groupOf(inst) != ticketenv.CodeProd {
			return
		}
		if len(allow) > 0 {
			if _, ok := allow[strings.ToLower(codeOf(inst))]; !ok {
				return
			}
		}
		if engine != "" && strings.ToLower(strings.TrimSpace(inst.DBType)) != engine {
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
			if !gateDBNameMatch(name, test, q) {
				continue
			}
			key := inst.ID + "\x00" + strings.ToLower(name)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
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

func gateRows(issues []store.ReleaseDDL, insts []store.Instance, groupOf func(*store.Instance) string) []releaseSide {
	byID := map[string]*store.Instance{}
	for i := range insts {
		byID[insts[i].ID] = &insts[i]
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
	return rows
}

func groupVisible(g releaseGroup, q ticketver.GateRequest) bool {
	if len(g.tests) == 0 || g.sha == "" {
		return false
	}
	if q.LogicalSHA != "" && !strings.EqualFold(g.sha, q.LogicalSHA) {
		return false
	}
	for _, t := range g.tests {
		if gateTextMatch(t, q) {
			return true
		}
	}
	return false
}

func gateTextMatch(test releaseSide, q ticketver.GateRequest) bool {
	blob := strings.ToLower(test.issue.DBName + "\n" + test.issue.SQLContent + "\n" + test.issue.NeedRollback)
	if q.DBName != "" && !strings.EqualFold(test.issue.DBName, q.DBName) && !strings.Contains(blob, strings.ToLower(q.DBName)) {
		return false
	}
	if q.DBPrefix != "" && !strings.Contains(blob, strings.ToLower(q.DBPrefix)) {
		return false
	}
	if q.TablePrefix != "" && !strings.Contains(blob, strings.ToLower(q.TablePrefix)) {
		return false
	}
	if q.TargetTable != "" && !strings.Contains(blob, strings.ToLower(q.TargetTable)) {
		return false
	}
	if q.TargetDB != "" && q.DBName == "" && q.DBPrefix == "" && q.TablePrefix == "" && q.TargetTable == "" && q.LogicalSHA == "" {
		if !strings.EqualFold(test.issue.DBName, q.TargetDB) && !strings.Contains(blob, strings.ToLower(q.TargetDB)) {
			return false
		}
	}
	return true
}

func gateShapeMismatch(test *releaseSide, q ticketver.GateRequest) bool {
	if test == nil || q.Source.Kind == "" {
		return false
	}
	return !ticketver.ShapeApplies(test.issue.SQLContent, q.Source.Filled(test.issue.NeedRollback))
}

func matchProds(test releaseSide, rows []releaseSide, q ticketver.GateRequest) []*releaseSide {
	var out []*releaseSide
	for i := range rows {
		p := &rows[i]
		if p.group != ticketenv.CodeProd || p.engine != test.engine {
			continue
		}
		if !gatePair(test, *p, q) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func matchProd(test releaseSide, rows []releaseSide, q ticketver.GateRequest) *releaseSide {
	return preferExecutedProd(matchProds(test, rows, q))
}

func sameSHAProds(prod *releaseSide, rows []releaseSide) []*releaseSide {
	if prod == nil {
		return nil
	}
	var out []*releaseSide
	for i := range rows {
		p := &rows[i]
		if p.group != ticketenv.CodeProd || p.engine != prod.engine || p.sha == "" || p.sha != prod.sha {
			continue
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return []*releaseSide{prod}
	}
	return out
}

func preferExecutedProd(prods []*releaseSide) *releaseSide {
	var executed, any *releaseSide
	for _, p := range prods {
		if p == nil {
			continue
		}
		if any == nil || p.issue.CreatedAt > any.issue.CreatedAt {
			any = p
		}
		if p.issue.Status == store.StatusExecuted && (executed == nil || p.issue.CreatedAt > executed.issue.CreatedAt) {
			executed = p
		}
	}
	if executed != nil {
		return executed
	}
	return any
}

func matchTest(prod releaseSide, rows []releaseSide, q ticketver.GateRequest) *releaseSide {
	var test *releaseSide
	for i := range rows {
		t := &rows[i]
		if t.group != ticketenv.CodeTest || t.issue.Status != store.StatusExecuted || t.engine != prod.engine {
			continue
		}
		if !gatePair(*t, prod, q) {
			continue
		}
		if test == nil || t.issue.CreatedAt > test.issue.CreatedAt {
			test = t
		}
	}
	return test
}

func gatePair(test, prod releaseSide, q ticketver.GateRequest) bool {
	if q.Source.Kind == "" && q.Target.Kind == "" {
		return test.sha != "" && test.sha == prod.sha
	}
	src := q.Source
	if src.Kind == "" {
		src = ticketver.ShapeFromRollback(test.issue.NeedRollback)
	} else {
		src = src.Filled(test.issue.NeedRollback)
	}
	dst := q.Target
	if dst.Kind == "" {
		dst = ticketver.ShapeFromRollback(prod.issue.NeedRollback)
	} else {
		dst = dst.Filled(prod.issue.NeedRollback)
	}
	if q.TargetTable != "" {
		dst.FixedTable = q.TargetTable
	}
	return ticketver.SameChange(test.issue.SQLContent, src, prod.issue.SQLContent, dst)
}

func gateDBNameMatch(name string, test *releaseSide, q ticketver.GateRequest) bool {
	kind := q.Target.Kind
	if kind == "" {
		kind = q.Source.Kind
	}
	switch kind {
	case ticketver.ShapeExact, ticketver.ShapeSingleDBMultiTable:
		want := q.TargetDB
		if want == "" {
			want = q.DBName
		}
		if want == "" && test != nil {
			want = test.issue.DBName
		}
		return want != "" && strings.EqualFold(name, want)
	default:
		prefix := q.DBPrefix
		if prefix == "" {
			prefix = q.Target.DBPrefix
		}
		if prefix == "" && test != nil {
			prefix = ticketver.ShapeFromRollback(test.issue.NeedRollback).DBPrefix
		}
		if prefix != "" {
			return strings.HasPrefix(strings.ToLower(name), strings.ToLower(prefix))
		}
		if q.DBName != "" {
			return strings.EqualFold(name, q.DBName)
		}
		if q.TargetDB != "" {
			return strings.EqualFold(name, q.TargetDB)
		}
		if test != nil {
			return strings.EqualFold(name, test.issue.DBName)
		}
		return false
	}
}

func firstTicket(test, prod *releaseSide) string {
	if test != nil && test.issue.TicketNo != "" {
		return test.issue.TicketNo
	}
	if prod != nil {
		return prod.issue.TicketNo
	}
	return ""
}
