package middleware

import (
	"context"
	"net/http"

	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

const (
	reviewRoleKey       = "ticket_review_role"
	clientReviewOnlyKey = "client_ticket_review_only"
)

// 仅匹配 Gin 注册的路由模版。提交、转派、撤销、执行、下载等接口不在授权内。
func ticketReviewRoute(method, path string) bool {
	switch method {
	case http.MethodGet:
		switch path {
		case "/tickets", "/tickets/:id", "/tickets/todos", "/tickets/dashboard/stats", "/tickets/activities":
			return true
		}
	case http.MethodPut:
		return path == "/tickets/:id/approve" || path == "/tickets/:id/reject"
	}
	return false
}

func ReviewActor(c *gin.Context) store.TicketReviewActor {
	return store.TicketReviewActor{UserID: UserID(c), Username: Username(c), TenantID: TenantID(c), Impersonating: IsImpersonating(c)}
}

// 仅在本次请求内复用，客户端审批事务会再次读取资格。
func TicketReviewRole(c *gin.Context, db interface {
	TicketReviewRole(context.Context, store.TicketReviewActor) store.TicketReviewRole
}) store.TicketReviewRole {
	if AuthKind(c) != "jwt" || (ClientType(c) != "" && ClientType(c) != "browser") || UserID(c) == "" || Username(c) == "" || TenantID(c) == "" {
		return ""
	}
	if v, ok := c.Get(reviewRoleKey); ok {
		role, _ := v.(store.TicketReviewRole)
		return role
	}
	role := db.TicketReviewRole(c.Request.Context(), ReviewActor(c))
	c.Set(reviewRoleKey, role)
	return role
}

func ClientReviewOnly(c *gin.Context) bool {
	return c.GetBool(clientReviewOnlyKey)
}
