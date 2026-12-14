package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/config"
	"auto-dba/internal/store"
)

func TestGateTokenRejectsMissingWrongAndPAT(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prev := config.Live()
	cfg := &config.Config{}
	cfg.Gate.Token = "gate-secret"
	config.BindLive(cfg)
	t.Cleanup(func() { config.BindLive(prev) })

	r := gin.New()
	r.Use(GateToken())
	r.GET("/api/v1/gates/ddl-release", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	cases := []struct {
		name   string
		header string
		value  string
		want   int
		body   string
	}{
		{name: "missing", want: http.StatusUnauthorized, body: "未提供门禁令牌"},
		{name: "wrong", header: "Authorization", value: "Bearer nope", want: http.StatusUnauthorized, body: "门禁令牌无效"},
		{name: "pat", header: "Authorization", value: "Bearer " + store.PATPrefix + "abc", want: http.StatusUnauthorized, body: "个人访问令牌不能调用门禁"},
		{name: "ok", header: "X-Gate-Token", value: "gate-secret", want: http.StatusOK, body: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/gates/ddl-release", nil)
			if tc.header != "" {
				req.Header.Set(tc.header, tc.value)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status %d body %s", w.Code, w.Body.String())
			}
			if tc.body != "" && !strings.Contains(w.Body.String(), tc.body) {
				t.Fatalf("body %s", w.Body.String())
			}
		})
	}
}

func TestGateTokenUnsetRejects(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prev := config.Live()
	config.BindLive(&config.Config{})
	t.Cleanup(func() { config.BindLive(prev) })

	r := gin.New()
	r.Use(GateToken())
	r.GET("/api/v1/gates/ddl-release", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/gates/ddl-release", nil)
	req.Header.Set("X-Gate-Token", "gate-secret")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unset token must fail closed: %d", w.Code)
	}
}
