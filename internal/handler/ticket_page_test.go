package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"auto-dba/internal/middleware"
	"github.com/gin-gonic/gin"
)

func TestOfflineTicketListPage(t *testing.T) {
	for _, tc := range []struct {
		query              string
		global, imp, paged bool
		page, size         int
	}{
		{"", true, true, false, 1, 20},
		{"", true, false, true, 1, 20},
		{"", false, false, true, 1, 20},
		{"page_size=15", true, true, true, 1, 15},
		{"page=3&page_size=500", true, true, true, 3, 100},
		{"page=-1&page_size=0", true, true, true, 1, 20},
		{"page=9223372036854775807&page_size=99", false, false, true, 1, 99},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/tickets?"+tc.query, nil)
		c.Set(middleware.CtxImpersonate, tc.imp)
		page, size := ticketListPage(c)
		if page != tc.page || size != tc.size || ticketListPaged(c, tc.global) != tc.paged {
			t.Errorf("%+v got %d/%d", tc, page, size)
		}
	}
}

func TestOfflineTicketListMissingScope(t *testing.T) {
	for _, user := range []string{"", "member"} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/tickets?scope=platform&tenant_id=other", nil)
		c.Set(middleware.CtxUsername, user)
		c.Set(middleware.CtxUserID, "id")
		(&TicketHandler{}).List(c)
		if w.Code != http.StatusBadRequest && w.Code != http.StatusUnauthorized {
			t.Fatal(w.Code)
		}
	}
}

func TestOfflineTicketRejectInvalidSchedule(t *testing.T) {
	for _, submit := range []gin.HandlerFunc{(&TicketHandler{}).Submit, (&CreateDBHandler{}).Submit, (&KafkaHandler{}).Create} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"scheduled_at":"not-a-date"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		submit(c)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "预约时间无效") {
			t.Fatal(w.Code, w.Body)
		}
	}
}
