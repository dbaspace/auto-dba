package middleware

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

type reviewScopeStub struct {
	role   store.TicketReviewRole
	active bool
	checks int
}

func (s *reviewScopeStub) UserIsPlatformAdmin(string) (bool, error) {
	return s.role == store.ReviewBuiltinAdmin, nil
}
func (s *reviewScopeStub) GetTenant(string) (*store.Tenant, error) {
	if !s.active {
		return nil, nil
	}
	return &store.Tenant{Status: store.TenantStatusActive}, nil
}
func (*reviewScopeStub) ResourceOperator(string) bool                      { return false }
func (*reviewScopeStub) IsActiveTenantMember(string, string) (bool, error) { return false, nil }
func (s *reviewScopeStub) TicketReviewRole(_ context.Context, a store.TicketReviewActor) store.TicketReviewRole {
	s.checks++
	if a.TenantID != "B" || !a.Impersonating || a.Username == "" || a.UserID != "uid" {
		return ""
	}
	return s.role
}

func TestTicketReviewTenantGuard(t *testing.T) {
	const base = "/api/v1"
	db := &reviewScopeStub{role: store.ReviewDBA, active: true}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(CtxUserID, "uid")
		c.Set(CtxUsername, "reviewer")
		c.Set(CtxTenantID, "B")
		c.Set(CtxImpersonate, true)
		c.Set(CtxAuthKind, "jwt")
	}, resourceScope(db), tenantGuard(db))
	handle := func(c *gin.Context) {
		if ResourceOperator(c) || ClientReviewOnly(c) != (db.role != store.ReviewBuiltinAdmin) {
			t.Errorf("incorrect scope %s", c.FullPath())
		}
		c.Status(204)
	}
	allowed := []string{"GET /tickets", "GET /tickets/todos", "GET /tickets/:id", "GET /tickets/activities", "GET /tickets/dashboard/stats", "PUT /tickets/:id/approve", "PUT /tickets/:id/reject"}
	denied := []string{"POST /tickets", "GET /tickets/stats", "GET /tickets/targets", "PUT /tickets/:id/cancel", "PUT /tickets/:id/assignee", "PUT /tickets/:id/revise", "POST /tickets/:id/execute", "POST /tickets/:id/stop", "GET /tickets/:id/export/file", "GET /tickets/:id/sql-versions", "POST /migration/tasks/:id/approve", "GET /query-audits/stats"}
	for _, route := range append(allowed, denied...) {
		method, path, _ := strings.Cut(route, " ")
		router.Handle(method, base+path, handle)
	}
	check := func(route string, want int, header string) {
		method, path, _ := strings.Cut(route, " ")
		req := httptest.NewRequest(method, base+strings.ReplaceAll(path, ":id", "123")+"?type=ddl", nil)
		if header != "" {
			req.Header.Set(HeaderTenantID, header)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("%s %s: got %d want %d", db.role, route, w.Code, want)
		}
	}
	for _, role := range []store.TicketReviewRole{store.ReviewDBA, store.ReviewWhitelist} {
		db.role = role
		for _, route := range allowed {
			db.checks = 0
			check(route, 204, "")
			if db.checks != 1 {
				t.Fatalf("role checks %d", db.checks)
			}
		}
		for _, route := range denied {
			check(route, 403, "")
		}
		check(allowed[0], 403, "C")
		db.active = false
		check(allowed[0], 403, "")
		db.active = true
	}
	db.role = ""
	for _, route := range allowed {
		check(route, 403, "")
	}
	db.role = store.ReviewBuiltinAdmin
	for _, route := range allowed {
		check(route, 204, "")
	}
}

func TestTicketReviewRequiresBrowserAndTenant(t *testing.T) {
	db := &reviewScopeStub{role: store.ReviewBuiltinAdmin, active: true}
	for _, kind := range []string{"pat", "", "jwt"} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/", nil)
		c.Set(CtxAuthKind, kind)
		c.Set(CtxUserID, "uid")
		c.Set(CtxUsername, "admin")
		c.Set(CtxImpersonate, true)
		if TicketReviewRole(c, db) != "" {
			t.Fatal("missing tenant")
		}
		c.Set(CtxTenantID, "B")
		c.Set(CtxClientType, "cli")
		if TicketReviewRole(c, db) != "" {
			t.Fatal("non-browser reviewer")
		}
		c.Set(CtxClientType, "browser")
		if TicketReviewRole(c, db).CanViewClients() != (kind == "jwt") {
			t.Fatal(kind)
		}
	}
}
