package handler

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/clientaccess"
	"auto-dba/internal/keeplusdist"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
)

type ClientAccessHandler struct {
	Store *store.DB
}

type createGrantReq struct {
	UserID           string `json:"user_id"`
	Username         string `json:"username"`
	TenantID         string `json:"tenant_id"`
	Scopes           string `json:"scopes"`
	ExpiresAt        string `json:"expires_at"`
	Remark           string `json:"remark"`
	SourceCIDRs      string `json:"source_cidrs"`
	Days             int    `json:"days"` // >0 时按天计算过期
	QueryConcurrency int    `json:"query_concurrency"`
	QueryTimeoutSec  int    `json:"query_timeout_sec"`
	AllowedTenants   string `json:"allowed_tenant_ids"`
}

func (h *ClientAccessHandler) ListGrants(c *gin.Context) {
	if !requireAdminViewer(h.Store, c, "仅管理员可管理客户端访问授权") {
		return
	}
	page, _ := strconv.Atoi(c.Query("page"))
	pageSize, _ := strconv.Atoi(c.Query("page_size"))
	list, total, err := h.Store.ListClientAccessGrants(c.Request.Context(), c.Query("username"), c.Query("status"), page, pageSize)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": list, "total": total})
}

func (h *ClientAccessHandler) CreateGrant(c *gin.Context) {
	if !requireAdminViewer(h.Store, c, "仅管理员可管理客户端访问授权") {
		return
	}
	var req createGrantReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	uid := strings.TrimSpace(req.UserID)
	if uid == "" && strings.TrimSpace(req.Username) != "" {
		u, err := h.Store.GetUserByUsername(strings.TrimSpace(req.Username))
		if err != nil || u == nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "用户不存在"})
			return
		}
		uid = u.ID
	}
	if uid == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "user_id 或 username 必填"})
		return
	}
	expires := strings.TrimSpace(req.ExpiresAt)
	if expires == "" && req.Days > 0 {
		expires = time.Now().UTC().Add(time.Duration(req.Days) * 24 * time.Hour).Format(time.RFC3339)
	}
	tid := strings.TrimSpace(req.TenantID)
	if store.RequestsHostLog(req.Scopes) && (tid == "" || req.Scopes != store.ClientScopeHostLog) {
		c.JSON(400, gin.H{"message": "日志专用授权必须明确指定租户和单一范围"})
		return
	}
	if tid == "" {
		if ts, _ := h.Store.ListUserTenants(uid); len(ts) > 0 {
			tid = ts[0].ID
		}
	}
	sources, err := clientaccess.NormalizeSourceCIDRs(req.SourceCIDRs)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if req.QueryConcurrency < 0 || req.QueryTimeoutSec < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "查询配额和语句超时不能为负数"})
		return
	}
	it := &store.ClientAccessGrant{
		UserID:           uid,
		TenantID:         tid,
		Scopes:           req.Scopes,
		ExpiresAt:        expires,
		CreatedBy:        middleware.Username(c),
		Remark:           req.Remark,
		SourceCIDRs:      sources,
		QueryConcurrency: req.QueryConcurrency,
		QueryTimeoutSec:  req.QueryTimeoutSec,
		AllowedTenants:   req.AllowedTenants,
	}
	if err := h.Store.CreateClientAccessGrant(it); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": it})
}

func (h *ClientAccessHandler) UpdateGrantSources(c *gin.Context) {
	if !requireAdminViewer(h.Store, c, "仅管理员可管理客户端访问授权") {
		return
	}
	var req struct {
		SourceCIDRs      string  `json:"source_cidrs"`
		QueryConcurrency *int    `json:"query_concurrency"`
		QueryTimeoutSec  *int    `json:"query_timeout_sec"`
		AllowedTenants   *string `json:"allowed_tenant_ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if (req.QueryConcurrency != nil && *req.QueryConcurrency < 0) || (req.QueryTimeoutSec != nil && *req.QueryTimeoutSec < 0) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "查询配额和语句超时不能为负数"})
		return
	}
	if err := h.Store.UpdateClientAccessGrantSettings(c.Param("id"), req.SourceCIDRs, req.QueryConcurrency, req.QueryTimeoutSec, req.AllowedTenants); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

func (h *ClientAccessHandler) RevokeGrant(c *gin.Context) {
	if !requireAdminViewer(h.Store, c, "仅管理员可管理客户端访问授权") {
		return
	}
	if err := h.Store.RevokeClientAccessGrant(c.Param("id"), middleware.Username(c)); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

func (h *ClientAccessHandler) MyStatus(c *gin.Context) {
	g, err := h.Store.ActiveClientAccessGrantForUser(middleware.UserID(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"enabled":             h.Store.ClientAccessEnabled(),
		"enforce_machine_pat": h.Store.ClientAccessEnforceMachinePAT(),
		"has_grant":           g != nil,
		"grant":               g,
	})
}

type createPATReq struct {
	GrantID    string `json:"host_log_grant_id,omitempty"`
	Name       string `json:"name"`
	ClientType string `json:"client_type"`
	Scopes     string `json:"scopes"` // 可选；默认跟随授权；credential 须全局开关
	ExpiresAt  string `json:"expires_at"`
	Days       int    `json:"days"`
}

func (h *ClientAccessHandler) ListMyPATs(c *gin.Context) {
	uid := middleware.UserID(c)
	admin := false
	if h.Store != nil {
		ok, err := h.Store.UserIsAdmin(uid)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
			return
		}
		admin = ok
	}
	scope := uid
	if admin {
		scope = ""
	}
	if !admin && strings.TrimSpace(uid) == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "unauthorized"})
		return
	}
	rows, err := h.Store.ListClientPATRows(c.Request.Context(), scope)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	filtered := store.SelectClientPATs(rows, c.Query("status"), c.Query("q"), admin, time.Now())
	page, _ := strconv.Atoi(c.Query("page"))
	pageSize, _ := strconv.Atoi(c.Query("page_size"))
	list, total := pageClientPATs(filtered, page, pageSize)
	c.JSON(http.StatusOK, gin.H{"data": list, "total": total, "is_admin": admin})
}

func pageClientPATs(rows []store.ClientPAT, page, pageSize int) ([]store.ClientPAT, int) {
	if page <= 0 {
		page = 1
	}
	switch pageSize {
	case 10, 20, 30, 50, 100:
	default:
		pageSize = 10
	}
	total := len(rows)
	if total == 0 {
		return []store.ClientPAT{}, 0
	}
	start := (page - 1) * pageSize
	if start >= total {
		return []store.ClientPAT{}, total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return rows[start:end], total
}

func (h *ClientAccessHandler) CreateMyPAT(c *gin.Context) {
	uid := middleware.UserID(c)
	var req createPATReq
	bindErr := c.ShouldBindJSON(&req)
	var g *store.ClientAccessGrant
	var err error
	if req.GrantID != "" || store.RequestsHostLog(req.Scopes) {
		if bindErr != nil || req.GrantID == "" || req.Scopes != store.ClientScopeHostLog {
			c.JSON(400, gin.H{"message": "日志专用令牌须指定独立范围和授权"})
			return
		}
		g, err = h.Store.HostLogGrant(c.Request.Context(), req.GrantID, uid, middleware.TenantID(c))
	} else {
		g, err = h.Store.ActiveClientAccessGrantForUser(uid)
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if g == nil {
		c.JSON(http.StatusForbidden, gin.H{"message": "未开通本地 AI/CLI/MCP 访问授权，请联系管理员"})
		return
	}
	expires := store.ClampNewPATExpiry(req.ExpiresAt, req.Days, time.Now().UTC())
	raw, prefix, err := store.GenerateScopedPAT(g.Scopes)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	ct := strings.ToLower(strings.TrimSpace(req.ClientType))
	if ct == "" {
		ct = "mcp"
	}
	scopes := g.Scopes
	if s := strings.TrimSpace(req.Scopes); s != "" {
		scopes = s
	}
	if g.FromClientApplication() || g.Scopes == store.ClientScopeHostLog {
		scopes = store.ClientScopeQuery
		if g.Scopes == store.ClientScopeHostLog {
			scopes = g.Scopes
			c.Header("Cache-Control", "no-store")
		}
		if end, err := time.Parse(time.RFC3339, g.ExpiresAt); err == nil {
			if until, _ := time.Parse(time.RFC3339, expires); until.After(end) {
				expires = g.ExpiresAt
			}
		}
	}
	it := &store.ClientPAT{
		UserID:      uid,
		GrantID:     g.ID,
		Name:        req.Name,
		TokenPrefix: prefix,
		Scopes:      scopes,
		ClientType:  ct,
		ExpiresAt:   expires,
	}
	if err := h.Store.CreateClientPAT(it, raw); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": it, "token": raw, "hint": "请立即保存令牌，之后无法再查看明文"})
}

func (h *ClientAccessHandler) RevokeMyPAT(c *gin.Context) {
	if err := h.Store.RevokeClientPAT(c.Param("id"), middleware.UserID(c)); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

func (h *ClientAccessHandler) ListKeeplus(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"data": keeplusdist.List(keeplusdist.DefaultRoots())})
}

func (h *ClientAccessHandler) DownloadKeeplus(c *gin.Context) {
	name := c.Param("name")
	path, err := keeplusdist.Open(keeplusdist.DefaultRoots(), name)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"message": err.Error()})
		return
	}
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	c.File(path)
}

func (h *ClientAccessHandler) ListAPIAudits(c *gin.Context) {
	if !requireAdminViewer(h.Store, c, "仅管理员可查看客户端接口审计") {
		return
	}
	page, _ := strconv.Atoi(c.Query("page"))
	pageSize, _ := strconv.Atoi(c.Query("page_size"))
	list, hasMore, err := h.Store.ListClientAPIAudits(c.Request.Context(), store.ClientAPIAuditFilter{
		Username:   c.Query("username"),
		ClientType: c.Query("client_type"),
		Page:       page,
		PageSize:   pageSize,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": list, "has_more": hasMore})
}
