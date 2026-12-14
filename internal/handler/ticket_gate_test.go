package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestGateDDLReleaseEarlyPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &TicketHandler{}
	r := gin.New()
	r.GET("/api/v1/gates/ddl-release", h.GateDDLRelease)

	t.Run("empty blocks", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/gates/ddl-release", nil)
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status %d body %s", w.Code, w.Body.String())
		}
		var body gateReleaseBody
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if !body.Blocking || body.Message != "未指定检查范围" {
			t.Fatalf("body %+v", body)
		}
	})

	t.Run("version without ddl passes", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/gates/ddl-release?release_version=v1.2.3", nil)
		r.ServeHTTP(w, req)
		var body gateReleaseBody
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Blocking || body.Message != "当前版本无 DDL：v1.2.3" {
			t.Fatalf("body %+v", body)
		}
		if body.ReleaseVersion != "v1.2.3" || body.CheckedAt == "" {
			t.Fatalf("version or time missing: %+v", body)
		}
	})

	t.Run("version does not pass a ticket scope", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/gates/ddl-release?release_version=v9&ticket_no=Te1", nil)
		r.ServeHTTP(w, req)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("scoped query must not pass without storage: %d %s", w.Code, w.Body.String())
		}
	})
}
