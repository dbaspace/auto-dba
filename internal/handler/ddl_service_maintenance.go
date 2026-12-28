package handler

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

var serviceTicketNo = regexp.MustCompile("^T[0-9a-f]{12}$")

func serviceSession(c *gin.Context) bool {
	return middleware.AuthKind(c) == "jwt" && (middleware.ClientType(c) == "" || middleware.ClientType(c) == "browser") &&
		middleware.UserID(c) != "" && middleware.TenantID(c) != "" && middleware.Username(c) != ""
}

// Exact-number maintenance has a separate read projection. It must not call
// the general ticket detail handler or relax board / SQL visibility.
func (h *TicketHandler) DDLServiceMaintenance(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	if !serviceSession(c) {
		c.JSON(403, gin.H{"message": "请使用浏览器登录后操作"})
		return
	}
	var req store.ServiceRequest
	if c.Request.Method == http.MethodGet {
		req.Ticket = c.Query("ticket_no")
	} else if c.ShouldBindJSON(&req) != nil || len(req.IDs) == 0 || len(req.IDs) > 500 {
		c.JSON(400, gin.H{"message": "请核对工单及关联服务"})
		return
	}
	req.Ticket = strings.TrimSpace(req.Ticket)
	if len(req.Ticket) > 0 {
		req.Ticket = strings.ToUpper(req.Ticket[:1]) + strings.ToLower(req.Ticket[1:])
	}
	if !serviceTicketNo.MatchString(req.Ticket) {
		c.JSON(404, gin.H{"message": store.ErrServiceInvisible.Error()})
		return
	}
	out, err := h.Store.MaintainService(c.Request.Context(), middleware.ReviewActor(c), req, h.Secret)
	switch {
	case errors.Is(err, store.ErrServiceInvisible):
		c.JSON(404, gin.H{"message": store.ErrServiceInvisible.Error()})
	case errors.Is(err, store.ErrServiceTarget), errors.Is(err, store.ErrServiceSelection):
		c.JSON(400, gin.H{"message": err.Error()})
	case errors.Is(err, store.ErrChangeConflict):
		c.JSON(409, gin.H{"message": "工单、服务或权限已变化，请刷新后重新预览"})
	case err != nil:
		c.JSON(500, gin.H{"message": "无法核对服务归属，请稍后重试"})
	default:
		c.JSON(200, gin.H{"data": out})
	}
}

func (h *TicketHandler) applyServiceRights(c *gin.Context, rows []releaseRow) {
	if !serviceSession(c) {
		return
	}
	var tickets []store.ReleaseDDL
	for _, r := range rows {
		if !r.serviceTenantActive {
			continue
		}
		for _, t := range r.members {
			if t.Status == store.StatusExecuted && t.TenantID == r.TenantID {
				tickets = append(tickets, t)
			}
		}
	}
	valid, err := h.Store.ServiceEditors(c.Request.Context(), middleware.ReviewActor(c), tickets)
	if err != nil {
		return
	}
	for i := range rows {
		services := make(map[string][]string)
		for j, t := range rows[i].members {
			if !rows[i].Restricted && j < len(rows[i].serviceIDs) && valid[t.ID] {
				services[t.ID] = append([]string{}, uniqueTrimmedIDs(strings.Split(rows[i].serviceIDs[j], ","))...)
			}
		}
		for _, refs := range [][]prodTicket{rows[i].TestTickets, rows[i].ProdTickets} {
			for j := range refs {
				refs[j].CanEditService = valid[refs[j].TicketID]
				if ids, ok := services[refs[j].TicketID]; ok {
					refs[j].ServiceIDs = &ids
				}
			}
		}
	}
}
