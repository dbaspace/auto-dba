package router

import (
	"auto-dba/internal/clientaccess"
	"auto-dba/internal/handler"
	"auto-dba/internal/hostlog"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
	"net/http/httptest"
	"testing"
)

func TestHostLogRoute(t *testing.T) {
	// Deliberately no database driver. Authentication must stop at the token type.
	db := new(store.DB)
	auth := &handler.AuthHandler{Store: db}
	for _, deps := range []Deps{{}, {Auth: auth}, {Auth: auth, ClientAccess: &handler.ClientAccessHandler{Store: db}}} {
		e := gin.New()
		registerHostLogs(e, deps)
		routes := e.Routes()
		if deps.ClientAccess == nil {
			if len(routes) > 0 {
				t.Fatal("missing gate")
			}
			continue
		}
		if len(routes) != 1 || routes[0].Path != hostlog.Route || routes[0].Method != "POST" || clientaccess.WhitelistOK("POST", hostlog.Route) {
			t.Fatal("route exposed")
		}
	}
	e := gin.New()
	e.Use(middleware.Auth(nil, db, nil))
	e.Any("/*path", func(c *gin.Context) { t.Fatal("log PAT reached legacy handler") })
	for _, path := range []string{"/query", "/query/catalog", "/instances/i/redis/execute", "/instances/i/kafka/topics", "/instances/i/open-terminal", "/db-accounts/x", "/users", "/client-access/pats", "/backup/agents"} {
		req := httptest.NewRequest("POST", "/api/v1"+path, nil)
		req.Header.Set("Authorization", "Bearer "+store.HostLogPrefix+"synthetic")
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		if w.Code != 401 {
			t.Fatal(path, w.Code)
		}
	}
}
