package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"auto-dba/internal/cdc"
	"auto-dba/internal/dbmig"
	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"auto-dba/internal/ticketexec"
	"auto-dba/internal/ticketver"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type publicationCandidate struct {
	TargetCount    int  `json:"target_count,omitempty"`
	PriorBatch     bool `json:"prior_batch,omitempty"`
	mixedBasis     string
	tableConfig    ddlmatch.Shards
	KeepProduction bool            `json:"keep_production,omitempty"`
	ID             string          `json:"id"`
	No             string          `json:"no"`
	User           string          `json:"user"`
	DB             string          `json:"db"`
	At             string          `json:"at"`
	Parts          []ddlmatch.Part `json:"parts"`
	SummaryOnly    bool            `json:"summary_only,omitempty"`
	Available      int             `json:"available"`
	Total          int             `json:"total"`
	proof          []ddlmatch.Part
	ticket         store.ReleaseDDL
	ContentMatched int    `json:"content_matched,omitempty"`
	Score          int    `json:"score"`
	Matched        int    `json:"matched"`
	Production     int    `json:"production"`
	Mine           bool   `json:"mine"`
	Basis          string `json:"basis"`
	Reason         string `json:"reason,omitempty"`
	Published      bool   `json:"published,omitempty"`
}

// Original read scope for test SQL and service discovery. Association alone
// must never grant access to a database or to the test ticket's SQL.
type publicationReader struct {
	tenant, user string
	admin        bool
	grants       map[string]bool
}

func (h *TicketHandler) publicationReader(c *gin.Context) (publicationReader, error) {
	r := publicationReader{tenant: middleware.TenantID(c), user: middleware.Username(c), admin: h.changeAdmin(c)}
	if r.admin {
		return r, nil
	}
	ctx, uid := c.Request.Context(), middleware.UserID(c)
	direct, err := h.Store.ListGrantedDatabasesContext(ctx, r.tenant, uid, "", "")
	if err != nil {
		return r, err
	}
	via, err := h.Store.ListDatabasesViaInstanceAccessContext(ctx, r.tenant, uid, "", "")
	if err != nil {
		return r, err
	}
	r.grants = make(map[string]bool, len(direct)+len(via))
	for _, db := range append(direct, via...) {
		r.grants[db.ID] = true
	}
	return r, nil
}

func (r publicationReader) canRead(t store.ReleaseDDL) bool {
	return r.tenant != "" && t.TenantID == r.tenant && (r.admin || r.grants[t.DatabaseID] ||
		r.user != "" && (t.Submitter == r.user || assigneeIs(t.AssignedTo, r.user)))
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

// 只列出本次选择的域名或实例标识，不暴露其他租户的登记信息。
func missingPublicationTargets(it *store.Issue, ids []string, prefix string) error {
	target := "目标库「" + it.DBName + "」"
	if prefix != "" {
		target = "前缀为「" + prefix + "」的数字分库"
	}
	sources := publicationSourceLabels(it, ids)
	return fmt.Errorf("暂时无法关联测试工单。以下数据源在当前租户下未找到已登记的%s。\n%s\n请核对库登记和所属租户，或取消勾选不参与本次发布的数据源。", target, strings.Join(sources, "\n"))
}

func publicationSourceLabels(it *store.Issue, ids []string) []string {
	var extra struct {
		Sources []ddlCheckSource `json:"data_sources"`
	}
	_ = json.Unmarshal([]byte(it.NeedRollback), &extra)
	domains := map[string][]string{}
	for _, src := range extra.Sources {
		id, domain := strings.TrimSpace(src.InstanceID), strings.TrimSpace(src.Domain)
		if domain != "" && !slices.Contains(domains[id], domain) {
			domains[id] = append(domains[id], domain)
		}
	}
	var sources []string
	for _, id := range ids {
		if len(domains[id]) > 0 {
			sources = append(sources, domains[id]...)
		} else if id == it.InstanceID && strings.TrimSpace(it.Domain) != "" {
			sources = append(sources, strings.TrimSpace(it.Domain))
		} else {
			sources = append(sources, "实例 "+id)
		}
	}
	return sources
}

func (h *TicketHandler) publicationTargets(it *store.Issue, dbs []store.Database) ([]store.Database, string, error) {
	return registeredPublicationTargets(it, dbs, h.Store.GetInstance)
}

func registeredPublicationTargets(it *store.Issue, dbs []store.Database, instance func(string) (*store.Instance, error)) ([]store.Database, string, error) {
	var targets []store.Database
	var missing []string
	prefix := ddlShardDBPrefix(it.NeedRollback)
	engine := ""
	primary := false
	for _, id := range ddlDataSourceIDs(it.NeedRollback, it.InstanceID) {
		inst, e := instance(id)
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
			if prefix == "" && it.DBName == d.DBName || prefix != "" && cdc.MatchNumericShardName(d.DBName, prefix) {
				targets = append(targets, d)
			}
		}
		if len(targets) == before {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return nil, "", missingPublicationTargets(it, missing, prefix)
	}
	if !primary {
		return nil, "", errors.New("请选择已登记的生产库")
	}
	return targets, engine, nil
}

func publicationPreviewIssue(c *gin.Context, req ticketSubmitReq) *store.Issue {
	return &store.Issue{
		IssueType: store.IssueTypeDDL,
		TenantID:  middleware.TenantID(c), InstanceID: req.InstanceID, DatabaseID: req.DatabaseID,
		DBName: req.DBName, SQLContent: strings.TrimSpace(req.SQLContent), Domain: req.Domain,
		NeedRollback: req.NeedRollback, BizServiceID: string(req.BizServiceID),
	}
}

// Only log server-defined categories. Neither request fields nor errors
// are safe to log here because they can carry SQL or source ticket details.
func publicationDiagnostic(stage string, preview gin.H, err error) string {
	switch {
	case preview["comparison"] == "invalid":
		return "parse"
	case preview["reference_incomplete"] == true || errors.Is(err, errReferenceUnavailable):
		return "query"
	case errors.Is(err, errUsedStatement) || preview["matched_statuses"] != nil:
		return "occupied"
	case stage == "lookup" || stage == "evidence" || stage == "occupancy":
		return "query"
	case stage == "targets" || stage == "service":
		return "validation"
	case errors.Is(err, errScopeChanged):
		return "stale"
	default:
		return "match"
	}
}

func previewTableRule(req ticketSubmitReq) string {
	if req.TableRule != ddlmatch.TableRule {
		return ""
	}
	if req.TableGroups && req.DDLTestRef == "" {
		return ddlmatch.GroupRule
	}
	return ddlmatch.TableRule
}

func publicationTableTargets(rule, engine string, prod []ddlmatch.Part, cfg ddlmatch.Shards) ddlmatch.TableTargets {
	if rule == ddlmatch.GroupRule && (engine == "postgres" || engine == "postgresql") {
		return ddlmatch.InspectGroupTargets(prod, cfg)
	}
	if rule == ddlmatch.TableRule || rule == ddlmatch.GroupRule {
		return ddlmatch.InspectTargets(prod, cfg)
	}
	return ddlmatch.TableTargets{}
}

func (h *TicketHandler) PreviewPublication(c *gin.Context) {
	requestID := uuid.NewString()
	c.Header("X-Request-ID", requestID)
	c.Header("Cache-Control", "private, no-store")
	var req ticketSubmitReq
	if c.ShouldBindJSON(&req) != nil || (req.Type != "" && !strings.EqualFold(req.Type, store.IssueTypeDDL)) {
		c.JSON(400, gin.H{"message": "请检查参数"})
		return
	}
	it := publicationPreviewIssue(c, req)
	preview := gin.H{}
	items, err := h.reviewPublication(c, it, req.TestTicketIDs, "", preview, nil, nil, referenceRequest{include: req.IncludeReferences, token: req.DDLTestRef, tableRule: previewTableRule(req)}, nil)
	msg := ""
	if err != nil {
		msg = err.Error()
		stage := c.GetString("ddl_preview_stage")
		kind := publicationDiagnostic(stage, preview, err)
		if kind == "query" && preview["excluded"] == nil && preview["comparison"] == nil {
			msg = "测试工单查询暂未完成，请稍后重试"
		}
		if kind != "match" || len(req.TestTicketIDs) > 0 || req.DDLTestRef != "" {
			slog.Info("ddl-match", "request_id", requestID, "stage", stage, "category", kind)
		}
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
	return h.reviewPublication(c, it, ids, confirmation, preview, nil, nil, referenceRequest{}, nil)
}

// Service discovery is read-scoped. Only the production picker and its
// submission check may use another member's ticket as evidence.
func (h *TicketHandler) reviewPublication(c *gin.Context, it *store.Issue, ids []string, confirmation string, preview gin.H, discovery *ddlServiceView, choice *scopeChoice, ref referenceRequest, expected *bool) ([]publicationCandidate, error) {
	it.Publications = nil
	it.MatchStamp = ""
	it.DDLTestTicketRequired = nil
	it.IndependentDDL = nil
	stage := func(value string) {
		if preview != nil && discovery == nil {
			c.Set("ddl_preview_stage", value)
		}
	}
	stage("targets")
	prod, err := h.productionDDL(it)
	if err != nil {
		return nil, err
	}
	if !prod {
		if expected != nil {
			return nil, errors.New("生产目标环境已变化，请重新选择数据源")
		}
		if len(ids) > 0 || choice != nil || ref.token != "" {
			return nil, errors.New("非生产工单不能关联测试工单")
		}
		return nil, nil
	}
	if ref.token != "" && (len(ids) != 0 || discovery != nil) {
		return nil, errReference
	}
	tid := it.TenantID
	if tid == "" || tid != middleware.TenantID(c) || !h.changeSession(c) || middleware.UserID(c) == "" {
		return nil, errors.New("请在目标租户提交生产 DDL")
	}
	ctx := c.Request.Context()
	independent := false
	if preview == nil && discovery == nil {
		required, policyErr := h.Store.DDLTestTicketRequired(ctx, tid)
		if policyErr != nil {
			return nil, errors.New("无法读取租户的测试工单关联要求，请稍后重试")
		}
		independent, err = independentSubmission(required, expected, ids, ref.token, confirmation, ref.tableRule, choice)
		if err != nil {
			return nil, err
		}
		it.DDLTestTicketRequired = &required
	}
	stage("lookup")
	it.MatchStamp, err = h.Store.BoardRevision(ctx, tid)
	if err != nil {
		return nil, err
	}
	dbs, err := h.Store.ReleaseDatabasesContext(ctx, tid)
	if err != nil {
		return nil, err
	}
	stage("targets")
	if independent {
		it.IndependentDDL, err = h.independentSnapshot(ctx, it, dbs)
		return nil, err
	}
	targets, engine, err := h.publicationTargets(it, dbs)
	if err != nil {
		return nil, err
	}
	// Resolve the same owner policy, service locks and grants as the DDL form.
	// Submission has already called ddlServiceSaveID with the final SQL.
	stage("service")
	var serviceView ddlServiceView
	if discovery != nil {
		serviceView = *discovery
	} else if preview != nil {
		serviceView, _, err = h.previewDDLService(c, ticketSubmitReq{
			Type: store.IssueTypeDDL, InstanceID: it.InstanceID, DBName: it.DBName,
			NeedRollback: it.NeedRollback, SQLContent: it.SQLContent,
		}, false)
		if err != nil {
			return nil, err
		}
		// Match ddlServiceSaveID: discard stale optional fields, and apply
		// a valid historical lock even if a client omitted the service.
		if !serviceView.Required {
			it.BizServiceID = ""
		} else if serviceView.Locked && it.BizServiceID == "" {
			it.BizServiceID = serviceView.ServiceID
		}
		if msg := serviceView.selectionError(it.BizServiceID); msg != "" {
			return nil, errors.New(msg)
		}
	}
	stage("lookup")
	events, err := h.Store.DDLEvents(tid)
	if err != nil {
		return nil, err
	}
	logical, err := h.Store.LogicalDatabases(tid)
	if err != nil {
		return nil, err
	}
	allowed, basis := resolvePublicationSources(tid, engine, targets, events, ddlShardDBPrefix(it.NeedRollback), dbs, logical)
	stage("evidence")
	problems := map[string]string{}
	times, fallback, err := h.publicationTimes(ctx, tid, engine, problems)
	if err != nil {
		return nil, err
	}
	stage("lookup")
	reader, err := h.publicationReader(c)
	if err != nil {
		return nil, err
	}
	user := reader.user
	env := h.tenantEnvGroup(tid)
	corrections := store.ServiceCorrections(events)
	intents := map[string]string{}
	removed := map[string]bool{}
	previous := map[string]releaseSide{}
	history := localPublications(events, tid)
	// Before a selection is made, only a prior numeric shard could
	// supply additional evidence. Do not retain every historical SQL.
	needShardHistory := false
	for _, method := range basis {
		if method == mixedShardBasis {
			needShardHistory = true
			break
		}
	}
	for _, e := range events {
		if e.Kind == "intent" {
			intents[e.TestID] = e.Value
			if e.Handling != nil && e.Handling.Original == tid {
				removed[e.TestID] = e.Handling.Action == "remove"
			}
		}
		if e.Kind == store.PublicationKind && (slices.Contains(ids, e.TestID) || ref.token != "" && e.Publication != nil && e.Publication.SourceTenantID != "") {
			previous[e.ProdID] = releaseSide{}
		}
	}
	changes, err := h.Store.DDLChanges(tid)
	if err != nil {
		return nil, err
	}
	states := map[string]string{}
	var tests []store.ReleaseDDL
	stage("service")
	strict, err := h.publicationServiceStrict(tid)
	if err != nil {
		return nil, err
	}
	var excluded []publicationCandidate
	lookup := ""
	if preview != nil {
		lookup = strings.TrimSpace(c.Query("ticket_no"))
	}
	diagnose := preview != nil && discovery == nil && ref.token == "" &&
		serviceTicketNo.MatchString(strings.Replace(strings.ToLower(lookup), "t", "T", 1)) && historyAdmin(c, h.Store)
	reject := func(t store.ReleaseDDL, reason string, published bool) {
		if diagnose {
			if diagnostic := localRejection(reader, lookup, t, allowed, reason, published); diagnostic != nil {
				preview["local_diagnostic"] = diagnostic
			}
		}
		if preview != nil && (discovery != nil || t.Submitter == user) {
			excluded = append(excluded, publicationCandidate{ID: t.ID, No: t.TicketNo, User: t.Submitter, DB: t.DBName, At: times[t.ID], Mine: t.Submitter == user, Basis: basis[t.DatabaseID], Reason: reason, Published: published})
		}
	}
	stage("lookup")
	err = h.Store.VisitBoardDDL(ctx, tid, func(t store.ReleaseDDL, meta store.Instance) {
		if t.TenantID != tid {
			return
		}
		states[t.ID] = t.Status
		group := env(&meta)
		if _, ok := previous[t.ID]; ok || needShardHistory && group == ticketenv.CodeProd && ddlShardDBPrefix(t.NeedRollback) != "" {
			p := releaseSide{issue: t, group: group, engine: strings.ToLower(engine), fingerprint: changeKey(releaseSide{issue: t})}
			p.issue.SQLContent = ""
			previous[t.ID] = p
		}
		d, ok := allowed[t.DatabaseID]
		if group != ticketenv.CodeTest || removed[t.ID] {
			return
		}
		readable := reader.canRead(t)
		if discovery != nil && !readable {
			return
		}
		requested := lookup != "" && strings.EqualFold(lookup, t.TicketNo)
		if discovery != nil && lookup != "" && !requested {
			return
		}
		if !ok || t.InstanceID != d.InstanceID || t.DBName != d.DBName {
			// Show binding problems for the same DB or shard family. An exact
			// number must not disclose unrelated databases to a summary viewer.
			_, mixed := mixedNames(t.DBName, it.DBName, "")
			related := mixed || t.DBName == it.DBName || sameHistoryShard(t.DBName, it.DBName)
			if preview == nil || !related && !(requested && readable) {
				return
			}
			switch {
			case !ok && basis[t.DatabaseID] == "人工映射":
				reject(t, "人工映射未覆盖全部已选生产库", false)
			case !ok && basis[t.DatabaseID] == "逻辑库":
				reject(t, "测试库与已选生产库未全部归入同一逻辑库", false)
			case !ok && basis[t.DatabaseID] == "库名":
				reject(t, "库名或分库前缀不匹配，且没有可用映射", false)
			default:
				reject(t, "工单记录与当前登记库不一致，请核对测试实例和库名", false)
			}
			return
		}
		if t.Status != store.StatusExecuted {
			if t.Status == store.StatusFailed {
				reject(t, "测试执行失败", false)
			} else if requested {
				reject(t, "测试工单尚未成功执行", false)
			}
			return
		}
		if times[t.ID] == "" {
			reason := problems[t.ID]
			if reason == "" && t.CurrentVersionNo > 0 {
				// Neither the exact revision nor an eligible fallback row was found.
				reason = "测试当前版本未能与落地记录对应，请核对版本、落地状态和原执行目标"
			}
			if reason == "" {
				reason = "测试执行证据不足，请核对当前版本和原目标的逐条执行明细"
			}
			reject(t, reason, false)
			return
		}
		if intents[t.ID] != "" {
			reject(t, "存在特殊发布意图", false)
			return
		}
		t.ApplyCorrection(corrections[t.ID])
		if discovery != nil {
			if ddlsvc.NormalizeServiceSet(t.EffectiveServices()) == "" {
				reject(t, "该测试工单未关联服务，请核实历史工单", false)
				return
			}
			if msg := serviceView.selectionError(t.EffectiveServices()); msg != "" {
				reject(t, msg, false)
				return
			}
		} else if strict && serviceDiff(t.EffectiveServices(), it.BizServiceID) {
			if preview != nil {
				reject(t, serviceView.mismatchReason(t.EffectiveServices(), it.BizServiceID), false)
			}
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
	// A statement publication would suppress the repaired row and its audit.
	// Only an effective repair reserves the ticket, never an old undone pair.
	if discovery == nil {
		for pair, active := range activeHistoryPairs(events) {
			if active {
				historical[pair[0]] = true
			}
		}
	}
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
	var candidateEvents []store.DDLEvent
	for _, t := range tests {
		candidateEvents = append(candidateEvents, history[t.ID]...)
	}
	var attempts []string
	for _, e := range candidateEvents {
		if (canRepublish(states[e.ProdID]) || states[e.ProdID] == store.StatusExecuted) &&
			slices.ContainsFunc(e.Targets, func(key string) bool { return slices.Contains(keys, key) }) {
			attempts = append(attempts, e.ProdID)
		}
	}
	stage("occupancy")
	landed, err := h.publicationLandings(ctx, tid, attempts, targets, states)
	if err != nil {
		return nil, err
	}
	uses := publicationUses(candidateEvents, states, targets, landed)
	prodParts, parseErr := ddlmatch.ProofForEngine(engine, it.SQLContent)
	cfg := ddlmatch.Config(it.NeedRollback)
	var tableTargets ddlmatch.TableTargets
	if ref.token == "" && discovery == nil && parseErr == nil {
		tableTargets = publicationTableTargets(ref.tableRule, engine, prodParts, cfg)
	}
	var traces map[string]string
	if !cfg.DB && (discovery != nil || it.BizServiceID != "") {
		traces, err = mixedTraces(ctx, tid, tests, basis, h.Store.BoardExecution, engine)
		if err != nil {
			return nil, err
		}
	}
	var statuses []publicationStatus
	var checked, allowedStatus bool
	var items []publicationCandidate
	var instances []string
	for _, t := range tests {
		instances = append(instances, t.InstanceID)
	}
	if len(ids) > 0 && (preview != nil || choice != nil) {
		for _, d := range dbs {
			instances = append(instances, d.InstanceID)
		}
	}
	stage("lookup")
	byID, err := h.Store.GetInstancesByIDsPageContext(ctx, uniqueTrimmedIDs(instances))
	if err != nil {
		return nil, err
	}
	stage("match")
	for _, t := range tests {
		if inst := byID[t.InstanceID]; inst == nil || inst.DBType != engine {
			reject(t, "实例不可用或数据库类型不一致", false)
			continue
		}
		if historical[t.ID] {
			reject(t, "已有历史补关联或变更组处置记录，请先核对原关联与发布进度", false)
			continue
		}
		parts, e := ddlmatch.ProofForEngine(engine, t.SQLContent)
		if e != nil {
			reject(t, e.Error(), false)
			continue
		}
		tableConfig, tableProblem := tableTargets.Source(parts, ddlmatch.Config(t.NeedRollback))
		var mixed string
		if basis[t.DatabaseID] == mixedShardBasis {
			service := it.BizServiceID
			if discovery != nil {
				service = t.EffectiveServices()
			}
			src := mixedTest(t)
			// Mixed database matching requires a full per-table match even if the
			// ordinary tenant policy accepts a lower score.
			if tableConfig.ToBase() && !tableConfig.EquivalentBase() && tableConfig.Rule() != ddlmatch.GroupRule {
				reject(t, "分库与基础库匹配要求各测试分表和生产单表逐条一致，请核对列注释、内容和顺序", false)
				continue
			}
			// Keep per-group diagnostics visible. bindPublication still requires
			// complete ordered proof before accepting a strict database mapping.
			src.equivalentBase = tableConfig.EquivalentBase() || tableConfig.Rule() == ddlmatch.GroupRule
			src.traceAt = traces[t.ID]
			mixed, e = src.proof(targets, it.NeedRollback, service, history[t.ID], func(id string) releaseSide { return previous[id] })
			if e != nil {
				reject(t, e.Error(), false)
				continue
			}
		}
		use := uses[t.ID]
		state, reason := use.availabilityFor(t, parts, targets, prodParts, cfg, tableConfig)
		if state != "" {
			if preview != nil && t.Submitter == user && (state == "mixed" || state == "pending") {
				reason += use.targetHint(it, targets, state)
			}
			reject(t, reason, state == "published")
			if preview != nil && discovery == nil && ref.token == "" && user != t.Submitter && parseErr == nil {
				if status, ok := publicationMatchStatus(t, state, parts, prodParts, cfg, mixed != ""); ok {
					if !checked {
						checked = true
						allowedStatus = h.Store.CheckTicketSubmitAllowed(user) == nil && h.referenceApplicant(ctx, referenceInput{it: it, targets: targets, user: user, uid: middleware.UserID(c)})
					}
					if allowedStatus {
						statuses = append(statuses, status)
					}
				}
			}
			continue
		}
		summaryOnly := !reader.canRead(t)
		available := 0
		for i := range parts {
			parts[i].SummaryOnly = summaryOnly
			if !parts[i].Used {
				available++
			}
		}
		if available == 0 {
			reject(t, "全部语句已发布", true)
			continue
		}
		if tableConfig.Mapped() && available < len(parts) && ddlmatch.ReusesPublished(parts, tableConfig, prodParts, cfg) {
			reject(t, errUsedStatement.Error(), true)
			continue
		}
		if mixed != "" && tableConfig.Rule() == ddlmatch.BaseRule && tableConfig.EquivalentBase() && available != len(parts) {
			reject(t, "测试分表已有语句被占用，无法逐表核对生产单表", false)
			continue
		}
		if mixed != "" && tableConfig.Rule() != ddlmatch.GroupRule && !tableConfig.EquivalentBase() && (discovery == nil || strings.TrimSpace(it.SQLContent) != "") && (parseErr != nil || !mixedCandidate(parts, prodParts)) {
			reject(t, errMixedSQL.Error(), false)
			continue
		}
		item := publicationCandidate{
			TargetCount: len(targets), PriorBatch: !summaryOnly && len(history[t.ID]) > 0, mixedBasis: mixed,
			ID: t.ID, No: t.TicketNo, User: t.Submitter, DB: t.DBName, At: times[t.ID],
			Mine: t.Submitter == user, Basis: candidateBasis(basis[t.DatabaseID], mixed, t.DBName, it.DBName, fallback[t.ID], summaryOnly),
			SummaryOnly: summaryOnly, Available: available, Total: len(parts), ticket: t, proof: parts,
		}
		item.tableConfig = tableConfig
		item.KeepProduction = !summaryOnly && (tableTargets.DifferentTables(parts) ||
			ref.tableRule == ddlmatch.GroupRule && parseErr != nil && strings.TrimSpace(it.SQLContent) != "")
		if tableConfig.Mapped() {
			item.Basis += " · " + tableConfig.TableHint(summaryOnly)
		} else if tableProblem != "" && !summaryOnly {
			item.Basis += " · " + tableProblem
		}
		if parseErr == nil && discovery == nil && (exactPublicationContent(t, parts, prodParts, cfg) || mixed != "" && samePublicationParts(parts, prodParts)) {
			item.ContentMatched = len(parts)
		}
		if summaryOnly {
			item.Parts = []ddlmatch.Part{}
		} else {
			item.Parts = parts
		}
		items = append(items, item)
	}
	if preview != nil {
		preview["excluded"] = excluded
		if discovery == nil {
			if len(statuses) > 0 {
				preview["matched_statuses"] = statuses
			}
			switch {
			case strings.TrimSpace(it.SQLContent) == "":
				preview["comparison"] = "empty"
			case parseErr != nil:
				preview["comparison"] = "invalid"
				preview["comparison_reason"] = "生产 SQL " + parseErr.Error()
			default:
				preview["comparison"] = "ready"
			}
		}
	}
	slices.SortFunc(items, func(a, b publicationCandidate) int {
		if a.At == b.At {
			return strings.Compare(a.No, b.No)
		}
		return strings.Compare(a.At, b.At)
	})
	configs := map[string]ddlmatch.Shards{}
	score := ddlmatch.Scorer(prodParts, cfg)
	for i, t := range items {
		configs[t.ID] = t.tableConfig
		if parseErr == nil {
			items[i].Score, items[i].Matched, items[i].Production = score(t.proof, configs[t.ID])
			if diagnose && !t.Mine && items[i].Matched == 0 {
				reject(t.ticket, "生产 SQL 与测试表名、分表规则或变更内容不匹配", false)
			}
		}
	}
	if discovery != nil {
		return items, nil
	}
	items = filterPublicationItems(items, parseErr)
	if ref.token != "" && parseErr != nil {
		return items, errReference
	}
	if ref.token != "" || ref.include && preview != nil && len(ids) == 0 && parseErr == nil {
		input := referenceInput{it: it, targets: targets, databases: dbs, logical: logical, engine: engine, events: events, parts: prodParts, user: user, uid: middleware.UserID(c), lookup: lookup}
		err := h.reviewReferences(c, input, ref, previous, reader, preview, choice, confirmation)
		if ref.token != "" {
			return items, err
		}
		if errors.Is(err, errReferenceUnavailable) {
			preview["reference_incomplete"] = true
		}
	}
	if preview != nil && !cfg.Table {
		preview["suggestion"] = ddlmatch.Suggest(prodParts)
	}
	if len(ids) == 0 {
		return items, errors.New("生产 DDL 必须选择已执行成功的测试工单")
	}
	var sources []ddlmatch.Source
	var warnings []string
	var usesGroups, groupConflict bool
	for _, t := range items {
		if slices.Contains(ids, t.ID) {
			if t.ticket.Correction != nil && !h.Store.ValidServiceBasis(ctx, tid, t.ID, t.ticket.CurrentVersionNo, t.ticket.Correction) {
				return items, store.ErrChangeConflict
			}
			if parseErr == nil && t.Available < t.Total && ddlmatch.ReusesPublished(t.proof, configs[t.ID], prodParts, cfg) {
				return items, errUsedStatement
			}
			if configs[t.ID].Rule() == ddlmatch.GroupRule {
				usesGroups = true
				groupConflict = groupConflict || configs[t.ID].GroupProblem(t.proof) != ""
			}
			warnings = publicationWarnings(warnings, t.No, t.ticket.EffectiveServices(), it.BizServiceID, basis[t.ticket.DatabaseID], t.DB, it.DBName)
			sources = append(sources, ddlmatch.Source{ID: t.ID, Parts: t.proof})
		}
	}
	if len(sources) != len(ids) {
		return items, errors.New("测试工单重复、无权限、目标不匹配或已发布，请重新选择")
	}
	if parseErr != nil {
		return items, parseErr
	}
	analysis, err := ddlmatch.Analyze(sources, configs, prodParts, cfg)
	analysis.Warnings = append(analysis.Warnings, warnings...)
	if policyErr := applyPublicationMinimum(&analysis, events); policyErr != nil && !groupConflict {
		err = policyErr
	}
	if preview != nil {
		preview["analysis"] = analysis
	}
	if err != nil {
		return items, err
	}
	if preview == nil && ref.tableRule == ddlmatch.GroupRule && !usesGroups {
		return items, store.ErrChangeConflict
	}
	selectedTests, err := bindPublication(it, items, prodParts, analysis, keys, engine, user, confirmation, preview)
	if err != nil {
		return items, err
	}
	if preview == nil && choice == nil && slices.ContainsFunc(it.Publications, func(e store.DDLEvent) bool {
		return e.Publication.ServiceBasis != nil || e.Publication.MixedBasis != ""
	}) {
		return items, errScopeChanged
	}
	if preview != nil || choice != nil {
		envs, err := h.Store.ListEnvironmentsContext(ctx)
		if err != nil {
			it.Publications = nil
			return items, err
		}
		inventory := buildReleaseInventory(dbs, byID, envs, env)
		index := newBoardIndex(selectedTests, inventory.targets, events)
		index.applyLogical(selectedTests, logical, inventory.other)
		if err := h.reviewScopes(c, it, index, previous, reader, preview, choice); err != nil {
			it.Publications = nil
			return items, err
		}
	}
	return items, nil
}

func applyPublicationMinimum(a *ddlmatch.Analysis, events []store.DDLEvent) error {
	a.Minimum = publicationMinimum(events)
	if a.Matched*100 < a.Tests*a.Minimum {
		return fmt.Errorf("工单关联性低，关联度不足 %d%%，请核对所选测试工单", a.Minimum)
	}
	return nil
}

// Preview and save must derive exactly the same batch from the matched
// ordinals. Do not attach partial links if a later source fails validation.
func bindPublication(it *store.Issue, items []publicationCandidate, prodParts []ddlmatch.Part, analysis ddlmatch.Analysis, keys []string, engine, user, confirmation string, preview gin.H) ([]releaseSide, error) {
	tid := it.TenantID
	var links []store.DDLEvent
	hits := analysis.Hits
	var selectedTests []releaseSide
	for _, t := range items {
		if len(hits[t.ID]) == 0 {
			continue
		}
		if problem := t.tableConfig.GroupProblem(t.proof); problem != "" {
			return nil, errors.New(problem)
		}
		if t.mixedBasis != "" && (len(analysis.Extra) != 0 || !validMappedHits(t.tableConfig, t.proof, prodParts, hits[t.ID])) {
			return nil, errMixedSQL
		}
		selectedTests = append(selectedTests, releaseSide{issue: t.ticket, engine: strings.ToLower(strings.TrimSpace(engine))})
		link := &store.Publication{
			TableRule: t.tableConfig.Rule(), MixedBasis: t.mixedBasis, ServiceBasis: t.ticket.Correction, TestVersion: t.ticket.CurrentVersionNo, Total: t.Total, TestHash: changeKey(releaseSide{issue: t.ticket}),
			SummaryOnly: t.SummaryOnly,
		}
		for _, part := range t.proof {
			if part.Used {
				link.Used = append(link.Used, part.Ord)
			}
		}
		for _, hit := range hits[t.ID] {
			link.Ordinals = append(link.Ordinals, hit.Test)
			link.Production = append(link.Production, hit.Prod)
		}
		links = append(links, store.DDLEvent{TenantID: tid, TestID: t.ID, Kind: store.PublicationKind, Targets: keys, Publication: link, Actor: user, Reason: "按所选测试工单核对生产 SQL", Basis: publicationHash(it, 1)})
	}
	if len(links) == 0 {
		return nil, store.ErrChangeConflict
	}
	const rule = "logical-v2"
	if len(analysis.Extra) > 0 || len(analysis.Warnings) > 0 || analysis.Matched*5 < analysis.Tests*4 {
		var versions []string
		for _, e := range links {
			versions = append(versions, e.TestID, e.Publication.TestHash)
			if e.Publication.TableRule != "" {
				versions = append(versions, e.Publication.TableRule)
				if preview != nil {
					if e.Publication.TableRule == ddlmatch.GroupRule {
						preview["table_rule"] = ddlmatch.GroupRule
					} else if preview["table_rule"] == nil {
						preview["table_rule"] = ddlmatch.TableRule
					}
				}
			}
			if e.Publication.MixedBasis != "" {
				versions = append(versions, e.Publication.MixedBasis)
			}
			if e.Publication.ServiceBasis != nil {
				versions = append(versions, releaseHash(e.Publication.ServiceBasis))
			}
		}
		token := releaseHash([]any{rule, tid, user, versions, keys, it.SQLContent, ticketver.CanonicalTarget(it.InstanceID, it.Domain, it.DatabaseID, it.DBName, it.NeedRollback), it.BizServiceID, analysis})
		if preview != nil {
			preview["confirmation"] = token
		} else if token != confirmation {
			return nil, errors.New("请重新核对生产差异并确认提交")
		}
		if preview == nil {
			links[0].Publication.Confirmation = token
		}
	}
	snapshot, err := json.Marshal(analysis)
	if err != nil {
		return nil, err
	}
	links[0].Publication.Analysis = snapshot
	for _, e := range links {
		e.Publication.Rule = rule
	}
	it.Publications = links
	return selectedTests, nil
}

func publicationHash(it *store.Issue, v int) string {
	return releaseHash([]string{it.DatabaseID, it.Domain, store.ChangeFingerprint(it.SQLContent, it.InstanceID, it.DBName, it.NeedRollback, it.BizServiceID, v)})
}
func (h *TicketHandler) checkPublication(it *store.Issue) (map[string]bool, error) {
	scope, err := h.checkPublicationContext(context.Background(), it)
	return scope.frozen, err
}

func (h *TicketHandler) checkPublicationContext(ctx context.Context, it *store.Issue) (ddlExecutionScope, error) {
	prod, err := h.productionDDL(it)
	if err != nil {
		return ddlExecutionScope{}, err
	}
	events, err := h.Store.DDLEvents(it.TenantID)
	if err != nil {
		return ddlExecutionScope{}, err
	}
	links, snapshot, err := publicationEvidence(it, prod, events)
	if err != nil || !prod {
		return ddlExecutionScope{}, err
	}
	dbs, err := h.Store.ReleaseDatabasesContext(ctx, it.TenantID)
	if err != nil {
		return ddlExecutionScope{}, err
	}
	if snapshot != nil {
		current, err := h.independentSnapshot(ctx, it, dbs)
		if err != nil {
			return ddlExecutionScope{}, err
		}
		return independentScope(snapshot, current)
	}
	frozen, err := h.checkLinkedPublication(ctx, it, events, links, dbs)
	return ddlExecutionScope{frozen: frozen}, err
}

func (h *TicketHandler) checkLinkedPublication(ctx context.Context, it *store.Issue, events, links []store.DDLEvent, dbs []store.Database) (map[string]bool, error) {
	targets, engine, err := h.publicationTargets(it, dbs)
	if err != nil {
		return nil, err
	}
	for _, e := range links {
		if e.Publication != nil && (e.Publication.SourceTenantID != "" || e.Publication.Rule == autoReferenceRule || e.Publication.Rule == referenceRule) {
			if len(links) != 1 {
				return nil, errReference
			}
			return validateStoredReference(ctx, referenceInput{it: it, targets: targets, databases: dbs, engine: engine, events: events, user: it.Submitter, uid: e.Publication.ReferenceUser}, e, h.resolveStoredReference)
		}
	}
	logical, err := h.Store.LogicalDatabases(it.TenantID)
	if err != nil {
		return nil, err
	}
	allowed, basis := resolvePublicationSources(it.TenantID, engine, targets, events, ddlShardDBPrefix(it.NeedRollback), dbs, logical)
	env := h.tenantEnvGroup(it.TenantID)
	frozen := map[string]bool{}
	times, _, err := h.publicationTimes(ctx, it.TenantID, engine, nil)
	if err != nil {
		return nil, err
	}
	var sources []ddlmatch.Source
	var warnings []string
	configs := map[string]ddlmatch.Shards{}
	strict, err := h.publicationServiceStrict(it.TenantID)
	if err != nil {
		return nil, err
	}
	history := localPublications(events, it.TenantID)
	priorShard := func(id string) releaseSide {
		if ctx.Err() != nil {
			return releaseSide{}
		}
		prior, err := h.Store.GetIssue(id)
		if err != nil || prior == nil || prior.TenantID != it.TenantID || prior.IssueType != store.IssueTypeDDL {
			return releaseSide{}
		}
		inst, err := h.Store.GetInstance(prior.InstanceID)
		if err != nil || inst == nil || inst.DBType != engine {
			return releaseSide{}
		}
		return releaseSide{group: env(inst), issue: store.ReleaseDDL{ID: prior.ID, TenantID: prior.TenantID, NeedRollback: prior.NeedRollback},
			fingerprint: store.ChangeFingerprint(prior.SQLContent, prior.InstanceID, prior.DBName, prior.NeedRollback, prior.BizServiceID, prior.CurrentVersionNo)}
	}
	for _, e := range links {
		if times[e.TestID] == "" || !freezePublicationBatch(it, e, targets, frozen) {
			return nil, store.ErrChangeConflict
		}
		for _, other := range history[e.TestID] {
			if other.ProdID == it.ID {
				continue
			}
			if slices.ContainsFunc(targets, registrationsFor(other).changed) {
				return nil, store.ErrChangeConflict
			}
			if !publicationOverlap(e, other) {
				continue
			}
			prior, err := h.Store.GetIssue(other.ProdID)
			if err != nil || prior == nil || !canRepublish(prior.Status) {
				return nil, errors.New("另有生产工单已占用该测试语句，不能重复执行")
			}
			hits, err := h.publicationLandings(ctx, it.TenantID, []string{prior.ID}, targets, map[string]string{prior.ID: prior.Status})
			if err != nil {
				return nil, err
			}
			for _, d := range targets {
				if _, reserved := hits[[3]string{prior.ID, d.InstanceID, d.DBName}]; slices.Contains(other.Targets, d.ID) && reserved {
					return nil, errUsedStatement
				}
			}
		}
		t, err := h.Store.GetIssue(e.TestID)
		if err != nil || t == nil || t.TenantID != it.TenantID || allowed[t.DatabaseID].InstanceID != t.InstanceID || allowed[t.DatabaseID].DBName != t.DBName || store.ChangeFingerprint(t.SQLContent, t.InstanceID, t.DBName, t.NeedRollback, t.BizServiceID, t.CurrentVersionNo) != e.Publication.TestHash {
			return nil, store.ErrChangeConflict
		}
		effective := t.BizServiceID
		if b := e.Publication.ServiceBasis; b != nil {
			if !h.Store.ValidServiceBasis(ctx, it.TenantID, t.ID, t.CurrentVersionNo, b) {
				return nil, store.ErrChangeConflict
			}
			effective = b.IDs
		}
		if strict && serviceDiff(effective, it.BizServiceID) {
			return nil, store.ErrChangeConflict
		}
		if basis[t.DatabaseID] == mixedShardBasis || e.Publication.MixedBasis != "" {
			src := mixedSource{tenant: t.TenantID, id: t.ID, database: t.DatabaseID, name: t.DBName,
				raw: t.NeedRollback, service: effective, hash: e.Publication.TestHash, version: t.CurrentVersionNo}
			if strings.HasPrefix(e.Publication.MixedBasis, mixedTraceBasis) {
				src.traceAt, _ = legacyEvidence(engine, t.InstanceID, t.DBName, t.SQLContent, t.ExecuteResult)
			}
			if t.Status != store.StatusExecuted || !src.verify(e, basis[t.DatabaseID], it, targets, history[t.ID], priorShard) {
				return nil, store.ErrChangeConflict
			}
		}
		if (basis[t.DatabaseID] == historyShardBasis || e.Publication.TableRule != "") && e.Publication.Rule != "logical-v2" {
			// Older links have no signed-off analysis for an inferred shard match.
			return nil, store.ErrChangeConflict
		}
		if e.Publication.Rule == "logical-v2" {
			warnings = publicationWarnings(warnings, t.TicketNo, effective, it.BizServiceID, basis[t.DatabaseID], t.DBName, it.DBName)
			parts, err := ddlmatch.ProofForEngine(engine, t.SQLContent)
			if err != nil {
				return nil, err
			}
			for i := range parts {
				parts[i].SummaryOnly = e.Publication.SummaryOnly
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
	if err := validatePublicationAnalysis(it, links, sources, configs, warnings, engine); err != nil {
		return nil, err
	}
	return frozen, nil
}

func validatePublicationAnalysis(it *store.Issue, links []store.DDLEvent, sources []ddlmatch.Source, configs map[string]ddlmatch.Shards, warnings []string, engine string) error {
	if len(sources) == 0 {
		return nil
	}
	prodParts, err := ddlmatch.ProofForEngine(engine, it.SQLContent)
	if err != nil {
		return err
	}
	if len(links) != len(sources) {
		return store.ErrChangeConflict
	}
	dst := ddlmatch.Config(it.NeedRollback)
	tables := ddlmatch.InspectTargets(prodParts, dst)
	var groups *ddlmatch.TableTargets
	for i, source := range sources {
		if links[i].Publication == nil || links[i].TestID != source.ID {
			return store.ErrChangeConflict
		}
		if rule := links[i].Publication.TableRule; rule != "" {
			targets := tables
			if rule == ddlmatch.GroupRule {
				if groups == nil {
					g := publicationTableTargets(rule, engine, prodParts, dst)
					groups = &g
				}
				targets = *groups
			}
			cfg, _ := targets.Source(source.Parts, configs[source.ID])
			if cfg.Rule() != rule || links[i].Publication.Rule != "logical-v2" {
				return store.ErrChangeConflict
			}
			configs[source.ID] = cfg
		}
		if ddlmatch.ReusesPublished(source.Parts, configs[source.ID], prodParts, dst) {
			return errUsedStatement
		}
	}
	a, err := ddlmatch.Analyze(sources, configs, prodParts, ddlmatch.Config(it.NeedRollback))
	if err != nil {
		return err
	}
	if !validMixedAnalysis(links, sources, prodParts, a, configs) {
		return store.ErrChangeConflict
	}
	snap := links[0].Publication
	var approved ddlmatch.Analysis
	if json.Unmarshal(snap.Analysis, &approved) != nil {
		return store.ErrChangeConflict
	}
	a.Warnings = append(a.Warnings, warnings...)
	a.Minimum = approved.Minimum
	if a.Matched*100 < a.Tests*max(50, a.Minimum) || releaseHash(a) != releaseHash(approved) || len(sources) != len(links) {
		return store.ErrChangeConflict
	}
	if (len(a.Extra) > 0 || len(a.Warnings) > 0 || a.Matched*5 < a.Tests*4) && snap.Confirmation == "" {
		return errors.New("缺少差异确认，请重新提交")
	}
	return nil
}

const historyShardBasis = "同前缀分库"

// Use the schema comparison naming rules only to find historical evidence.
// Never pass a derived prefix to publicationTargets or the execution planner.
func sameHistoryShard(a, b string) bool {
	left, shard := dbmig.ShardLogicalName(a)
	if !shard || left == "_" {
		return false
	}
	right, shard := dbmig.ShardLogicalName(b)
	return shard && left == right
}

func publicationSourceBasis(d store.Database, targets []store.Database, groups map[string]string, mapped []string, prefix string) (string, bool) {
	if len(targets) == 0 {
		return "", false
	}
	method := "同名库"
	for _, target := range targets {
		switch {
		case len(mapped) > 0:
			if !slices.Contains(mapped, target.ID) {
				return "人工映射", false
			}
			method = "人工映射"
		case groups[d.ID] != "" || groups[target.ID] != "":
			if groups[d.ID] != groups[target.ID] {
				return "逻辑库", false
			}
			method = "逻辑库"
		case prefix != "" && cdc.MatchNumericShardName(d.DBName, prefix):
			method = "分库前缀"
		case d.DBName == target.DBName:
			continue
		case prefix == "" && sameHistoryShard(d.DBName, target.DBName):
			method = historyShardBasis
		default:
			if _, ok := mixedNames(d.DBName, target.DBName, prefix); !ok {
				return "库名", false
			}
			method = mixedShardBasis
		}
	}
	return method, true
}

func (h *TicketHandler) publicationSources(tid, engine string, targets []store.Database, events []store.DDLEvent, prefix string) (map[string]store.Database, map[string]string, error) {
	logical, err := h.Store.LogicalDatabases(tid)
	if err != nil {
		return nil, nil, err
	}
	dbs, err := h.Store.ReleaseDatabases(tid)
	if err != nil {
		return nil, nil, err
	}
	allowed, basis := resolvePublicationSources(tid, engine, targets, events, prefix, dbs, logical)
	return allowed, basis, nil
}

func resolvePublicationSources(tid, engine string, targets []store.Database, events []store.DDLEvent, prefix string, dbs []store.Database, logical []store.LogicalDatabase) (map[string]store.Database, map[string]string) {
	groups := map[string]string{}
	for _, g := range logical {
		if g.Engine == engine {
			for _, id := range g.Members {
				groups[id] = g.ID
			}
		}
	}
	mapping := map[string][]string{}
	for _, e := range events {
		if e.Kind == "map" && e.Source != "" {
			mapping[e.Source] = e.Targets
		}
	}
	basis := map[string]string{}
	allowed := map[string]store.Database{}
	for _, d := range dbs {
		mapped := mapping[mapKey(releaseSide{engine: strings.ToLower(engine), issue: store.ReleaseDDL{TenantID: tid, InstanceID: d.InstanceID, DBName: d.DBName}})]
		method, ok := publicationSourceBasis(d, targets, groups, mapped, prefix)
		basis[d.ID] = method
		if ok {
			allowed[d.ID] = d
		}
	}

	return allowed, basis
}

func canRepublish(status string) bool {
	switch status {
	case store.StatusFailed, store.StatusRejected, store.StatusCanceled, store.StatusStopped:
		return true
	}
	return false
}

// Recover missing revision evidence only from a complete statement trace.
// Never substitute another ticket's revision or write synthetic history.
func (h *TicketHandler) publicationTimes(ctx context.Context, tid, engine string, problems map[string]string) (map[string]string, map[string]bool, error) {
	times, err := h.Store.MatchExecutionTimes(ctx, tid)
	if err != nil {
		return nil, nil, err
	}
	fallback := map[string]bool{}
	rows, err := h.Store.QueryContext(ctx, `SELECT t.id,t.instance_id,t.db_name,t.sql_content,COALESCE(t.execute_result,'')
 FROM tbl_issues t LEFT JOIN tbl_issue_sql_versions v ON v.issue_id=t.id AND v.version_no=t.current_version_no
 WHERE t.tenant_id=? AND t.issue_type='ddl' AND t.status='executed'
 AND t.instance_id IS NOT NULL AND t.db_name IS NOT NULL AND t.sql_content IS NOT NULL
 AND (COALESCE(t.current_version_no,0)=0 OR ((v.issue_id IS NULL OR (v.sql_content=t.sql_content AND v.land_status='done' AND v.logical_sha<>'')) AND NOT EXISTS (
 SELECT 1 FROM tbl_db_revisions r WHERE r.issue_id=t.id AND r.version_no=t.current_version_no AND r.instance_id=t.instance_id AND r.db_name=t.db_name)))`, tid)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, inst, db, raw, result string
		if err := rows.Scan(&id, &inst, &db, &raw, &result); err != nil {
			return nil, nil, err
		}
		if times[id] != "" {
			continue
		}
		at, reason := legacyEvidence(engine, inst, db, raw, result)
		if reason != "" && problems != nil {
			problems[id] = reason
		}
		if at != "" {
			times[id] = at
			fallback[id] = true
		}
	}
	return times, fallback, rows.Err()
}

func legacyDDLTime(inst, db, raw, result string) string {
	at, _ := legacyEvidence("", inst, db, raw, result)
	return at
}

func legacyEvidence(engine, inst, db, raw, result string) (string, string) {
	parts, err := ddlmatch.ProofForEngine(engine, raw)
	if err != nil {
		return "", "测试原文无法比对，" + err.Error()
	}
	r := ticketexec.Parse(result)
	if r != nil && r.Compacted {
		return "", "测试执行明细已压缩，无法逐条核验"
	}
	if r == nil || !r.Success || r.Skipped || r.RolledBack || r.FailCount != 0 || r.EndedAt == "" {
		return "", "测试执行证据不足，请核对成功状态、回滚、跳过和完成时间"
	}
	n := 0
	for _, rec := range r.Records {
		if rec.InstanceID != inst || rec.DB != db {
			continue
		}
		if rec.Status != "success" {
			return "", "测试明细存在未成功的语句"
		}
		p, e := ddlmatch.ProofForEngine(engine, rec.SQL)
		if e != nil || len(p) != 1 {
			return "", fmt.Sprintf("测试目标第 %d 条执行明细无法逐条解析", n+1)
		}
		if n >= len(parts) || p[0].Key != parts[n].Key {
			return "", fmt.Sprintf("测试目标第 %d 条执行明细与原文内容、顺序或次数不一致", n+1)
		}
		n++
	}
	if n == 0 && len(r.Records) > 0 {
		return "", "执行明细与测试原实例或原库不匹配"
	}
	if n != len(parts) {
		return "", fmt.Sprintf("测试原目标执行明细不足，仅能核验 %d/%d 条", n, len(parts))
	}
	return r.EndedAt, ""
}

func publicationBasis(method string, fallback bool) string {
	if fallback {
		return method + " · 逐条明细核验"
	}
	return method
}
func serviceDiff(a, b string) bool {
	return ddlsvc.NormalizeServiceSet(a) != ddlsvc.NormalizeServiceSet(b)
}
func (h *TicketHandler) publicationServiceStrict(tid string) (bool, error) {
	t, err := h.Store.GetTenant(tid)
	if err != nil {
		return false, err
	}
	if t == nil {
		return false, store.ErrChangeConflict
	}
	if t.DDLRequireService != 0 {
		return true, nil
	}
	return h.Store.StrictDDLBindings(tid)
}
func publicationWarnings(w []string, no, test, prod, basis, testDB, prodDB string) []string {
	if serviceDiff(test, prod) {
		w = append(w, no+" 与生产工单的服务信息不同，请核对业务归属")
	}
	if basis == "分库前缀" {
		w = append(w, no+" 按分库前缀匹配，请核对目标库范围")
	}
	if basis == mixedShardBasis {
		w = append(w, fmt.Sprintf("%s 分库与基础库匹配，请确认测试库 %s 与生产库 %s 属于同一业务。本单仅执行本次选中的生产目标。", no, testDB, prodDB))
	}
	if basis == historyShardBasis {
		w = append(w, fmt.Sprintf("%s 按数字后缀匹配，请确认测试库 %s 与生产库 %s 属于同一业务。关联不会扩大生产执行范围。", no, testDB, prodDB))
	}
	return w
}

// Project a single read-only reason. The caller checks the built-in account
// and review role. Never return the full candidate or a free-form store error.
type publicationRejection struct {
	No     string `json:"no"`
	Reason string `json:"reason"`
}

func localRejection(r publicationReader, lookup string, t store.ReleaseDDL, allowed map[string]store.Database, reason string, published bool) *publicationRejection {
	d, ok := allowed[t.DatabaseID]
	if !ok || !r.canRead(t) || t.Submitter == r.user || !strings.EqualFold(lookup, t.TicketNo) || !serviceTicketNo.MatchString(t.TicketNo) || t.InstanceID != d.InstanceID || t.DBName != d.DBName {
		return nil
	}
	safe := "该测试工单暂不可关联，请核对执行记录、服务和所选目标"
	switch {
	case published:
		safe = "当前目标已有发布记录，请核对发布范围"
	case strings.HasPrefix(reason, "测试原文"), strings.HasPrefix(reason, "第 "):
		safe = "测试原文无法安全比对"
	case strings.HasPrefix(reason, "测试当前版本"):
		safe = "测试版本未能与落地记录对应，请核对版本和落地状态"
	case strings.HasPrefix(reason, "测试执行明细已压缩"):
		safe = "测试执行明细已压缩，无法逐条核验"
	case strings.HasPrefix(reason, "执行明细与测试原实例"):
		safe = "测试执行目标不匹配"
	case strings.HasPrefix(reason, "测试目标第"):
		safe = "测试执行明细无法解析或与原文不一致"
	case strings.HasPrefix(reason, "测试原目标执行明细不足"), strings.HasPrefix(reason, "测试执行证据不足"):
		safe = "测试执行证据不足，无法逐条核验"
	case reason == "测试执行失败", reason == "存在特殊发布意图", reason == "测试工单尚未成功执行", reason == "生产 SQL 与测试表名、分表规则或变更内容不匹配":
		safe = reason
	case strings.Contains(reason, "分表"):
		safe = "分表规则或变更内容不一致，请核对表名、顺序和列注释"
	case strings.Contains(reason, "服务"):
		safe = "服务不匹配，请核对当前授权及有效绑定"
	}
	return &publicationRejection{No: t.TicketNo, Reason: safe}
}
