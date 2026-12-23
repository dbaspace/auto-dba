package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/colmask"
	"auto-dba/internal/dbprobe"
	"auto-dba/internal/middleware"
	"auto-dba/internal/secret"
	"auto-dba/internal/store"
)

var (
	errQueryNotFound   = errors.New("数据库不存在")
	errQueryForbidden  = errors.New("无权限访问该库")
	errQueryNoInstance = errors.New("所属实例不存在")
)

const maxQueryStatements = 3

// browserQueryDeadline 按登记库的读查询超时停语句。不支持库端超时的引擎仍用原来的 25 秒接口等待。
// PAT 不走这里，仍用该用户授权上的语句超时。
func browserQueryDeadline(rec *store.Database, dbType string) (stmt, wait time.Duration, ok bool) {
	if !dbprobe.SupportsStatementTimeout(dbType) {
		return 0, 25 * time.Second, false
	}
	stmt = rec.EffectiveQueryTimeout()
	return stmt, stmt + 5*time.Second, true
}

func (h *DatabaseHandler) resolveVisibleDB(c *gin.Context, id string) (*store.Database, *store.Instance, string, error) {
	rec, acceptedTenant, err := h.lookupQueryDatabase(c, id)
	if err != nil {
		return nil, nil, "", err
	}
	if rec == nil {
		return nil, nil, "", errQueryNotFound
	}
	tenantID := middleware.TenantID(c)
	if middleware.IsPATAuth(c) {
		tenantID = queryInstanceTenant(tenantID, acceptedTenant)
	}
	inst, err := resolveParentInstanceForTenant(h.Store, c, rec, tenantID)
	if err != nil {
		return nil, nil, "", err
	}
	if inst == nil {
		return nil, nil, "", errQueryNoInstance
	}
	password, err := secret.Decrypt(h.Secret, inst.Password)
	if err != nil {
		name := strings.TrimSpace(inst.Name)
		if name == "" {
			name = inst.ID
		}
		return nil, nil, "", fmt.Errorf(
			"实例「%s」密码解密失败（密钥可能已变更）。指定库租户不会改实例密码，请到资源配置→实例中重新填写密码后保存",
			name,
		)
	}
	return rec, inst, password, nil
}

func (h *DatabaseHandler) lookupQueryDatabase(c *gin.Context, id string) (*store.Database, string, error) {
	if platformAdminAuditing(h.Store, c) {
		rec, err := h.Store.GetDatabase(id)
		return rec, "", err
	}
	if middleware.IsPATAuth(c) {
		return h.lookupPATQueryDatabase(c, id)
	}
	tid := middleware.TenantID(c)
	rec, err := h.lookupTenantQueryDatabase(c, id, tid)
	return rec, tid, err
}

// queryInstanceTenant 决定取所属实例时用的租户。
// PAT 已经用某个成员租户放行了库时，用这个租户；否则用请求上的租户。
func queryInstanceTenant(requestTenant, acceptedTenant string) string {
	if t := strings.TrimSpace(acceptedTenant); t != "" {
		return t
	}
	return strings.TrimSpace(requestTenant)
}

func (h *DatabaseHandler) lookupTenantQueryDatabase(c *gin.Context, id, tenantID string) (*store.Database, error) {
	rec, err := h.Store.GetDatabase(id)
	if err != nil || rec == nil {
		return rec, err
	}
	allowed, err := h.Store.BrowserQueryAllowed(rec, tenantID, middleware.UserID(c), middleware.Username(c), middleware.Role(c))
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, errQueryForbidden
	}
	return rec, nil
}

// lookupPATQueryDatabase 在该用户每个生效租户里查找同一条可见性规则。
// 浏览器查询仍走 lookupTenantQueryDatabase，只看当前租户。
func (h *DatabaseHandler) lookupPATQueryDatabase(c *gin.Context, id string) (*store.Database, string, error) {
	ids, err := h.patVisibleTenantIDs(c)
	if err != nil {
		return nil, "", err
	}
	var denied error
	for _, tid := range ids {
		rec, err := h.Store.GetDatabaseVisible(id, tid, middleware.UserID(c))
		if err != nil {
			return nil, "", err
		}
		if rec == nil {
			continue
		}
		if h.queryDatabaseAllowed(c, rec, tid) {
			c.Set(middleware.CtxPATDataTenant, tid)
			return rec, tid, nil
		}
		denied = errQueryForbidden
	}
	if denied != nil {
		return nil, "", denied
	}
	return nil, "", nil
}

// patVisibleTenantIDs 是该用户生效成员租户。授权填了可访问租户时只留这些；没填则全部。
func (h *DatabaseHandler) patVisibleTenantIDs(c *gin.Context) ([]string, error) {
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

func (h *DatabaseHandler) queryDatabaseAllowed(c *gin.Context, rec *store.Database, tenantID string) bool {
	uid := middleware.UserID(c)
	granted, _ := h.Store.HasResourceGrant(tenantID, uid, "database", rec.ID)
	if !granted {
		via, _ := h.Store.DatabaseVisibleViaInstanceAccess(tenantID, uid, rec)
		granted = via
	}
	if granted {
		return true
	}
	viewer := h.Store.ViewerOfInTenant(middleware.Username(c), middleware.Role(c), rec.TenantID)
	return rec.VisibleTo(viewer)
}

func (h *DatabaseHandler) auditSubmittedQuery(c *gin.Context, sql, target, msg string, inst *store.Instance, success bool, rows int, elapsed int64, reqID string) {
	if strings.TrimSpace(sql) == "" {
		return
	}
	it := &store.QueryAudit{
		Kind: "db", Target: target, Statement: sql,
		Success: success, Message: msg, RowCount: rows, ElapsedMS: elapsed,
		ClientRequestID: reqID,
	}
	fillInstanceAudit(it, inst)
	recordQueryAudit(h.Store, c, it)
}

func writeQueryErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, errQueryNotFound), errors.Is(err, errQueryNoInstance):
		c.JSON(http.StatusNotFound, gin.H{"message": err.Error()})
	case errors.Is(err, errQueryForbidden):
		c.JSON(http.StatusForbidden, gin.H{"message": err.Error()})
	default:
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
	}
}

// 限定库名必须在同一实例重新匹配登记库，不能借当前库的权限读取其它业务库。
func (h *DatabaseHandler) browserDBNames(c *gin.Context, rec *store.Database, inst *store.Instance) func(string) bool {
	cache := map[string]bool{rec.DBName: true}
	return func(name string) bool {
		if name == "" || !dbprobe.CrossDBEngine(inst.DBType) || middleware.IsPATAuth(c) || strings.EqualFold(name, "information_schema") {
			return true
		}
		if ok, found := cache[name]; found {
			return ok
		}
		if platformAdminAuditing(h.Store, c) {
			return true
		}
		other, err := h.Store.FindDatabase(inst.ID, name)
		if err != nil || other == nil {
			return false
		}
		ok, err := h.Store.BrowserQueryAllowed(other, middleware.TenantID(c), middleware.UserID(c), middleware.Username(c), middleware.Role(c))
		cache[name] = err == nil && ok
		return cache[name]
	}
}

func (h *DatabaseHandler) ListTables(c *gin.Context) {
	rec, inst, password, err := h.resolveVisibleDB(c, c.Param("id"))
	if err != nil {
		writeQueryErr(c, err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	schema := strings.TrimSpace(c.Query("schema"))
	if !h.browserDBNames(c, rec, inst)(schema) {
		writeQueryErr(c, errQueryForbidden)
		return
	}
	var tables []string
	if schema != "" && !strings.EqualFold(schema, rec.DBName) {
		if !dbprobe.ValidSchemaIdent(schema) {
			c.JSON(http.StatusOK, gin.H{"data": []string{}})
			return
		}
		tables, err = dbprobe.ListTablesInSchema(ctx, inst, password, rec.DBName, schema)
	} else {
		tables, err = dbprobe.ListTables(ctx, inst, password, rec.DBName)
	}
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"data": []string{}, "message": err.Error()})
		return
	}
	if tables == nil {
		tables = []string{}
	}
	c.JSON(http.StatusOK, gin.H{"data": tables})
}

// ListColumns GET /databases/:id/columns?table=
// 查询窗口补全用。先确认库可见，不支持的类型不连库。一张表只发一条字典查询。
func (h *DatabaseHandler) ListColumns(c *gin.Context) {
	raw := strings.TrimSpace(c.Query("table"))
	if raw == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "表名不能为空"})
		return
	}
	schema, table := dbprobe.SplitHintTable(raw)
	if table == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "表名不能为空"})
		return
	}
	rec, inst, password, err := h.resolveVisibleDB(c, c.Param("id"))
	if err != nil {
		writeQueryErr(c, err)
		return
	}
	if !h.browserDBNames(c, rec, inst)(schema) {
		writeQueryErr(c, errQueryForbidden)
		return
	}
	if !dbprobe.HintColumnsSupported(inst.DBType) {
		c.JSON(http.StatusOK, gin.H{"data": gin.H{
			"schema": schema, "table": table, "columns": []dbprobe.HintColumn{},
		}})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	outSchema, cols, err := dbprobe.ListHintColumns(ctx, inst, password, rec.DBName, schema, table)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if cols == nil {
		cols = []dbprobe.HintColumn{}
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{
		"schema": outSchema, "table": table, "columns": cols,
	}})
}

type queryReq struct {
	DatabaseID      string `json:"database_id"`
	SQL             string `json:"sql"`
	Limit           int    `json:"limit"`
	ClientRequestID string `json:"client_request_id"`
}

func (h *DatabaseHandler) Query(c *gin.Context) {
	var req queryReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	req.SQL = strings.TrimSpace(req.SQL)
	reqID := normalizeClientRequestID(req.ClientRequestID)
	stmts, err := dbprobe.SplitReadOnlyStatements(req.SQL, maxQueryStatements)
	if err != nil {
		h.auditSubmittedQuery(c, req.SQL, strings.TrimSpace(req.DatabaseID), err.Error(), nil, false, 0, 0, reqID)
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	var maskCols []string
	if middleware.IsPATAuth(c) {
		maskCols = configuredMaskColumns(h.Store)
		if _, msg, blocked := dbprobe.PATQueryBlocked(stmts); blocked {
			h.auditSubmittedQuery(c, req.SQL, strings.TrimSpace(req.DatabaseID), msg, nil, false, 0, 0, reqID)
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return
		}
		if idx, missing := dbprobe.MissingPATSelectLimit(stmts); missing {
			msg := dbprobe.PATSelectLimitMessage(idx, len(stmts))
			h.auditSubmittedQuery(c, req.SQL, strings.TrimSpace(req.DatabaseID), msg, nil, false, 0, 0, reqID)
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return
		}
		if idx, bad := dbprobe.PATNonZeroOffset(stmts); bad {
			msg := dbprobe.PATOffsetMessage(idx, len(stmts))
			h.auditSubmittedQuery(c, req.SQL, strings.TrimSpace(req.DatabaseID), msg, nil, false, 0, 0, reqID)
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return
		}
		if idx, msg, blocked := colmask.PATSensitiveBlocked(stmts, maskCols); blocked {
			if len(stmts) > 1 {
				msg = fmt.Sprintf("第 %d 条 SQL：%s", idx+1, msg)
			}
			h.auditSubmittedQuery(c, req.SQL, strings.TrimSpace(req.DatabaseID), msg, nil, false, 0, 0, reqID)
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return
		}
	}
	rec, inst, password, err := h.resolveVisibleDB(c, strings.TrimSpace(req.DatabaseID))
	if err != nil {
		h.auditSubmittedQuery(c, req.SQL, strings.TrimSpace(req.DatabaseID), err.Error(), nil, false, 0, 0, reqID)
		writeQueryErr(c, err)
		return
	}
	if middleware.IsPATAuth(c) {
		if _, msg, blocked := dbprobe.PATStarRocksShowOnly(stmts, inst.DBType); blocked {
			h.auditSubmittedQuery(c, req.SQL, rec.DBName, msg, inst, false, 0, 0, reqID)
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return
		}
		if _, msg, blocked := dbprobe.PATForeignDatabase(stmts, inst.DBType, rec.DBName); blocked {
			h.auditSubmittedQuery(c, req.SQL, rec.DBName, msg, inst, false, 0, 0, reqID)
			c.JSON(http.StatusBadRequest, gin.H{"message": msg})
			return
		}
	} else if !dbprobe.BrowserDatabasesAllowed(stmts, inst.DBType, h.browserDBNames(c, rec, inst)) {
		h.auditSubmittedQuery(c, req.SQL, rec.DBName, errQueryForbidden.Error(), inst, false, 0, 0, reqID)
		writeQueryErr(c, errQueryForbidden)
		return
	}
	defLimit, maxLimit := dbprobe.DefaultQueryLimit, dbprobe.MaxQueryLimit
	if h.Store != nil {
		defLimit = h.Store.QueryDefaultLimit()
		maxLimit = h.Store.QueryMaxLimit()
	}
	if middleware.IsPATAuth(c) && h.Store != nil {
		maxLimit = h.Store.PATQueryMaxLimit()
		if defLimit > maxLimit {
			defLimit = maxLimit
		}
	}
	qctx := c.Request.Context()
	wait := 25 * time.Second
	shown := wait
	if middleware.IsPATAuth(c) {
		var grant *store.ClientAccessGrant
		var gerr error
		if h.Store != nil {
			grant, gerr = h.Store.ActiveClientAccessGrantForUser(middleware.UserID(c))
		}
		if gerr != nil {
			h.auditSubmittedQuery(c, req.SQL, rec.DBName, gerr.Error(), inst, false, 0, 0, reqID)
			c.JSON(http.StatusBadRequest, gin.H{"message": gerr.Error()})
			return
		}
		userLimit := grant.EffectiveQueryConcurrency()
		release, ok := acquirePATQuery(middleware.UserID(c), inst.ID, userLimit)
		if !ok {
			h.auditSubmittedQuery(c, req.SQL, rec.DBName, "查询过于频繁", inst, false, 0, 0, reqID)
			c.JSON(http.StatusTooManyRequests, gin.H{"message": "查询过于频繁"})
			return
		}
		defer release()
		if dbprobe.ForcePATReadOnlySession(inst.DBType) {
			qctx = dbprobe.WithReadOnlySession(qctx)
		}
		stmtTimeout := grant.EffectiveQueryTimeout()
		qctx = dbprobe.WithStatementTimeout(qctx, stmtTimeout)
		shown = stmtTimeout
		wait = stmtTimeout + 5*time.Second
	} else {
		if h.Store != nil && h.Store.HardenReadOnlySession() {
			qctx = dbprobe.WithReadOnlySession(qctx)
		}
		if stmt, next, ok := browserQueryDeadline(rec, inst.DBType); ok {
			qctx = dbprobe.WithStatementTimeout(qctx, stmt)
			shown = stmt
			wait = next
		}
	}
	ctx, cancel := context.WithTimeout(qctx, wait)
	defer cancel()

	if reqID != "" {
		rememberPendingQuery(reqID, pendingQuery{
			UserID:       middleware.UserID(c),
			Username:     middleware.Username(c),
			DatabaseID:   rec.ID,
			SQL:          req.SQL,
			Target:       rec.DBName,
			InstanceID:   inst.ID,
			InstanceName: instanceAuditName(inst),
			DBType:       inst.DBType,
		})
		defer forgetPendingQuery(reqID)
	}

	results := make([]*dbprobe.QueryResult, 0, len(stmts))
	totalRows := 0
	var totalMS int64
	for _, stmt := range stmts {
		if middleware.IsPATAuth(c) && len(maskCols) > 0 {
			if _, need := colmask.PATNeedsColumnProbe([]string{stmt}); need {
				probeSQL, ok := dbprobe.RewriteTailLimit(stmt, 1)
				if !ok {
					msg := dbprobe.PATSelectLimitMessage(0, 1)
					h.auditSubmittedQuery(c, req.SQL, rec.DBName, msg, inst, false, 0, 0, reqID)
					writeQueryJSON(c, http.StatusBadRequest, gin.H{"message": msg})
					return
				}
				probed, qerr := dbprobe.ExecQuery(ctx, inst, password, rec.DBName, probeSQL, 1)
				if qerr != nil {
					msg := explainQueryErr(qerr, shown)
					if respondInteractiveQueryErr(c, qerr) {
						h.auditSubmittedQuery(c, req.SQL, rec.DBName, "查询已终止", inst, false, 0, 0, reqID)
						return
					}
					h.auditSubmittedQuery(c, req.SQL, rec.DBName, msg, inst, false, 0, 0, reqID)
					writeQueryJSON(c, http.StatusBadRequest, gin.H{"message": msg})
					return
				}
				var probeCols []string
				if probed != nil {
					probeCols = probed.Columns
				}
				if hits := colmask.HitMaskColumns(probeCols, maskCols); len(hits) > 0 {
					msg := colmask.SensitiveColumnMessage(hits)
					h.auditSubmittedQuery(c, req.SQL, rec.DBName, msg, inst, false, 0, 0, reqID)
					writeQueryJSON(c, http.StatusBadRequest, gin.H{"message": msg})
					return
				}
			}
		}
		ens := dbprobe.EnsureQueryLimit(stmt, defLimit, maxLimit)
		res, qerr := dbprobe.ExecQuery(ctx, inst, password, rec.DBName, ens.SQL, ens.AppliedLimit)
		if qerr != nil {
			msg := explainQueryErr(qerr, shown)
			if respondInteractiveQueryErr(c, qerr) {
				h.auditSubmittedQuery(c, req.SQL, rec.DBName, "查询已终止", inst, false, 0, 0, reqID)
				return
			}
			h.auditSubmittedQuery(c, req.SQL, rec.DBName, msg, inst, false, 0, 0, reqID)
			writeQueryJSON(c, http.StatusBadRequest, gin.H{"message": msg})
			return
		}
		if res == nil {
			res = &dbprobe.QueryResult{Columns: []string{}, Rows: [][]any{}}
		}
		res.Limit = ens.MaxLimit
		res.AppliedLimit = ens.AppliedLimit
		res.ValidSQL = ens.SQL
		if len(res.Rows) >= ens.AppliedLimit {
			res.Truncated = true
		}
		// 查询结果列脱敏（全局参数配置的列名）
		applyQueryDataMask(h.Store, res)
		results = append(results, res)
		totalRows += len(res.Rows)
		totalMS += res.ElapsedMS
	}

	primary := results[0]
	h.auditSubmittedQuery(c, req.SQL, rec.DBName, "", inst, true, totalRows, totalMS, reqID)

	payload := gin.H{"data": primary}
	if len(results) > 1 {
		payload["results"] = results
	}
	writeQueryJSON(c, http.StatusOK, payload)
}

type tableInfoReq struct {
	DatabaseID string `json:"database_id"`
	SQL        string `json:"sql"`
}

// TableInfo 解析 SQL 中 FROM 后第一个表并返回字段列表与建表 SQL。
func (h *DatabaseHandler) TableInfo(c *gin.Context) {
	var req tableInfoReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	schema, table, err := dbprobe.FirstTableFromSQL(req.SQL)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	rec, inst, password, err := h.resolveVisibleDB(c, strings.TrimSpace(req.DatabaseID))
	if err != nil {
		writeQueryErr(c, err)
		return
	}
	if !h.browserDBNames(c, rec, inst)(schema) {
		writeQueryErr(c, errQueryForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	info, err := dbprobe.DescribeTable(ctx, inst, password, rec.DBName, schema, table)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": info})
}
