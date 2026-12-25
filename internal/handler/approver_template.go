package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
)

func (h *TicketHandler) ListApproverTemplates(c *gin.Context) {
	tid := strings.TrimSpace(c.Query("tenant_id"))
	if tid == "" {
		tid = middleware.TenantID(c)
	}
	if tid == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请先选择租户"})
		return
	}
	if tid != middleware.TenantID(c) && !h.canReadForeignApproverTemplates(c) {
		c.JSON(http.StatusForbidden, gin.H{"message": "只能查看本租户的审核人模版"})
		return
	}
	binding := strings.TrimSpace(c.Query("tenant_id")) != ""
	opts := store.ApproverTemplateListOptions{Adoptable: binding && middleware.IsAdminRole(middleware.Role(c))}
	var canConfigureClient bool
	if c.Query("include_global") == "1" {
		page := h.hasTemplateURN(c, store.URNSidebarApproverTemplates)
		if page && !middleware.IsPATAuth(c) && (!binding || h.hasTemplateURN(c, store.URNTenantsEdit)) {
			actor := templateActor(c)
			actor.TemplateEntry = true
			allowed, err := h.Store.CanConfigureClientTemplate(c.Request.Context(), tid, actor)
			// 该权限不可确认时禁用本类型，其他工单仍可按原有权限配置。
			canConfigureClient = err == nil && allowed
		}
		opts.IncludeGlobal = page
		if binding {
			opts.OptionsOnly = true
			opts.IncludeGlobal = page || h.hasTemplateURN(c, store.URNDatabasesEdit) || h.hasTemplateURN(c, store.URNInstancesEdit) || h.hasTemplateURN(c, store.URNTenantsEdit) || h.Store.ResourceOperator(middleware.UserID(c))
		} else if page {
			admin, err := h.Store.UserIsPlatformAdmin(middleware.UserID(c))
			opts.ManageGlobal = err == nil && admin
		}
	}
	list, err := h.Store.ListApproverTemplatesContext(c.Request.Context(), tid, opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if binding || !opts.IncludeGlobal {
		list = filterClientTemplateOptions(list, tid, canConfigureClient)
	}
	c.JSON(http.StatusOK, gin.H{"data": approverTemplateListData(list, opts), "can_manage_global": opts.ManageGlobal, "can_configure_client_apply": canConfigureClient})
}

// 只有模版管理页展示全局默认流程。绑定候选仅包含有权配置的本租户模版。
func filterClientTemplateOptions(list []store.ApproverTemplate, tenantID string, allowed bool) []store.ApproverTemplate {
	out := list[:0]
	for _, t := range list {
		if t.IssueType == store.IssueTypeClientAccessApply && (!allowed || t.Scope != store.ApproverScopeTenant || t.TenantID != tenantID) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func approverTemplateListData(list []store.ApproverTemplate, opts store.ApproverTemplateListOptions) []any {
	data := make([]any, 0, len(list))
	for i := range list {
		t := &list[i]
		if opts.OptionsOnly {
			data = append(data, gin.H{"id": t.ID, "name": t.Name, "issue_type": t.IssueType, "scope": t.Scope, "tenant_id": t.TenantID})
			continue
		}
		if t.IsGlobal() && !opts.ManageGlobal {
			t.CreatedBy, t.AdminCreated, t.Description, t.GlobalUsage = "", false, "", nil
			for j := range t.Stages {
				t.Stages[j].Approvers = nil
			}
		}
		data = append(data, t)
	}
	return data
}

func (h *TicketHandler) hasTemplateURN(c *gin.Context, urn string) bool {
	return hasTemplateURN(c, h.Store, urn)
}

func hasTemplateURN(c *gin.Context, db *store.DB, urn string) bool {
	uid := middleware.UserID(c)
	if uid == "" {
		return false
	}
	if middleware.IsImpersonating(c) || store.IsPlatformURN(urn) {
		ok, err := db.UserHasURN(uid, urn)
		return err == nil && ok
	}
	ok, err := db.UserHasURNInTenant(uid, middleware.TenantID(c), urn)
	return err == nil && ok
}

func (h *TicketHandler) canReadForeignApproverTemplates(c *gin.Context) bool {
	if middleware.IsPrivileged(middleware.Role(c)) {
		return true
	}
	u, err := h.Store.GetUserByUsername(middleware.Username(c))
	if err != nil || u == nil {
		return false
	}
	for _, urn := range []string{store.URNDatabasesEdit, store.URNInstancesEdit, store.URNTenantsEdit, store.URNSidebarApproverTemplates} {
		ok, err := h.Store.UserHasURN(u.ID, urn)
		if err == nil && ok {
			return true
		}
		ok, err = h.Store.UserHasURNInTenant(u.ID, middleware.TenantID(c), urn)
		if err == nil && ok {
			return true
		}
	}
	return false
}

type approverTemplateInput struct {
	Name        string                `json:"name"`
	Description string                `json:"description"`
	IssueType   string                `json:"issue_type"`
	Stages      []store.ApproverStage `json:"stages"`
	Scope       json.RawMessage       `json:"scope"`
}

func approverScope(raw json.RawMessage, cur *store.ApproverTemplate) (string, error) {
	scope := store.ApproverScopeTenant
	if cur != nil {
		scope = cur.Scope
	}
	if len(raw) == 0 {
		return scope, nil
	}
	var requested string
	if err := json.Unmarshal(raw, &requested); err != nil || (requested != store.ApproverScopeTenant && requested != store.ApproverScopeGlobal) {
		return "", errors.New("应用范围只能是租户模版或全局模版")
	}
	if cur != nil && requested != scope {
		return "", errors.New("已有模版不能修改应用范围")
	}
	return requested, nil
}

func (h *TicketHandler) CreateApproverTemplate(c *gin.Context) {
	h.writeApproverTemplate(c, "", false)
}

func (h *TicketHandler) UpdateApproverTemplate(c *gin.Context) {
	h.writeApproverTemplate(c, c.Param("id"), false)
}

func (h *TicketHandler) DeleteApproverTemplate(c *gin.Context) {
	h.writeApproverTemplate(c, c.Param("id"), true)
}

func requireGlobalTemplateAdmin(c *gin.Context, check func(string) (bool, error)) bool {
	admin, err := check(middleware.UserID(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "无法校验平台管理员身份"})
		return false
	}
	if !admin {
		c.JSON(http.StatusForbidden, gin.H{"message": "仅平台管理员可维护全局模版"})
		return false
	}
	return true
}

func (h *TicketHandler) writeApproverTemplate(c *gin.Context, id string, remove bool) {
	tid, ok := requireTenantID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	var cur *store.ApproverTemplate
	var err error
	if id != "" {
		cur, err = h.Store.GetApproverTemplateContext(ctx, id, remove)
		if err != nil {
			c.JSON(500, gin.H{"message": err.Error()})
			return
		}
		if cur == nil || (!cur.IsGlobal() && (cur.Scope != store.ApproverScopeTenant || cur.TenantID != tid)) {
			c.JSON(404, gin.H{"message": "模版不存在"})
			return
		}
	}
	var req approverTemplateInput
	if !remove && c.ShouldBindJSON(&req) != nil {
		c.JSON(400, gin.H{"message": "参数无效"})
		return
	}
	scope, err := approverScope(req.Scope, cur)
	if err != nil {
		c.JSON(400, gin.H{"message": err.Error()})
		return
	}
	if scope == store.ApproverScopeGlobal && !requireGlobalTemplateAdmin(c, h.Store.UserIsPlatformAdmin) {
		return
	}
	var next *store.ApproverTemplate
	if !remove {
		kind, e := store.NormalizeApproverIssueType(req.IssueType)
		if e != nil {
			c.JSON(400, gin.H{"message": e.Error()})
			return
		}
		if kind == "" {
			c.JSON(400, gin.H{"message": "请选择适用工单"})
			return
		}
		next = &store.ApproverTemplate{Name: req.Name, Description: req.Description, IssueType: kind, Stages: req.Stages}
	}
	actor := templateActor(c)
	// 仅在涉及此类模版时核验入口。事务内按锁定记录复核，防止并发改类型绕过检查。
	if scope == store.ApproverScopeTenant && (cur != nil && cur.IssueType == store.IssueTypeClientAccessApply || next != nil && next.IssueType == store.IssueTypeClientAccessApply) {
		actor.TemplateEntry = !middleware.IsPATAuth(c) && h.hasTemplateURN(c, store.URNSidebarApproverTemplates)
		allowed, e := h.Store.CanConfigureClientTemplate(ctx, tid, actor)
		if e != nil {
			c.JSON(500, gin.H{"message": "无法核验客户端访问申请模版权限"})
			return
		}
		if !allowed {
			c.JSON(403, gin.H{"message": store.ErrClientTemplateForbidden.Error()})
			return
		}
	}
	switch {
	case scope == store.ApproverScopeGlobal:
		next, err = h.Store.ChangeGlobalApproverTemplate(ctx, middleware.UserID(c), middleware.Username(c), id, next)
	case id == "":
		next, err = h.Store.CreateTenantApproverTemplateAs(ctx, tid, next, actor)
	default:
		next, err = h.Store.ChangeTenantApproverTemplateAs(ctx, tid, id, next, actor)
	}
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, store.ErrClientTemplateForbidden) {
			status = http.StatusForbidden
		}
		if errors.Is(err, store.ErrApproverTemplateBound) {
			status = http.StatusConflict
		}
		if errors.Is(err, store.ErrApproverTemplateMissing) {
			status = http.StatusNotFound
		}
		c.JSON(status, gin.H{"message": err.Error()})
		return
	}
	if remove {
		c.JSON(200, gin.H{"message": "已删除。库和实例上的审核人名单还在，已提交工单仍按原流程审批", "database_count": cur.DatabaseCount, "instance_count": cur.InstanceCount, "tenant_using": cur.TenantUsing})
		return
	}
	c.JSON(200, gin.H{"data": next})
}

func (h *TicketHandler) ListApproverTemplateUsers(c *gin.Context) {
	list, err := h.Store.ActivePlatformUsers()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	type item struct {
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
	}
	out := make([]item, 0, len(list))
	for _, u := range list {
		out = append(out, item{Username: u.Username, DisplayName: u.DisplayName})
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

func templateActor(c *gin.Context) store.ApproverBindingActor {
	return store.ApproverBindingActor{UserID: middleware.UserID(c), Username: middleware.Username(c), Admin: middleware.IsAdminRole(middleware.Role(c))}
}

func (h *DatabaseHandler) SetApproverTemplate(c *gin.Context) {
	h.writeApproverTemplate(c, false)
}

func (h *DatabaseHandler) BatchApproverTemplate(c *gin.Context) {
	var req struct {
		IDs        []string `json:"ids"`
		TemplateID string   `json:"template_id"`
		IssueType  string   `json:"issue_type"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	ctx := c.Request.Context()
	allowedTenant := effectiveListTenantID(h.Store, c)
	tenantID := ""
	for _, id := range req.IDs {
		db, err := h.Store.GetDatabaseInTenant(strings.TrimSpace(id), allowedTenant)
		if err != nil {
			c.JSON(500, gin.H{"message": err.Error()})
			return
		}
		if db == nil {
			c.JSON(400, gin.H{"message": "库不存在或无权修改"})
			return
		}
		if tenantID != "" && db.TenantID != tenantID {
			c.JSON(400, gin.H{"message": "一次绑定的库必须属于同一个租户"})
			return
		}
		tenantID = db.TenantID
	}
	b := store.ApproverBinding{TemplateID: strings.TrimSpace(req.TemplateID), Batch: true}
	slot, err := store.NormalizeApproverIssueType(req.IssueType)
	if slot == store.IssueTypeClientAccessApply {
		c.JSON(400, gin.H{"message": "客户端访问申请只能按类型绑定在租户上"})
		return
	}
	if b.TemplateID != "" {
		tpl, e := h.Store.GetApproverTemplateContext(ctx, b.TemplateID, false)
		if e != nil {
			c.JSON(500, gin.H{"message": e.Error()})
			return
		}
		if tpl == nil {
			c.JSON(400, gin.H{"message": store.ErrApproverTemplateMissing.Error()})
			return
		}
		slot = tpl.IssueType
	} else if err != nil {
		c.JSON(400, gin.H{"message": "请选择要解除的工单类型"})
		return
	}
	if slot != "" {
		b.WriteByType = true
		b.ByType = map[string]string{slot: b.TemplateID}
	}
	if err := h.Store.SaveApproverBindings(ctx, "tbl_databases", tenantID, req.IDs, b, templateActor(c)); err != nil {
		c.JSON(400, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "已设置审核人模版"})
}

func (h *DatabaseHandler) writeApproverTemplate(c *gin.Context, _ bool) {
	var req store.ApproverBinding
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	db, err := h.Store.GetDatabaseInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if db == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "库不存在"})
		return
	}
	if err := h.Store.SaveApproverBindings(c.Request.Context(), "tbl_databases", db.TenantID, []string{db.ID}, req, templateActor(c)); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "已更新审核人模版"})
}

func (h *InstanceHandler) SetApproverTemplate(c *gin.Context) {
	var req store.ApproverBinding
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	inst, err := h.Store.GetInstanceInTenant(c.Param("id"), effectiveListTenantID(h.Store, c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if inst == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "实例不存在"})
		return
	}
	if err := h.Store.SaveApproverBindings(c.Request.Context(), "tbl_instances", inst.TenantID, []string{inst.ID}, req, templateActor(c)); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "已更新审核人模版"})
}

func (h *TenantHandler) SetApproverTemplate(c *gin.Context) {
	var req store.ApproverBinding
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	tenant, err := h.Store.GetTenant(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if tenant == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "租户不存在"})
		return
	}
	actor := templateActor(c)
	if _, sent := req.ByType[store.IssueTypeClientAccessApply]; sent {
		actor.TemplateEntry = !middleware.IsPATAuth(c) && hasTemplateURN(c, h.Store, store.URNSidebarApproverTemplates)
		if !actor.TemplateEntry {
			c.JSON(http.StatusForbidden, gin.H{"message": store.ErrClientTemplateForbidden.Error()})
			return
		}
	}
	if err := h.Store.SaveApproverBindings(c.Request.Context(), "tbl_tenants", tenant.ID, []string{tenant.ID}, req, actor); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, store.ErrClientTemplateForbidden) {
			status = http.StatusForbidden
		} else if errors.Is(err, store.ErrClientBindingChanged) {
			status = http.StatusConflict
		}
		c.JSON(status, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "已更新审核人模版"})
}
