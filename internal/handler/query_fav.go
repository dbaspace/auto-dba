package handler

import (
	"database/sql"
	"errors"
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
	list, err := h.Store.ListQueryFavorites(middleware.Username(c), middleware.TenantID(c), 100)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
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

func (h *DatabaseHandler) CreateQueryFavorite(c *gin.Context) {
	var req struct {
		Name       string `json:"name"`
		DatabaseID string `json:"database_id"`
		DBName     string `json:"db_name"`
		Env        string `json:"env"`
		SQL        string `json:"sql"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	sqlText := strings.TrimSpace(req.SQL)
	if sqlText == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "SQL 不能为空"})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = strings.TrimSpace(req.DBName)
	}
	if name == "" {
		name = "未命名"
	}
	it := &store.QueryFavorite{
		TenantID:   middleware.TenantID(c),
		UserID:     middleware.UserID(c),
		Username:   middleware.Username(c),
		Name:       name,
		DatabaseID: strings.TrimSpace(req.DatabaseID),
		DBName:     strings.TrimSpace(req.DBName),
		Env:        strings.TrimSpace(req.Env),
		SQL:        sqlText,
	}
	if err := h.Store.CreateQueryFavorite(it); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": it})
}

func (h *DatabaseHandler) UpdateQueryFavorite(c *gin.Context) {
	var req struct {
		Name       string `json:"name"`
		DatabaseID string `json:"database_id"`
		DBName     string `json:"db_name"`
		Env        string `json:"env"`
		SQL        string `json:"sql"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	sqlText := strings.TrimSpace(req.SQL)
	if sqlText == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "SQL 不能为空"})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请输入名称"})
		return
	}
	it := &store.QueryFavorite{
		ID:         c.Param("id"),
		TenantID:   middleware.TenantID(c),
		Username:   middleware.Username(c),
		Name:       name,
		DatabaseID: strings.TrimSpace(req.DatabaseID),
		DBName:     strings.TrimSpace(req.DBName),
		Env:        strings.TrimSpace(req.Env),
		SQL:        sqlText,
	}
	if err := h.Store.UpdateQueryFavorite(it); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			c.JSON(http.StatusNotFound, gin.H{"message": "收藏不存在"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": it})
}

func (h *DatabaseHandler) DeleteQueryFavorite(c *gin.Context) {
	err := h.Store.DeleteQueryFavorite(c.Param("id"), middleware.Username(c), middleware.TenantID(c))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			c.JSON(http.StatusNotFound, gin.H{"message": "收藏不存在"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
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
