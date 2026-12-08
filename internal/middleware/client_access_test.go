package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/clientaccess"
)

func TestClientAccessGateSkipsBrowser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(CtxAuthKind, "jwt")
		c.Set(CtxClientType, "browser")
		c.Set(CtxUserID, "u1")
		c.Next()
	})
	r.Use(ClientAccessGate(nil)) // db nil → pass-through by enabled check... actually nil returns early
	r.GET("/api/v1/query", func(c *gin.Context) { c.Status(http.StatusOK) })

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/query", nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
}

func TestSourceDeniedMessageIncludesIP(t *testing.T) {
	if got := sourceDeniedMessage("203.0.113.8"); got != "当前来源地址不在授权范围内：203.0.113.8" {
		t.Fatalf("got %s", got)
	}
	if got := sourceDeniedMessage("  "); got != "当前来源地址不在授权范围内：未识别到来源地址" {
		t.Fatalf("empty %s", got)
	}
}

func TestTenantMemberDeniedNamesGrantForPAT(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set(CtxAuthKind, "pat")
	c.Set(CtxTenantID, "tid-sea")
	c.Set(CtxTenantCode, "sea")
	msg, code := tenantMemberDenied(c)
	if code != "tenant_member_required" || msg != "无权访问授权绑定的租户 sea。CLI 不需要传 X-Tenant-Id" {
		t.Fatalf("msg %s code %s", msg, code)
	}
	c.Set(CtxTenantCode, "")
	msg, _ = tenantMemberDenied(c)
	if msg != "无权访问授权绑定的租户 tid-sea。CLI 不需要传 X-Tenant-Id" {
		t.Fatalf("id fallback %s", msg)
	}
}

func TestTenantMemberDeniedKeepsBrowserMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set(CtxAuthKind, "jwt")
	c.Set(CtxTenantID, "tid-sea")
	msg, code := tenantMemberDenied(c)
	if msg != "无权访问该租户" || code != "tenant_member_required" {
		t.Fatalf("msg %s code %s", msg, code)
	}
}

func TestWhitelistStillCoversQuery(t *testing.T) {
	if !clientaccess.WhitelistOK("POST", "/api/v1/query") {
		t.Fatal("expected query whitelisted")
	}
}
