package handler

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
)

// 收藏按数据库 ID，历史按实例 ID 和库名匹配。不同实例的同名库不能相互替代。
func (h *DatabaseHandler) queryRecordScope(c *gin.Context) (map[string]bool, map[[2]string]bool, error) {
	dbs, _, err := h.Store.ListQueryCatalog(middleware.TenantID(c), middleware.UserID(c), middleware.Username(c), middleware.Role(c))
	if err != nil {
		return nil, nil, err
	}
	ids := make(map[string]bool, len(dbs))
	names := make(map[[2]string]bool, len(dbs))
	for _, db := range dbs {
		ids[db.ID] = true
		names[[2]string{db.InstanceID, db.DBName}] = true
	}
	return ids, names, nil
}

func (h *DatabaseHandler) ListQueryFavorites(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	list, err := h.Store.ListQueryFavorites(c.Request.Context(), favoriteOwner(c), 100)
	if err != nil {
		favoriteError(c, err)
		return
	}
	if middleware.IsPATAuth(c) {
		for i := range list {
			list[i].SQL = ""
		}
	} else if len(list) > 0 && !platformAdminAuditing(h.Store, c) {
		ids, _, err := h.queryRecordScope(c)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": "无法验证数据库权限"})
			return
		}
		visible := list[:0]
		for _, item := range list {
			if (item.UserID == "" || item.UserID == middleware.UserID(c)) && ids[item.DatabaseID] {
				visible = append(visible, item)
			}
		}
		list = visible
	}
	c.JSON(http.StatusOK, gin.H{"data": list})
}

func favoriteOwner(c *gin.Context) store.FavoriteOwner {
	return store.FavoriteOwner{UserID: middleware.UserID(c), TenantID: middleware.TenantID(c), Username: middleware.Username(c), Role: middleware.Role(c)}
}

func favoriteError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		c.JSON(http.StatusNotFound, gin.H{"message": "收藏不存在或已不可用"})
	case errors.Is(err, store.ErrFavoriteRequest):
		c.JSON(http.StatusBadRequest, gin.H{"message": store.ErrFavoriteRequest.Error()})
	case errors.Is(err, store.ErrFavoriteTarget):
		c.JSON(http.StatusForbidden, gin.H{"message": store.ErrFavoriteTarget.Error()})
	case errors.Is(err, store.ErrFavoriteConflict), errors.Is(err, store.ErrFavoriteName), errors.Is(err, store.ErrFavoriteAmbiguous):
		c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"message": "收藏操作失败，请稍后重试"})
	}
}

func (h *DatabaseHandler) SearchQueryFavorites(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	if middleware.IsPATAuth(c) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	var raw json.RawMessage
	var req store.FavoriteSearch
	input := json.NewDecoder(c.Request.Body)
	if input.Decode(&raw) != nil || json.Unmarshal(raw, &req) != nil {
		favoriteError(c, store.ErrFavoriteRequest)
		return
	}
	browser := middleware.AuthKind(c) == "jwt" && middleware.ClientType(c) == "browser"
	if req.Mode == "unavailable_detail" {
		if !browser {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if input.Decode(&struct{}{}) != io.EOF {
			favoriteError(c, store.ErrFavoriteRequest)
			return
		}
		h.readUnavailableFavorite(c, raw)
		return
	}
	result, err := h.Store.SearchQueryFavorites(c.Request.Context(), favoriteOwner(c), req)
	if err != nil {
		favoriteError(c, err)
		return
	}
	result.CanViewUnavailable = browser && result.Counts != nil && result.Counts.Unavailable > 0
	c.JSON(http.StatusOK, result)
}

func (h *DatabaseHandler) readUnavailableFavorite(c *gin.Context, raw json.RawMessage) {
	owner := favoriteOwner(c)
	defer func() {
		// 不记录请求、编号、名称或正文，也不把查看动作记入 SQL 执行历史。
		log.Printf("favorite.view_unavailable tenant=%q user=%q status=%d", owner.TenantID, owner.UserID, c.Writer.Status())
	}()
	var req struct {
		Mode      string  `json:"mode"`
		Ref       string  `json:"ref"`
		UpdatedAt *string `json:"updated_at"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || req.UpdatedAt == nil {
		favoriteError(c, store.ErrFavoriteRequest)
		return
	}
	detail, err := h.Store.ReadUnavailableFavorite(c.Request.Context(), owner, req.Ref, *req.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, store.ErrFavoriteTarget) {
		c.JSON(http.StatusNotFound, gin.H{"message": "收藏不存在或无法访问"})
		return
	}
	if err != nil {
		favoriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"user_id": owner.UserID, "tenant_id": owner.TenantID, "unavailable_detail": detail})
}

func (h *DatabaseHandler) CreateQueryFavorite(c *gin.Context) {
	h.writeFavorite(c, http.MethodPost)
}

// 其他窗口切换登录账号时，请求可能已使用新令牌。客户端身份只作一致性校验，
// 数据归属仍完全取自登录态。专用路径避免旧服务把本机保存当成普通提交。
type localFavoriteScope struct {
	UserID   string `json:"user_id"`
	TenantID string `json:"tenant_id"`
}

func localFavoriteOwner(c *gin.Context, body any, scope *localFavoriteScope) (store.FavoriteOwner, bool) {
	c.Header("Cache-Control", "private, no-store")
	owner := favoriteOwner(c)
	if middleware.AuthKind(c) != "jwt" || middleware.ClientType(c) != "browser" {
		c.AbortWithStatus(http.StatusForbidden)
		return owner, false
	}
	input := json.NewDecoder(c.Request.Body)
	input.DisallowUnknownFields()
	if input.Decode(body) != nil || input.Decode(&struct{}{}) != io.EOF {
		favoriteError(c, store.ErrFavoriteRequest)
		return owner, false
	}
	if owner.UserID == "" || owner.TenantID == "" || owner.UserID != scope.UserID || owner.TenantID != scope.TenantID {
		c.AbortWithStatus(http.StatusForbidden)
		return owner, false
	}
	return owner, true
}

func (h *DatabaseHandler) CheckLocalFavorites(c *gin.Context) {
	var req struct {
		localFavoriteScope
		IDs []string `json:"ids"`
	}
	owner, ok := localFavoriteOwner(c, &req, &req.localFavoriteScope)
	if !ok {
		return
	}
	ids, err := h.Store.CheckLocalFavorites(c.Request.Context(), owner, req.IDs)
	if err != nil {
		favoriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"user_id": owner.UserID, "tenant_id": owner.TenantID, "existing_ids": ids})
}

func (h *DatabaseHandler) SaveLocalFavorite(c *gin.Context) {
	var req struct {
		localFavoriteScope
		SourceID string `json:"source_id"`
		store.FavoriteWrite
	}
	owner, ok := localFavoriteOwner(c, &req, &req.localFavoriteScope)
	if !ok {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	item, err := h.Store.SaveLocalFavorite(c.Request.Context(), owner, req.SourceID, req.FavoriteWrite)
	if err != nil {
		favoriteError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{
		"id": item.ID, "version": item.Version, "user_id": item.UserID, "tenant_id": item.TenantID,
	}})
}

func (h *DatabaseHandler) UpdateQueryFavorite(c *gin.Context) {
	h.writeFavorite(c, http.MethodPut)
}

func (h *DatabaseHandler) DeleteQueryFavorite(c *gin.Context) {
	h.writeFavorite(c, http.MethodDelete)
}

func (h *DatabaseHandler) writeFavorite(c *gin.Context, method string) {
	c.Header("Cache-Control", "private, no-store")
	if middleware.IsPATAuth(c) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	var w store.FavoriteWrite
	if method == http.MethodDelete {
		w.Operation = "delete"
		w.Version = c.Query("version")
	} else {
		if c.ShouldBindJSON(&w) != nil {
			favoriteError(c, store.ErrFavoriteRequest)
			return
		}
		if (method == http.MethodPost && w.Operation != "" && w.Operation != "save" && w.Operation != "saveas") ||
			(method == http.MethodPut && w.Operation != "" && w.Operation != "rename" && w.Operation != "update") {
			favoriteError(c, store.ErrFavoriteRequest)
			return
		}
		w.Name = strings.TrimSpace(w.Name)
		w.DatabaseID = strings.TrimSpace(w.DatabaseID)
		w.DBName = strings.TrimSpace(w.DBName)
		w.Env = strings.TrimSpace(w.Env)
		w.SQL = strings.TrimSpace(w.SQL)
		if w.Operation == "rename" {
			w.SQL = ""
		} else if w.SQL == "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": "SQL 不能为空"})
			return
		}
		if w.Name == "" && method == http.MethodPost {
			w.Name = w.DBName
			if w.Name == "" {
				w.Name = "未命名"
			}
		}
		if w.Name == "" {
			c.JSON(http.StatusBadRequest, gin.H{"message": "请输入名称"})
			return
		}
	}
	if method != http.MethodPost {
		w.ID = strings.TrimSpace(c.Param("id"))
		if w.ID == "" {
			favoriteError(c, store.ErrFavoriteRequest)
			return
		}
	}
	item, err := h.Store.WriteQueryFavorite(c.Request.Context(), favoriteOwner(c), w)
	if err != nil {
		favoriteError(c, err)
		return
	}
	if method == http.MethodDelete {
		c.JSON(http.StatusOK, gin.H{"ok": true})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": item})
}

func (h *DatabaseHandler) ListMyQueryHistory(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	list, err := h.Store.ListMyQueryAudits(middleware.Username(c), middleware.TenantID(c), 100)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if middleware.IsPATAuth(c) {
		for i := range list {
			list[i].Statement = ""
		}
	} else if len(list) > 0 && !platformAdminAuditing(h.Store, c) {
		_, names, err := h.queryRecordScope(c)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": "无法验证数据库权限"})
			return
		}
		visible := list[:0]
		for _, item := range list {
			if (item.UserID == "" || item.UserID == middleware.UserID(c)) && names[[2]string{item.InstanceID, item.Target}] {
				visible = append(visible, item)
			}
		}
		list = visible
	}
	c.JSON(http.StatusOK, gin.H{"data": list})
}
