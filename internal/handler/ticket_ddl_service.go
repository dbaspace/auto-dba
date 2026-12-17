package handler

import (
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketver"
)

type ddlServiceOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type ddlServiceView struct {
	Suggested       []string           `json:"suggested,omitempty"`
	Required        bool               `json:"required"`
	Split           bool               `json:"split"`
	Locked          bool               `json:"locked"`
	Message         string             `json:"message,omitempty"`
	OwnerTenantID   string             `json:"owner_tenant_id,omitempty"`
	OwnerTenantName string             `json:"owner_tenant_name,omitempty"`
	ServiceID       string             `json:"service_id,omitempty"`
	ServiceName     string             `json:"service_name,omitempty"`
	Services        []ddlServiceOption `json:"services"`
}

func (h *TicketHandler) DDLServiceRequirement(c *gin.Context) {
	var req ticketSubmitReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	view, _, err := h.previewDDLService(req, false)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": view})
}

func (h *TicketHandler) ddlServiceSaveID(req ticketSubmitReq) (string, error) {
	if req.Type != store.IssueTypeDDL {
		return "", nil
	}
	_, saveID, err := h.previewDDLService(req, true)
	return saveID, err
}

func (h *TicketHandler) previewDDLService(req ticketSubmitReq, submitting bool) (ddlServiceView, string, error) {
	view := ddlServiceView{Services: []ddlServiceOption{}}
	if h == nil || h.Store == nil {
		return view, "", nil
	}
	owners, err := h.ddlOwnerTenants(req.InstanceID, req.DBName, req.NeedRollback)
	if err != nil {
		return view, "", err
	}
	require := map[string]bool{}
	names := map[string]string{}
	for _, id := range owners {
		if _, ok := require[id]; ok {
			continue
		}
		t, err := h.Store.GetTenant(id)
		if err != nil {
			return view, "", err
		}
		if t == nil {
			require[id] = false
			continue
		}
		require[id] = t.DDLRequireService != 0
		names[id] = t.Name
		if names[id] == "" {
			names[id] = t.Code
		}
	}
	requiring := ddlsvc.RequiringTenants(owners, func(id string) bool { return require[id] })
	if len(requiring) == 0 {
		return view, "", nil
	}
	view.Required = true
	if len(requiring) > 1 {
		view.Split = true
		view.Message = "所选库分属多个要求选择服务的租户，请按租户分开提交"
		if submitting {
			return view, "", errString(view.Message)
		}
		return view, "", nil
	}
	owner := requiring[0]
	view.OwnerTenantID = owner
	view.OwnerTenantName = names[owner]
	options, err := h.Store.ListActiveGrantedBizServices(owner)
	if err != nil {
		return view, "", err
	}
	bindings, strict, err := h.ddlBindings(owner, req)
	if err != nil {
		return view, "", err
	}
	for _, it := range options {
		if slices.Contains(bindings, it.ID) {
			view.Suggested = append(view.Suggested, it.ID)
		} else if strict {
			continue
		}
		view.Services = append(view.Services, ddlServiceOption{ID: it.ID, Name: it.Name})
	}
	slices.SortStableFunc(view.Services, func(a, b ddlServiceOption) int {
		x, y := slices.Contains(bindings, a.ID), slices.Contains(bindings, b.ID)
		if x == y {
			return 0
		}
		if x {
			return -1
		}
		return 1
	})
	var anchors []string
	if strings.TrimSpace(req.SQLContent) != "" {
		anchors, err = h.ddlServiceAnchors(owner, req)
		if err != nil {
			return view, "", err
		}
	}
	requested := ""
	if submitting {
		requested = string(req.BizServiceID)
	}
	out := ddlsvc.Choose(requiring, anchors, requested, func(id string) ddlsvc.Known {
		return h.knownDDLService(owner, id)
	})
	view.Locked = out.Locked
	view.ServiceID = out.SaveID
	view.ServiceName = out.Name
	if view.ServiceName == "" && out.SaveID != "" {
		view.ServiceName = serviceSetLabel(out.SaveID, func(id string) string {
			return h.knownDDLService(owner, id).Name
		})
	}
	msg := ddlServiceMessage(out, len(view.Services) == 0)
	if strict && (len(view.Suggested) == 0 || out.SaveID != "" && !boundServices(out.SaveID, view.Suggested)) {
		view.Message = "当前租户要求服务与所选库匹配，请维护逻辑库及服务关联"
		if submitting {
			return view, "", errString(view.Message)
		}
		return view, "", nil
	}
	if submitting {
		if msg != "" {
			return view, "", errString(msg)
		}
		return view, out.SaveID, nil
	}
	if out.Code == ddlsvc.CodeNeedService && len(view.Services) == 0 {
		view.Message = "该租户还没有已授权的在用服务，请先到「资源配置 → 服务管理」勾选并授权"
	} else if out.Code != ddlsvc.CodeOK && out.Code != ddlsvc.CodeNeedService {
		view.Message = msg
	}
	if out.Locked && out.SaveID != "" {
		view.Services = nil
		for _, id := range ddlsvc.SplitServiceIDs(out.SaveID) {
			name := h.knownDDLService(owner, id).Name
			if name == "" {
				name = "服务已删除"
			}
			view.Services = append(view.Services, ddlServiceOption{ID: id, Name: name})
		}
	}
	return view, "", nil
}

func (h *TicketHandler) ddlOwnerTenants(primaryInstance, dbName, needRollback string) ([]string, error) {
	ids := ddlDataSourceIDs(needRollback, primaryInstance)
	var out []string
	for _, id := range ids {
		name := dbName
		if !ddlRequireRegisteredDB(id, primaryInstance, needRollback) {
			name = ""
		}
		out = append(out, resourceTenantID(h.Store, id, name))
	}
	return out, nil
}

func (h *TicketHandler) ddlServiceAnchors(owner string, req ticketSubmitReq) ([]string, error) {
	if owner == "" || req.DBName == "" {
		return nil, nil
	}
	inst, err := h.Store.GetInstance(req.InstanceID)
	if err != nil || inst == nil {
		return nil, err
	}
	rows, err := h.Store.ListDDLServiceRows(owner)
	if err != nil {
		return nil, err
	}
	var out []string
	sha := ticketver.LogicalSHA(store.IssueTypeDDL, req.SQLContent, req.NeedRollback)
	for _, row := range rows {
		if row.DBName != req.DBName || ticketver.LogicalSHA(store.IssueTypeDDL, row.SQL, row.NeedRollback) != sha || !sameDDLText(req.SQLContent, row.SQL) {
			continue
		}
		other, err := h.Store.GetInstance(row.InstanceID)
		if err != nil {
			return nil, err
		}
		if other == nil || !strings.EqualFold(other.DBType, inst.DBType) || resourceTenantID(h.Store, row.InstanceID, row.DBName) != owner {
			continue
		}
		out = append(out, row.ServiceID)
	}
	return out, nil
}

func (h *TicketHandler) knownDDLService(owner, id string) ddlsvc.Known {
	id = strings.TrimSpace(id)
	if h == nil || h.Store == nil || id == "" {
		return ddlsvc.Known{}
	}
	svc, err := h.Store.GetBizService(id, "")
	if err != nil || svc == nil {
		return ddlsvc.Known{}
	}
	granted, err := h.Store.HasResourceGrant(owner, "", store.ResourceTypeBizService, id)
	if err != nil {
		granted = false
	}
	return ddlsvc.Known{
		Name: svc.Name, Found: true,
		Active: svc.Status == store.BizServiceActive, Granted: granted,
	}
}

func (h *TicketHandler) alignRevisedDDLService(it *store.Issue, body ticketSubmitReq) error {
	if it == nil || body.Type != store.IssueTypeDDL {
		return nil
	}
	oldSHA := ticketver.LogicalSHA(it.IssueType, it.SQLContent, it.NeedRollback)
	newSHA := ticketver.LogicalSHA(body.Type, body.SQLContent, body.NeedRollback)
	owners, err := h.ddlOwnerTenants(body.InstanceID, body.DBName, body.NeedRollback)
	if err != nil {
		return err
	}
	requiring := ddlsvc.RequiringTenants(owners, func(id string) bool {
		t, err := h.Store.GetTenant(id)
		return err == nil && t != nil && t.DDLRequireService != 0
	})
	if len(requiring) == 0 {
		return nil
	}
	if len(requiring) > 1 {
		return errString("所选库分属多个要求选择服务的租户，请按租户分开提交")
	}
	anchors, err := h.ddlServiceAnchors(requiring[0], body)
	if err != nil {
		return err
	}
	it.BizServiceID = ddlsvc.ReviseServiceID(oldSHA, newSHA, it.BizServiceID, anchors, func(id string) bool {
		k := h.knownDDLService(requiring[0], id)
		return k.Found && k.Active && k.Granted
	})
	bindings, strict, err := h.ddlBindings(requiring[0], body)
	if err != nil {
		return err
	}
	if strict && !boundServices(it.BizServiceID, bindings) {
		return errString("修订工单的服务与逻辑库绑定不一致")
	}
	return nil
}

func serviceSetLabel(set string, nameOf func(string) string) string {
	var names []string
	for _, id := range ddlsvc.SplitServiceIDs(set) {
		name := ""
		if nameOf != nil {
			name = strings.TrimSpace(nameOf(id))
		}
		if name == "" {
			name = "服务已删除"
		}
		names = append(names, name)
	}
	return strings.Join(names, "、")
}

func ddlServiceMessage(out ddlsvc.Outcome, noneGranted bool) string {
	name := strings.TrimSpace(out.Name)
	if name == "" {
		name = "该服务"
	}
	switch out.Code {
	case ddlsvc.CodeSplit:
		return "所选库分属多个要求选择服务的租户，请按租户分开提交"
	case ddlsvc.CodeManyAnchors:
		return "这次变更已经对应多个服务，请先整理后再提交"
	case ddlsvc.CodeAnchorMissing:
		return "这次变更已经对应的服务已删除，不能改选"
	case ddlsvc.CodeAnchorRetired:
		return "这次变更已经对应服务「" + name + "」，该服务已下线，请先恢复为在用"
	case ddlsvc.CodeAnchorDenied:
		return "这次变更已经对应服务「" + name + "」，该服务未授权给此租户，不能改选"
	case ddlsvc.CodeAnchorMismatch:
		return "这次变更已经对应服务「" + name + "」，请使用同一服务"
	case ddlsvc.CodeNeedService:
		if noneGranted {
			return "该租户还没有已授权的在用服务，请先到「资源配置 → 服务管理」勾选并授权"
		}
		return "请选择服务"
	case ddlsvc.CodeBadService:
		return "请选择已授权给该租户且在用的服务"
	default:
		return ""
	}
}
