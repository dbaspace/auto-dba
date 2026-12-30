package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/archive"
	"auto-dba/internal/backup"
	"auto-dba/internal/cdc"
	"auto-dba/internal/cloudsvc"
	"auto-dba/internal/colmask"
	"auto-dba/internal/dbmig"
	"auto-dba/internal/dbprobe"
	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/flashback"
	"auto-dba/internal/goinception"
	"auto-dba/internal/middleware"
	"auto-dba/internal/rediscmd"
	"auto-dba/internal/redisquery"
	"auto-dba/internal/secret"
	"auto-dba/internal/sqlcheck"
	"auto-dba/internal/sqlexec"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
	"auto-dba/internal/ticketver"
)

type TicketHandler struct {
	Store          *store.DB
	releaseCache   boardCache
	referenceLimit referenceLimiter
	Secret         string
	Flashback      *flashback.FlashbackImpl
	Migration      *dbmig.Engine
	Archive        *archive.Engine
	CDC            *cdc.Orchestrator
	Backup         *backup.Engine
	Cloud          *cloudsvc.Service
	DNS            *DNSHandler
}

type ticketCheckReq struct {
	SQLContent string `json:"sql_content"`
	Type       string `json:"type"`
	DBType     string `json:"db_type"`
	InstanceID string `json:"instance_id"`
	DBName     string `json:"db_name"`
	// 分库/分表：SQL 为待前缀展开的模板，字面表名通常不存在，跳过库表存在性校验。
	ShardDB     bool             `json:"shard_db"`
	ShardTable  bool             `json:"shard_table"`
	Domain      string           `json:"domain"`
	DataSources []ddlCheckSource `json:"data_sources"`
	DBNames     []string         `json:"db_names"`
}

type ticketSubmitReq struct {
	// Optional for older clients. Only detects a stale form, never grants an exemption.
	ExpectedRequireTestTicket *bool `json:"expected_require_test_ticket"`

	TableRule         string            `json:"ddl_table_match"`
	TableGroups       bool              `json:"ddl_table_groups"`
	ReleaseScope      *scopeChoice      `json:"ddl_scope"`
	Confirmation      string            `json:"ddl_confirmation"`
	DDLTestRef        string            `json:"ddl_test_ref"`
	IncludeReferences bool              `json:"include_ddl_test_references"`
	TestTicketIDs     []string          `json:"test_ticket_ids"`
	Match             *matchChoice      `json:"ddl_match"`
	ChangeID          string            `json:"change_id"`
	ChangeRevision    int               `json:"change_revision"`
	ChangeName        string            `json:"change_name"`
	ChangeReason      string            `json:"change_reason"`
	ChangeRemaining   string            `json:"change_remaining"`
	ChangeTargets     []string          `json:"change_targets"`
	ReleaseSource     string            `json:"release_source"`
	ReleaseChanged    bool              `json:"release_changed"`
	InstanceID        string            `json:"instance_id"`
	Domain            string            `json:"domain"`
	DBName            string            `json:"db_name"`
	DatabaseID        string            `json:"database_id"`
	Type              string            `json:"type"`
	SQLContent        string            `json:"sql_content"`
	Description       string            `json:"description"`
	DBType            string            `json:"db_type"`
	Username          string            `json:"username"`    // DCL 目标账号
	Permissions       []string          `json:"permissions"` // DCL: r/c/u/d
	AssignedTo        string            `json:"assigned_to"`
	AssignedToA       string            `json:"AssignedTo"`
	Reviewer          string            `json:"reviewer"`
	Approver          string            `json:"approver"`
	NeedRollback      string            `json:"need_rollback"`
	ScheduledAt       string            `json:"scheduled_at"`
	NeedSensitive     bool              `json:"need_sensitive_data"`
	EncryptExport     bool              `json:"encrypt_export"`
	DBAAssigned       string            `json:"dba_assigned_to"`
	SecAssigned       string            `json:"security_assigned_to"`
	RowCount          int               `json:"row_count"`
	ApprovalAssignees []string          `json:"approval_assignees"`
	SensitiveColumns  []string          `json:"sensitive_columns"`
	BizServiceID      bizServiceIDValue `json:"biz_service_id"`
}

// bizServiceIDValue 接受字符串或字符串数组，收成同一组逗号分隔的服务号。
type bizServiceIDValue string

var errBizServiceID = errors.New("服务号须是字符串或字符串数组")

func (v *bizServiceIDValue) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*v = ""
		return nil
	}
	switch b[0] {
	case '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return errBizServiceID
		}
		*v = bizServiceIDValue(ddlsvc.NormalizeServiceSet(s))
		return nil
	case '[':
		var ids []string
		if err := json.Unmarshal(b, &ids); err != nil {
			return errBizServiceID
		}
		*v = bizServiceIDValue(ddlsvc.NormalizeServiceSet(strings.Join(ids, ",")))
		return nil
	default:
		return errBizServiceID
	}
}

func (r ticketSubmitReq) reviewer() string {
	for _, v := range []string{r.AssignedTo, r.AssignedToA, r.Reviewer, r.Approver} {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

type targetActDeny int

const (
	targetActAllow targetActDeny = iota
	targetActDenyNotApprover
	targetActDenyDBNotRegistered
	targetActDenyInstanceMissing
)

func usernameInList(username string, list []string) bool {
	username = strings.TrimSpace(username)
	for _, v := range list {
		if strings.EqualFold(strings.TrimSpace(v), username) {
			return true
		}
	}
	return false
}

// canActOnTarget 校验提交目标：实例/库已登记，且对本租户可见（自有或跨租授权）。
// tenantID 为空时仅校验登记存在（兼容无租户上下文的单测）。
// 提交人不必在审批人名单中；所选审核人由 Submit 路径另行校验。userID 用于 to_user_id 授权判定。
func (h *TicketHandler) canActOnTarget(tenantID, instanceID, dbName, userID string) (bool, targetActDeny, string, error) {
	inst, err := h.Store.GetInstance(instanceID)
	if err != nil {
		return false, targetActAllow, "", err
	}
	if inst == nil {
		return false, targetActDenyInstanceMissing, "实例未登记，请先在「配置 → 实例」中登记", nil
	}
	tid := strings.TrimSpace(tenantID)
	if tid != "" {
		ownsInst := strings.TrimSpace(inst.TenantID) == tid
		if !ownsInst {
			ok, err := h.instanceReachableForTicket(tid, userID, instanceID)
			if err != nil {
				return false, targetActAllow, "", err
			}
			if !ok {
				return false, targetActDenyInstanceMissing, "实例未登记，请先在「配置 → 实例」中登记", nil
			}
		}
	}
	if strings.TrimSpace(dbName) == "" {
		return true, targetActAllow, "", nil
	}
	dbEnt, err := h.Store.FindDatabase(instanceID, dbName)
	if err != nil {
		return false, targetActAllow, "", err
	}
	if dbEnt == nil {
		return false, targetActDenyDBNotRegistered, "库未登记，请先在「配置 → 已登记库」中登记 " + dbName, nil
	}
	if tid != "" && strings.TrimSpace(dbEnt.TenantID) != tid {
		ok, err := h.Store.HasResourceGrant(tid, userID, "database", dbEnt.ID)
		if err != nil {
			return false, targetActAllow, "", err
		}
		if !ok {
			via, verr := h.Store.DatabaseVisibleViaInstanceAccess(tid, userID, dbEnt)
			if verr != nil {
				return false, targetActAllow, "", verr
			}
			if !via {
				return false, targetActDenyDBNotRegistered, h.foreignDatabaseDeny(dbEnt), nil
			}
		}
	}
	return true, targetActAllow, "", nil
}

// foreignDatabaseDeny 行已经登记，但当前租户既没有库授权，也没有通过域名或实例授权看到它。
func (h *TicketHandler) foreignDatabaseDeny(db *store.Database) string {
	name := ""
	owner := ""
	if db != nil {
		name = strings.TrimSpace(db.DBName)
		owner = h.databaseTenantLabel(db.TenantID)
	}
	if name == "" {
		name = "该库"
	}
	if owner == "" {
		owner = "其它租户"
	}
	return "库 " + name + " 已登记在租户「" + owner + "」，当前租户未获授权"
}

func (h *TicketHandler) databaseTenantLabel(tenantID string) string {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" || h == nil || h.Store == nil {
		return tenantID
	}
	t, err := h.Store.GetTenant(tenantID)
	if err != nil || t == nil {
		return tenantID
	}
	if name := strings.TrimSpace(t.Name); name != "" {
		return name
	}
	if code := strings.TrimSpace(t.Code); code != "" {
		return code
	}
	return tenantID
}

// instanceReachableForTicket 与 resolveInstanceInTenant 对齐：自有库宿主机 / instance 授权 / 域名可达 / 被授库父实例。
func (h *TicketHandler) instanceReachableForTicket(tenantID, userID, instanceID string) (bool, error) {
	n, err := h.Store.CountDatabasesOnInstanceInTenant(instanceID, tenantID)
	if err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	ok, err := h.Store.HasResourceGrant(tenantID, userID, "instance", instanceID)
	if err != nil || ok {
		return ok, err
	}
	viaDomain, err := h.Store.InstanceReachableViaAccessDomain(instanceID, tenantID, userID)
	if err != nil || viaDomain {
		return viaDomain, err
	}
	granted, err := h.Store.ListGrantedDatabases(tenantID, userID, instanceID, "")
	if err != nil {
		return false, err
	}
	return len(granted) > 0, nil
}

// submitInstanceIDs 提交时要逐条校验审核人的实例。DDL 取全部数据源，其余用主实例。
func submitInstanceIDs(req ticketSubmitReq) []string {
	if req.Type == store.IssueTypeDDL {
		return ddlDataSourceIDs(req.NeedRollback, req.InstanceID)
	}
	id := strings.TrimSpace(req.InstanceID)
	if id == "" {
		return nil
	}
	return []string{id}
}

// reviewerCoversInstances 多实例 DDL：审核人须出现在至少一个已配置审核人的数据源名单中（并集）。
// 全部数据源都未配置审核人时不拦。
// needRollback 用于读取 shard_db / shard_db_prefix，按实例解析真实登记库名后再取审核人。
func (h *TicketHandler) reviewerCoversInstances(reviewer, dbName string, ids []string, needRollback string) string {
	reviewer = strings.TrimSpace(reviewer)
	if reviewer == "" || h == nil {
		return ""
	}
	shardDB := ddlShardDBEnabled(needRollback)
	shardPrefix := ddlShardDBPrefix(needRollback)
	lists := make([][]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		lookupDB := strings.TrimSpace(dbName)
		if h.Store != nil {
			records, _ := h.Store.ListDatabases(id, "")
			lookupDB = resolveDbNameForApprover(id, dbName, records, shardDB, shardPrefix)
		}
		lists = append(lists, h.resolveApprovers(id, lookupDB))
	}
	return reviewerAllowedByUnion(reviewer, lists)
}

// reviewerAllowedByUnion 审核人命中任一非空名单即通过；全部为空则放行。
func reviewerAllowedByUnion(reviewer string, lists [][]string) string {
	reviewer = strings.TrimSpace(reviewer)
	if reviewer == "" {
		return ""
	}
	configured := 0
	for _, list := range lists {
		if len(list) == 0 {
			continue
		}
		configured++
		if usernameInList(reviewer, list) {
			return ""
		}
	}
	if configured == 0 {
		return ""
	}
	return "审核人不在任一数据源的库/实例审核人名单中"
}

func (h *TicketHandler) resolveApprovers(instanceID, dbName string) []string {
	if dbName != "" {
		if dbEnt, _ := h.Store.FindDatabase(instanceID, dbName); dbEnt != nil && len(dbEnt.Approvers) > 0 {
			return store.ExpandApproverNames(dbEnt.Approvers)
		}
	}
	if inst, _ := h.Store.GetInstance(instanceID); inst != nil {
		return store.ExpandApproverNames(inst.Approvers)
	}
	return nil
}

// resolveApproversForIssue 优先用工单已绑定的 database_id 取审批人，避免仅按提交时 instance_id+库名重查错绑。
func (h *TicketHandler) resolveApproversForIssue(it *store.Issue) []string {
	if it == nil {
		return nil
	}
	if dbID := strings.TrimSpace(it.DatabaseID); dbID != "" {
		dbEnt, _ := h.Store.GetDatabase(dbID)
		if dbEnt != nil {
			if len(dbEnt.Approvers) > 0 {
				return store.ExpandApproverNames(dbEnt.Approvers)
			}
			return h.resolveApprovers(dbEnt.InstanceID, dbEnt.DBName)
		}
	}
	return h.resolveApprovers(it.InstanceID, it.DBName)
}

func (h *TicketHandler) ListDBTypes(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"data": []string{"mysql", "postgres", "tidb", "starrocks", "clickhouse"}})
}

func (h *TicketHandler) GetTargets(c *gin.Context) {
	list, err := h.Store.ListInstancesPageContext(c.Request.Context(), effectiveListTenantID(h.Store, c), c.Query("db_type"), c.Query("q"))
	if writeListErr(c, err) {
		return
	}
	for i := range list {
		redactInstance(&list[i])
	}
	c.JSON(http.StatusOK, gin.H{"data": list})
}

func (h *TicketHandler) ListInstances(c *gin.Context) {
	h.GetTargets(c)
}

func (h *TicketHandler) ListInstanceDatabases(c *gin.Context) {
	tid := effectiveListTenantID(h.Store, c)
	instID := c.Param("instance_id")
	q := c.Query("q")
	list, err := h.Store.ListDatabasesInTenant(tid, instID, q)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	list = store.FilterVisibleDatabasesByTenant(list, viewerForRequest(h.Store, c))
	// 与 DatabaseHandler.List 对齐：合并 database grant，以及 domain/instance grant（或本租域名）展开的归属库
	viewerTid := middleware.TenantID(c)
	uid := middleware.UserID(c)
	extra, gerr := h.Store.ListGrantedDatabases(viewerTid, uid, instID, q)
	if gerr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": gerr.Error()})
		return
	}
	viaAccess, aerr := h.Store.ListDatabasesViaInstanceAccess(viewerTid, uid, instID, q)
	if aerr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": aerr.Error()})
		return
	}
	seen := map[string]struct{}{}
	for i := range list {
		seen[list[i].ID] = struct{}{}
	}
	for _, it := range extra {
		if _, ok := seen[it.ID]; ok {
			continue
		}
		seen[it.ID] = struct{}{}
		list = append(list, it)
	}
	for _, it := range viaAccess {
		if _, ok := seen[it.ID]; ok {
			continue
		}
		seen[it.ID] = struct{}{}
		list = append(list, it)
	}
	if list == nil {
		list = []store.Database{}
	}
	if c.Query("ddl_services") == "1" {
		if links, err := h.visibleDDLBindings(viewerTid, list); err == nil {
			c.JSON(200, gin.H{"data": list, "bindings": links})
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"data": list})
}

// resourceTenantIDForTarget 工单目标资源所属租户（库优先，否则实例）；用于审批人作用域。
func (h *TicketHandler) resourceTenantIDForTarget(instanceID, dbName string) string {
	if h == nil {
		return ""
	}
	return resourceTenantID(h.Store, instanceID, dbName)
}

func (h *TicketHandler) GetTargetApprovers(c *gin.Context) {
	if middleware.TenantID(c) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请先选择租户"})
		return
	}
	if strings.EqualFold(strings.TrimSpace(c.Query("issue_type")), store.IssueTypeRedis) {
		h.writeRedisTransferApprovers(c)
		return
	}
	if strings.EqualFold(strings.TrimSpace(c.Query("issue_type")), store.IssueTypeCloudApply) {
		h.writeCloudApplyApprovers(c)
		return
	}
	instID := strings.TrimSpace(c.Query("instance_id"))
	dbName := strings.TrimSpace(c.Query("db_name"))
	issueType := strings.ToLower(strings.TrimSpace(c.Query("issue_type")))
	if store.IssueTypeUsesApproverTemplate(issueType) {
		preview, err := h.previewApproverFlow(instID, dbName, issueType)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		if preview != nil && preview.TemplateID != "" {
			type item struct {
				Type string `json:"type"`
				Name string `json:"name"`
			}
			out := make([]item, 0)
			if len(preview.Stages) > 0 {
				for _, name := range preview.Stages[0].Approvers {
					out = append(out, item{Type: "user", Name: name})
				}
			}
			c.JSON(http.StatusOK, gin.H{
				"data":               out,
				"resource_tenant_id": preview.ResourceTid,
				"template_scope":     preview.TemplateScope,
				"template_id":        preview.TemplateID,
				"template_name":      preview.TemplateName,
				"stages":             preview.Stages,
				"message":            preview.Message,
			})
			return
		}
	}
	list := h.resolveApprovers(instID, dbName)
	configured := len(list) > 0
	resourceTid := h.resourceTenantIDForTarget(instID, dbName)
	if resourceTid == "" {
		resourceTid = middleware.TenantID(c)
	}
	memberSet := map[string]struct{}{}
	if members, err := listTenantMemberUsernames(h.Store, resourceTid); err == nil {
		for _, n := range members {
			memberSet[strings.ToLower(n)] = struct{}{}
		}
	}
	type item struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	seen := map[string]bool{}
	out := make([]item, 0)
	add := func(name string) {
		for _, n := range store.ExpandApproverNames([]string{name}) {
			key := strings.ToLower(n)
			if _, ok := memberSet[key]; !ok {
				continue
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, item{Type: "user", Name: n})
		}
	}
	if strings.EqualFold(strings.TrimSpace(c.Query("issue_type")), store.IssueTypeMigration) {
		names, err := listCreateDBApproverNames(h.Store)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		for _, name := range names {
			out = append(out, item{Type: "user", Name: name})
		}
		c.JSON(http.StatusOK, gin.H{"data": out, "resource_tenant_id": resourceTid})
		return
	}
	for _, name := range list {
		add(name)
	}
	// 已配置库/实例审批人：只返回资源所属租户内有效成员，禁止回退提交人租户全员/登录用户。
	if configured {
		msg := ""
		if len(out) == 0 {
			msg = "库/实例审批人不在资源所属租户或未配置有效成员，请到资源配置维护审批人"
		}
		c.JSON(http.StatusOK, gin.H{"data": out, "resource_tenant_id": resourceTid, "message": msg})
		return
	}
	// 未配置审批人：仅允许全局默认审批人（须为资源所属租户成员），仍不回退本租全体成员。
	if def, _ := h.Store.GetGlobalArg("sync_default_approver"); def != "" {
		add(def)
	}
	msg := ""
	if len(out) == 0 {
		msg = "未配置库/实例审批人，且无可用的默认审批人（须为资源所属租户成员）"
	}
	c.JSON(http.StatusOK, gin.H{"data": out, "resource_tenant_id": resourceTid, "message": msg})
}

func (h *TicketHandler) writeRedisTransferApprovers(c *gin.Context) {
	names, err := redisTransferCandidates(h.Store, c.Query("instance_id"), c.Query("domain"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	type item struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	out := make([]item, 0, len(names))
	for _, name := range names {
		out = append(out, item{Type: "user", Name: name})
	}
	msg := ""
	if len(out) == 0 {
		msg = "请到「域名管理」为该 Redis 域名配置审核人"
	}
	c.JSON(http.StatusOK, gin.H{"data": out, "message": msg})
}

func (h *TicketHandler) CheckSQL(c *gin.Context) {
	var req ticketCheckReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if strings.EqualFold(strings.TrimSpace(req.Type), store.IssueTypeDML) {
		c.JSON(http.StatusOK, h.checkDMLRequestFor(req, middleware.TenantID(c), middleware.UserID(c)))
		return
	}
	skipSchema := skipDDLSchemaCheck(req.ShardDB, req.ShardTable)
	res := h.checkTicketSQL(req.SQLContent, req.Type, req.DBType, req.InstanceID, req.DBName, skipSchema, req.Domain)
	sources := req.DataSources
	if len(sources) == 0 && strings.TrimSpace(req.InstanceID) != "" {
		sources = []ddlCheckSource{{InstanceID: req.InstanceID, Domain: req.Domain}}
	}
	res = h.confirmStarRocksDDLTables(res, req.Type, req.DBType, req.SQLContent, req.DBName, req.InstanceID, skipSchema, sources)
	res = h.confirmPostgresDDLTables(c.Request.Context(), res, req.Type, req.DBType, req.SQLContent, req.DBName, req.InstanceID, skipSchema, sources)
	if c.Request.Context().Err() != nil {
		return
	}
	c.JSON(http.StatusOK, res)
}

// skipDDLSchemaCheck 分库/分表模式下仅做语法与规范校验，不连库校验对象是否存在。
func skipDDLSchemaCheck(shardDB, shardTable bool) bool {
	return shardDB || shardTable
}

// ddlShardSkipSchema 从 need_rollback JSON 解析分库/分表标记。
func ddlShardSkipSchema(needRollback string) bool {
	raw := strings.TrimSpace(needRollback)
	if raw == "" {
		return false
	}
	var extra struct {
		ShardDB    bool `json:"shard_db"`
		ShardTable bool `json:"shard_table"`
	}
	if json.Unmarshal([]byte(raw), &extra) != nil {
		return false
	}
	return skipDDLSchemaCheck(extra.ShardDB, extra.ShardTable)
}

// ddlShardDBPrefix 勾选分库时返回前缀；未勾选或前缀为空则返回空，执行仍只跑代表库。
func ddlShardDBPrefix(needRollback string) string {
	raw := strings.TrimSpace(needRollback)
	if raw == "" {
		return ""
	}
	var extra struct {
		ShardDB       bool   `json:"shard_db"`
		ShardDBPrefix string `json:"shard_db_prefix"`
	}
	if json.Unmarshal([]byte(raw), &extra) != nil || !extra.ShardDB {
		return ""
	}
	return strings.TrimSpace(extra.ShardDBPrefix)
}

// ddlRequireRegisteredDB 分库前缀非空时，只有代表实例要求登记代表库名；其它实例只校验实例可见。
// 未勾选分库、前缀为空，或无法确定代表实例时，每个实例仍要求登记同名库。
func ddlRequireRegisteredDB(instanceID, primaryInstanceID, needRollback string) bool {
	if ddlShardDBPrefix(needRollback) == "" {
		return true
	}
	primary := strings.TrimSpace(primaryInstanceID)
	if primary == "" {
		return true
	}
	return strings.TrimSpace(instanceID) == primary
}

func (h *TicketHandler) resolveReviewEngine(dbType, instanceID string) string {
	if e := store.NormalizeReviewEngine(dbType); e != "" {
		return e
	}
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return ""
	}
	inst, err := h.Store.GetInstance(instanceID)
	if err != nil || inst == nil {
		return ""
	}
	return store.NormalizeReviewEngine(inst.DBType)
}

func toCheckRules(list []store.ReviewRule) []sqlcheck.Rule {
	out := make([]sqlcheck.Rule, 0, len(list))
	for _, it := range list {
		out = append(out, sqlcheck.Rule{Name: it.Name, Value: it.Value, Label: it.Label})
	}
	return out
}

// reviewRulesForCheck 仅测试注入审核规则，生产为 nil。
var reviewRulesForCheck func(engine string) []sqlcheck.Rule

// ddlConstraintCheckEnabled 读取总开关。测试可替换，避免依赖元库。
var ddlConstraintCheckEnabled = func(h *TicketHandler) bool {
	if h == nil || h.Store == nil {
		return true
	}
	return h.Store.TicketDDLConstraintCheckEnabled()
}

func (h *TicketHandler) loadReviewRules(engine string) []sqlcheck.Rule {
	if reviewRulesForCheck != nil {
		return reviewRulesForCheck(engine)
	}
	if engine == "" || h == nil || h.Store == nil {
		return nil
	}
	list, err := h.Store.ListReviewRules(engine)
	if err != nil {
		return nil
	}
	return toCheckRules(list)
}

func (h *TicketHandler) checkTicketSQL(sqlContent, issueType, dbType, instanceID, dbName string, skipSchemaCheck bool, dialDomain string) sqlcheck.Result {
	engine := h.resolveReviewEngine(dbType, instanceID)
	issueType = strings.ToLower(strings.TrimSpace(issueType))
	if issueType == store.IssueTypeDDL && !ddlConstraintCheckEnabled(h) {
		return skippedDDLConstraintResult(sqlContent)
	}
	var res sqlcheck.Result
	// 分库/分表：模板表名通常不存在于代表库，跳过 goInception 库表存在性审核，仅静态规则。
	if !skipSchemaCheck && engine == "mysql" && (issueType == store.IssueTypeDDL || issueType == store.IssueTypeDML) {
		if out, used := h.checkViaGoInception(sqlContent, instanceID, dbName, dialDomain); used {
			res = out
			sqlcheck.AttachStatementCount(&res, sqlContent)
			return res
		}
	}
	rules := h.loadReviewRules(engine)
	if len(rules) == 0 {
		rules = sqlcheck.LegacyRules(
			h.Store.BoolArg("ddl_forbid_drop_database", true),
			h.Store.BoolArg("dml_require_where", true),
		)
	}
	res = sqlcheck.CheckTicketWithRules(sqlContent, issueType, engine, rules)
	sqlcheck.AttachStatementCount(&res, sqlContent)
	// 某一条静态失败时，其余语句和这条语句仍要 EXPLAIN。
	if skipSchemaCheck || issueType != store.IssueTypeDML {
		return res
	}
	if engine != "postgres" && engine != "starrocks" {
		return res
	}
	instanceID = strings.TrimSpace(instanceID)
	dbName = strings.TrimSpace(dbName)
	if instanceID == "" || dbName == "" {
		return res
	}
	return h.confirmDMLTables(res, sqlContent, instanceID, dbName, dialDomain, engine)
}

func skippedDDLConstraintResult(sqlContent string) sqlcheck.Result {
	if strings.TrimSpace(sqlContent) == "" {
		return sqlcheck.CheckTicketWithRules("", store.IssueTypeDDL, "postgres", nil)
	}
	log.Printf("ddl_constraint_check_skipped sql_len=%d", len(sqlContent))
	res := sqlcheck.Result{
		OK:                     true,
		ConstraintCheckSkipped: true,
		Statements: []sqlcheck.StatementRow{{
			Stage:      "check",
			ErrorLevel: "WARN",
			Message:    "平台已关闭 DDL 约束检查，仅做提交门禁",
			SQL:        sqlContent,
		}},
	}
	sqlcheck.AttachStatementCount(&res, sqlContent)
	return res
}

func stampConstraintCheckSkipped(raw string) string {
	m := map[string]any{}
	raw = strings.TrimSpace(raw)
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &m); err != nil || m == nil {
			log.Printf("ddl_constraint_check_skipped_stamp_failed: %v", err)
			return raw
		}
	}
	m["constraint_check_skipped"] = true
	b, err := json.Marshal(m)
	if err != nil {
		log.Printf("ddl_constraint_check_skipped_stamp_failed: %v", err)
		return raw
	}
	return string(b)
}

func applyCreateDBReview(h *TicketHandler, sqlContent, dbType, instanceID string) sqlcheck.Result {
	engine := ""
	if h != nil {
		engine = h.resolveReviewEngine(dbType, instanceID)
	} else {
		engine = store.NormalizeReviewEngine(dbType)
	}
	var rules []sqlcheck.Rule
	if h != nil {
		rules = h.loadReviewRules(engine)
	}
	res := sqlcheck.CheckCreateDBWithRules(sqlContent, engine, rules)
	sqlcheck.AttachStatementCount(&res, sqlContent)
	return res
}

func (h *TicketHandler) checkViaGoInception(sqlContent, instanceID, dbName, dialDomain string) (sqlcheck.Result, bool) {
	cfg, err := h.Store.GetGoInceptionSettings(h.Secret)
	if err != nil || cfg == nil || !cfg.Ready() {
		return sqlcheck.Result{}, false
	}
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return giCheckFail("goInception 需要先选择实例"), true
	}
	inst, err := h.Store.GetInstance(instanceID)
	if err != nil || inst == nil {
		return giCheckFail("实例不存在"), true
	}
	host, herr := h.resolveTicketDialHost(inst, dialDomain)
	if herr != nil || strings.TrimSpace(host) == "" {
		msg := "域名管理中没有该数据源的地址"
		if herr != nil && strings.TrimSpace(herr.Error()) != "" {
			msg = herr.Error()
		}
		return giCheckFail(msg), true
	}
	password := ""
	if strings.TrimSpace(inst.Password) != "" {
		plain, decErr := secret.Decrypt(h.Secret, inst.Password)
		if decErr != nil {
			return giCheckFail("解密实例密码失败: " + decErr.Error()), true
		}
		password = plain
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := goinception.Audit(ctx, goinception.Config{
		Host:     cfg.Host,
		Port:     cfg.Port,
		User:     cfg.User,
		Password: cfg.Password,
	}, sqlContent, host, inst.Port, inst.Username, password, dbName)
	if err != nil {
		return giCheckFail(err.Error()), true
	}
	if res.OK {
		return sqlcheck.Result{
			OK: true,
			Statements: []sqlcheck.StatementRow{{
				Stage: "Audit completed", ErrorLevel: "INFO", Message: "goInception 审核通过", SQL: sqlContent, RuleID: "goInception",
			}},
		}, true
	}
	out := sqlcheck.Result{OK: false}
	for _, e := range res.Errors {
		msg := strings.TrimSpace(e.Message)
		if msg == "" {
			msg = "审核未通过"
		}
		out.Statements = append(out.Statements, sqlcheck.StatementRow{
			Stage: "goInception", ErrorLevel: "ERROR", Message: msg, SQL: e.SQL, RuleID: e.RuleID,
		})
		out.Errors = append(out.Errors, map[string]any{"rule_id": e.RuleID, "message": msg, "sql": e.SQL})
	}
	if len(out.Errors) == 0 {
		out.Statements = append(out.Statements, sqlcheck.StatementRow{
			Stage: "goInception", ErrorLevel: "ERROR", Message: "审核未通过", SQL: sqlContent, RuleID: "goInception",
		})
		out.Errors = append(out.Errors, map[string]any{"rule_id": "goInception", "message": "审核未通过"})
	}
	return out, true
}

func giCheckFail(msg string) sqlcheck.Result {
	return sqlcheck.Result{
		OK: false,
		Statements: []sqlcheck.StatementRow{{
			Stage: "goInception", ErrorLevel: "ERROR", Message: msg, RuleID: "goInception",
		}},
		Errors: []map[string]any{{"rule_id": "goInception", "message": msg}},
	}
}

func (h *TicketHandler) Submit(c *gin.Context) {
	var req ticketSubmitReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if !validateTicketSchedule(c, &req.ScheduledAt) {
		return
	}
	username := middleware.Username(c)
	if err := h.Store.CheckTicketSubmitAllowed(username); err != nil {
		c.JSON(http.StatusForbidden, gin.H{"message": err.Error()})
		return
	}
	req.Type = strings.ToLower(strings.TrimSpace(req.Type))
	if req.DDLTestRef != "" && req.Type != store.IssueTypeDDL {
		c.JSON(400, gin.H{"message": "仅生产 DDL 可引用测试工单"})
		return
	}
	if !store.ValidIssueType(req.Type) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "不支持的工单类型: " + req.Type})
		return
	}
	if req.Type == store.IssueTypeSrCluster {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请通过 StarRocks 集群工作台预检并提交工单"})
		return
	}
	if req.Type == store.IssueTypeClientAccessApply {
		c.JSON(400, gin.H{"message": "请使用客户端访问申请入口"})
		return
	}
	if req.Type == store.IssueTypeResourceApply {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请使用 POST /resource-apply 提交平台资源申请"})
		return
	}
	if req.Type == store.IssueTypeDQL {
		if err := h.prepareDQLSubmit(c, &req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
	} else if req.Type == store.IssueTypeDDL {
		ids := ddlDataSourceIDs(req.NeedRollback, req.InstanceID)
		if len(ids) == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"message": "请选择数据源实例"})
			return
		}
		for _, id := range ids {
			dbName := req.DBName
			if !ddlRequireRegisteredDB(id, req.InstanceID, req.NeedRollback) {
				dbName = ""
			}
			ok, _, msg, err := h.canActOnTarget(middleware.TenantID(c), id, dbName, middleware.UserID(c))
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
				return
			}
			if !ok {
				c.JSON(http.StatusBadRequest, gin.H{"message": h.decorateTargetDeny(id, msg)})
				return
			}
		}
	} else if req.Type == store.IssueTypeDML {
		targets, msg := h.dmlTargetsForIssue(&store.Issue{
			IssueType: req.Type, InstanceID: req.InstanceID, Domain: req.Domain, DBName: req.DBName, NeedRollback: stripDMLTargets(req.NeedRollback),
		})
		if msg == "" {
			req.NeedRollback = stampDMLTargets(req.NeedRollback, targets)
			if len(targets) > 0 {
				req.InstanceID = targets[0].InstanceID
				req.Domain = targets[0].Domain
				req.DBName = targets[0].DBName
				req.DatabaseID = ""
				if h.Store != nil {
					if db, err := h.Store.FindDatabase(targets[0].InstanceID, targets[0].DBName); err == nil && db != nil {
						req.DatabaseID = db.ID
					}
				}
			}
		}
		if msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return
		}
		var denies []string
		for _, target := range targets {
			ok, _, deny, err := h.canActOnTarget(middleware.TenantID(c), target.InstanceID, target.DBName, middleware.UserID(c))
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
				return
			}
			if !ok {
				denies = append(denies, h.decorateDMLTargetDeny(target, deny))
			}
		}
		if len(denies) > 0 {
			c.JSON(http.StatusBadRequest, gin.H{"message": strings.Join(denies, "；")})
			return
		}
	} else {
		ok, _, msg, err := h.canActOnTarget(middleware.TenantID(c), req.InstanceID, req.DBName, middleware.UserID(c))
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return
		}
	}
	resourceTid := h.resourceTenantIDForTarget(req.InstanceID, req.DBName)
	if resourceTid == "" {
		resourceTid = middleware.TenantID(c)
	}
	var reviewer string
	var approvalFlow string
	if store.IssueTypeUsesApproverTemplate(req.Type) {
		targets, msg := h.approverTargetsFromSubmit(req)
		if msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return
		}
		picks := req.ApprovalAssignees
		if len(picks) == 0 && strings.TrimSpace(req.reviewer()) != "" {
			picks = []string{req.reviewer()}
		}
		var extra *dqlStageExtra
		if req.Type == store.IssueTypeDQL {
			extra = &dqlStageExtra{Over: req.RowCount > dqlPlainApprovalRows, Plain: req.NeedSensitive && !req.EncryptExport}
		}
		flow, msg := h.buildSubmitApprovalFlow(req.Type, targets, picks, extra)
		if msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return
		}
		if flow != nil {
			raw, err := store.EncodeApprovalFlow(flow)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
				return
			}
			reviewer = flow.Stages[0].Assignee
			approvalFlow = raw
		}
	}
	if approvalFlow == "" {
		var err error
		reviewer, err = resolveTenantAssignee(h.Store, resourceTid, req.reviewer())
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
		if req.Type == store.IssueTypeDML {
			targets, _ := h.dmlTargetsForIssue(&store.Issue{
				IssueType: req.Type, InstanceID: req.InstanceID, Domain: req.Domain, DBName: req.DBName, NeedRollback: req.NeedRollback,
			})
			if msg := h.reviewerCoversTargets(reviewer, targets); msg != "" {
				c.JSON(http.StatusBadRequest, gin.H{"message": msg})
				return
			}
		} else if msg := h.reviewerCoversInstances(reviewer, req.DBName, submitInstanceIDs(req), req.NeedRollback); msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return
		}
	}
	skipSchema := req.Type == store.IssueTypeDDL && ddlShardSkipSchema(req.NeedRollback)
	var res sqlcheck.Result
	if req.Type == store.IssueTypeDML {
		checkReq := dmlCheckReqFromSubmit(req)
		if dmlCheckIsMulti(checkReq) {
			res = h.checkDMLStatic(checkReq)
		} else {
			res = h.checkDMLRequestFor(checkReq, middleware.TenantID(c), middleware.UserID(c))
		}
	} else {
		res = h.checkTicketSQL(req.SQLContent, req.Type, req.DBType, req.InstanceID, req.DBName, skipSchema, req.Domain)
	}
	res = h.confirmStarRocksDDLTables(res, req.Type, req.DBType, req.SQLContent, req.DBName, req.InstanceID, skipSchema, ddlSourcesFromRollback(req.NeedRollback, req.InstanceID, req.Domain))
	res = h.confirmPostgresDDLTables(c.Request.Context(), res, req.Type, req.DBType, req.SQLContent, req.DBName, req.InstanceID, skipSchema, ddlSourcesFromRollback(req.NeedRollback, req.InstanceID, req.Domain))
	if c.Request.Context().Err() != nil {
		return
	}
	if !res.OK {
		c.JSON(http.StatusBadRequest, gin.H{"message": "SQL 校验未通过", "details": res})
		return
	}
	if req.Type == store.IssueTypeDDL && res.ConstraintCheckSkipped {
		req.NeedRollback = stampConstraintCheckSkipped(req.NeedRollback)
		log.Printf("ddl_constraint_check_skipped_submit instance_id=%s db=%s", req.InstanceID, req.DBName)
	}
	if req.Type == store.IssueTypeDQL && req.NeedRollback == "" {
		extra, err := buildDQLSubmitExtra(&req, reviewer)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		req.NeedRollback = extra
	}
	domain := strings.TrimSpace(req.Domain)
	if domain == "" {
		// 兼容 need_rollback 内嵌 domain
		var extra struct {
			Domain string `json:"domain"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(req.NeedRollback)), &extra) == nil {
			domain = strings.TrimSpace(extra.Domain)
		}
	}
	if req.Type == store.IssueTypeDDL {
		ids := ddlDataSourceIDs(req.NeedRollback, req.InstanceID)
		for _, id := range ids {
			dom := ddlDomainForInstance(req.NeedRollback, id, domain)
			if strings.TrimSpace(dom) == "" {
				continue
			}
			inst, ierr := h.Store.GetInstance(id)
			if ierr != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"message": ierr.Error()})
				return
			}
			if inst == nil {
				c.JSON(http.StatusBadRequest, gin.H{"message": "数据源域名不属于所选实例登记的域名"})
				return
			}
			if err := ensureTicketDomainVisible(h.Store, c, inst, dom); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
				return
			}
		}
	} else if domain != "" && strings.TrimSpace(req.InstanceID) != "" {
		inst, ierr := h.Store.GetInstance(req.InstanceID)
		if ierr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": ierr.Error()})
			return
		}
		if inst == nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "数据源域名不属于所选实例登记的域名"})
			return
		}
		if err := ensureTicketDomainVisible(h.Store, c, inst, domain); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
		if strings.TrimSpace(req.DBName) != "" {
			dbEnt, derr := h.Store.FindDatabase(req.InstanceID, req.DBName)
			if derr != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"message": derr.Error()})
				return
			}
			if dbEnt != nil && len(dbEnt.Domains) > 0 && !databaseContainsDomain(dbEnt, domain) {
				c.JSON(http.StatusBadRequest, gin.H{"message": "所选数据库未绑定该域名"})
				return
			}
		}
	}
	bizServiceID := ""
	if req.Type == store.IssueTypeDDL {
		id, err := h.ddlServiceSaveID(c, req)
		if err != nil {
			if _, ok := err.(errString); ok {
				c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			} else {
				c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			}
			return
		}
		bizServiceID = id
	}
	issue := &store.Issue{
		IssueType:    req.Type,
		Type:         req.Type,
		InstanceID:   req.InstanceID,
		Domain:       domain,
		DatabaseID:   req.DatabaseID,
		DBName:       req.DBName,
		SQLContent:   req.SQLContent,
		Description:  req.Description,
		Status:       store.StatusPending,
		Submitter:    username,
		AssignedTo:   reviewer,
		ApprovalFlow: approvalFlow,
		NeedRollback: req.NeedRollback,
		ScheduledAt:  req.ScheduledAt,
		BizServiceID: bizServiceID,
	}
	stampTenantID(c, func(tid string) { issue.TenantID = tid })
	if store.IssueHasSQLVersion(issue.IssueType) {
		issue.VersionLogicalSHA = ticketver.LogicalSHA(issue.IssueType, issue.SQLContent, issue.NeedRollback)
		issue.VersionTargetSnap = ticketver.CanonicalTarget(issue.InstanceID, issue.Domain, issue.DatabaseID, issue.DBName, issue.NeedRollback)
	}
	var currentReference func() bool
	if req.DDLTestRef != "" {
		currentReference = referenceConfigCheck()
	}
	if issue.IssueType == store.IssueTypeDDL {
		if req.ChangeID != "" || req.ChangeName != "" || req.ReleaseSource != "" || req.Match != nil {
			c.JSON(400, gin.H{"message": "提交方式已更新，请刷新页面后重新提交"})
			return
		}
		if _, err := h.reviewPublication(c, issue, req.TestTicketIDs, req.Confirmation, nil, nil, req.ReleaseScope, referenceRequest{token: req.DDLTestRef, tableRule: req.TableRule}, req.ExpectedRequireTestTicket); err != nil {
			if errors.Is(err, store.ErrDDLPolicyChanged) {
				c.JSON(http.StatusConflict, gin.H{"message": err.Error(), "ddl_policy_changed": true})
				return
			}
			if errors.Is(err, errScopeChanged) {
				c.JSON(http.StatusConflict, gin.H{"message": err.Error(), "scope_changed": true})
				return
			}
			c.JSON(400, gin.H{"message": err.Error()})
			return
		}
	}
	if err := h.Store.CreateIssueContext(c.Request.Context(), issue, currentReference); err != nil {
		if errors.Is(err, store.ErrDDLPolicyChanged) {
			c.JSON(http.StatusConflict, gin.H{"message": err.Error(), "ddl_policy_changed": true})
			return
		}
		if errors.Is(err, store.ErrChangeConflict) {
			c.JSON(409, gin.H{"message": err.Error()})
			return
		}
		if errors.Is(err, store.ErrDuplicateRelease) {
			c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	NotifyIssueCreatedAsync(h.Store, h.Secret, issue)
	c.JSON(http.StatusOK, gin.H{"data": issue})
}

func (h *TicketHandler) prepareDQLSubmit(c *gin.Context, req *ticketSubmitReq) error {
	if strings.TrimSpace(req.SQLContent) == "" {
		return errors.New("SQL语句不能为空")
	}
	limit, err := dbprobe.RequireExportSQLLimit(req.SQLContent)
	if err != nil {
		return err
	}
	var rec *store.Database
	if strings.TrimSpace(req.DatabaseID) != "" {
		it, err := h.Store.GetDatabaseInTenant(req.DatabaseID, effectiveListTenantID(h.Store, c))
		if err != nil {
			return err
		}
		rec = it
	}
	if rec == nil && req.InstanceID != "" && req.DBName != "" {
		it, err := h.Store.FindDatabase(req.InstanceID, req.DBName)
		if err != nil {
			return err
		}
		rec = it
	}
	if rec == nil {
		return errors.New("库未登记，请先在「配置 → 已登记库」中登记")
	}
	viewer := h.Store.ViewerOfInTenant(middleware.Username(c), middleware.Role(c), rec.TenantID)
	if !rec.VisibleTo(viewer) {
		return errors.New("无权限访问该库")
	}
	req.DatabaseID = rec.ID
	req.InstanceID = rec.InstanceID
	req.DBName = rec.DBName
	if h.databaseHasApproverTemplate(rec.InstanceID, rec.DBName, store.IssueTypeDQL) {
		hit, cols := h.dqlExportHitsSensitive(c, rec, req.SQLContent)
		req.SensitiveColumns = cols
		req.RowCount = limit
		req.DBAAssigned = ""
		req.SecAssigned = ""
		if hit && req.EncryptExport {
			req.NeedSensitive = false
		} else if hit {
			req.NeedSensitive = true
			req.EncryptExport = false
		}
		return nil
	}
	hit, cols := h.dqlExportHitsSensitive(c, rec, req.SQLContent)
	req.SensitiveColumns = cols
	encrypt, needSensitive, err := decideDQLSensitiveExport(limit, hit, req.EncryptExport, req.DBAAssigned, req.SecAssigned)
	if err != nil {
		return err
	}
	req.RowCount = limit
	req.EncryptExport = encrypt
	req.NeedSensitive = needSensitive
	if limit <= dqlPlainApprovalRows && (encrypt || !needSensitive) {
		req.DBAAssigned = ""
		req.SecAssigned = ""
	}
	if strings.TrimSpace(req.DBAAssigned) != "" || strings.TrimSpace(req.SecAssigned) != "" {
		if err := h.requireDQLSubmitApprovers(req.DBAAssigned, req.SecAssigned); err != nil {
			return err
		}
	}
	return nil
}

// dqlExportHitsSensitive 用脱敏配置判断本次导出是否会带出敏感列。
// select * 会先查表字段；查不到时按命中处理。
func (h *TicketHandler) dqlExportHitsSensitive(c *gin.Context, rec *store.Database, sql string) (bool, []string) {
	if h == nil || h.Store == nil {
		return false, nil
	}
	raw, err := h.Store.GetGlobalArg(ArgQueryDataMaskColumns)
	if err != nil || strings.TrimSpace(raw) == "" {
		return false, nil
	}
	cfg := loadQueryMask(raw)
	if !cfg.Enabled || len(cfg.Columns) == 0 {
		return false, nil
	}
	names, uncertain := colmask.MatchExport(sql, nil, cfg.Columns)
	if uncertain {
		if cols, ok := h.dqlExportColumnNames(c, rec, sql); ok {
			names, uncertain = colmask.MatchExport(sql, cols, cfg.Columns)
		}
	}
	if uncertain {
		return true, nil
	}
	return len(names) > 0, names
}

func (h *TicketHandler) dqlExportColumnNames(c *gin.Context, rec *store.Database, sql string) (cols []string, ok bool) {
	if h == nil || h.Store == nil || rec == nil || c == nil {
		return nil, false
	}
	tables := colmask.ExportTables(sql)
	if len(tables) == 0 {
		return nil, false
	}
	inst, err := resolveInstanceInTenant(h.Store, c, rec.InstanceID)
	if err != nil || inst == nil {
		return nil, false
	}
	if !dbprobe.HintColumnsSupported(inst.DBType) {
		return nil, false
	}
	password, err := secret.Decrypt(h.Secret, inst.Password)
	if err != nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	var all []string
	for _, ref := range tables {
		schema, table := dbprobe.SplitHintTable(ref)
		if table == "" {
			return nil, false
		}
		_, got, err := dbprobe.ListHintColumns(ctx, inst, password, rec.DBName, schema, table)
		if err != nil {
			return nil, false
		}
		for _, col := range got {
			all = append(all, col.Name)
		}
	}
	return all, true
}

// applyIssueListPrefix 用正文前缀补列表上仍空的环境和数据库类型，不把正文放进响应。
func applyIssueListPrefix(it *store.Issue, raw string) {
	if it == nil {
		return
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || raw[0] != '{' {
		return
	}
	var obj map[string]any
	if json.Unmarshal([]byte(raw), &obj) != nil {
		return
	}
	if it.Env == "" {
		for _, key := range []string{"idc_scope", "env", "idc"} {
			if s, ok := obj[key].(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					it.Env = s
					break
				}
			}
		}
	}
	if it.DBType == "" {
		for _, key := range []string{"db_type", "dbType", "engine"} {
			if s, ok := obj[key].(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					it.DBType = s
					break
				}
			}
		}
	}
}

func ticketListPage(c *gin.Context) (page, size int) {
	page, size = 1, 20
	if n, err := strconv.Atoi(strings.TrimSpace(c.Query("page"))); err == nil && n > 0 {
		page = n
	}
	if n, err := strconv.Atoi(strings.TrimSpace(c.Query("page_size"))); err == nil && n > 0 {
		size = n
	}
	if size > 100 {
		size = 100
	}
	if page-1 > math.MaxInt/size {
		page = 1
	}
	return page, size
}

func ticketListPaged(c *gin.Context, global bool) bool {
	// 旧审计客户端未传分页参数时仍接收完整 data，成员客户端沿用默认分页。
	_, page := c.GetQuery("page")
	_, size := c.GetQuery("page_size")
	return page || size || !global || !(middleware.IsImpersonating(c) || middleware.ResourceOperator(c))
}

func (h *TicketHandler) List(c *gin.Context) {
	user := strings.TrimSpace(middleware.Username(c))
	if user == "" || strings.TrimSpace(middleware.UserID(c)) == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "缺少工单查看人身份"})
		return
	}
	role := middleware.TicketReviewRole(c, h.Store)
	global := role.CanViewClients() || h.canViewPlatformWorkbench(c)
	tid := middleware.TenantID(c)
	if !global && tid == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请先选择租户"})
		return
	}
	page, size := ticketListPage(c)
	paged := ticketListPaged(c, global)
	if !paged {
		page, size = 1, 0
	}
	ctx := c.Request.Context()
	typ, status, q := c.Query("type"), c.Query("status"), c.Query("q")
	var list []store.Issue
	var total int
	var err error
	if middleware.ClientReviewOnly(c) {
		typ = store.IssueTypeClientAccessApply
	}
	if role == store.ReviewBuiltinAdmin {
		list, total, err = h.Store.ListAllIssueSummaries(ctx, typ, status, q, size, (page-1)*size)
	} else if global {
		list, total, err = h.Store.ListPlatformIssueSummaries(ctx, typ, status, q, user, size, (page-1)*size)
	} else {
		list, total, err = h.Store.ListMemberIssueSummariesContext(ctx, tid, typ, status, q, user, middleware.IsPrivileged(middleware.Role(c)), size, (page-1)*size)
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if len(list) != 0 {
		h.fillTicketListFields(ctx, list, global)
	}
	if !paged {
		c.JSON(http.StatusOK, gin.H{"data": list})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"data": list, "total": total, "page": page, "page_size": size, "paged": true,
	})
}

func (h *TicketHandler) fillTicketListFields(ctx context.Context, list []store.Issue, global bool) {
	names := tenantNameMapContext(ctx, h.Store)
	var prefixIDs []string
	for i := range list {
		it := &list[i]
		it.TenantName = names[it.TenantID]
		it.SQLContent = ""
		if it.IssueType == store.IssueTypeClientAccessApply {
			it.RejectReason = ""
			continue
		}
		if global && (it.Env == "" || it.DBType == "") {
			prefixIDs = append(prefixIDs, it.ID)
		}
	}
	if len(prefixIDs) == 0 {
		return
	}
	prefixes, err := h.Store.ListIssueSQLPrefixesContext(ctx, prefixIDs)
	if err != nil {
		log.Printf("ticket list sql prefix: %v", err)
		return
	}
	for i := range list {
		applyIssueListPrefix(&list[i], prefixes[list[i].ID])
	}
}

func (h *TicketHandler) GetDetail(c *gin.Context) {
	var flowOnly gin.H
	it, err := h.loadReviewIssue(c, c.Param("id"), clientVisibleDetail, func(raw *store.Issue) {
		flowOnly = dqlSecurityFlowDetail(c, raw)
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if flowOnly != nil {
		c.JSON(http.StatusOK, flowOnly)
		return
	}
	if it == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "工单不存在"})
		return
	}
	it = h.maybeFinishApprovedCreateDB(c.Request.Context(), it)
	if n := tenantNameMap(h.Store)[it.TenantID]; n != "" {
		it.TenantName = n
	}
	if it.IssueType == store.IssueTypeClientAccessApply {
		h.clientApplyDetail(c, it)
		return
	}
	canApprove := it.Status == store.StatusPending && h.canReviewTicket(c, it)
	canTransfer := it.Status == store.StatusPending && strings.EqualFold(it.Submitter, middleware.Username(c))
	canStop := it.Status == store.StatusRunning && h.actorCanStopIssue(c, it)
	notifyAudits, aerr := h.Store.ListNotifyAuditsByTicket(it.TicketNo, 20)
	if aerr != nil {
		log.Printf("ticket notify audits ticket=%s: %v", it.TicketNo, aerr)
		notifyAudits = nil
	}
	var match gin.H
	if it.IssueType == store.IssueTypeDDL && it.TenantID != "" && it.TenantID == middleware.TenantID(c) {
		if events, err := h.Store.DDLEvents(it.TenantID); err == nil {
			var tests, targets int
			var referenced bool
			var summary any
			var scoped []store.DDLEvent
			var scopes []*store.PublicationScope
			var changed bool
			for _, e := range events {
				if e.Kind == store.PublicationKind && e.ProdID == it.ID {
					tests++
					if e.Publication != nil && len(e.Publication.Analysis) > 0 {
						summary = e.Publication.Analysis
						referenced = e.Publication.SourceTenantID != ""
					}
					if e.Publication != nil && e.Publication.ReleaseScope != nil {
						scoped = append(scoped, e)
						scopes = append(scopes, e.Publication.ReleaseScope)
					}
					targets = len(e.Targets)
					changed = changed || e.Basis != publicationHash(it, it.CurrentVersionNo)
				}
			}
			if tests > 0 {
				match = gin.H{"analysis": summary, "id": "测试工单关联", "tests": tests, "targets": targets, "changed": changed, "reason": "可在关联版本查看逐库发布进度"}
				if referenced {
					match["id"] = referenceMethod
					match["reason"] = "仅统计当前租户的生产执行记录"
				}
				if len(scopes) > 0 {
					var reports []scopeSummary
					// Keep the approval summary available even when grants cannot be loaded.
					var visible scopeAccess
					if reader, err := h.publicationReader(c); err == nil {
						visible, _ = h.scopeVisibility(c, scopes, reader.grants)
					}
					for i, s := range scopes {
						reports = append(reports, summarizeScope(s, scoped[i], visible))
					}
					match["release_scopes"] = reports
				}
			}
		}
		if g, err := h.Store.ChangeForIssue(c.Request.Context(), it.TenantID, it.ID); err == nil && g != nil && len(g.Prods) > 0 {
			if fingerprint, ok := g.Frozen[it.ID]; ok {
				match = gin.H{"id": g.ID, "tests": len(g.Tests), "targets": len(g.Targets), "remaining": g.Remaining, "reason": g.MatchReason, "changed": fingerprint != store.ChangeFingerprint(it.SQLContent, it.InstanceID, it.DBName, it.NeedRollback, it.BizServiceID, it.CurrentVersionNo)}
			}
		}
	}
	var originalServices []string
	if it.IssueType == store.IssueTypeDDL && it.Status == store.StatusExecuted {
		display := *it
		originalServices, err = h.Store.PresentDDLServices(c.Request.Context(), &display)
		if err != nil {
			c.JSON(500, gin.H{"message": "无法读取工单关联服务"})
			return
		}
		it = &display
	}
	c.JSON(http.StatusOK, gin.H{
		"ddl_original_services": originalServices,
		"ddl_match":             match,
		"data":                  it,
		"can_approve":           canApprove,
		"can_transfer":          canTransfer,
		"can_stop":              canStop,
		"notify_audits":         notifyAudits,
	})
}

func saveIssueReview(c *gin.Context, db *store.DB, before, next *store.Issue, status, reason string) bool {
	if err := db.SaveIssueReview(c.Request.Context(), before, next, status, reason); err != nil {
		if errors.Is(err, store.ErrIssueReviewChanged) {
			c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		}
		return false
	}
	return true
}

func (h *TicketHandler) Approve(c *gin.Context) {
	it, err := h.loadReviewIssue(c, c.Param("id"), clientVisibleIssue, nil)
	if err != nil || it == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "工单不存在"})
		return
	}
	if it.IssueType == store.IssueTypeClientAccessApply {
		h.reviewClientApply(c, it, false)
		return
	}
	if it.Status != store.StatusPending {
		c.JSON(http.StatusConflict, gin.H{"message": store.ErrIssueReviewChanged.Error()})
		return
	}
	user := middleware.Username(c)
	if !h.canReviewTicket(c, it) {
		msg := "仅指定审批人、超级审核白名单或管理员可批准"
		if m := h.dqlPhaseDenyMessage(it); m != "" {
			msg = m
		} else if cloudKeepsPlatformReviewer(it) {
			msg = "云变更只能由平台管理员、dba 租户用户或全局审核白名单审批"
		}
		c.JSON(http.StatusForbidden, gin.H{"message": msg})
		return
	}
	before := *it
	h.recordProxyApproval(c, it, user, "approved")
	if flow := store.ParseApprovalFlow(it.ApprovalFlow); flow != nil {
		advanced, passed, nextTitle, nextAssignee, aerr := advanceApprovalFlow(flow, user)
		if aerr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": aerr.Error()})
			return
		}
		raw, encErr := store.EncodeApprovalFlow(flow)
		if encErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": encErr.Error()})
			return
		}
		it.ApprovalFlow = raw
		line := approvalFlowHistoryLine(passed + "已通过 by=" + user)
		if advanced {
			it.AssignedTo = nextAssignee
			line = approvalFlowHistoryLine(fmt.Sprintf("%s已通过 by=%s next=%s(%s)", passed, user, nextTitle, nextAssignee))
			hist := store.AppendAssigneeTransferHistory(it.AssigneeTransferHistory, line)
			it.AssigneeTransferHistory = hist
			if !saveIssueReview(c, h.Store, &before, it, store.StatusPending, it.RejectReason) {
				return
			}
			NotifyIssueStageAdvancedAsync(h.Store, h.Secret, it, passed, nextTitle)
			c.JSON(http.StatusOK, gin.H{
				"data":    it,
				"message": fmt.Sprintf("%s已通过，等待%s（%s）", passed, nextTitle, nextAssignee),
			})
			return
		}
		hist := store.AppendAssigneeTransferHistory(it.AssigneeTransferHistory, line)
		it.AssigneeTransferHistory = hist
	} else if it.IssueType == store.IssueTypeDQL {
		exBefore, _ := parseDQLApprovalExtra(it.NeedRollback)
		if exBefore != nil {
			exBefore.normalizePhase(it.AssignedTo, it.Status)
		}
		prevPhase := ""
		if exBefore != nil {
			prevPhase = exBefore.Phase
		}
		advanced, aerr := advanceDQLApproval(it, user)
		if aerr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": aerr.Error()})
			return
		}
		if advanced {
			ex, _ := parseDQLApprovalExtra(it.NeedRollback)
			nextPhase := ""
			if ex != nil {
				nextPhase = ex.Phase
			}
			hist := store.AppendAssigneeTransferHistory(
				it.AssigneeTransferHistory,
				fmt.Sprintf("dql_%s_approved by=%s next=%s(%s) at=%s",
					prevPhase, user, nextPhase, it.AssignedTo, time.Now().UTC().Format(time.RFC3339)),
			)
			it.AssigneeTransferHistory = hist
			if !saveIssueReview(c, h.Store, &before, it, store.StatusPending, it.RejectReason) {
				return
			}
			NotifyIssueAssigneeChangedAsync(h.Store, h.Secret, it)
			c.JSON(http.StatusOK, gin.H{
				"data":    it,
				"message": fmt.Sprintf("%s已通过，等待%s（%s）", dqlPhaseLabel(prevPhase), dqlPhaseLabel(nextPhase), it.AssignedTo),
			})
			return
		}
	}
	if store.IsCloudIssueType(it.IssueType) && h.Cloud != nil {
		var body struct {
			Comment string `json:"comment"`
		}
		_ = c.ShouldBindJSON(&body)
		opinion := strings.TrimSpace(body.Comment)
		if opinion == "" {
			opinion = "审批通过"
		}
		if err := h.Cloud.PrepareApproval(it, user, opinion, "", ""); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
	}
	if !saveIssueReview(c, h.Store, &before, it, store.StatusApproved, "") {
		return
	}
	if store.IssueHasSQLVersion(it.IssueType) {
		_ = h.Store.MarkVersionReview(it.ID, it.CurrentVersionNo)
	}
	it.Status = store.StatusApproved
	if err := h.syncArchiveAfterIssue(it, store.StatusApproved); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "工单已通过，但同步归档任务失败: " + err.Error()})
		return
	}
	if err := h.syncFlashbackAfterIssue(c.Request.Context(), it, store.StatusApproved); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "工单已通过，但启动闪回任务失败: " + err.Error()})
		return
	}
	if err := h.syncCDCAfterIssue(it, store.StatusApproved); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "工单已通过，但启动 CDC 任务失败: " + err.Error()})
		return
	}
	if err := h.syncMigrationAfterIssue(it, store.StatusApproved, user); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "工单已通过，但启动迁移任务失败: " + err.Error()})
		return
	}
	if ticketexec.ShouldAutoRun(it.IssueType) && it.AutomaticExecutionDue(time.Now()) {
		if err := h.beginAsyncAutoExec(c.Request.Context(), it); err != nil {
			if errors.Is(err, store.ErrScheduleChanged) {
				if latest, e := h.Store.GetIssue(it.ID); e == nil && latest != nil {
					it = latest
				}
				c.JSON(http.StatusOK, gin.H{"data": it, "message": err.Error()})
				return
			}
			NotifyIssueAwaitExecAsync(h.Store, h.Secret, it)
			c.JSON(http.StatusOK, gin.H{"data": it, "message": "已通过，启动后台执行失败: " + err.Error()})
			return
		}
		if latest, err := h.Store.GetIssue(it.ID); err == nil && latest != nil {
			it = latest
		}
		c.JSON(http.StatusOK, gin.H{"data": it, "message": "已通过，正在后台执行"})
		return
	}
	if latest, err := h.Store.GetIssue(it.ID); err == nil && latest != nil {
		it = latest
	}
	if it.Status == store.StatusApproved {
		NotifyIssueAwaitExecAsync(h.Store, h.Secret, it)
	}
	c.JSON(http.StatusOK, gin.H{"data": it})
}

func (h *TicketHandler) Reject(c *gin.Context) {
	it, err := h.loadReviewIssue(c, c.Param("id"), clientVisibleIssue, nil)
	if err != nil || it == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "工单不存在"})
		return
	}
	if it.IssueType == store.IssueTypeClientAccessApply {
		h.reviewClientApply(c, it, true)
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	_ = c.ShouldBindJSON(&req)
	if it.Status != store.StatusPending {
		c.JSON(http.StatusConflict, gin.H{"message": store.ErrIssueReviewChanged.Error()})
		return
	}
	user := middleware.Username(c)
	if !h.canReviewTicket(c, it) {
		msg := "仅指定审批人、超级审核白名单或管理员可驳回"
		if m := h.dqlPhaseDenyMessage(it); m != "" {
			msg = m
		} else if cloudKeepsPlatformReviewer(it) {
			msg = "云变更只能由平台管理员、dba 租户用户或全局审核白名单审批"
		}
		c.JSON(http.StatusForbidden, gin.H{"message": msg})
		return
	}
	before := *it
	h.recordProxyApproval(c, it, user, "rejected")
	if flow := store.ParseApprovalFlow(it.ApprovalFlow); flow != nil {
		title := markApprovalFlowRejected(flow, user)
		raw, encErr := store.EncodeApprovalFlow(flow)
		if encErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": encErr.Error()})
			return
		}
		it.ApprovalFlow = raw
		line := approvalFlowHistoryLine("驳回 " + title + " by=" + user)
		hist := store.AppendAssigneeTransferHistory(it.AssigneeTransferHistory, line)
		it.AssigneeTransferHistory = hist
	} else if it.IssueType == store.IssueTypeDQL {
		if err := markDQLRejected(it, user); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
	}
	if !saveIssueReview(c, h.Store, &before, it, store.StatusRejected, req.Reason) {
		return
	}
	it.Status = store.StatusRejected
	it.RejectReason = req.Reason
	NotifyIssueRejectedAsync(h.Store, h.Secret, it, rejectedNoticeStage(it), req.Reason)
	_ = h.syncArchiveAfterIssue(it, store.StatusRejected)
	_ = h.syncFlashbackAfterIssue(c.Request.Context(), it, store.StatusRejected)
	_ = h.syncCDCAfterIssue(it, store.StatusRejected)
	_ = h.syncMigrationAfterIssue(it, store.StatusRejected, user)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// TransferAssignee PUT /tickets/:id/assignee — 仅提交者在 pending 时可更换审核人。
func (h *TicketHandler) TransferAssignee(c *gin.Context) {
	var req struct {
		AssignedTo string `json:"assigned_to"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	newAssignee := strings.TrimSpace(req.AssignedTo)
	if newAssignee == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "assigned_to 必填"})
		return
	}
	it, err := h.Store.GetIssueInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	if err != nil || it == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "工单不存在"})
		return
	}
	if it.IssueType == store.IssueTypeClientAccessApply {
		c.JSON(403, gin.H{"message": "客户端访问申请不支持此操作"})
		return
	}
	if it.Status != store.StatusPending {
		c.JSON(http.StatusBadRequest, gin.H{"message": "仅待审批状态可转移审核人"})
		return
	}
	user := middleware.Username(c)
	if !strings.EqualFold(it.Submitter, user) {
		c.JSON(http.StatusForbidden, gin.H{"message": "仅提交者可转移审核人"})
		return
	}
	if strings.EqualFold(it.AssignedTo, newAssignee) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "新审核人与当前审核人相同"})
		return
	}
	if errMsg := h.validateTransferAssignee(it, newAssignee); errMsg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": errMsg})
		return
	}
	if flow := store.ParseApprovalFlow(it.ApprovalFlow); flow != nil {
		_, _ = flowTransfer(flow, newAssignee)
		raw, encErr := store.EncodeApprovalFlow(flow)
		if encErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": encErr.Error()})
			return
		}
		it.ApprovalFlow = raw
	}
	hist := store.AppendAssigneeTransferHistory(
		it.AssigneeTransferHistory,
		store.FormatAssigneeTransferLine(it.AssignedTo, newAssignee, user),
	)
	if err := syncDQLExtraOnTransfer(it, newAssignee); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	it.AssignedTo = newAssignee
	if strings.TrimSpace(it.ApprovalFlow) != "" {
		if err := h.Store.UpdateIssueApprovalFlow(it.ID, newAssignee, hist, it.ApprovalFlow); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
	} else if it.IssueType == store.IssueTypeDQL && strings.TrimSpace(it.NeedRollback) != "" {
		if err := h.Store.UpdateIssueAssigneeAndRollback(it.ID, newAssignee, hist, it.NeedRollback); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
	} else if err := h.Store.UpdateIssueAssignee(it.ID, newAssignee, hist); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	it.AssigneeTransferHistory = hist
	h.syncMigrationAssigneeAfterTransfer(it, newAssignee)
	NotifyIssueAssigneeChangedAsync(h.Store, h.Secret, it)
	c.JSON(http.StatusOK, gin.H{"data": it})
}

func (h *TicketHandler) validateTransferAssignee(it *store.Issue, newAssignee string) string {
	if it == nil {
		return "工单不存在"
	}
	if strings.EqualFold(strings.TrimSpace(it.Submitter), newAssignee) {
		return "不能将审核人转给提交人本人"
	}
	if it.IssueType == store.IssueTypeSrCluster {
		var tp SrClusterTicketPayload
		if json.Unmarshal([]byte(it.SQLContent), &tp) != nil {
			return "工单内容无效"
		}
		if srScaling(tp.Action) {
			if _, err := (&SrClusterHandler{Store: h.Store}).scalingAssignee(newAssignee); err != nil {
				return err.Error()
			}
			return ""
		}
	}
	if flow := store.ParseApprovalFlow(it.ApprovalFlow); flow != nil {
		needMember, msg := flowTransfer(flow, newAssignee)
		if msg != "" {
			return msg
		}
		if needMember {
			tid := strings.TrimSpace(it.TenantID)
			if tid == "" {
				tid = store.DefaultTenantID
			}
			if err := requireTenantMemberUsernames(h.Store, tid, []string{newAssignee}); err != nil {
				return err.Error()
			}
		}
		return ""
	}
	if it.IssueType == store.IssueTypeDQL {
		if msg := h.validateDQLPhaseTransfer(it, newAssignee); msg != "" {
			return msg
		}
		ex, err := parseDQLApprovalExtra(it.NeedRollback)
		if err == nil && ex != nil {
			ex.normalizePhase(it.AssignedTo, it.Status)
			if ex.Phase == dqlPhaseDBA || ex.Phase == dqlPhaseSecurity {
				return ""
			}
		}
	}
	if it.IssueType == store.IssueTypeCreateDB || it.IssueType == store.IssueTypeMigration {
		ok, err := createDBApproverAllowed(h.Store, newAssignee)
		if err != nil {
			return err.Error()
		}
		if !ok {
			return createDBApproverDenied
		}
		return ""
	}
	if it.IssueType == store.IssueTypeRedis {
		names, err := redisTransferCandidates(h.Store, it.InstanceID, it.Domain)
		if err != nil {
			return err.Error()
		}
		if !usernameInList(newAssignee, names) {
			return "审核人不在该 Redis 域名审核人或平台审核池中"
		}
		return ""
	}
	tid := strings.TrimSpace(it.TenantID)
	if tid == "" {
		tid = store.DefaultTenantID
	}
	if err := requireTenantMemberUsernames(h.Store, tid, []string{newAssignee}); err != nil {
		return err.Error()
	}
	approvers := h.resolveApproversForIssue(it)
	if len(approvers) > 0 && !usernameInList(newAssignee, approvers) {
		return "审核人不在审批人列表"
	}
	return ""
}

func (h *TicketHandler) syncMigrationAssigneeAfterTransfer(it *store.Issue, newAssignee string) {
	if h == nil || h.Store == nil || it == nil || it.IssueType != store.IssueTypeMigration {
		return
	}
	m := regexp.MustCompile(`(?i)^migration\s+([0-9a-fA-F-]{36})`).FindStringSubmatch(strings.TrimSpace(it.SQLContent))
	if len(m) < 2 {
		return
	}
	t, err := h.Store.GetMigration(m[1])
	if err != nil || t == nil {
		return
	}
	t.AssignedApprover = newAssignee
	t.AssignedApproverLogin = newAssignee
	_ = h.Store.UpdateMigration(t)
}

func (h *TicketHandler) Cancel(c *gin.Context) {
	it, err := h.Store.GetIssueInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	if err != nil || it == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "工单不存在"})
		return
	}
	if it.IssueType == store.IssueTypeClientAccessApply {
		if owner, _, _ := clientActor(c, it); !owner {
			c.JSON(403, gin.H{"message": "仅本人可撤销申请"})
			return
		}
		if err := h.cancelIssue(c.Request.Context(), it, ""); err != nil {
			c.JSON(409, gin.H{"message": err.Error()})
			return
		}
		c.JSON(200, gin.H{"ok": true})
		return
	}
	if it.Submitter != middleware.Username(c) && !middleware.IsPrivileged(middleware.Role(c)) {
		c.JSON(http.StatusForbidden, gin.H{"message": "仅提交人或管理员可撤销"})
		return
	}
	if err := h.cancelIssue(c.Request.Context(), it, ""); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *TicketHandler) cancelIssue(ctx context.Context, it *store.Issue, reason string) error {
	if h == nil || h.Store == nil || it == nil {
		return nil
	}
	if it.IssueType == store.IssueTypeClientAccessApply {
		return h.Store.CancelClientApplication(ctx, it, reason)
	}
	if err := h.Store.UpdateIssueStatus(it.ID, store.StatusCanceled, reason); err != nil {
		return err
	}
	_ = h.syncArchiveAfterIssue(it, store.StatusCanceled)
	_ = h.syncFlashbackAfterIssue(ctx, it, store.StatusCanceled)
	_ = h.syncCDCAfterIssue(it, store.StatusCanceled)
	_ = h.syncMigrationAfterIssue(it, store.StatusCanceled, "")
	return nil
}

// Reopen 把执行失败或已终止的工单退回待审批，不再次执行 SQL。
func (h *TicketHandler) Reopen(c *gin.Context) {
	it, err := h.Store.GetIssueInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	if err != nil || it == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "工单不存在"})
		return
	}
	if it.IssueType == store.IssueTypeClientAccessApply {
		c.JSON(403, gin.H{"message": "客户端访问申请不支持此操作"})
		return
	}
	if h.Store != nil && h.Store.HardenTicketExecute() && !h.actorCanExecuteIssue(c, it) {
		c.JSON(http.StatusForbidden, gin.H{
			"message":      "无权执行该工单（须为提交人、审批人或持有执行权限）",
			"code":         "ticket_execute_forbidden",
			"required_urn": store.URNTicketsExecute,
		})
		return
	}
	if it.Status != store.StatusFailed && it.Status != store.StatusStopped {
		c.JSON(http.StatusBadRequest, gin.H{"message": "仅执行失败或已终止的工单可退回待审批"})
		return
	}
	prevExec := it.ExecuteResult
	if err := h.Store.SetIssueStatus(it.ID, store.StatusPending); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if latest, err := h.Store.GetIssue(it.ID); err == nil && latest != nil {
		it = latest
	}
	it.Status = store.StatusPending
	if strings.TrimSpace(it.ExecuteResult) == "" {
		it.ExecuteResult = prevExec
	}
	NotifyIssueCreatedAsync(h.Store, h.Secret, it)
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": it, "message": "已退回待审批"})
}

func (h *TicketHandler) Execute(c *gin.Context) {
	it, err := h.Store.GetIssueInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	if err != nil || it == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "工单不存在"})
		return
	}
	if it.IssueType == store.IssueTypeClientAccessApply {
		c.JSON(403, gin.H{"message": "客户端访问申请不支持此操作"})
		return
	}
	if h.Store != nil && h.Store.HardenTicketExecute() && !h.actorCanExecuteIssue(c, it) {
		c.JSON(http.StatusForbidden, gin.H{
			"message":      "无权执行该工单（须为提交人、审批人或持有执行权限）",
			"code":         "ticket_execute_forbidden",
			"required_urn": store.URNTicketsExecute,
		})
		return
	}
	if ticketexec.IsExecuting(it.Status) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "工单正在后台执行中，请稍后刷新"})
		return
	}
	if !ticketexec.CanRetry(it.Status) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "仅已通过或执行失败的工单可执行"})
		return
	}
	if it.IssueType == store.IssueTypeFlashback {
		if err := h.syncFlashbackAfterIssue(c.Request.Context(), it, store.StatusApproved); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "message": "已触发闪回执行"})
		return
	}
	if it.IssueType == store.IssueTypeCDC {
		if err := h.syncCDCAfterIssue(it, store.StatusApproved); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "message": "已触发 CDC 执行"})
		return
	}
	if it.IssueType == store.IssueTypeMigration {
		if err := h.syncMigrationAfterIssue(it, store.StatusApproved, ""); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "message": "已触发数据迁移执行"})
		return
	}
	if it.IssueType == store.IssueTypeArchive {
		t, err := h.Store.GetArchiveByIssueID(it.ID)
		if err != nil || t == nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "未找到归档任务"})
			return
		}
		if h.Archive == nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": "归档引擎未就绪"})
			return
		}
		if err := h.Archive.Start(t.ID); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "message": "已触发归档执行"})
		return
	}
	if !ticketexec.ShouldAutoRun(it.IssueType) {
		if err := h.Store.UpdateIssueStatus(it.ID, store.StatusExecuted, ""); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "message": "已标记执行"})
		return
	}
	if err := h.beginAsyncAutoExec(c.Request.Context(), it); err != nil {
		if errors.Is(err, store.ErrScheduleChanged) {
			c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error(), "data": it})
		return
	}
	if latest, err := h.Store.GetIssue(it.ID); err == nil && latest != nil {
		it = latest
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": it, "message": "已开始后台执行"})
}

// beginAsyncAutoExec 将 DDL/DML/建库执行放到后台，避免 HTTP WriteTimeout 切断大 SQL。
func (h *TicketHandler) beginAsyncAutoExec(ctx context.Context, it *store.Issue) error {
	if h == nil || h.Store == nil || it == nil {
		return errors.New("工单无效")
	}
	if ticketexec.IsExecuting(it.Status) {
		return errors.New("工单正在执行中")
	}
	if it.IssueType == store.IssueTypeSrCluster && it.Status != store.StatusApproved {
		var tp SrClusterTicketPayload
		if err := json.Unmarshal([]byte(it.SQLContent), &tp); err != nil {
			return errors.New("集群工单内容无效")
		}
		if tp.Approval != nil {
			return errors.New("高风险 FE 缩容失败后须重新审批，不能直接重试")
		}
	}
	if it.Status == store.StatusApproved && strings.TrimSpace(it.ScheduledAt) != "" {
		if err := h.Store.ClaimScheduledIssue(ctx, it.ID, it.ScheduledAt); err != nil {
			return err
		}
	} else if err := h.Store.UpdateIssueStatus(it.ID, store.StatusRunning, ""); err != nil {
		return err
	}
	it.Status = store.StatusRunning
	id := it.ID
	markExecLive(id)
	go func() {
		defer unbindExecCancel(id)
		defer func() {
			if r := recover(); r != nil {
				log.Printf("ticket async exec panic %s: %v", id, r)
				h.failAsyncIssue(id, fmt.Sprintf("执行异常: %v", r))
			}
		}()
		latest, err := h.Store.GetIssue(id)
		if err != nil || latest == nil {
			log.Printf("ticket async exec load %s: %v", id, err)
			msg := "加载工单失败"
			if err != nil {
				msg = "加载工单失败: " + err.Error()
			}
			h.failAsyncIssue(id, msg)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), asyncExecMaxWait(h.Store, latest))
		bindExecCancel(id, cancel)
		defer func() {
			unbindExecCancel(id)
			cancel()
		}()
		if err := h.executeTicket(ctx, latest); err != nil {
			if errors.Is(err, errExecStopped) || h.issueStopped(id) {
				return
			}
			log.Printf("ticket async exec %s: %v", id, err)
			h.failAsyncIssue(id, err.Error())
			return
		}
		if cur, e := h.Store.GetIssue(id); e == nil && cur != nil {
			if err := h.finishCreateDBAfterExec(ctx, cur); err != nil {
				log.Printf("ticket async createdb account %s: %v", id, err)
			}
		}
	}()
	return nil
}

// asyncExecMaxWait 后台执行总墙钟；DDL 多数据源串行，含长耗时语句时按数据源数放宽。
func asyncExecMaxWait(st *store.DB, it *store.Issue) time.Duration {
	targets := 1
	if it.IssueType == store.IssueTypeDDL {
		targets = len(ddlDataSourceIDs(it.NeedRollback, it.InstanceID))
	}
	if it.IssueType == store.IssueTypeDML {
		if n := dmlSerialDepth(it.NeedRollback, it.InstanceID, it.DBName); n > 1 {
			return ticketexec.DMLSerialMaxWait(it.SQLContent, n, st.TicketDDLLongStmtTimeout())
		}
	}
	return ticketexec.AsyncMaxWait(it.SQLContent, targets, st.TicketDDLLongStmtTimeout())
}

// failAsyncIssue 后台失败时写入 failed + exec_result，避免长期卡在 running 且无结果。
func (h *TicketHandler) failAsyncIssue(id, msg string) {
	if h == nil || h.Store == nil || strings.TrimSpace(id) == "" {
		return
	}
	cur, err := h.Store.GetIssue(id)
	if err != nil || cur == nil {
		_ = h.Store.UpdateIssueStatus(id, store.StatusFailed, msg)
		return
	}
	// 已由 persistExec 落成终态则不再覆盖
	if !ticketexec.IsExecuting(cur.Status) {
		return
	}
	if store.IsCloudIssueType(cur.IssueType) && strings.Contains(cur.SQLContent, `"task_id":"`) && !strings.Contains(cur.SQLContent, `"task_id":""`) {
		return
	}
	res := ticketexec.FailBeforeExec(msg, ticketexec.Record{
		InstanceID: cur.InstanceID, DB: cur.DBName, SQL: "(后台执行)",
	})
	res.Summary = "后台执行异常终止"
	res.ChangeID = prevChangeID(cur.ExecuteResult)
	if err := h.Store.UpdateIssueExec(id, store.StatusFailed, ticketexec.ToJSON(res)); err != nil {
		log.Printf("ticket async fail persist %s: %v", id, err)
		_ = h.Store.UpdateIssueStatus(id, store.StatusFailed, msg)
		return
	}
	cur.Status = store.StatusFailed
	cur.ExecuteResult = ticketexec.ToJSON(res)
	NotifyIssueExecFailedAsync(h.Store, h.Secret, cur, msg)
}

func (h *TicketHandler) syncArchiveAfterIssue(it *store.Issue, issueStatus string) error {
	if it == nil || it.IssueType != store.IssueTypeArchive {
		return nil
	}
	t, err := h.Store.GetArchiveByIssueID(it.ID)
	if err != nil {
		return err
	}
	if t == nil {
		return nil
	}
	switch issueStatus {
	case store.StatusRejected:
		return h.Store.UpdateArchiveState(t.ID, store.StatusRejected, store.StatusRejected)
	case store.StatusCanceled:
		return h.Store.UpdateArchiveState(t.ID, store.StatusCanceled, store.StatusCanceled)
	case store.StatusApproved:
		if store.ArchiveRunMode(t) == "scheduled" {
			return h.Store.UpdateArchiveState(t.ID, "scheduled", store.StatusApproved)
		}
		if err := h.Store.UpdateArchiveState(t.ID, store.StatusApproved, store.StatusApproved); err != nil {
			return err
		}
		if h.Archive != nil {
			return h.Archive.Start(t.ID)
		}
		return nil
	default:
		return nil
	}
}

func (h *TicketHandler) fbEngine() *flashback.FlashbackImpl {
	if h != nil && h.Flashback != nil {
		return h.Flashback
	}
	return flashback.New()
}

func (h *TicketHandler) syncFlashbackAfterIssue(ctx context.Context, it *store.Issue, issueStatus string) error {
	if it == nil || it.IssueType != store.IssueTypeFlashback {
		return nil
	}
	return h.fbEngine().SyncAfterIssue(ctx, it.ID, issueStatus)
}

func (h *TicketHandler) syncCDCAfterIssue(it *store.Issue, issueStatus string) error {
	if it == nil || it.IssueType != store.IssueTypeCDC {
		return nil
	}
	list, err := h.Store.ListCDCByIssueID(it.ID)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return nil
	}
	var engine cdcReviewEngine
	if h.CDC != nil {
		engine = h.CDC
	}
	return applyCDCReview(h.Store, engine, h.applyCDCInBackground, it, list, issueStatus)
}

type cdcReviewStore interface {
	UpdateCDCStatus(string, string, string) error
	InsertCDCLog(*store.CDCSyncLog) error
	UpdateIssueStatus(string, string, string) error
}
type cdcReviewEngine interface {
	Apply(context.Context, string, string) error
	ApplyInBackground(string, time.Duration, func(error)) bool
}

func applyCDCReview(db cdcReviewStore, engine cdcReviewEngine, backgroundApply func(string, []string), it *store.Issue, list []store.CDCTask, issueStatus string) error {
	var last error
	started := 0
	var background []string
	for i := range list {
		t := &list[i]
		switch issueStatus {
		case store.StatusRejected:
			if err := db.UpdateCDCStatus(t.ID, store.StatusRejected, store.StatusRejected); err != nil {
				last = err
			}
		case store.StatusCanceled:
			if err := db.UpdateCDCStatus(t.ID, store.StatusCanceled, store.StatusCanceled); err != nil {
				last = err
			}
		case store.StatusApproved:
			next := t.Status
			if next == store.StatusPending || next == store.StatusRejected || next == store.StatusCanceled {
				next = store.StatusInit
				if t.TaskType == "add_table" || t.TaskType == "alter_schema" || t.TaskType == "remove_table" || t.TaskType == "delete_task" || t.TaskType == "config_patch" {
					next = store.StatusRunning
				}
			}
			if err := db.UpdateCDCStatus(t.ID, next, store.StatusApproved); err != nil {
				last = err
				continue
			}
			started++
			if engine != nil && (t.TaskType == "init" || t.TaskType == "add_table" || t.TaskType == "alter_schema" || t.TaskType == "remove_table" || t.TaskType == "delete_task" || t.TaskType == "config_patch") {
				_ = db.InsertCDCLog(&store.CDCSyncLog{
					TaskID: t.ID, Level: "INFO", Step: "orchestrate",
					Message: "approval passed, start execution",
				})
				// 加列、加表、移除表、删除任务、批量改配置都在后台按顺序执行。加表会改 Debezium，
				// 同步跑会在审批请求的 45 秒里撞上 Kafka Connect rebalance。
				if t.TaskType == "alter_schema" || t.TaskType == "add_table" || t.TaskType == "remove_table" || t.TaskType == "delete_task" || t.TaskType == "config_patch" {
					background = append(background, t.ID)
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				err := engine.Apply(ctx, t.ID, "")
				cancel()
				if err != nil {
					last = err
				}
			}
		}
	}
	if len(background) > 0 {
		if last == nil {
			backgroundApply(it.ID, background)
		} else {
			for _, id := range background {
				engine.ApplyInBackground(id, cdc.AlterSchemaApplyTimeout, nil)
			}
		}
		return last
	}
	// 任务已全部触发且执行没有报错时，工单不再停在「已通过」，避免待执行超时邮件。
	if issueStatus == store.StatusApproved && started > 0 && last == nil {
		if err := db.UpdateIssueStatus(it.ID, store.StatusExecuted, ""); err != nil {
			return err
		}
		it.Status = store.StatusExecuted
	}
	return last
}

// applyCDCInBackground 后台按顺序执行工单下的任务，全部成功后工单仍为「已通过」时改为「已执行」；任一失败则保留「已通过」。
func (h *TicketHandler) applyCDCInBackground(issueID string, taskIDs []string) {
	go func() {
		failed := false
		for _, id := range taskIDs {
			timeout := cdc.AlterSchemaApplyTimeout
			if t, err := h.Store.GetCDC(id); err == nil && t != nil && t.TaskType != "alter_schema" {
				timeout = cdc.ChildApplyTimeout
			}
			errCh := make(chan error, 1)
			if !h.CDC.ApplyInBackground(id, timeout, func(err error) { errCh <- err }) {
				_ = h.Store.InsertCDCLog(&store.CDCSyncLog{
					TaskID: id, Level: "WARN", Step: "orchestrate",
					Message: "任务已在后台执行，本次不重复触发",
				})
				failed = true
				continue
			}
			if err := <-errCh; err != nil {
				failed = true
			}
		}
		if failed {
			return
		}
		cur, gerr := h.Store.GetIssue(issueID)
		if gerr != nil || cur == nil || cur.Status != store.StatusApproved {
			return
		}
		_ = h.Store.UpdateIssueStatus(issueID, store.StatusExecuted, "")
	}()
}

func (h *TicketHandler) migEngine() *dbmig.Engine {
	if h != nil && h.Migration != nil {
		return h.Migration
	}
	if h == nil {
		return nil
	}
	return dbmig.New(h.Store, h.Secret)
}

func (h *TicketHandler) syncMigrationAfterIssue(it *store.Issue, issueStatus, reviewer string) error {
	if it == nil || it.IssueType != store.IssueTypeMigration {
		return nil
	}
	t, err := h.Store.GetMigrationByIssueID(it.ID)
	if err != nil {
		return err
	}
	if t == nil {
		return nil
	}
	return applyMigrationReview(h.Store, t, issueStatus, reviewer, it.AssignedTo, func(id string) error {
		return h.migEngine().Start(id)
	})
}

type migrationReviewStore interface {
	UpdateMigration(*store.MigrationTask) error
	AddMigrationLog(string, string, string) error
}

func applyMigrationReview(db migrationReviewStore, t *store.MigrationTask, issueStatus, reviewer, assigned string, start func(string) error) error {
	if reviewer != "" {
		t.ApprovedBy = reviewer
	}
	switch issueStatus {
	case store.StatusRejected:
		t.ApprovalStatus = store.StatusRejected
		t.Status = store.StatusCanceled
		t.ErrorMessage = "审批已驳回"
		_ = db.AddMigrationLog(t.ID, "WARN", "审批已驳回")
		return db.UpdateMigration(t)
	case store.StatusCanceled:
		t.ApprovalStatus = store.StatusCanceled
		t.Status = store.StatusCanceled
		t.ErrorMessage = "审批已撤销"
		_ = db.AddMigrationLog(t.ID, "WARN", "审批已撤销")
		return db.UpdateMigration(t)
	case store.StatusApproved:
		t.ApprovalStatus = store.StatusApproved
		if t.ApprovedBy == "" {
			t.ApprovedBy = assigned
		}
		if t.StartMode == "scheduled" {
			t.Status = store.StatusScheduled
			if err := db.UpdateMigration(t); err != nil {
				return err
			}
			_ = db.AddMigrationLog(t.ID, "INFO", "审批已通过，等待定时启动")
			return nil
		}
		if err := db.UpdateMigration(t); err != nil {
			return err
		}
		_ = db.AddMigrationLog(t.ID, "INFO", "审批已通过，开始执行")
		return start(t.ID)
	default:
		return nil
	}
}

func (h *TicketHandler) executeTicket(ctx context.Context, it *store.Issue) error {
	if it == nil {
		return errors.New("工单不存在")
	}
	if it.IssueType == store.IssueTypeDDL || it.IssueType == store.IssueTypeDML {
		if err := h.bindExecutableSQL(it); err != nil {
			return err
		}
	}
	if store.IsCloudIssueType(it.IssueType) {
		if h.Cloud == nil {
			return h.persistExec(it, &ticketexec.Result{Success: false, Message: "云资源未启用"})
		}
		return h.Cloud.Execute(ctx, it)
	}
	if it.IssueType == store.IssueTypeCreateDB {
		return h.executeCreateDBTicket(ctx, it)
	}
	if it.IssueType == store.IssueTypeDCL {
		return h.executeDCLTicket(ctx, it)
	}
	if it.IssueType == store.IssueTypeDDL {
		return h.executeDDLTicket(ctx, it)
	}
	if it.IssueType == store.IssueTypeRedis {
		return h.executeRedisTicket(ctx, it)
	}
	if it.IssueType == store.IssueTypeKafka {
		return h.executeKafkaTicket(ctx, it)
	}
	if it.IssueType == store.IssueTypeHA {
		return h.executeHATicket(ctx, it)
	}
	if it.IssueType == store.IssueTypeK8sChange {
		return h.executeK8sChangeTicket(ctx, it)
	}
	if it.IssueType == store.IssueTypeDnsChange {
		if h.DNS == nil {
			return h.persistExec(it, &ticketexec.Result{Success: false, Message: "DNS 管理未启用"})
		}
		return h.persistExec(it, h.DNS.ExecuteDnsChangeTicket(ctx, it))
	}
	if it.IssueType == store.IssueTypeSrCluster {
		return h.executeSrClusterTicket(ctx, it)
	}
	if it.IssueType == store.IssueTypeDbDeploy {
		return h.executeDbDeployTicket(ctx, it)
	}
	if it.IssueType == store.IssueTypeResourceApply {
		return h.executeResourceApplyTicket(ctx, it)
	}
	if it.IssueType == store.IssueTypeBackupRestore {
		return h.executeBackupRestoreTicket(ctx, it)
	}
	if it.IssueType == store.IssueTypeDML {
		targets, msg := h.dmlTargetsForIssue(it)
		if msg != "" {
			return h.persistExec(it, ticketexec.FailBeforeExec(msg, ticketexec.Record{
				InstanceID: it.InstanceID, DB: it.DBName,
			}))
		}
		if len(targets) > 1 {
			return h.executeDMLTargets(ctx, it, targets)
		}
	}
	inst, err := h.instanceUsableOrRegistered(it.InstanceID, it.TenantID)
	if err != nil {
		return err
	}
	if inst == nil {
		res := ticketexec.FailBeforeExec("工单实例不存在: "+it.InstanceID, ticketexec.Record{
			InstanceID: it.InstanceID, DB: it.DBName,
		})
		return h.persistExec(it, res)
	}
	check := h.checkTicketSQL(it.SQLContent, it.IssueType, inst.DBType, it.InstanceID, it.DBName, false, it.Domain)
	if !check.OK {
		return h.persistExec(it, reviewGateResult(check))
	}
	t, err := h.execTarget(inst, it.DBName, it.Domain)
	if err != nil {
		res := ticketexec.FailBeforeExec(err.Error(), ticketexec.Record{
			InstanceID: inst.ID, InstanceName: inst.Name, Host: resolveInstanceHost(inst, it.Domain), DB: it.DBName, Port: inst.Port,
		})
		return h.persistExec(it, res)
	}
	if it.IssueType == store.IssueTypeDML {
		if ticketexec.EngineOf(inst.DBType) == "postgres" {
			t.LockTimeout = h.Store.TicketDMLLockTimeout()
		}
		localCodes, execs, routeErr := h.executionCatalog()
		if routeErr != nil {
			return routeErr
		}
		dec := sqlexec.Decide(inst.IDC, localCodes, execs)
		if dec.Mode == sqlexec.ModeMissing {
			return h.persistExec(it, ticketexec.FailBeforeExec(
				fmt.Sprintf("环境 %s 未绑定执行器，不从本机直连", inst.IDC),
				ticketexec.Record{InstanceID: inst.ID, InstanceName: inst.Name, Host: t.Host, DB: it.DBName},
			))
		}
		if dec.Mode == sqlexec.ModeRemote {
			return h.executeRemoteDML(ctx, it, inst, t, dec.Executor)
		}
	}
	h.watchSession(it, inst, t.Host, it.DBName, &t)
	res := ticketexec.Run(ctx, it.IssueType, it.SQLContent, t)
	return h.persistExec(it, res)
}

// ddlDataSourceIDs 从 need_rollback JSON 解析多选实例；空则回退到主 instance_id。
func ddlDataSourceIDs(needRollback, fallbackInstanceID string) []string {
	var ids []string
	raw := strings.TrimSpace(needRollback)
	if raw != "" {
		var extra struct {
			DataSourceIDs []string `json:"data_source_ids"`
			DataSources   []struct {
				InstanceID string `json:"instance_id"`
				Domain     string `json:"domain"`
			} `json:"data_sources"`
		}
		if json.Unmarshal([]byte(raw), &extra) == nil {
			ids = append(ids, extra.DataSourceIDs...)
			for _, ds := range extra.DataSources {
				ids = append(ids, ds.InstanceID)
			}
		}
	}
	out := uniqueTrimmedIDs(ids)
	if len(out) == 0 {
		fb := strings.TrimSpace(fallbackInstanceID)
		if fb != "" {
			return []string{fb}
		}
		return nil
	}
	return out
}

// ddlDomainForInstance 从 need_rollback.data_sources 取该实例对应域名；无则回退 issue.Domain。
func ddlDomainForInstance(needRollback, instanceID, fallbackDomain string) string {
	raw := strings.TrimSpace(needRollback)
	if raw != "" {
		var extra struct {
			Domain      string `json:"domain"`
			DataSources []struct {
				InstanceID string `json:"instance_id"`
				Domain     string `json:"domain"`
			} `json:"data_sources"`
		}
		if json.Unmarshal([]byte(raw), &extra) == nil {
			id := strings.TrimSpace(instanceID)
			for _, ds := range extra.DataSources {
				if strings.TrimSpace(ds.InstanceID) == id && strings.TrimSpace(ds.Domain) != "" {
					return strings.TrimSpace(ds.Domain)
				}
			}
			if d := strings.TrimSpace(extra.Domain); d != "" {
				return d
			}
		}
	}
	return strings.TrimSpace(fallbackDomain)
}

func uniqueTrimmedIDs(ids []string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func (h *TicketHandler) decorateDMLTargetDeny(target dmlTarget, msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		msg = "目标校验失败"
	}
	name := strings.TrimSpace(target.InstanceID)
	if h != nil && h.Store != nil {
		if inst, err := h.Store.GetInstance(target.InstanceID); err == nil && inst != nil && strings.TrimSpace(inst.Name) != "" {
			name = strings.TrimSpace(inst.Name)
		}
	}
	var extra []string
	if name != "" {
		extra = append(extra, "实例 "+name)
	}
	if domain := strings.TrimSpace(target.Domain); domain != "" {
		extra = append(extra, "域名 "+domain)
	}
	if len(extra) == 0 {
		return msg
	}
	return msg + "（" + strings.Join(extra, "，") + "）"
}

func (h *TicketHandler) decorateTargetDeny(instanceID, msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		msg = "目标校验失败"
	}
	inst, err := h.Store.GetInstance(instanceID)
	if err != nil || inst == nil {
		return msg + "（实例 " + instanceID + "）"
	}
	name := strings.TrimSpace(inst.Name)
	if name == "" {
		name = instanceID
	}
	return msg + "（实例 " + name + "）"
}

type ddlExecJob struct {
	inst       *store.Instance
	id         string
	domain     string
	dbName     string
	host       string
	skip       bool
	skipReason string
	failMsg    string
}

func (h *TicketHandler) executeDDLTicket(ctx context.Context, it *store.Issue) error {
	scope, err := h.checkPublicationContext(ctx, it)
	if err != nil {
		return err
	}
	ids := ddlDataSourceIDs(it.NeedRollback, it.InstanceID)
	if len(ids) == 0 {
		return h.persistExec(it, &ticketexec.Result{Success: false, Message: "工单未指定实例"})
	}
	stmtN := len(sqlcheck.SplitSQL(it.SQLContent))
	shardPrefix := ddlShardDBPrefix(it.NeedRollback)
	var prev *ticketexec.Result
	if len(ids) > 1 || shardPrefix != "" {
		prev = ticketexec.Parse(it.ExecuteResult)
	}
	merged := &ticketexec.Result{
		StartedAt:      time.Now().UTC().Format(time.RFC3339),
		Success:        true,
		StatementCount: stmtN,
	}
	prog := &store.ExecProgress{Phase: "preparing"}
	h.saveProgress(it.ID, prog)
	if err := h.checkpointExec(it, merged); err != nil {
		return err
	}

	var jobs []ddlExecJob
	var skipped []string
	plannedDBs := 0
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return errExecStopped
		}
		inst, err := h.instanceUsableOrRegistered(id, it.TenantID)
		if err != nil {
			return err
		}
		if inst == nil {
			if scope.independent {
				return errIndependentChanged
			}
			jobs = append(jobs, ddlExecJob{id: id, dbName: it.DBName, failMsg: "实例不存在: " + id})
			continue
		}
		domain := ddlDomainForInstance(it.NeedRollback, id, it.Domain)
		dialHost := ""
		if dial, herr := h.resolveTicketDialHost(inst, domain); herr == nil {
			dialHost = dial
		}
		// 未分库：整实例只跑代表库，上次已全部成功则跳过
		if shardPrefix == "" {
			if ddlDoneSource(prev, id, it.DBName, stmtN) != nil {
				jobs = append(jobs, ddlExecJob{inst: inst, id: id, domain: domain, dbName: it.DBName, host: dialHost, skip: true})
				skipped = append(skipped, inst.Name)
				continue
			}
			if ticketver.SkipForLandedRevision(ddlSourceSeen(prev, id, it.DBName), h.Store.HasDBRevision(id, it.DBName, ticketver.LogicalSHA(store.IssueTypeDDL, it.SQLContent, it.NeedRollback))) {
				jobs = append(jobs, ddlExecJob{inst: inst, id: id, domain: domain, dbName: it.DBName, host: dialHost, skip: true, skipReason: "该库已落地同一结构版本，本次跳过"})
				skipped = append(skipped, inst.Name)
				continue
			}
		}
		// 分库前缀非空时只要求代表实例登记代表库；其它实例按前缀现查，不要求同名库。
		if ddlRequireRegisteredDB(id, it.InstanceID, it.NeedRollback) {
			dbEnt, err := h.Store.FindDatabase(id, it.DBName)
			if err != nil {
				return err
			}
			if dbEnt == nil {
				if scope.independent {
					return errIndependentChanged
				}
				msg := h.decorateTargetDeny(id, "库未登记，请先在「配置 → 已登记库」中登记 "+it.DBName)
				jobs = append(jobs, ddlExecJob{inst: inst, id: id, domain: domain, dbName: it.DBName, host: dialHost, failMsg: msg})
				continue
			}
		}
		skipSchema := ddlShardSkipSchema(it.NeedRollback)
		check := h.checkTicketSQL(it.SQLContent, it.IssueType, inst.DBType, id, it.DBName, skipSchema, domain)
		if !check.OK {
			msg := "执行前审核规则未通过"
			if gate := reviewGateResult(check); gate != nil && strings.TrimSpace(gate.Message) != "" {
				msg = gate.Message
			}
			jobs = append(jobs, ddlExecJob{inst: inst, id: id, domain: domain, dbName: it.DBName, host: dialHost, failMsg: msg})
			continue
		}
		dbNames := []string{it.DBName}
		if shardPrefix != "" {
			host := dialHost
			if store.NormalizeReviewEngine(inst.DBType) != "postgres" {
				if scope.independent {
					return errors.New("分库执行仅支持 PostgreSQL")
				}
				jobs = append(jobs, ddlExecJob{inst: inst, id: id, domain: domain, dbName: it.DBName, host: host, failMsg: "分库执行仅支持 PostgreSQL"})
				continue
			}
			names, listErr := h.listShardDatabases(ctx, inst, domain, shardPrefix)
			if scope.independent && ctx.Err() != nil {
				return errExecStopped
			}
			if scope.independent && (listErr != nil || len(names) == 0) {
				return errors.New("无法完整核对生产分库目标，请核对后重试")
			}
			if listErr != nil {
				if errors.Is(ctx.Err(), context.Canceled) {
					return errExecStopped
				}
				jobs = append(jobs, ddlExecJob{inst: inst, id: id, domain: domain, dbName: "(获取库列表)", host: host, failMsg: listErr.Error()})
				continue
			}
			if len(names) == 0 {
				jobs = append(jobs, ddlExecJob{inst: inst, id: id, domain: domain, dbName: "(获取库列表)", host: host, failMsg: fmt.Sprintf("未匹配到分库前缀 %q 且后缀为数字的库", shardPrefix)})
				continue
			}
			if err := scope.checkShards(id, names); err != nil {
				return err
			}
			dbNames = names
			plannedDBs += len(dbNames)
		}
		for _, dbName := range dbNames {
			host := dialHost
			if shardPrefix != "" && ddlDoneSource(prev, id, dbName, stmtN) != nil {
				jobs = append(jobs, ddlExecJob{inst: inst, id: id, domain: domain, dbName: dbName, host: host, skip: true})
				skipped = append(skipped, inst.Name+"/"+dbName)
				continue
			}
			if ticketver.SkipForLandedRevision(ddlSourceSeen(prev, id, dbName), h.Store.HasDBRevision(id, dbName, ticketver.LogicalSHA(store.IssueTypeDDL, it.SQLContent, it.NeedRollback))) {
				jobs = append(jobs, ddlExecJob{inst: inst, id: id, domain: domain, dbName: dbName, host: host, skip: true, skipReason: "该库已落地同一结构版本，本次跳过"})
				skipped = append(skipped, inst.Name+"/"+dbName)
				continue
			}
			jobs = append(jobs, ddlExecJob{inst: inst, id: id, domain: domain, dbName: dbName, host: host})
		}
	}

	doneN, failN, successN := 0, 0, 0
	for _, job := range jobs {
		rec := ticketexec.Record{InstanceID: job.id, DB: job.dbName, Host: job.host}
		if job.inst != nil {
			rec.InstanceName = job.inst.Name
		}
		if job.failMsg != "" {
			rec.ErrorMessage = job.failMsg
			appendCompactDB(merged, rec, false, 0, 1)
			failN++
			doneN++
			continue
		}
		if job.skip {
			rec.SQL = "上次已全部成功，本次跳过"
			if job.skipReason != "" {
				rec.SQL = job.skipReason
			}
			appendCompactDB(merged, rec, true, stmtN, 0)
			successN++
			doneN++
		}
	}
	prog.Phase = "running"
	prog.Total = len(jobs)
	prog.Done = doneN
	prog.Failed = failN
	h.saveProgress(it.ID, prog)
	if err := h.checkpointExec(it, merged); err != nil {
		return err
	}

	live := &ddlLive{prog: prog, merged: merged, doneN: doneN, failN: failN, okN: successN, it: it}
	if err := h.runDDLLanes(ctx, it, jobs, stmtN, live); err != nil {
		return err
	}
	doneN, failN, successN = live.doneN, live.failN, live.okN
	if shardPrefix != "" && plannedDBs > 0 && stmtN > 0 {
		merged.StatementCount = stmtN * plannedDBs
	}
	merged.EndedAt = time.Now().UTC().Format(time.RFC3339)
	if note := ddlExecOutcomeSummary(successN, failN); note != "" {
		merged.Summary = note
		merged.Message = note
	} else if merged.Success && merged.Summary == "" {
		if shardPrefix != "" {
			merged.Summary = fmt.Sprintf("DDL 已在 %d 个分库执行", plannedDBs)
		} else {
			merged.Summary = "DDL 已在全部目标实例执行"
		}
	}
	if len(skipped) > 0 {
		note := "重试跳过此前已全部成功的数据源：" + strings.Join(skipped, "、")
		if merged.Summary != "" {
			note = merged.Summary + "；" + note
		}
		merged.Summary = note
	}
	return h.persistExec(it, merged)
}

func failDDLInstance(merged *ticketexec.Result, msg string, rec ticketexec.Record) {
	if merged == nil {
		return
	}
	merged.Success = false
	if msg != "" {
		merged.Message = msg
	}
	rec.Status = "failed"
	rec.ErrorMessage = msg
	rec.Order = len(merged.Records) + 1
	merged.Records = append(merged.Records, rec)
}

func (h *TicketHandler) listShardDatabases(ctx context.Context, inst *store.Instance, domain, prefix string) ([]string, error) {
	t, err := h.execTarget(inst, "postgres", domain)
	if err != nil {
		return nil, err
	}
	names, err := ticketexec.ListPostgresDatabasesByPrefix(ctx, t, prefix)
	if err != nil {
		return nil, err
	}
	return cdc.FilterNumericShardNames(names, prefix), nil
}

func (h *TicketHandler) executeHATicket(ctx context.Context, it *store.Issue) error {
	haH := &HAHandler{Store: h.Store, Secret: h.Secret}
	res, err := haH.ExecuteHATicket(ctx, it)
	if err != nil {
		return err
	}
	return h.persistExec(it, res)
}

func (h *TicketHandler) executeK8sChangeTicket(ctx context.Context, it *store.Issue) error {
	k8sH := NewK8sHandler(h.Store, h.Secret)
	res, err := k8sH.ExecuteK8sChangeTicket(ctx, it)
	if err != nil {
		return err
	}
	return h.persistExec(it, res)
}

func (h *TicketHandler) executeSrClusterTicket(ctx context.Context, it *store.Issue) error {
	srH := &SrClusterHandler{Store: h.Store, Secret: h.Secret}
	res, err := srH.ExecuteSrClusterTicket(ctx, it)
	if err != nil {
		return err
	}
	return h.persistExec(it, res)
}

func (h *TicketHandler) executeDbDeployTicket(ctx context.Context, it *store.Issue) error {
	dbH := &DbDeployHandler{Store: h.Store, Secret: h.Secret}
	res, err := dbH.ExecuteDbDeployTicket(ctx, it)
	if err != nil {
		return err
	}
	return h.persistExec(it, res)
}

func (h *TicketHandler) executeResourceApplyTicket(ctx context.Context, it *store.Issue) error {
	raH := &ResourceApplyHandler{Store: h.Store, Secret: h.Secret}
	res, err := raH.ExecuteResourceApplyTicket(ctx, it)
	if err != nil {
		return err
	}
	return h.persistExec(it, res)
}

func (h *TicketHandler) executeBackupRestoreTicket(ctx context.Context, it *store.Issue) error {
	payload, err := backup.ParseLogicalRestorePayload(it.SQLContent)
	if err != nil {
		return h.persistExec(it, ticketexec.FailBeforeExec(err.Error(), ticketexec.Record{
			InstanceID: it.InstanceID, DB: it.DBName,
		}))
	}
	eng := h.Backup
	if eng == nil {
		eng = backup.New(h.Store, h.Secret, backup.Config{AllowEmbedded: true})
	}
	msg, err := eng.ExecuteLogicalRestore(ctx, payload)
	if err != nil {
		res := ticketexec.FailBeforeExec(err.Error(), ticketexec.Record{
			InstanceID: payload.TargetInstanceID, DB: payload.TargetDB,
			SQL: "logical_restore", Status: "failed",
		})
		res.Message = err.Error()
		return h.persistExec(it, res)
	}
	res := &ticketexec.Result{
		Success:   true,
		Summary:   msg,
		Message:   msg,
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		EndedAt:   time.Now().UTC().Format(time.RFC3339),
		Engine:    payload.Engine,
	}
	res.Records = []ticketexec.Record{{
		InstanceID: payload.TargetInstanceID, DB: payload.TargetDB,
		SQL: "logical_restore", Status: "success", StartedAt: res.StartedAt, EndedAt: res.EndedAt,
	}}
	return h.persistExec(it, res)
}

func (h *TicketHandler) isPlatformResourceApplyReviewer(c *gin.Context) bool {
	if h == nil || h.Store == nil || c == nil {
		return false
	}
	return h.Store.IsPlatformResourceApplyReviewer(middleware.UserID(c), middleware.Username(c))
}

// proxyApprovalRole 代审身份。顺序为平台管理员、审核白名单、dba 租户。都不是则不是代审身份。
func (h *TicketHandler) proxyApprovalRole(c *gin.Context, username string) string {
	if h == nil || h.Store == nil || c == nil {
		return ""
	}
	username = strings.TrimSpace(username)
	userID := strings.TrimSpace(middleware.UserID(c))
	if userID != "" {
		if ok, err := h.Store.UserIsPlatformAdmin(userID); err == nil && ok {
			return "platform_admin"
		}
	}
	if middleware.IsAdminRole(middleware.Role(c)) {
		return "platform_admin"
	}
	if username != "" && h.Store.IsGlobalApprover(username) {
		return "whitelist"
	}
	if userID != "" {
		if t, err := h.Store.GetTenantByCode(store.DBATenantCode); err == nil && t != nil {
			if ok, err := h.Store.IsActiveTenantMember(t.ID, userID); err == nil && ok {
				return "dba_tenant"
			}
		}
	}
	return ""
}

// recordProxyApproval 操作人不是当前指定审批人，且属于管理员、白名单或 dba 租户时记下代审。
func (h *TicketHandler) recordProxyApproval(c *gin.Context, it *store.Issue, actor, action string) {
	if h == nil || h.Store == nil || it == nil {
		return
	}
	actor = strings.TrimSpace(actor)
	designated := strings.TrimSpace(it.AssignedTo)
	if actor == "" || designated == "" || strings.EqualFold(actor, designated) {
		return
	}
	role := string(middleware.TicketReviewRole(c, h.Store))
	if role != string(store.ReviewBuiltinAdmin) {
		role = h.proxyApprovalRole(c, actor)
	}
	if role == "" {
		return
	}
	hist := store.AppendAssigneeTransferHistory(it.AssigneeTransferHistory, store.FormatProxyApprovalLine(actor, designated, role, action))
	it.AssigneeTransferHistory = hist
}

// 仅详情和审批使用，执行、转派等动作仍走原来的权限判断。
func (h *TicketHandler) canReviewTicket(c *gin.Context, it *store.Issue) bool {
	if middleware.IsPATAuth(c) || middleware.ClientReviewOnly(c) || it == nil || it.IssueType == store.IssueTypeClientAccessApply || it.Status != store.StatusPending {
		return false
	}
	return middleware.TicketReviewRole(c, h.Store) == store.ReviewBuiltinAdmin || h.actorCanApproveIssue(c, it)
}

type clientIssueFilter func(*gin.Context, *store.Issue) *store.Issue

func (h *TicketHandler) loadReviewIssue(c *gin.Context, id string, visible clientIssueFilter, onHidden func(*store.Issue)) (*store.Issue, error) {
	role := middleware.TicketReviewRole(c, h.Store)
	if role == store.ReviewBuiltinAdmin || middleware.ClientReviewOnly(c) {
		it, err := h.Store.GetIssue(id)
		if err != nil || it == nil {
			return nil, err
		}
		if role == store.ReviewBuiltinAdmin || (role.CanViewClients() && it.IssueType == store.IssueTypeClientAccessApply) {
			return it, nil
		}
		return nil, nil
	}
	if role.CanViewClients() {
		visible = func(_ *gin.Context, it *store.Issue) *store.Issue { return it }
	}
	return h.loadIssueWithClientVisibility(c, id, visible, onHidden)
}

func (h *TicketHandler) actorCanApproveIssue(c *gin.Context, it *store.Issue) bool {
	if it == nil {
		return false
	}
	if it.IssueType == store.IssueTypeClientAccessApply {
		_, ok, _ := clientActor(c, it)
		return ok && it.Status == store.StatusPending
	}
	user := middleware.Username(c)
	priv := middleware.IsPrivileged(middleware.Role(c))
	if it.IssueType == store.IssueTypeResourceApply {
		return h.Store.CanApproveResourceApply(it, user, middleware.UserID(c), priv)
	}
	if it.IssueType == store.IssueTypeDnsChange && h.DNS != nil && h.DNS.IsDNSApprover(user) {
		return true
	}
	if it.IssueType == store.IssueTypeCreateDB {
		ok, err := createDBApproverAllowed(h.Store, user)
		return err == nil && ok
	}
	if store.IsCloudIssueType(it.IssueType) {
		if !cloudKeepsPlatformReviewer(it) {
			return h.Store.CanApproveIssue(it, user, priv)
		}
		return h.cloudChangeReviewer(c)
	}
	if it.IssueType == store.IssueTypeDCL && dclReviewerBypassesTenant(h.Store, user) {
		return true
	}
	if it.IssueType == store.IssueTypeRedis {
		return h.Store.CanApproveIssue(it, user, priv) || h.cloudChangeReviewer(c)
	}
	if it.IssueType == store.IssueTypeDQL {
		phase := store.DQLReviewPhase(it.NeedRollback, it.AssignedTo, it.Status)
		if phase == "dba" || phase == "security" {
			if h.Store.UserCanReviewDQLPhase(it, user) {
				return true
			}
			return priv || h.Store.IsGlobalApprover(user)
		}
	}
	return h.Store.CanApproveIssue(it, user, priv)
}

// cloudKeepsPlatformReviewer 没有审批快照的云工单仍由平台云审批人处理。带模版快照的创建工单走当前级指定人。
func cloudKeepsPlatformReviewer(it *store.Issue) bool {
	return it != nil && store.IsCloudIssueType(it.IssueType) && store.ParseApprovalFlow(it.ApprovalFlow) == nil
}

// cloudChangeReviewer 云变更只能由平台管理员、dba 租户活跃成员或全局审核白名单审批。
func (h *TicketHandler) cloudChangeReviewer(c *gin.Context) bool {
	if h == nil || c == nil {
		return false
	}
	return platformChangeReviewer(h.Store, middleware.Username(c), middleware.UserID(c))
}

// actorCanExecuteIssue 加固开启时：提交人、可审批人、特权角色或持有 tickets.execute URN。
func (h *TicketHandler) actorCanExecuteIssue(c *gin.Context, it *store.Issue) bool {
	if it == nil {
		return false
	}
	user := middleware.Username(c)
	if strings.EqualFold(strings.TrimSpace(it.Submitter), user) {
		return true
	}
	if h.actorCanApproveIssue(c, it) {
		return true
	}
	if middleware.IsPrivileged(middleware.Role(c)) {
		return true
	}
	ok, _ := h.Store.UserHasURN(middleware.UserID(c), store.URNTicketsExecute)
	return ok
}

// loadIssueForActor 本租可见；异租额外允许：提交人/指定审批人；平台资源申请另允许平台管理员/白名单。
func (h *TicketHandler) loadIssueForActor(c *gin.Context, id string) (*store.Issue, error) {
	return h.loadIssueWithClientVisibility(c, id, clientVisibleIssue, nil)
}

func (h *TicketHandler) loadIssueWithClientVisibility(c *gin.Context, id string, visible clientIssueFilter, onHidden func(*store.Issue)) (*store.Issue, error) {
	tid := effectiveListTenantID(h.Store, c)
	it, err := h.Store.GetIssueInTenant(id, tid)
	if err != nil {
		return nil, err
	}
	if it != nil && it.IssueType == store.IssueTypeClientAccessApply {
		return visible(c, it), nil
	}
	if it != nil {
		return it, nil
	}
	raw, err := h.Store.GetIssue(id)
	if err != nil || raw == nil {
		return raw, err
	}
	if raw.IssueType == store.IssueTypeClientAccessApply {
		return visible(c, raw), nil
	}
	if h.actorCanStopIssue(c, raw) {
		return raw, nil
	}
	user := middleware.Username(c)
	if strings.EqualFold(raw.Submitter, user) || strings.EqualFold(raw.AssignedTo, user) {
		return raw, nil
	}
	if raw.IssueType == store.IssueTypeDQL && h.Store.UserCanReviewDQLPhase(raw, user) {
		return raw, nil
	}
	if raw.IssueType == store.IssueTypeResourceApply && h.isPlatformResourceApplyReviewer(c) {
		return raw, nil
	}
	if raw.IssueType == store.IssueTypeDCL && h.canReviewDCLAcrossTenants(c) {
		return raw, nil
	}
	if store.IsCloudIssueType(raw.IssueType) && h.cloudChangeReviewer(c) {
		return raw, nil
	}
	// 仅详情可从同一份快照提取只读信息。这里仍不返回可用于操作的工单。
	if onHidden != nil {
		onHidden(raw)
	}
	return nil, nil
}

// instanceUsableOrRegistered 执行用实例：先按租户可用性，再回退全局登记（授权库工单实例可能不在提交人租户）。
func (h *TicketHandler) instanceUsableOrRegistered(instanceID, tenantID string) (*store.Instance, error) {
	inst, err := h.Store.GetInstanceUsableInTenant(instanceID, tenantID)
	if err != nil || inst != nil {
		return inst, err
	}
	return h.Store.GetInstance(instanceID)
}

func (h *TicketHandler) executeRedisTicket(ctx context.Context, it *store.Issue) error {
	inst, err := h.instanceUsableOrRegistered(it.InstanceID, it.TenantID)
	if err != nil {
		return err
	}
	if inst == nil {
		return h.persistExec(it, &ticketexec.Result{Success: false, Message: "工单实例不存在"})
	}
	if !strings.EqualFold(strings.TrimSpace(inst.DBType), "redis") {
		return h.persistExec(it, &ticketexec.Result{Success: false, Message: "实例类型不是 redis"})
	}
	rules, err := h.Store.GetRedisCommandRules()
	if err != nil {
		return h.persistExec(it, &ticketexec.Result{Success: false, Message: err.Error()})
	}
	cmds, err := rediscmd.ValidCommandsWith(rules, it.SQLContent)
	if err != nil {
		return h.persistExec(it, &ticketexec.Result{Success: false, Message: err.Error()})
	}
	password := ""
	if strings.TrimSpace(inst.Password) != "" {
		plain, decErr := secret.Decrypt(h.Secret, inst.Password)
		if decErr != nil {
			return h.persistExec(it, &ticketexec.Result{Success: false, Message: "解密实例密码失败: " + decErr.Error()})
		}
		password = plain
	}
	host, err := h.resolveTicketDialHost(inst, it.Domain)
	if err != nil {
		return h.persistExec(it, &ticketexec.Result{Success: false, Message: err.Error()})
	}
	opt := redisquery.Options{Username: inst.Username, Password: password, Host: host}
	started := time.Now().UTC().Format(time.RFC3339)
	res := &ticketexec.Result{StartedAt: started, Engine: "redis", Success: true}
	for i, cmd := range cmds {
		if err := ctx.Err(); err != nil {
			return errExecStopped
		}
		cmdStart := time.Now().UTC().Format(time.RFC3339)
		runCtx := redisquery.WithSessionHook(ctx, func(id int64) {
			h.saveProgress(it.ID, &store.ExecProgress{
				CurrentInstance: inst.Name,
				CurrentDB:       it.DBName,
				InstanceID:      inst.ID,
				Host:            host,
				DBType:          inst.DBType,
				Engine:          "redis",
				SessionID:       id,
				StmtIndex:       i + 1,
				StmtTotal:       len(cmds),
			})
		})
		out, execErr := redisquery.ExecuteAllowed(runCtx, inst, opt, it.DBName, cmd, rules)
		cmdEnd := time.Now().UTC().Format(time.RFC3339)
		rec := ticketexec.Record{
			InstanceID: inst.ID, InstanceName: inst.Name, Host: host, DB: it.DBName,
			Port: inst.Port, Username: inst.Username, SQL: cmd,
			StartedAt: cmdStart, EndedAt: cmdEnd, Order: i + 1,
		}
		if execErr != nil {
			if errors.Is(ctx.Err(), context.Canceled) || errors.Is(execErr, context.Canceled) || h.issueStopped(it.ID) {
				return errExecStopped
			}
			rec.Status = "failed"
			rec.ErrorMessage = execErr.Error()
			res.Records = append(res.Records, rec)
			res.Success = false
			res.Message = execErr.Error()
			if len(res.SuccessSQLs) > 0 {
				res.Summary = fmt.Sprintf("部分执行后失败，已成功 %d/%d 条", len(res.SuccessSQLs), len(cmds))
			}
			res.EndedAt = cmdEnd
			return h.persistExec(it, res)
		}
		rec.Status = "success"
		if out != nil {
			rec.AffectedRow = int64(out.RowCount)
		}
		res.Records = append(res.Records, rec)
		res.SuccessSQLs = append(res.SuccessSQLs, ticketexec.SuccSQL{
			Host: host, DB: it.DBName, SQL: cmd, Order: i + 1,
		})
	}
	res.Summary = fmt.Sprintf("成功执行 %d 条 Redis 命令", len(cmds))
	res.EndedAt = time.Now().UTC().Format(time.RFC3339)
	return h.persistExec(it, res)
}

func tagExecRecords(res *ticketexec.Result, instanceID, instanceName string) {
	if res == nil {
		return
	}
	for i := range res.Records {
		if strings.TrimSpace(res.Records[i].InstanceID) == "" {
			res.Records[i].InstanceID = instanceID
		}
		if strings.TrimSpace(res.Records[i].InstanceName) == "" {
			res.Records[i].InstanceName = instanceName
		}
	}
}

func (h *TicketHandler) persistExec(it *store.Issue, res *ticketexec.Result) error {
	if it != nil && h.issueStopped(it.ID) {
		return nil
	}
	status := store.StatusFailed
	if res != nil && res.Success {
		status = store.StatusExecuted
	}
	payload := ticketexec.ToJSON(res)
	if err := h.Store.UpdateIssueExec(it.ID, status, payload); err != nil {
		return err
	}
	if status == store.StatusExecuted && (it.IssueType == store.IssueTypeDDL || it.IssueType == store.IssueTypeDML) {
		_ = h.Store.MarkVersionLand(it.ID, it.CurrentVersionNo)
		if it.IssueType == store.IssueTypeDDL && it.TenantID != "" {
			if err := h.snapshotRelease(it.TenantID, it.ID); err != nil {
				log.Printf("DDL snapshot %s: %v", it.ID, err)
			}
		}
	}
	_ = h.Store.ClearIssueProgress(it.ID)
	it.Status = status
	it.ExecuteResult = payload
	if res != nil {
		it.Exec = res
	}
	if status == store.StatusFailed {
		msg := ""
		if res != nil {
			msg = strings.TrimSpace(res.Message)
			if msg == "" {
				msg = strings.TrimSpace(res.Summary)
			}
		}
		NotifyIssueExecFailedAsync(h.Store, h.Secret, it, msg)
	}
	return nil
}

func reviewGateResult(check sqlcheck.Result) *ticketexec.Result {
	res := &ticketexec.Result{
		Success:   false,
		Message:   "执行前审核规则未通过",
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		EndedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	for _, st := range check.Statements {
		if !strings.EqualFold(st.ErrorLevel, "ERROR") {
			continue
		}
		res.Records = append(res.Records, ticketexec.Record{
			SQL:          st.SQL,
			Status:       "failed",
			ErrorMessage: st.Message,
			Order:        len(res.Records) + 1,
		})
	}
	if len(res.Records) == 0 {
		res.Records = append(res.Records, ticketexec.Record{
			Status: "failed", ErrorMessage: res.Message, Order: 1,
		})
	}
	return res
}

func validateTicketSchedule(c *gin.Context, raw *string) bool {
	value, err := store.NormalizeIssueSchedule(*raw)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return false
	}
	*raw = value
	return true
}

func (h *TicketHandler) Stats(c *gin.Context) {
	st, err := h.Store.IssueStats()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": st})
}

func dashboardFilterFromQuery(c *gin.Context, viewer string) store.DashboardFilter {
	return store.DashboardFilter{
		Q:         c.Query("q"),
		IssueType: firstQuery(c, "issue_type", "type"),
		Status:    c.Query("status"),
		DBType:    c.Query("db_type"),
		IDC:       c.Query("idc"),
		IDCScope:  c.Query("idc_scope"),
		DateFrom:  c.Query("date_from"),
		DateTo:    c.Query("date_to"),
		Viewer:    viewer,
		ViewerID:  middleware.UserID(c),
		TenantID:  middleware.TenantID(c),
	}
}

// canViewPlatformWorkbench 平台管理员 ∪ 超级审核白名单 ∪ dba 租户成员：工作台可看跨租工单数据（不含「我的草稿」）。
func (h *TicketHandler) canViewPlatformWorkbench(c *gin.Context) bool {
	if h == nil || h.Store == nil || c == nil {
		return false
	}
	uid := middleware.UserID(c)
	uname := middleware.Username(c)
	if h.Store.IsPlatformResourceApplyReviewer(uid, uname) {
		return true
	}
	return h.userInDBATenant(uid)
}

// dashboardFilterForWorkbench 特权角色清空 TenantID 以聚合全平台工单；普通用户仍限当前租户。
func (h *TicketHandler) dashboardFilterForWorkbench(c *gin.Context, viewer string) store.DashboardFilter {
	f := dashboardFilterFromQuery(c, viewer)
	if middleware.ClientReviewOnly(c) {
		f.TenantID = ""
		f.IssueType = store.IssueTypeClientAccessApply
	} else if middleware.TicketReviewRole(c, h.Store).CanViewClients() || h.canViewPlatformWorkbench(c) {
		f.TenantID = ""
	}
	return f
}

func firstQuery(c *gin.Context, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(c.Query(k)); v != "" {
			return v
		}
	}
	return ""
}

func (h *TicketHandler) DashboardStats(c *gin.Context) {
	st, err := h.Store.DashboardStats(h.dashboardFilterForWorkbench(c, middleware.Username(c)))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": st})
}

func (h *TicketHandler) Todos(c *gin.Context) {
	page, size := store.ParsePage(c.Query("current"), c.Query("page_size"))
	role := middleware.TicketReviewRole(c, h.Store)
	seeAllWB := role.CanViewClients() || h.canViewPlatformWorkbench(c)
	seeAllRA := seeAllWB || h.isPlatformResourceApplyReviewer(c)
	f := h.dashboardFilterForWorkbench(c, "")
	if (role.CanViewClients() || c.Query("include_client_tracking") == "1") && !middleware.IsPATAuth(c) {
		f.ClientTracking = &store.ClientTodoScope{TenantID: middleware.TenantID(c), ReadOnly: middleware.IsImpersonating(c), Role: role}
	}
	result, err := h.Store.DashboardTodosContext(c.Request.Context(), f, middleware.Username(c), page, size, seeAllRA, seeAllWB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	list := result.List
	if list == nil {
		list = []store.DashboardTodo{}
	}
	names := tenantNameMapContext(c.Request.Context(), h.Store)
	for i := range list {
		if n := names[list[i].TenantID]; n != "" {
			list[i].TenantName = n
		}
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{"pending_count": result.Pending, "list": list, "pagination": gin.H{"total": result.Total, "current": page, "page_size": size}}})
}

func (h *TicketHandler) Activities(c *gin.Context) {
	limit := 20
	if v := strings.TrimSpace(c.Query("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	list, err := h.Store.DashboardActivities(h.dashboardFilterForWorkbench(c, ""), limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if list == nil {
		list = []store.DashboardActivity{}
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{"list": list}})
}
