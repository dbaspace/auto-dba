package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestBizServiceInvalidGrantFilters(t *testing.T) {
	for _, q := range []string{"grant_status=invalid", "grant_tenant_ids=a,,b", "grant_tenant_ids=%20"} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/config/services?"+q, nil)
		(&BizServiceHandler{}).List(c)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d", q, w.Code)
		}
	}
}
