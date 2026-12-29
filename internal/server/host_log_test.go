package server

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"

	"auto-dba/internal/hostlog"
	"github.com/gin-gonic/gin"
)

func TestHostLogPrivacy(t *testing.T) {
	old := gin.DefaultWriter
	defer func() { gin.DefaultWriter = old }()
	var out bytes.Buffer
	gin.DefaultWriter = &out
	e := gin.New()
	e.Use(gin.RecoveryWithWriter(&out), accessLogger())
	e.POST(hostlog.Route, func(c *gin.Context) {
		if c.Query("panic") != "" {
			panic("private-marker")
		}
		c.String(403, "private-marker")
	})
	e.POST("/api/v1/query", func(c *gin.Context) { c.Status(200) })
	for i, suffix := range []string{"?q=private-marker", "?panic=private-marker"} {
		req := httptest.NewRequest("POST", hostlog.Route+suffix, strings.NewReader("private-marker"))
		req.Header.Set("Authorization", "private-marker")
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		if w.Header().Get("Cache-Control") != "no-store" || i == 1 && w.Code != 503 || strings.Contains(out.String(), "private-marker") {
			t.Fatal("leak")
		}
	}
	out.Reset()
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/v1/query", nil))
	if !strings.Contains(out.String(), "/api/v1/query") {
		t.Fatal("legacy access log missing")
	}
}

func TestHostLogBindingPreviewPrivacy(t *testing.T) {
	old := gin.DefaultWriter
	defer func() { gin.DefaultWriter = old }()
	var out bytes.Buffer
	gin.DefaultWriter = &out
	e := gin.New()
	e.Use(gin.RecoveryWithWriter(&out), accessLogger())
	e.POST(hostlog.PreviewRoute, func(c *gin.Context) { panic("private-marker") })
	req := httptest.NewRequest("POST", hostlog.PreviewRoute+"?policy_ref=private-marker", strings.NewReader("private-marker"))
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	if w.Header().Get("Cache-Control") != "no-store" || w.Code != 503 || strings.Contains(out.String(), "private-marker") {
		t.Fatal("preview leak")
	}
}
