package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/dbprobe"
	"auto-dba/internal/middleware"
)

func TestPATMissingLimitMessageIsAudited(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var gotStatus int
	var gotMsg string
	prev := middleware.ClientAPIAuditRecorderForTest
	middleware.ClientAPIAuditRecorderForTest = func(status int, msg string) {
		gotStatus = status
		gotMsg = msg
	}
	t.Cleanup(func() { middleware.ClientAPIAuditRecorderForTest = prev })

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.CtxAuthKind, "pat")
		c.Set(middleware.CtxClientType, "cli")
		c.Next()
	})
	r.Use(func(c *gin.Context) {
		middleware.CaptureClientResultForTest(nil, c)
	})
	h := &DatabaseHandler{}
	r.POST("/api/v1/query", h.Query)
	r.GET("/api/v1/query/catalog", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"data": gin.H{}})
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/query", strings.NewReader(`{"database_id":"db1","sql":"select 1"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	want := dbprobe.PATSelectLimitMessage(0, 1)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), want) {
		t.Fatalf("response %d %s", w.Code, w.Body.String())
	}
	if gotStatus != http.StatusBadRequest || gotMsg != want {
		t.Fatalf("audit status=%d msg=%q", gotStatus, gotMsg)
	}

	gotStatus, gotMsg = 0, "stale"
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/query/catalog", nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || gotStatus != http.StatusOK || gotMsg != "" {
		t.Fatalf("catalog response %d audit status=%d msg=%q", w.Code, gotStatus, gotMsg)
	}
}
