package handler

import (
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
)

// QueryCatalog GET /query/catalog
// 查询页尚未执行 SQL 时，只返回当前用户有权看到的已登记库。
func (h *DatabaseHandler) QueryCatalog(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	engine := strings.ToLower(strings.TrimSpace(c.Query("engine")))
	switch engine {
	case "", "sql":
	case "redis", "kafka":
		h.queryEngineCatalog(c, engine)
		return
	default:
		c.JSON(http.StatusBadRequest, gin.H{"message": "engine 仅支持 redis 或 kafka"})
		return
	}
	if h == nil || h.Store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "查询目录不可用"})
		return
	}
	var dbs []store.QueryCatalogDB
	var insts []store.QueryCatalogInstance
	var err error
	if middleware.IsPATAuth(c) {
		ids, terr := h.patVisibleTenantIDs(c)
		if terr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": terr.Error()})
			return
		}
		dbs, insts, err = h.Store.ListQueryCatalogForTenants(
			ids,
			middleware.UserID(c),
			middleware.Username(c),
			middleware.Role(c),
		)
	} else {
		dbs, insts, err = h.Store.ListQueryCatalog(
			middleware.TenantID(c),
			middleware.UserID(c),
			middleware.Username(c),
			middleware.Role(c),
		)
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if dbs == nil {
		dbs = []store.QueryCatalogDB{}
	}
	if insts == nil {
		insts = []store.QueryCatalogInstance{}
	}
	payload := gin.H{"databases": dbs, "instances": insts}
	if !middleware.IsPATAuth(c) {
		payload["user_id"] = middleware.UserID(c)
		payload["tenant_id"] = middleware.TenantID(c)
	}
	c.JSON(http.StatusOK, gin.H{"data": payload})
}

// queryEngineCatalog 只返回该用户可见的 Redis 或 Kafka 实例，不含主机、账号和密码。
// 不带 engine 时仍走 ListQueryCatalog，查询页结果不变。
func (h *DatabaseHandler) queryEngineCatalog(c *gin.Context, engine string) {
	if h == nil || h.Store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "查询目录不可用"})
		return
	}
	tid := middleware.TenantID(c)
	list, err := h.Store.ListInstancesInTenant(tid, "", "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	matched := make([]store.Instance, 0)
	for _, it := range list {
		if strings.EqualFold(strings.TrimSpace(it.DBType), engine) {
			matched = append(matched, it)
		}
	}
	viewer := h.Store.ViewerOfInTenant(middleware.Username(c), middleware.Role(c), tid)
	matched = store.FilterVisibleInstances(matched, viewer)
	ids, err := grantedVisibleInstanceIDs(h.Store, tid, middleware.UserID(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	matched, err = appendInstancesByIDs(h.Store, matched, ids, engine, "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	insts := make([]store.QueryCatalogInstance, 0, len(matched))
	for _, it := range matched {
		insts = append(insts, store.QueryCatalogInstance{
			ID: it.ID, Name: it.Name, DBType: it.DBType, IDC: it.IDC,
		})
	}
	sort.Slice(insts, func(i, j int) bool { return insts[i].Name < insts[j].Name })
	c.JSON(http.StatusOK, gin.H{"data": gin.H{
		"databases": []store.QueryCatalogDB{},
		"instances": insts,
	}})
}
