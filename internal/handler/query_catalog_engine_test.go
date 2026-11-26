package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestQueryCatalogRejectsUnknownEngine(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := &DatabaseHandler{}
	r.GET("/query/catalog", h.QueryCatalog)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/query/catalog?engine=mysql", nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "redis") {
		t.Fatalf("body %s", w.Body.String())
	}
}
