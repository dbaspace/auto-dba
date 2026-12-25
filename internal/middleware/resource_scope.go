package middleware

import (
	"context"
	"strings"

	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

const resourceOperatorKey = "resource_operator"

func ResourceOperator(c *gin.Context) bool { return c.GetBool(resourceOperatorKey) }

// 只在资源管理接口扩展权限。终端、查询、工单和其他使用相同资源的接口不继承。
func resourceRoute(path string) bool {
	switch path {
	case "/tenants/grant-users", "/tenants", "/tenants/:id/impersonate", "/tenants/exit-impersonate",
		"/tenants/:id/grants", "/tenants/:id/grant-resources", "/tenants/:id/grants/batch", "/tenants/:id/grants/batch-delete", "/tenants/:id/grants/:grantId",
		"/instances", "/instances/:id", "/instances/visible-types", "/instances/:id/approver-template",
		"/databases", "/databases/:id", "/databases/batch", "/databases/batch-delete", "/databases/:id/approver-template", "/databases/batch-approver-template", "/databases/batch-access-users", "/databases/batch-approvers", "/databases/batch-remove-approvers",
		"/connectors", "/connectors/:id", "/access-domains", "/access-domains/:id", "/access-domains/batch-delete", "/access-domains/:id/approvers", "/access-domains/batch-approvers", "/access-domains/batch-remove-approvers",
		"/tenant-acl-options":
		return true
	}
	return path == "/config/services" || strings.HasPrefix(path, "/config/services/")
}

// 划拨会改变归属，仅平台管理员使用，和只读授权分开。
func assignmentRoute(path string) bool {
	switch path {
	case "/instances/:id/assign-tenant", "/databases/assign-tenant", "/databases/:id/assign-tenant",
		"/access-domains/assign-tenant", "/access-domains/:id/assign-tenant", "/connectors/assign-tenant",
		"/sr-cluster/clusters/:id/assign-tenant", "/db-deploy/clusters/:id/assign-tenant":
		return true
	}
	return false
}

func resourceLookup(path string) bool {
	switch path {
	case "/auth/me", "/menus/mine", "/tenants/mine", "/tenants/plan-options", "/environments", "/regions", "/regions/:id/envs", "/global-args", "/k8s/clusters", "/approver-templates", "/instances/:id/databases", "/db-deploy/engines", "/db-deploy/releases", "/sr-cluster/releases":
		return true
	}
	return false
}

type scopeStore interface {
	UserIsPlatformAdmin(string) (bool, error)
	GetTenant(string) (*store.Tenant, error)
	ResourceOperator(string) bool
	IsActiveTenantMember(string, string) (bool, error)
	TicketReviewRole(context.Context, store.TicketReviewActor) store.TicketReviewRole
}

func ResourceScope(db *store.DB) gin.HandlerFunc {
	if db == nil {
		return resourceScope(nil)
	}
	return resourceScope(db)
}

func resourceScope(db scopeStore) gin.HandlerFunc {
	return func(c *gin.Context) {
		path := strings.TrimPrefix(c.FullPath(), "/api/v1")
		imp := IsImpersonating(c)
		if db == nil || IsPATAuth(c) || path == "/auth/logout" {
			c.Next()
			return
		}
		uid := UserID(c)
		if assignmentRoute(path) {
			admin, err := db.UserIsPlatformAdmin(uid)
			if err == nil && admin {
				c.Set(resourceOperatorKey, true)
			}
			c.Next()
			return
		}
		read := c.Request.Method == "GET"
		managed := resourceRoute(path) && (path != "/tenants" || read)
		// 工单、查询和配置页共用列表接口。管理页可显式请求平台范围，管理员租户模式保留全量视野。
		if read {
			switch path {
			case "/instances", "/databases", "/access-domains", "/connectors", "/sr-cluster/clusters", "/db-deploy/clusters":
				managed = imp || c.Query("scope") == "platform"
			}
		}
		if !managed && !imp {
			c.Next()
			return
		}
		if !managed {
			admin, err := db.UserIsPlatformAdmin(uid)
			if err == nil && admin {
				c.Next()
				return
			}
			if err == nil && ticketReviewRoute(c.Request.Method, path) {
				if role := TicketReviewRole(c, db); role.CanViewClients() {
					c.Set(clientReviewOnlyKey, role != store.ReviewBuiltinAdmin)
					c.Next()
					return
				}
			}
			if !read || !resourceLookup(path) {
				c.AbortWithStatusJSON(403, gin.H{"message": "当前租户模式无权使用此功能，请退出后重试"})
				return
			}
		}
		op := db.ResourceOperator(uid)
		if imp && path != "/tenants/exit-impersonate" {
			// 工作租户只决定会话上下文，授权的来源由选中的租户行和资源归属决定。
			t, err := db.GetTenant(TenantID(c))
			if !op || err != nil || t == nil || t.Status != store.TenantStatusActive {
				c.AbortWithStatusJSON(403, gin.H{"message": "租户模式权限已失效"})
				return
			}
		}
		c.Set(resourceOperatorKey, op)
		c.Next()
	}
}
