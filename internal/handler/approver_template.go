package handler

import (
	"errors"
	"fmt"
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
	var list []store.ApproverTemplate
	var err error
	if strings.TrimSpace(c.Query("tenant_id")) != "" && middleware.IsAdminRole(middleware.Role(c)) {
		list, err = h.Store.ListApproverTemplatesForAdopt(tid)
	} else {
		list, err = h.Store.ListApproverTemplates(tid)
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": list})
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

func (h *TicketHandler) CreateApproverTemplate(c *gin.Context) {
	var req struct {
		Name        string                `json:"name"`
		Description string                `json:"description"`
		IssueType   string                `json:"issue_type"`
		Stages      []store.ApproverStage `json:"stages"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	tid := middleware.TenantID(c)
	if tid == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请先选择租户"})
		return
	}
	issueType, err := store.NormalizeApproverIssueType(req.IssueType)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if issueType == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择适用工单"})
		return
	}
	if issueType == store.IssueTypeCloudApply && len(req.Stages) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "云资产申请至少要有一级审核"})
		return
	}
	it, err := h.Store.CreateApproverTemplate(tid, req.Name, req.Description, issueType, req.Stages, middleware.Username(c), middleware.IsAdminRole(middleware.Role(c)))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": it})
}

func (h *TicketHandler) UpdateApproverTemplate(c *gin.Context) {
	var req struct {
		Name        string                `json:"name"`
		Description string                `json:"description"`
		IssueType   string                `json:"issue_type"`
		Stages      []store.ApproverStage `json:"stages"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数无效"})
		return
	}
	issueType, err := store.NormalizeApproverIssueType(req.IssueType)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if issueType == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择适用工单"})
		return
	}
	if issueType == store.IssueTypeCloudApply && len(req.Stages) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "云资产申请至少要有一级审核"})
		return
	}
	it, err := h.Store.UpdateApproverTemplate(c.Param("id"), middleware.TenantID(c), req.Name, req.Description, issueType, req.Stages)
	if err != nil {
		status := http.StatusBadRequest
		if err.Error() == "模版不存在" {
			status = http.StatusNotFound
		}
		c.JSON(status, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": it})
}

func (h *TicketHandler) DeleteApproverTemplate(c *gin.Context) {
	cur, err := h.Store.GetApproverTemplate(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if cur == nil || cur.TenantID != middleware.TenantID(c) {
		c.JSON(http.StatusNotFound, gin.H{"message": "模版不存在"})
		return
	}
	if err := h.Store.DeleteApproverTemplate(cur.ID, cur.TenantID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"message":        "已删除。库和实例上的审核人名单还在，已提交工单仍按原流程审批",
		"database_count": cur.DatabaseCount,
		"instance_count": cur.InstanceCount,
		"tenant_using":   cur.TenantUsing,
	})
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

type templateBindActor struct {
	Username string
	Admin    bool
}

func templateActor(c *gin.Context) templateBindActor {
	return templateBindActor{Username: middleware.Username(c), Admin: middleware.IsAdminRole(middleware.Role(c))}
}

// adoptTemplates 先核对这一次要绑的全部模版，再改归属。清空的 id 不改归属。
func (h *TicketHandler) adoptTemplates(resourceTenant string, templateIDs []string, actor templateBindActor) error {
	if h == nil || h.Store == nil {
		return errors.New("存储不可用")
	}
	resourceTenant = strings.TrimSpace(resourceTenant)
	seen := map[string]struct{}{}
	type move struct {
		id   string
		fill bool
	}
	var moves []move
	for _, raw := range templateIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		tpl, err := h.Store.GetApproverTemplate(id)
		if err != nil {
			return err
		}
		if tpl == nil {
			return errTemplateMissing
		}
		if strings.TrimSpace(tpl.TenantID) == resourceTenant {
			continue
		}
		if resourceTenant == "" || !actor.Admin || (!tpl.AdminCreated && strings.TrimSpace(tpl.CreatedBy) != "") {
			return errTemplateTenant
		}
		taken, err := h.Store.ApproverTemplateNameTaken(resourceTenant, tpl.Name, tpl.ID)
		if err != nil {
			return err
		}
		if taken {
			return fmt.Errorf("目标租户已有同名模版「%s」", tpl.Name)
		}
		outside, err := h.Store.ApproverTemplateBoundOutside(tpl.ID, resourceTenant)
		if err != nil {
			return err
		}
		if outside {
			return errors.New("这份模版已绑在其它租户，请先解开再改归属")
		}
		moves = append(moves, move{id: tpl.ID, fill: strings.TrimSpace(tpl.CreatedBy) == ""})
	}
	for _, item := range moves {
		if err := h.Store.AdoptApproverTemplate(item.id, resourceTenant, actor.Username, item.fill); err != nil {
			return err
		}
	}
	return nil
}

var (
	errTemplateMissing = errors.New("审核人模版不存在")
	errTemplateTenant  = errors.New("模版必须属于该资源所在的租户")
)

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
	if middleware.IsImpersonating(c) && !platformAdminAuditing(h.Store, c) {
		for _, id := range req.IDs {
			if !h.Store.OwnsGrantResource(middleware.TenantID(c), "database", id) {
				c.JSON(403, gin.H{"message": "只能修改当前租户的库"})
				return
			}
		}
	}
	th := &TicketHandler{Store: h.Store}
	slot := strings.ToLower(strings.TrimSpace(req.IssueType))
	if strings.TrimSpace(req.TemplateID) != "" {
		tpl, err := h.Store.GetApproverTemplate(req.TemplateID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		if tpl == nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": errTemplateMissing.Error()})
			return
		}
		slot = strings.ToLower(strings.TrimSpace(tpl.IssueType))
	} else if slot != "" {
		normalized, err := store.NormalizeApproverIssueType(slot)
		if err != nil || normalized == "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": "请选择要解除的工单类型"})
			return
		}
		slot = normalized
	}
	if strings.TrimSpace(req.TemplateID) != "" {
		tenantID := ""
		seen := 0
		for _, id := range req.IDs {
			db, err := h.Store.GetDatabase(strings.TrimSpace(id))
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
				return
			}
			if db == nil {
				c.JSON(http.StatusBadRequest, gin.H{"message": "库不存在"})
				return
			}
			tid := strings.TrimSpace(db.TenantID)
			if seen == 0 {
				tenantID = tid
			} else if tid != tenantID {
				c.JSON(http.StatusBadRequest, gin.H{"message": "一次绑定的库必须属于同一个租户"})
				return
			}
			seen++
		}
		if seen == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"message": "库不存在"})
			return
		}
		if err := th.adoptTemplates(tenantID, []string{req.TemplateID}, templateActor(c)); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
	}
	if err := h.Store.BatchSetDatabaseApproverTemplate(req.IDs, req.TemplateID, slot); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "已设置审核人模版"})
}

func (h *DatabaseHandler) writeApproverTemplate(c *gin.Context, _ bool) {
	var req approverBindReq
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
	if err := saveApproverBinding(h.Store, "tbl_databases", db.ID, db.TenantID, req, templateActor(c)); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "已更新审核人模版"})
}

func (h *InstanceHandler) SetApproverTemplate(c *gin.Context) {
	var req approverBindReq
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
	if err := saveApproverBinding(h.Store, "tbl_instances", inst.ID, inst.TenantID, req, templateActor(c)); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "已更新审核人模版"})
}

func (h *TenantHandler) SetApproverTemplate(c *gin.Context) {
	var req approverBindReq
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
	if err := saveApproverBinding(h.Store, "tbl_tenants", tenant.ID, tenant.ID, req, templateActor(c)); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "已更新审核人模版"})
}

type approverBindReq struct {
	TemplateID  string            `json:"template_id"`
	ByType      map[string]string `json:"by_type"`
	WriteByType bool              `json:"write_by_type"`
}

func saveApproverBinding(db *store.DB, table, id, tenantID string, req approverBindReq, actor templateBindActor) error {
	th := &TicketHandler{Store: db}
	ids := []string{req.TemplateID}
	if req.WriteByType {
		for _, templateID := range req.ByType {
			ids = append(ids, templateID)
		}
	}
	if err := th.adoptTemplates(tenantID, ids, actor); err != nil {
		return err
	}
	if err := db.SetApproverTemplateColumn(table, id, req.TemplateID); err != nil {
		return err
	}
	if !req.WriteByType {
		return nil
	}
	return db.SetApproverTemplateByType(table, id, req.ByType)
}
