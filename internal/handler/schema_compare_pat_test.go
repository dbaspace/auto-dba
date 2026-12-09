package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/dbmig"
)

func TestPATCompareUsageDoesNotCreate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := &MigrationHandler{}
	r.POST("/api/v1/query/schema-compare", h.PATSchemaCompareCreate)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/query/schema-compare", strings.NewReader(`{"left":"db_ods"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	var body struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body.Message, dbmig.CompareUsage) {
		t.Fatalf("应返回比较用法: %s", body.Message)
	}
}
