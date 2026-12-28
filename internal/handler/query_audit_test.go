package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/store"
)

func TestFillInstanceAudit(t *testing.T) {
	it := &store.QueryAudit{}
	fillInstanceAudit(it, &store.Instance{ID: "i1", Host: "db.local", DBType: "mysql"})
	if it.InstanceID != "i1" || it.InstanceName != "db.local" || it.DBType != "mysql" {
		t.Fatalf("%+v", it)
	}
	it2 := &store.QueryAudit{}
	fillInstanceAudit(it2, &store.Instance{ID: "i2", Name: "prod", DomainName: "x", Host: "h", DBType: "redis"})
	if it2.InstanceName != "prod" {
		t.Fatalf("prefer name, got %q", it2.InstanceName)
	}
}

func TestRecordQueryAuditNilStore(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/api/v1/query", nil)
	recordQueryAudit(nil, c, &store.QueryAudit{Kind: "db", Statement: "select 1"})
}

func TestRequireAdminViewerWithoutStore(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/api/v1/query-audits", nil)
	if requireAdminViewer(nil, c, "仅管理员可查看查询审计") {
		t.Fatal("want deny")
	}
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("code=%d", w.Code)
	}
}

func TestListQueryAuditsRequiresAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/api/v1/query-audits", nil)
	h := &AuthHandler{}
	h.ListQueryAudits(c)
	if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestQueryAuditTimeRange(t *testing.T) {
	const start = "2026-12-28T09:50:44Z"
	const end = "2026-12-28T09:50:47Z"
	for _, tc := range []struct {
		name, from, to, wantFrom, wantTo string
	}{
		{"omitted", "", "", "", ""},
		{"from only", " " + start + " ", "", start, ""},
		{"to only", "", end, "", end},
		{"whole local day", "2026-12-28T00:00:00+08:00", "2026-12-28T23:59:59+08:00", "2026-12-27T16:00:00Z", "2026-12-28T15:59:59Z"},
		{"same second", start, "2026-12-28T04:50:44-05:00", start, start},
		{"compare instants", "2026-12-28T17:50:44+08:00", end, start, end},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from, to, err := queryAuditTimeRange(tc.from, tc.to)
			if err != nil || from != tc.wantFrom || to != tc.wantTo {
				t.Fatalf("got (%q, %q, %v), want (%q, %q)", from, to, err, tc.wantFrom, tc.wantTo)
			}
		})
	}
}

func TestQueryAuditTimeRangeInvalid(t *testing.T) {
	for _, tc := range [][2]string{
		{"2026-12-28", ""},
		{"", "2026-12-28T17:50:44"},
		{"2026-02-29T17:50:44Z", ""},
		{"", "2026-12-28T17:50:44.001Z"},
		{"2026-12-28T17:50:44+24:00", ""},
		{"", "2026-12-28T17:50:44+08:60"},
		{"2026-12-28T09:50:45Z", "2026-12-28T17:50:44+08:00"},
	} {
		if _, _, err := queryAuditTimeRange(tc[0], tc[1]); err == nil {
			t.Errorf("accepted invalid range %q", tc)
		}
	}
}
