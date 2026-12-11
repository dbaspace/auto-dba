package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestBrowserCORSSameSiteHostPort(t *testing.T) {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(browserCORS())
	e.POST("/api/v1/auth/login", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	cases := []struct {
		name   string
		origin string
		host   string
		fwd    string
		want   int
	}{
		{name: "host with default port", origin: "http://keeplus.universe.restosuite.cn", host: "keeplus.universe.restosuite.cn:80", want: http.StatusOK},
		{name: "forwarded host", origin: "http://keeplus.universe.restosuite.cn", host: "auto-dba.svc:8800", fwd: "keeplus.universe.restosuite.cn:80", want: http.StatusOK},
		{name: "localhost dev", origin: "http://localhost:5173", host: "keeplus.universe.restosuite.cn", want: http.StatusOK},
		{name: "no origin", host: "keeplus.universe.restosuite.cn:80", want: http.StatusOK},
		{name: "other site", origin: "http://evil.example", host: "keeplus.universe.restosuite.cn", want: http.StatusForbidden},
		{name: "non-default port stays", origin: "http://example.com", host: "example.com:8800", want: http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{}`))
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.fwd != "" {
				req.Header.Set("X-Forwarded-Host", tc.fwd)
			}
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			e.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}
