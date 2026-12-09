package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/config"
	"auto-dba/internal/dbmig"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
)

// 仅测试替换目录、建任务和后台采集。生产环境保持为空。
var (
	patCompareCatalogHook func(*gin.Context) ([]dbmig.CompareCatalogDB, error)
	patCompareCreateHook  func(*store.SchemaCompareTask) error
	patCompareStartHook   func(string)
	patCompareAuditHook   func(*store.QueryAudit)
)

type patCompareReq struct {
	Left   string   `json:"left"`
	Right  string   `json:"right"`
	Schema string   `json:"schema"`
	Tables []string `json:"tables"`
}

type patCompareOptions struct {
	PAT         bool     `json:"pat"`
	GroupShards bool     `json:"group_shards"`
	LeftLabel   string   `json:"left_label"`
	RightLabel  string   `json:"right_label"`
	Filters     []string `json:"filters"`
	Schema      string   `json:"schema"`
}

// PATSchemaCompareCreate POST /api/v1/query/schema-compare
// 两侧都必须在该用户的查询目录里。信息不完整时只返回用法，不建任务。
func (h *MigrationHandler) PATSchemaCompareCreate(c *gin.Context) {
	var req patCompareReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": dbmig.CompareUsageText(false)})
		return
	}
	req.Left = strings.TrimSpace(req.Left)
	req.Right = strings.TrimSpace(req.Right)
	withTables := len(cleanCompareFilters(req.Tables)) > 0
	if req.Left == "" || req.Right == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": dbmig.CompareUsageText(withTables)})
		return
	}
	if h == nil || (h.Store == nil && patCompareCreateHook == nil) {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "对比不可用"})
		return
	}
	entries, err := h.loadCompareCatalog(c)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	left, msg, ok := dbmig.ResolveCompareSide(entries, req.Left)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"message": msg})
		return
	}
	right, msg, ok := dbmig.ResolveCompareSide(entries, req.Right)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"message": msg})
		return
	}
	family, ok := dbmig.SameEngineFamily(left.Entry.DBType, right.Entry.DBType)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"message": dbmig.EngineFamilyMessage()})
		return
	}
	engine := family
	schema := strings.TrimSpace(req.Schema)
	if engine == "postgres" && schema == "" {
		schema = "public"
	}
	if engine != "postgres" {
		schema = ""
	}
	tenantID := strings.TrimSpace(left.Entry.TenantID)
	if tenantID == "" && h.Store != nil {
		if rec, err := h.Store.GetDatabase(left.Entry.ID); err == nil && rec != nil {
			tenantID = rec.TenantID
		}
	}
	opts := patCompareOptions{
		PAT: true, GroupShards: true,
		LeftLabel: left.Label, RightLabel: right.Label,
		Filters: cleanCompareFilters(req.Tables), Schema: schema,
	}
	rawOpts, _ := json.Marshal(opts)
	t := &store.SchemaCompareTask{
		Status:          store.StatusPending,
		TenantID:        tenantID,
		LeftInstanceID:  left.Entry.InstanceID,
		RightInstanceID: right.Entry.InstanceID,
		LeftDB:          left.Entry.DBName,
		RightDB:         right.Entry.DBName,
		LeftSchema:      schema,
		RightSchema:     schema,
		Tables:          opts.Filters,
		Engine:          engine,
		CreatedBy:       middleware.Username(c),
		ProgressMessage: "排队中",
		OptionsJSON:     string(rawOpts),
	}
	if t.LeftSchema == "" {
		t.LeftSchema = "public"
	}
	if t.RightSchema == "" {
		t.RightSchema = "public"
	}
	if err := h.insertPATCompareTask(t); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	h.recordPATCompareCreated(c, left.Label, right.Label)
	h.startPATCompare(t.ID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "data": gin.H{"id": t.ID, "status": t.Status}, "message": "任务已创建"})
}

func (h *MigrationHandler) loadCompareCatalog(c *gin.Context) ([]dbmig.CompareCatalogDB, error) {
	if patCompareCatalogHook != nil {
		return patCompareCatalogHook(c)
	}
	return h.compareCatalog(c)
}

func (h *MigrationHandler) insertPATCompareTask(t *store.SchemaCompareTask) error {
	if patCompareCreateHook != nil {
		return patCompareCreateHook(t)
	}
	return h.Store.CreateSchemaCompareTask(t)
}

func (h *MigrationHandler) startPATCompare(taskID string) {
	if patCompareStartHook != nil {
		patCompareStartHook(taskID)
		return
	}
	go h.runPATSchemaCompare(taskID)
}

func patCompareCreatedAudit(leftLabel, rightLabel string) *store.QueryAudit {
	return &store.QueryAudit{
		Kind:      "schema_compare",
		Statement: fmt.Sprintf("表结构比较 %s 与 %s", strings.TrimSpace(leftLabel), strings.TrimSpace(rightLabel)),
		Success:   true,
		Message:   "任务已创建",
	}
}

func (h *MigrationHandler) recordPATCompareCreated(c *gin.Context, leftLabel, rightLabel string) {
	it := patCompareCreatedAudit(leftLabel, rightLabel)
	if patCompareAuditHook != nil {
		patCompareAuditHook(it)
	}
	recordQueryAudit(h.Store, c, it)
}

// PATSchemaCompareGet GET /api/v1/query/schema-compare/:id
// 只返回当前用户自己创建的 PAT 对比任务。
func (h *MigrationHandler) PATSchemaCompareGet(c *gin.Context) {
	if h == nil || h.Store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "对比不可用"})
		return
	}
	t, err := h.Store.GetSchemaCompareTask(c.Param("id"), true)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if t == nil || strings.TrimSpace(t.CreatedBy) != middleware.Username(c) || !patCompareTask(t.OptionsJSON) {
		c.JSON(http.StatusNotFound, gin.H{"message": "任务不存在"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": t})
}

func patCompareTask(raw string) bool {
	opts := decodePATCompareOptions(raw)
	return opts.PAT
}

func decodePATCompareOptions(raw string) patCompareOptions {
	var opts patCompareOptions
	if strings.TrimSpace(raw) == "" {
		return opts
	}
	_ = json.Unmarshal([]byte(raw), &opts)
	return opts
}

func cleanCompareFilters(in []string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		k := strings.ToLower(s)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, s)
	}
	return out
}

func (h *MigrationHandler) compareCatalog(c *gin.Context) ([]dbmig.CompareCatalogDB, error) {
	var dbs []store.QueryCatalogDB
	var insts []store.QueryCatalogInstance
	var err error
	if middleware.IsPATAuth(c) {
		ids, terr := h.patCompareTenantIDs(c)
		if terr != nil {
			return nil, terr
		}
		dbs, insts, err = h.Store.ListQueryCatalogForTenants(ids, middleware.UserID(c), middleware.Username(c), middleware.Role(c))
	} else {
		dbs, insts, err = h.Store.ListQueryCatalog(middleware.TenantID(c), middleware.UserID(c), middleware.Username(c), middleware.Role(c))
	}
	if err != nil {
		return nil, err
	}
	instByID := map[string]store.QueryCatalogInstance{}
	var known []string
	for _, inst := range insts {
		instByID[inst.ID] = inst
		if strings.TrimSpace(inst.IDC) != "" {
			known = append(known, inst.IDC)
		}
	}
	var configured []config.TicketEnvGroup
	if h.Cfg != nil {
		configured = h.Cfg.Ticket.EnvGroups
	} else if live := config.Live(); live != nil {
		configured = live.Ticket.EnvGroups
	}
	resolved := ticketenv.Resolve(configured, known)
	labelOf := map[string]string{}
	for _, g := range resolved.Groups {
		for _, code := range g.Codes {
			labelOf[strings.ToLower(strings.TrimSpace(code))] = g.Label
		}
	}
	out := make([]dbmig.CompareCatalogDB, 0, len(dbs))
	for _, db := range dbs {
		inst := instByID[db.InstanceID]
		label := labelOf[strings.ToLower(strings.TrimSpace(inst.IDC))]
		if label == "" {
			label = strings.TrimSpace(inst.IDC)
		}
		quals := []string{}
		if label != "" {
			quals = append(quals, label)
		}
		if inst.IDC != "" {
			quals = append(quals, inst.IDC)
		}
		quals = append(quals, db.Domains...)
		out = append(out, dbmig.CompareCatalogDB{
			ID: db.ID, DBName: db.DBName, InstanceID: db.InstanceID,
			IDC: inst.IDC, DBType: inst.DBType, EnvLabel: label,
			Domains: append([]string{}, db.Domains...), Qualifiers: quals,
		})
	}
	return out, nil
}

func (h *MigrationHandler) patCompareTenantIDs(c *gin.Context) ([]string, error) {
	tenants, err := h.Store.ListUserTenants(middleware.UserID(c))
	if err != nil {
		return nil, err
	}
	ids := store.MemberTenantIDs(tenants, middleware.TenantID(c))
	grant, err := h.Store.ActiveClientAccessGrantForUser(middleware.UserID(c))
	if err != nil {
		return nil, err
	}
	return store.FilterAllowedTenants(ids, grant.AllowedTenantIDs()), nil
}
