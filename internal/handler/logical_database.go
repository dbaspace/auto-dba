package handler

import (
	"auto-dba/internal/cdc"
	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
	"slices"
	"strings"
)

type logicalScope struct {
	platform bool
	Tenant   string `json:"tenant"`
	Write    bool   `json:"write"`
	Global   bool   `json:"global"`
}

// Resolve the authenticated session first. Impersonation is always scoped to
// the working tenant, including for platform administrators.
func (h *TicketHandler) logicalAccess(c *gin.Context) (logicalScope, bool) {
	uid, tid := middleware.UserID(c), middleware.TenantID(c)
	scope := logicalScope{Tenant: tid}
	fail := func(code int, msg string) (logicalScope, bool) {
		c.JSON(code, gin.H{"message": msg})
		return logicalScope{}, false
	}
	if uid == "" {
		return fail(403, "无法识别当前用户")
	}
	platform, err := h.Store.UserIsPlatformAdmin(uid)
	if err != nil {
		return fail(500, "查询平台管理权限失败")
	}
	impersonating := middleware.IsImpersonating(c)
	if impersonating && !platform {
		return fail(403, "无效的租户模式会话")
	}
	scope.Global = !impersonating && (platform || h.canViewPlatformWorkbench(c))
	target := strings.TrimSpace(c.Query("tenant"))
	if target != "" && target != tid {
		if !scope.Global {
			return fail(403, "不能跨租户访问逻辑库")
		}
		scope.Tenant = target
	}
	if scope.Tenant == "" {
		return fail(400, "请先选择工作租户")
	}
	scope.platform = platform
	scope.Write = platform
	if !platform && scope.Tenant == tid {
		scope.Write, err = h.Store.UserIsTenantAdmin(uid, tid)
		if err != nil {
			return fail(500, "查询租户管理权限失败")
		}
	}
	if !scope.Global && !scope.Write {
		return fail(403, "当前账号没有逻辑库查看权限")
	}
	if c.Request.Method != "GET" && !scope.Write {
		return fail(403, "当前账号仅可查看该租户的逻辑库")
	}
	return scope, true
}

func (h *TicketHandler) LogicalDatabases(c *gin.Context) {
	scope, ok := h.logicalAccess(c)
	if !ok {
		return
	}
	tid := scope.Tenant
	fail := func() { c.JSON(500, gin.H{"message": "读取逻辑库配置失败"}) }
	if c.Query("access") == "1" && c.Request.Method == "GET" {
		c.JSON(200, scope)
		return
	}
	tenant, err := h.Store.GetTenant(tid)
	if err != nil {
		fail()
		return
	}
	if tenant == nil || tenant.Status != store.TenantStatusActive {
		c.JSON(403, gin.H{"message": "目标租户不可用"})
		return
	}
	var options []gin.H
	if c.Request.Method == "GET" && scope.Global {
		tenants, err := h.Store.ListTenants()
		if err != nil {
			fail()
			return
		}
		service := c.Query("service")
		authorized := map[string]bool{}
		if service != "" {
			authorized, err = h.Store.ActiveServiceTenantIDs(service)
			if err != nil {
				fail()
				return
			}
		}
		for _, t := range tenants {
			if t.Status == store.TenantStatusActive && (service == "" || authorized[t.ID]) {
				options = append(options, gin.H{"value": t.ID, "label": t.Name})
			}
		}
		if service != "" && !authorized[tid] && c.Query("tenant") == "" && len(options) > 0 {
			tid = options[0]["value"].(string)
			scope.Tenant = tid
			scope.Write = scope.platform
		}
	}
	databases, err := h.Store.ReleaseDatabases(tid)
	if err != nil {
		fail()
		return
	}
	var ids []string
	for _, db := range databases {
		ids = append(ids, db.InstanceID)
	}
	insts, err := h.Store.GetInstancesByIDsPageContext(c.Request.Context(), ids)
	if err != nil {
		fail()
		return
	}
	targets := []releaseTarget{}
	for _, db := range databases {
		if inst := insts[db.InstanceID]; inst != nil {
			targets = append(targets, releaseTarget{ID: db.ID, DB: db.DBName, Name: inst.Name, Instance: inst.ID, Engine: strings.ToLower(inst.DBType), Env: inst.IDC})
		}
	}
	services, err := h.Store.ListActiveGrantedBizServices(tid)
	if err != nil {
		fail()
		return
	}
	if id := c.Query("service"); id != "" && !slices.ContainsFunc(services, func(s store.BizService) bool { return s.ID == id }) {
		c.JSON(400, gin.H{"message": "所选服务未授权给目标租户或已停用，请先核对服务授权"})
		return
	}
	if c.Request.Method == "GET" {
		logical, err := h.Store.LogicalDatabases(tid)
		if err != nil {
			fail()
			return
		}
		strict, err := h.Store.StrictDDLBindings(tid)
		if err != nil {
			fail()
			return
		}
		c.JSON(200, gin.H{"data": logical, "targets": targets, "services": services, "strict": strict, "scope": scope, "tenants": options})
		return
	}
	var req struct {
		store.LogicalDatabase
		Action string                     `json:"action"`
		Strict bool                       `json:"strict"`
		Edits  []store.LogicalServiceEdit `json:"edits"`
	}
	if c.ShouldBindJSON(&req) != nil {
		c.JSON(400, gin.H{"message": "参数错误"})
		return
	}
	l := req.LogicalDatabase
	if l.Tenant != "" && l.Tenant != tid {
		c.JSON(403, gin.H{"message": "提交租户与工作租户不一致"})
		return
	}
	l.Tenant = tid
	if l.ID != "" {
		groups, err := h.Store.LogicalDatabases(tid)
		if err != nil {
			fail()
			return
		}
		if !slices.ContainsFunc(groups, func(g store.LogicalDatabase) bool { return g.ID == l.ID }) {
			c.JSON(403, gin.H{"message": "逻辑库不属于目标租户"})
			return
		}
	}
	l.Name = strings.TrimSpace(l.Name)
	switch req.Action {
	case "service":
		id := c.Query("service")
		if id == "" || len(req.Edits) == 0 {
			c.JSON(400, gin.H{"message": "请选择服务和逻辑库"})
			return
		}
		slices.SortFunc(req.Edits, func(a, b store.LogicalServiceEdit) int { return strings.Compare(a.ID, b.ID) })
		if err := h.Store.EditLogicalService(tid, id, middleware.Username(c), req.Edits); err != nil {
			c.JSON(409, gin.H{"message": "逻辑库已变化或不属于当前租户，请刷新后重试"})
			return
		}
		c.JSON(200, gin.H{"ok": true})
		return
	case "policy":
		l = store.LogicalDatabase{Tenant: tid}
	case "delete":
		if l.ID == "" {
			c.JSON(400, gin.H{"message": "请选择逻辑库"})
			return
		}
	case "save":
		if l.Name == "" || len(l.Name) > 160 || len(l.Members) == 0 {
			c.JSON(400, gin.H{"message": "请填写名称并选择已登记库"})
			return
		}
		for _, id := range l.Members {
			if !slices.ContainsFunc(targets, func(t releaseTarget) bool { return id == t.ID && t.Engine == l.Engine }) {
				c.JSON(400, gin.H{"message": "数据库类型或所属租户不符"})
				return
			}
		}
		for _, id := range l.Services {
			if !slices.ContainsFunc(services, func(s store.BizService) bool { return s.ID == id }) {
				c.JSON(400, gin.H{"message": "服务已失效或未授权"})
				return
			}
		}
	default:
		c.JSON(400, gin.H{"message": "无效操作"})
		return
	}
	if err = h.Store.SaveLogicalDatabase(l, req.Action, middleware.Username(c), req.Strict); err != nil {
		c.JSON(409, gin.H{"message": "配置冲突，请刷新并核对名称及物理库是否已绑定"})
		return
	}
	c.JSON(200, gin.H{"ok": true})
}

// A recommendation must apply to every selected registered target.
func (h *TicketHandler) ddlBindings(owner string, req ticketSubmitReq) ([]string, bool, error) {
	strict, err := h.Store.StrictDDLBindings(owner)
	if err != nil {
		return nil, false, err
	}
	logical, err := h.Store.LogicalDatabases(owner)
	if err != nil || len(logical) == 0 {
		return nil, strict, err
	}
	dbs, err := h.Store.ReleaseDatabases(owner)
	if err != nil {
		return nil, strict, err
	}
	byID := map[string][]string{}
	for _, l := range logical {
		for _, id := range l.Members {
			byID[id] = l.Services
		}
	}
	prefix := ddlShardDBPrefix(req.NeedRollback)
	var ids []string
	first := true
	for _, inst := range ddlDataSourceIDs(req.NeedRollback, req.InstanceID) {
		found := false
		for _, db := range dbs {
			if db.InstanceID != inst || (prefix == "" && db.DBName != req.DBName) || (prefix != "" && !cdc.MatchNumericShardName(db.DBName, prefix)) {
				continue
			}
			found = true
			if first {
				ids = slices.Clone(byID[db.ID])
				first = false
			} else {
				ids = slices.DeleteFunc(ids, func(id string) bool { return !slices.Contains(byID[db.ID], id) })
			}
		}
		if !found {
			return nil, strict, nil
		}
	}
	return ids, strict, nil
}
func boundServices(value string, allowed []string) bool {
	ids := ddlsvc.SplitServiceIDs(value)
	return len(ids) > 0 && !slices.ContainsFunc(ids, func(id string) bool { return !slices.Contains(allowed, id) })
}

// Explicit per-source mappings take precedence. Never fall through to a
// same-name database in another logical group when production is empty.
func (b *boardIndex) applyLogical(rows []releaseSide, logical []store.LogicalDatabase, other []releaseTarget) {
	byMember := map[string]*store.LogicalDatabase{}
	for i, l := range logical {
		for _, id := range l.Members {
			byMember[id] = &logical[i]
		}
	}
	b.logical = map[string][]string{}
	type key struct{ tenant, engine, instance, name string }
	sources := map[key]*store.LogicalDatabase{}
	for _, db := range other {
		if l := byMember[db.ID]; l != nil && l.Tenant == db.Tenant && l.Engine == db.Engine {
			sources[key{db.Tenant, db.Engine, db.Instance, db.DB}] = l
		}
	}
	production := map[string][]string{}
	for _, db := range b.targets {
		if l := byMember[db.ID]; l != nil && l.Tenant == db.Tenant && l.Engine == db.Engine {
			production[l.ID] = append(production[l.ID], db.ID)
		}
	}
	for _, s := range rows {
		l := sources[key{s.issue.TenantID, s.engine, s.issue.InstanceID, s.issue.DBName}]
		if l != nil && len(b.mappings[mapKey(s)]) == 0 {
			b.logical[mapKey(s)] = production[l.ID]
		}
	}
}

// Only annotate already visible database rows, with services granted to this tenant.
func (h *TicketHandler) visibleDDLBindings(tenant string, list []store.Database) (map[string][]ddlServiceOption, error) {
	out := map[string][]ddlServiceOption{}
	if tenant == "" || len(list) == 0 {
		return out, nil
	}
	links, err := h.Store.LogicalDatabases(tenant)
	if err != nil || len(links) == 0 {
		return out, err
	}
	options, err := h.Store.ListActiveGrantedBizServices(tenant)
	if err != nil {
		return nil, err
	}
	visible := map[string]bool{}
	for _, db := range list {
		visible[db.ID] = true
	}
	for _, l := range links {
		for _, id := range l.Members {
			if !visible[id] {
				continue
			}
			for _, s := range options {
				if slices.Contains(l.Services, s.ID) {
					out[id] = append(out[id], ddlServiceOption{ID: s.ID, Name: s.Name})
				}
			}
		}
	}
	return out, nil
}
