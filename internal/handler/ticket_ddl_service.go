package handler

import (
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketver"
)

type ddlServiceOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type ddlServiceView struct {
	// Only tenant-authorized, active names may be shown in mismatch diagnostics.
	activeNames       map[string]string
	Suggested         []string           `json:"suggested,omitempty"`
	Required          bool               `json:"required"`
	RequireTestTicket bool               `json:"require_test_ticket"`
	Split             bool               `json:"split"`
	Locked            bool               `json:"locked"`
	Message           string             `json:"message,omitempty"`
	OwnerTenantID     string             `json:"owner_tenant_id,omitempty"`
	OwnerTenantName   string             `json:"owner_tenant_name,omitempty"`
	ServiceID         string             `json:"service_id,omitempty"`
	ServiceName       string             `json:"service_name,omitempty"`
	Services          []ddlServiceOption `json:"services"`
}

func (h *TicketHandler) DDLServiceRequirement(c *gin.Context) {
	var req ticketSubmitReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	view, _, err := h.previewDDLService(c, req, false)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if c.Query("recommend") == "1" || c.Query("ticket_no") != "" {
		c.JSON(http.StatusOK, gin.H{"data": h.lookupDDLService(c, req, view)})
		return
	}
	view.RequireTestTicket, err = h.Store.DDLTestTicketRequired(c.Request.Context(), middleware.TenantID(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "无法读取租户的测试工单关联要求，请重试"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": view})
}

// Only return the service set and ticket summary after the same checks as
// the production picker. Do not expose SQL, excluded tickets or release tokens.
type ddlServiceLookup struct {
	Message string            `json:"message,omitempty"`
	Ticket  *ddlServiceTicket `json:"ticket,omitempty"`
}

type ddlServiceTicket struct {
	ID          string `json:"id"`
	No          string `json:"no"`
	DB          string `json:"db"`
	At          string `json:"at"`
	ServiceID   string `json:"service_id"`
	ServiceName string `json:"service_name"`
}

func (h *TicketHandler) lookupDDLService(c *gin.Context, req ticketSubmitReq, view ddlServiceView) ddlServiceLookup {
	no := strings.TrimSpace(c.Query("ticket_no"))
	missing := ddlServiceLookup{Message: "当前租户未找到可见的测试工单，请核对工单号、环境及权限"}
	if !view.Required || view.OwnerTenantID != middleware.TenantID(c) || view.Message != "" || req.DatabaseID == "" {
		return missing
	}
	it := publicationPreviewIssue(c, req)
	if no == "" && (it.SQLContent == "" || view.Locked || len(view.Suggested) == 1 || c.Query("recommend") != "1") {
		return ddlServiceLookup{}
	}
	preview := gin.H{}
	items, err := h.reviewPublication(c, it, nil, "", preview, &view, nil, referenceRequest{}, nil)
	if err != nil {
		return ddlServiceLookup{Message: "无法核对测试工单，请确认生产库和租户权限后重试"}
	}
	if no != "" {
		excluded, _ := preview["excluded"].([]publicationCandidate)
		for _, item := range excluded {
			if strings.EqualFold(item.No, no) {
				return ddlServiceLookup{Message: item.Reason}
			}
		}
	}
	var out ddlServiceLookup
	for _, item := range items {
		if no != "" && !strings.EqualFold(item.No, no) {
			continue
		}
		if it.SQLContent != "" && item.Matched == 0 {
			if no != "" {
				return ddlServiceLookup{Message: "当前生产 SQL 未匹配该工单的可发布语句，请核对 SQL 和分表设置"}
			}
			continue
		}
		set := ddlsvc.NormalizeServiceSet(item.ticket.EffectiveServices())
		if out.Ticket != nil && set != out.Ticket.ServiceID {
			// Matches across different services cannot identify the intended set.
			return ddlServiceLookup{}
		}
		out.Ticket = &ddlServiceTicket{ID: item.ID, No: item.No, DB: item.DB, At: item.At, ServiceID: set,
			ServiceName: serviceSetLabel(set, func(id string) string { return view.activeNames[id] })}
	}
	if no != "" && out.Ticket == nil {
		return missing
	}
	return out
}

func (h *TicketHandler) ddlServiceSaveID(c *gin.Context, req ticketSubmitReq) (string, error) {
	if req.Type != store.IssueTypeDDL {
		return "", nil
	}
	_, saveID, err := h.previewDDLService(c, req, true)
	return saveID, err
}

// 仅在选择 DDL 服务时为资源管理员保留库所属租户的候选范围。
// 工单路由不设置 ResourceOperator 标记，须按登录用户核实身份。PAT 仍受绑定租户限制。
func (h *TicketHandler) ddlServiceTenants(c *gin.Context, owner, issueTenant string) []string {
	tid := middleware.TenantID(c)
	if tid == "" {
		return nil
	}
	tenants := []string{owner}
	if tid != owner {
		tenants = append(tenants, tid)
	}
	// 修订不会改变工单归属，切换工作租户后仍需校验原工单租户的授权。
	if issueTenant != "" && issueTenant != owner && issueTenant != tid {
		tenants = append(tenants, issueTenant)
	}
	if len(tenants) > 1 && !middleware.IsPATAuth(c) && h.Store.ResourceOperator(middleware.UserID(c)) {
		return tenants[:1]
	}
	return tenants
}

func (h *TicketHandler) ddlServiceRequirements(req ticketSubmitReq) ([]string, map[string]string, error) {
	owners, err := h.ddlOwnerTenants(req.InstanceID, req.DBName, req.NeedRollback)
	if err != nil {
		return nil, nil, err
	}
	require := map[string]bool{}
	names := map[string]string{}
	for _, id := range owners {
		if _, ok := require[id]; ok {
			continue
		}
		t, err := h.Store.GetTenant(id)
		if err != nil {
			return nil, nil, err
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
	return ddlsvc.RequiringTenants(owners, func(id string) bool { return require[id] }), names, nil
}

func (h *TicketHandler) previewDDLService(c *gin.Context, req ticketSubmitReq, submitting bool) (ddlServiceView, string, error) {
	view := ddlServiceView{Services: []ddlServiceOption{}}
	if h == nil || h.Store == nil {
		return view, "", nil
	}
	requiring, names, err := h.ddlServiceRequirements(req)
	if err != nil {
		return view, "", err
	}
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
	tenants := h.ddlServiceTenants(c, owner, "")
	options, err := h.Store.ListCommonGrantedBizServices(tenants...)
	if err != nil {
		return view, "", err
	}
	bindings, strict, err := h.ddlBindings(owner, req)
	if err != nil {
		return view, "", err
	}
	view.activeNames = make(map[string]string, len(options))
	for _, it := range options {
		view.activeNames[it.ID] = it.Name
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
		if name, ok := view.activeNames[id]; ok {
			return ddlsvc.Known{Name: name, Found: true, Active: true, Granted: true}
		}
		// 仅为历史锁区分删除、停用与未授权，不回填交集以外的服务名称。
		if len(anchors) > 0 {
			svc, err := h.Store.GetBizService(id, "")
			if err == nil && svc != nil {
				return ddlsvc.Known{Found: true, Active: svc.Status == store.BizServiceActive}
			}
		}
		return ddlsvc.Known{}
	})
	view.Locked = out.Locked
	view.ServiceID = out.SaveID
	if out.SaveID != "" {
		view.ServiceName = out.Name
	}
	msg := ddlServiceMessage(out, len(view.Services) == 0)
	if len(tenants) > 1 && len(options) == 0 {
		view.Message = "当前租户和数据库所属租户没有共同获授权的在用服务，请联系管理员核对服务授权"
	} else if strict && (len(view.Suggested) == 0 || out.SaveID != "" && !boundServices(out.SaveID, view.Suggested)) {
		view.Message = "当前租户要求服务与所选库匹配，请维护逻辑库及服务关联"
	}
	if view.Message != "" {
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
			view.Services = append(view.Services, ddlServiceOption{ID: id, Name: view.activeNames[id]})
		}
	}
	return view, "", nil
}

func (view ddlServiceView) selectionError(selected string) string {
	if view.Message != "" {
		return view.Message
	}
	if !view.Required {
		return ""
	}
	if ddlsvc.NormalizeServiceSet(selected) == "" {
		return "请先选择生产工单所属服务"
	}
	if view.Locked && serviceDiff(view.ServiceID, selected) {
		return "服务与历史变更锁定的服务不一致，请刷新后重试"
	}
	for _, id := range ddlsvc.SplitServiceIDs(selected) {
		if !slices.ContainsFunc(view.Services, func(s ddlServiceOption) bool { return s.ID == id }) {
			return "所选服务不可用，请核对服务授权和逻辑库绑定"
		}
	}
	return ""
}

func (view ddlServiceView) mismatchReason(test, prod string) string {
	if ddlsvc.NormalizeServiceSet(test) == "" {
		return "该测试工单未关联服务，请核实历史工单"
	}
	if ddlsvc.NormalizeServiceSet(prod) == "" {
		if view.Required {
			return "请先选择生产工单所属服务"
		}
		return "历史测试工单已关联服务，请核对租户服务策略"
	}
	for _, id := range append(ddlsvc.SplitServiceIDs(test), ddlsvc.SplitServiceIDs(prod)...) {
		if view.activeNames[id] == "" {
			return "测试工单关联的服务已停用、已删除或未授权，请核实服务绑定"
		}
	}
	name := func(id string) string { return view.activeNames[id] }
	return "测试工单服务为「" + serviceSetLabel(test, name) + "」，当前选择「" + serviceSetLabel(prod, name) + "」，请核对全部服务"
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
	rows, err := h.Store.ListDDLServiceRows(owner, req.DBName)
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

func (h *TicketHandler) alignRevisedDDLService(c *gin.Context, it *store.Issue, body ticketSubmitReq) error {
	if it == nil || body.Type != store.IssueTypeDDL {
		return nil
	}
	oldSHA := ticketver.LogicalSHA(it.IssueType, it.SQLContent, it.NeedRollback)
	newSHA := ticketver.LogicalSHA(body.Type, body.SQLContent, body.NeedRollback)
	requiring, _, err := h.ddlServiceRequirements(body)
	if err != nil {
		return err
	}
	if len(requiring) == 0 {
		return nil
	}
	if len(requiring) > 1 {
		return errString("所选库分属多个要求选择服务的租户，请按租户分开提交")
	}
	owner := requiring[0]
	tenants := h.ddlServiceTenants(c, owner, it.TenantID)
	if len(tenants) == 0 {
		return errString("请先选择租户")
	}
	options, err := h.Store.ListCommonGrantedBizServices(tenants...)
	if err != nil {
		return err
	}
	allowed := make(map[string]bool, len(options))
	for _, svc := range options {
		allowed[svc.ID] = true
	}
	anchors, err := h.ddlServiceAnchors(owner, body)
	if err != nil {
		return err
	}
	next := ddlsvc.ReviseServiceID(oldSHA, newSHA, it.BizServiceID, anchors, func(id string) bool {
		return allowed[id]
	})
	// 没有可沿用的新历史记录时，修订会保留原服务，仍需检查跨租户授权。
	if len(tenants) > 1 {
		ids := ddlsvc.SplitServiceIDs(next)
		if len(ids) == 0 || slices.ContainsFunc(ids, func(id string) bool { return !allowed[id] }) {
			return errString("修订工单的服务不可用，请核对当前租户和数据库所属租户的服务授权")
		}
	}
	bindings, strict, err := h.ddlBindings(owner, body)
	if err != nil {
		return err
	}
	if strict && !boundServices(next, bindings) {
		return errString("修订工单的服务与逻辑库绑定不一致")
	}
	it.BizServiceID = next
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
		return "这次变更对应的服务未授权给此租户，不能改选"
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
