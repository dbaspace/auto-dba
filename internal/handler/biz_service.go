package handler

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/bizservice"
	"auto-dba/internal/k8s"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
)

// BizServiceHandler 服务管理。增删改查只写本地表，不调用 Kubernetes 写接口。
type BizServiceHandler struct {
	K8s *K8sHandler
}

func (h *BizServiceHandler) List(c *gin.Context) {
	// 收到的授权只展示识别信息，不返回运行位置、其他授权对象或编辑能力。
	if c.Query("scope") == "received" {
		tid, ok := requireTenantID(c)
		if !ok {
			return
		}
		items, err := h.K8s.Store.ListActiveGrantedBizServices(tid)
		if err != nil {
			c.JSON(500, gin.H{"message": "加载已获授权服务失败"})
			return
		}
		names := tenantNameMap(h.K8s.Store)
		rows := make([]gin.H, 0, len(items))
		for _, it := range items {
			rows = append(rows, gin.H{"id": it.ID, "name": it.Name, "code": it.Code, "tenant_name": names[it.TenantID]})
		}
		c.JSON(200, gin.H{"data": rows, "total": len(rows)})
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	grant := store.BizGrantFilter{Status: strings.TrimSpace(c.Query("grant_status")), AsOf: time.Now().UTC().Format(time.RFC3339)}
	if grant.Status != "" && grant.Status != "granted" && grant.Status != "ungranted" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "授权状态无效"})
		return
	}
	if raw := c.Query("grant_tenant_ids"); raw != "" {
		for _, id := range strings.Split(raw, ",") {
			id = strings.TrimSpace(id)
			if id == "" {
				c.JSON(http.StatusBadRequest, gin.H{"message": "授权租户 ID 不能为空"})
				return
			}
			grant.TenantIDs = append(grant.TenantIDs, id)
		}
	}
	tenantID := effectiveListTenantID(h.K8s.Store, c)
	list, total, err := h.K8s.Store.ListBizServices(tenantID, c.Query("q"), c.Query("status"), grant, page, pageSize)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if err := h.K8s.Store.DecorateBizServices(list, grant.AsOf); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "加载服务授权信息失败"})
		return
	}
	result := gin.H{"data": list, "total": total, "page": page, "page_size": pageSize}
	if c.Query("include_grant_options") == "1" {
		options, err := h.K8s.Store.BizServiceGrantOptions(tenantID, grant.AsOf)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": "加载授权租户失败"})
			return
		}
		result["grant_options"] = options
	}
	c.JSON(http.StatusOK, result)
}

func (h *BizServiceHandler) Get(c *gin.Context) {
	it, err := h.K8s.Store.GetBizService(c.Param("id"), effectiveListTenantID(h.K8s.Store, c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if it == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "服务不存在"})
		return
	}
	one := []store.BizService{*it}
	if err := h.K8s.Store.DecorateBizServices(one, time.Now().UTC().Format(time.RFC3339)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "加载服务授权信息失败"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": one[0]})
}

func (h *BizServiceHandler) Create(c *gin.Context) {
	tid, ok := requireTenantID(c)
	if !ok {
		return
	}
	var req bizServiceBody
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	it, msg := normalizeBizService(tid, "", req)
	if msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": msg})
		return
	}
	if err := h.ensureBizUnique(it, ""); err != nil {
		writeBizErr(c, err)
		return
	}
	if err := h.ensureRuntimeIdentity(it.Runtimes, ""); err != nil {
		writeBizErr(c, err)
		return
	}
	if err := h.K8s.Store.CreateBizService(it); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	saved, _ := h.K8s.Store.GetBizService(it.ID, tid)
	c.JSON(http.StatusOK, gin.H{"data": saved})
}

func (h *BizServiceHandler) Update(c *gin.Context) {
	tid, ok := requireTenantID(c)
	if !ok {
		return
	}
	exist, err := h.K8s.Store.GetBizService(c.Param("id"), effectiveListTenantID(h.K8s.Store, c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if exist == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "服务不存在"})
		return
	}
	var req bizServiceBody
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	tid = exist.TenantID
	it, msg := normalizeBizService(tid, exist.ID, req)
	if msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": msg})
		return
	}
	if msg := lockSyncedRuntimeIdentity(exist.Runtimes, it.Runtimes); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": msg})
		return
	}
	if err := h.ensureBizUnique(it, it.ID); err != nil {
		writeBizErr(c, err)
		return
	}
	if err := h.ensureRuntimeIdentity(it.Runtimes, ""); err != nil {
		writeBizErr(c, err)
		return
	}
	if err := h.K8s.Store.UpdateBizService(it); err != nil {
		if err == sql.ErrNoRows {
			c.JSON(http.StatusNotFound, gin.H{"message": "服务不存在"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	saved, _ := h.K8s.Store.GetBizService(it.ID, tid)
	c.JSON(http.StatusOK, gin.H{"data": saved})
}

func (h *BizServiceHandler) Delete(c *gin.Context) {
	tid, ok := requireTenantID(c)
	if !ok {
		return
	}
	if platformAdminAuditing(h.K8s.Store, c) {
		svc, msg := h.visibleBizService(c.Param("id"), "")
		if msg != "" || svc == nil {
			c.JSON(404, gin.H{"message": "服务不存在"})
			return
		}
		tid = svc.TenantID
	}
	if err := h.K8s.Store.DeleteBizService(c.Param("id"), tid); err != nil {
		if err == sql.ErrNoRows {
			c.JSON(http.StatusNotFound, gin.H{"message": "服务不存在"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *BizServiceHandler) Sync(c *gin.Context) {
	tid, ok := requireTenantID(c)
	if !ok {
		return
	}
	var req struct {
		ClusterID string `json:"cluster_id"`
		Namespace string `json:"namespace"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	req.ClusterID = strings.TrimSpace(req.ClusterID)
	req.Namespace = strings.TrimSpace(req.Namespace)
	if req.ClusterID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择集群"})
		return
	}
	cl, err := h.K8s.Store.GetK8sClusterInTenant(req.ClusterID, tid)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if cl == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "集群不存在"})
		return
	}
	allow, all, err := h.K8s.Store.AllowedNamespaces(cl.ID, tid, cl.TenantID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	queried, msg := syncNamespaces(req.Namespace, allow, all)
	if msg != "" {
		c.JSON(http.StatusForbidden, gin.H{"message": msg})
		return
	}
	scope := bizservice.Scope{TenantID: tid, ClusterID: cl.ID, EnvID: cl.EnvID, Namespaces: queried}
	if queried != nil && len(queried) == 0 {
		c.JSON(http.StatusOK, gin.H{"data": bizservice.Result{}})
		return
	}
	cli, msg, status := h.openCluster(c, cl)
	if status != 0 {
		c.JSON(status, gin.H{"message": msg})
		return
	}
	objects, err := h.collectObjects(c, cli, queried)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if queried == nil {
		scope.Namespaces = nil
	}
	res, err := h.K8s.Store.ApplyBizServiceSync(tid, scope, objects, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": res})
}

func syncNamespaces(requested string, allow []string, all bool) ([]string, string) {
	if requested != "" {
		if !all && !containsNS(allow, requested) {
			return nil, "命名空间未授权"
		}
		return []string{requested}, ""
	}
	if all {
		return nil, ""
	}
	var out []string
	for _, ns := range allow {
		if ns != "" && !bizservice.IsSystemNamespace(ns) {
			out = append(out, ns)
		}
	}
	if out == nil {
		out = []string{}
	}
	return out, ""
}

func containsNS(list []string, ns string) bool {
	for _, it := range list {
		if it == ns {
			return true
		}
	}
	return false
}

func (h *BizServiceHandler) openCluster(c *gin.Context, cl *store.K8sCluster) (*k8s.Client, string, int) {
	if h.K8s == nil || h.K8s.Mgr == nil {
		return nil, "集群客户端未就绪", http.StatusBadGateway
	}
	cred, err := h.K8s.credFromCluster(cl, middleware.Username(c), middleware.Role(c))
	if err != nil {
		return nil, err.Error(), http.StatusBadRequest
	}
	cli, err := h.K8s.Mgr.Get(cl.ID, cred)
	if err != nil {
		return nil, err.Error(), http.StatusBadGateway
	}
	return cli, "", 0
}

func (h *BizServiceHandler) collectObjects(c *gin.Context, cli *k8s.Client, namespaces []string) ([]bizservice.Object, error) {
	fetchNS := namespaces
	if fetchNS == nil {
		fetchNS = []string{""}
	}
	kinds := []string{bizservice.KindDeployment, bizservice.KindService}
	var all []bizservice.Object
	for _, ns := range fetchNS {
		for _, kind := range kinds {
			items, err := bizservice.CollectPages(func(cont string) (bizservice.Page, error) {
				gvr, err := k8s.ResolveGVR(kind)
				if err != nil {
					return bizservice.Page{}, err
				}
				res, err := cli.List(c.Request.Context(), gvr, k8s.ListOpts{Namespace: ns, Limit: 200, Continue: cont})
				if err != nil {
					return bizservice.Page{}, err
				}
				page := bizservice.Page{Next: res.Continue}
				for _, item := range res.Items {
					name, namespace := bizObjectMeta(item)
					if name == "" {
						continue
					}
					if namespace == "" {
						namespace = ns
					}
					page.Items = append(page.Items, bizservice.Object{Namespace: namespace, Kind: kind, Name: name})
				}
				return page, nil
			})
			if err != nil {
				return nil, err
			}
			all = append(all, items...)
		}
	}
	return all, nil
}

func bizObjectMeta(item map[string]any) (name, ns string) {
	meta, _ := item["metadata"].(map[string]any)
	if meta == nil {
		return "", ""
	}
	name, _ = meta["name"].(string)
	ns, _ = meta["namespace"].(string)
	return strings.TrimSpace(name), strings.TrimSpace(ns)
}

type bizServiceBody struct {
	Name        string           `json:"name"`
	Code        string           `json:"code"`
	Owner       string           `json:"owner"`
	Description string           `json:"description"`
	Status      string           `json:"status"`
	Runtimes    []bizRuntimeBody `json:"runtimes"`
}

type bizRuntimeBody struct {
	ID           string `json:"id"`
	EnvID        string `json:"env_id"`
	ClusterID    string `json:"cluster_id"`
	Namespace    string `json:"namespace"`
	WorkloadKind string `json:"workload_kind"`
	WorkloadName string `json:"workload_name"`
}

type bizUserError struct{ msg string }

func (e bizUserError) Error() string { return e.msg }

func normalizeBizService(tenantID, id string, req bizServiceBody) (*store.BizService, string) {
	it := &store.BizService{
		ID: id, TenantID: tenantID,
		Name: strings.TrimSpace(req.Name), Code: strings.TrimSpace(req.Code),
		Owner: strings.TrimSpace(req.Owner), Description: strings.TrimSpace(req.Description),
		Status: strings.TrimSpace(req.Status),
	}
	if it.Name == "" {
		return nil, "请填写服务名称"
	}
	if it.Status == "" {
		it.Status = store.BizServiceActive
	}
	if it.Status != store.BizServiceActive && it.Status != store.BizServiceRetired {
		return nil, "状态只能是在用或已下线"
	}
	it.Runtimes = []store.BizServiceRuntime{}
	seen := map[string]bool{}
	for _, raw := range req.Runtimes {
		rt := store.BizServiceRuntime{
			ID: strings.TrimSpace(raw.ID), EnvID: strings.TrimSpace(raw.EnvID),
			ClusterID: strings.TrimSpace(raw.ClusterID), Namespace: strings.TrimSpace(raw.Namespace),
			WorkloadKind: strings.TrimSpace(raw.WorkloadKind), WorkloadName: strings.TrimSpace(raw.WorkloadName),
		}
		if rt.WorkloadName == "" {
			return nil, "运行位置需要对象名"
		}
		if rt.WorkloadKind != "" && rt.WorkloadKind != bizservice.KindDeployment && rt.WorkloadKind != bizservice.KindService {
			return nil, "对象类型只能是 Deployment 或 Service"
		}
		key := rt.ClusterID + "\n" + rt.Namespace + "\n" + rt.WorkloadKind + "\n" + rt.WorkloadName
		if seen[key] {
			return nil, "运行位置重复"
		}
		seen[key] = true
		rt.TenantID = tenantID
		it.Runtimes = append(it.Runtimes, rt)
	}
	return it, ""
}

func lockSyncedRuntimeIdentity(old, next []store.BizServiceRuntime) string {
	prev := map[string]store.BizServiceRuntime{}
	for _, rt := range old {
		prev[rt.ID] = rt
	}
	for _, rt := range next {
		if rt.ID == "" {
			continue
		}
		was, ok := prev[rt.ID]
		if !ok || was.LastSyncedAt == "" {
			continue
		}
		if was.ClusterID != rt.ClusterID || was.Namespace != rt.Namespace || was.WorkloadKind != rt.WorkloadKind || was.WorkloadName != rt.WorkloadName {
			return "同步下来的对象名不能在这里修改，也不会改 Kubernetes"
		}
	}
	return ""
}

func (h *BizServiceHandler) ensureBizUnique(it *store.BizService, excludeID string) error {
	exist, err := h.K8s.Store.FindBizServiceByName(it.TenantID, it.Name, excludeID)
	if err != nil {
		return err
	}
	if exist != nil {
		return bizUserError{msg: "名称已存在，请编辑原服务并追加运行位置"}
	}
	if it.Code == "" {
		return nil
	}
	coded, err := h.K8s.Store.FindBizServiceByCode(it.TenantID, it.Code, excludeID)
	if err != nil {
		return err
	}
	if coded != nil {
		return bizUserError{msg: "标识已存在"}
	}
	return nil
}

func (h *BizServiceHandler) ensureRuntimeIdentity(runtimes []store.BizServiceRuntime, excludeService string) error {
	_ = excludeService
	for _, rt := range runtimes {
		exist, err := h.K8s.Store.FindBizRuntimeByIdentity(rt.TenantID, rt.ClusterID, rt.Namespace, rt.WorkloadKind, rt.WorkloadName, rt.ID)
		if err != nil {
			return err
		}
		if exist != nil {
			return bizUserError{msg: "运行位置已登记在其他服务上"}
		}
	}
	return nil
}

func (h *BizServiceHandler) GrantTenants(c *gin.Context) {
	list, err := h.K8s.Store.ListTenants()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	type item struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Code string `json:"code"`
	}
	out := make([]item, 0, len(list))
	for _, t := range list {
		if t.Status != "" && t.Status != store.TenantStatusActive {
			continue
		}
		out = append(out, item{ID: t.ID, Name: t.Name, Code: t.Code})
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

type bizBatchReq struct {
	IDs         []string `json:"ids"`
	ToTenantID  string   `json:"to_tenant_id"`
	Owner       *string  `json:"owner"`
	Description *string  `json:"description"`
	Status      *string  `json:"status"`
}

func (h *BizServiceHandler) BatchGrant(c *gin.Context) {
	var req bizBatchReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	to := strings.TrimSpace(req.ToTenantID)
	if to == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择租户"})
		return
	}
	tenant, err := h.K8s.Store.GetTenant(to)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if tenant == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "租户不存在"})
		return
	}
	scope := effectiveListTenantID(h.K8s.Store, c)
	created, skipped := 0, 0
	var failed []string
	for _, id := range req.IDs {
		svc, msg := h.visibleBizService(id, scope)
		if msg != "" {
			failed = append(failed, msg)
			continue
		}
		if strings.TrimSpace(svc.TenantID) == "" {
			failed = append(failed, svc.Name+"还没有所属租户")
			continue
		}
		added, err := h.K8s.Store.CreateBizServiceGrant(&store.TenantGrant{
			FromTenantID: svc.TenantID,
			ToTenantID:   to,
			ResourceType: store.ResourceTypeBizService,
			ResourceID:   svc.ID,
			Permission:   "read",
			CreatedBy:    middleware.UserID(c),
		})
		if err != nil {
			failed = append(failed, svc.Name+"："+err.Error())
			continue
		}
		if !added {
			skipped++
			continue
		}
		_ = h.K8s.Store.AppendTenantAudit(svc.TenantID, middleware.UserID(c), "grant.create", "biz_service:"+svc.ID+":tenant:"+to)
		created++
	}
	c.JSON(http.StatusOK, gin.H{"created": created, "skipped": skipped, "failed": failed})
}

func (h *BizServiceHandler) BatchRevoke(c *gin.Context) {
	var req bizBatchReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	to := strings.TrimSpace(req.ToTenantID)
	if to == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择租户"})
		return
	}
	scope := effectiveListTenantID(h.K8s.Store, c)
	var ids []string
	owners := map[string]string{}
	for _, id := range req.IDs {
		svc, msg := h.visibleBizService(id, scope)
		if msg != "" || svc == nil {
			continue
		}
		owners[svc.ID] = svc.TenantID
		ids = append(ids, svc.ID)
	}
	n, err := h.K8s.Store.RevokeBizServiceGrants(to, ids)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if n > 0 {
		for id, owner := range owners {
			_ = h.K8s.Store.AppendTenantAudit(owner, middleware.UserID(c), "grant.revoke.request", "biz_service:"+id+":tenant:"+to)
		}
	}
	c.JSON(http.StatusOK, gin.H{"deleted": n})
}

func (h *BizServiceHandler) BatchDelete(c *gin.Context) {
	var req bizBatchReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	if len(req.IDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请先选择服务"})
		return
	}
	scope := effectiveListTenantID(h.K8s.Store, c)
	deleted := 0
	var failed []string
	for _, id := range req.IDs {
		svc, msg := h.visibleBizService(id, scope)
		if msg != "" {
			failed = append(failed, msg)
			continue
		}
		if err := h.K8s.Store.DeleteBizService(svc.ID, svc.TenantID); err != nil {
			failed = append(failed, svc.Name)
			continue
		}
		deleted++
	}
	c.JSON(http.StatusOK, gin.H{"deleted": deleted, "failed": failed})
}

func (h *BizServiceHandler) BatchEdit(c *gin.Context) {
	var req bizBatchReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	if len(req.IDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请先选择服务"})
		return
	}
	status := ""
	if req.Status != nil {
		status = strings.TrimSpace(*req.Status)
		if status != "" && status != store.BizServiceActive && status != store.BizServiceRetired {
			c.JSON(http.StatusBadRequest, gin.H{"message": "状态只能是在用或已下线"})
			return
		}
	}
	scope := effectiveListTenantID(h.K8s.Store, c)
	updated := 0
	var failed []string
	for _, id := range req.IDs {
		svc, msg := h.visibleBizService(id, scope)
		if msg != "" {
			failed = append(failed, msg)
			continue
		}
		if req.Owner != nil && strings.TrimSpace(*req.Owner) != "" {
			svc.Owner = strings.TrimSpace(*req.Owner)
		}
		if req.Description != nil && strings.TrimSpace(*req.Description) != "" {
			svc.Description = strings.TrimSpace(*req.Description)
		}
		if status != "" {
			svc.Status = status
		}
		if err := h.K8s.Store.UpdateBizService(svc); err != nil {
			failed = append(failed, svc.Name)
			continue
		}
		updated++
	}
	c.JSON(http.StatusOK, gin.H{"updated": updated, "failed": failed})
}

func (h *BizServiceHandler) visibleBizService(id, scope string) (*store.BizService, string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, "请先选择服务"
	}
	svc, err := h.K8s.Store.GetBizService(id, "")
	if err != nil {
		return nil, err.Error()
	}
	if svc == nil || (scope != "" && svc.TenantID != scope) {
		return nil, "服务不存在"
	}
	return svc, ""
}

func (h *BizServiceHandler) ImportTemplate(c *gin.Context) {
	format := strings.ToLower(strings.TrimSpace(c.Query("format")))
	var body, filename, contentType string
	switch format {
	case "json":
		filename = "services-template.json"
		contentType = "application/json; charset=utf-8"
		body = "[\n  {\"name\": \"ai-assistant\", \"code\": \"\", \"owner\": \"\", \"description\": \"\", \"status\": \"active\"}\n]\n"
	case "csv", "":
		filename = "services-template.csv"
		contentType = "text/csv; charset=utf-8"
		body = "\uFEFF名称,标识,负责人,说明,状态\nai-assistant,,,,在用\n"
	default:
		c.JSON(http.StatusBadRequest, gin.H{"message": "模版格式只能是 csv 或 json"})
		return
	}
	c.Header("Content-Disposition", "attachment; filename=\""+filename+"\"")
	c.Data(http.StatusOK, contentType, []byte(body))
}

func (h *BizServiceHandler) Import(c *gin.Context) {
	tid, ok := requireTenantID(c)
	if !ok {
		return
	}
	var req struct {
		Filename string `json:"filename"`
		Text     string `json:"text"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "参数错误"})
		return
	}
	if len(req.Text) > 1<<20 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "文件不能超过 1MB"})
		return
	}
	res, err := h.K8s.Store.ImportBizServices(tid, req.Filename, req.Text)
	if err != nil {
		writeBizErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": res})
}

func writeBizErr(c *gin.Context, err error) {
	if err == nil {
		return
	}
	if ue, ok := err.(bizUserError); ok {
		c.JSON(http.StatusBadRequest, gin.H{"message": ue.msg})
		return
	}
	c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
}
