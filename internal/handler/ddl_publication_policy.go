package handler

import (
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
	"strconv"
)

func publicationMinimum(events []store.DDLEvent) int {
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.Kind == "publication_minimum" && e.TestID == "@publication" {
			if n, err := strconv.Atoi(e.Value); err == nil && n >= 50 && n <= 100 {
				return n
			}
		}
	}
	return 50
}
func (h *TicketHandler) PublicationPolicy(c *gin.Context) {
	tid := middleware.TenantID(c)
	if !h.changeAdmin(c) || middleware.UserID(c) == "" {
		c.JSON(403, gin.H{"message": "仅工作租户管理员可维护"})
		return
	}
	if c.Request.Method == "POST" {
		var req struct {
			Minimum int
			Tenant  string
		}
		if c.ShouldBindJSON(&req) != nil || req.Tenant != tid || req.Minimum < 50 || req.Minimum > 100 {
			c.JSON(400, gin.H{"message": "请核对租户及关联度范围 50–100"})
			return
		}
		if err := h.Store.SaveDDLEvent(store.DDLEvent{TenantID: tid, TestID: "@publication", Kind: "publication_minimum", Actor: middleware.Username(c), Value: strconv.Itoa(req.Minimum), Reason: "调整生产 DDL 最低关联度"}); err != nil {
			c.JSON(500, gin.H{"message": "保存失败"})
			return
		}
	}
	events, err := h.Store.DDLEvents(tid)
	if err != nil {
		c.JSON(500, gin.H{"message": "读取失败"})
		return
	}
	c.JSON(200, gin.H{"tenant": tid, "minimum": publicationMinimum(events)})
}
