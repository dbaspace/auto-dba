package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"auto-dba/internal/config"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
)

func TestCreateTenantOptionalFirstAdmin(t *testing.T) {
	cfgPath := filepath.Join("..", "..", "config", "config.yaml")
	if _, err := os.Stat(cfgPath); err != nil {
		t.Skip("no config/config.yaml")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil || cfg == nil || cfg.DB.DSN == "" {
		t.Skip("cannot load DSN via config/Nacos")
	}
	db, err := store.Open(cfg.DB.Driver, cfg.DB.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	role, err := db.GetRoleByCode("admin")
	if err != nil || role == nil {
		t.Fatal("admin role missing")
	}

	newUser := func(prefix string) *store.User {
		u := &store.User{Username: prefix + uuid.NewString()[:8], DisplayName: prefix, Role: "developer", RoleID: role.ID}
		if err := db.CreateUser(u, "x"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = db.Exec(`DELETE FROM tbl_tenant_members WHERE user_id=?`, u.ID)
			_, _ = db.Exec(`DELETE FROM tbl_user_roles WHERE user_id=?`, u.ID)
			_, _ = db.Exec(`DELETE FROM tbl_users WHERE id=?`, u.ID)
		})
		return u
	}
	creator := newUser("tca-c-")
	other := newUser("tca-o-")

	h := &TenantHandler{Store: db}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/tenants", func(c *gin.Context) {
		c.Set(middleware.CtxUserID, creator.ID)
		h.Create(c)
	})
	r.PUT("/tenants/:id", func(c *gin.Context) {
		c.Set(middleware.CtxUserID, creator.ID)
		h.Update(c)
	})

	post := func(body map[string]any) (int, map[string]any) {
		raw, _ := json.Marshal(body)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/tenants", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	cleanupTenant := func(id string) {
		if id == "" {
			return
		}
		t.Cleanup(func() {
			_, _ = db.Exec(`DELETE FROM tbl_tenant_members WHERE tenant_id=?`, id)
			_, _ = db.Exec(`DELETE FROM tbl_tenant_audit_logs WHERE tenant_id=?`, id)
			_, _ = db.Exec(`DELETE FROM tbl_tenants WHERE id=?`, id)
		})
	}
	memberIDs := func(tenantID string) map[string]bool {
		list, err := db.ListTenantMembers(tenantID)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, m := range list {
			out[m.UserID] = true
			hasAdmin := false
			for _, rid := range m.RoleIDs {
				if rid == role.ID {
					hasAdmin = true
				}
			}
			if !hasAdmin {
				t.Fatalf("member %s roles %v", m.UserID, m.RoleIDs)
			}
		}
		return out
	}

	code, body := post(map[string]any{"code": "tca-miss-" + uuid.NewString()[:6], "name": "missing admin", "admin_user_id": "no-such-user"})
	if code != http.StatusBadRequest || body["message"] != "首位租户管理员不存在" {
		t.Fatalf("missing user: code=%d body=%v", code, body)
	}

	code, body = post(map[string]any{"code": "tca-self-" + uuid.NewString()[:6], "name": "creator only"})
	if code != http.StatusOK {
		t.Fatalf("create: code=%d body=%v", code, body)
	}
	data, _ := body["data"].(map[string]any)
	id, _ := data["id"].(string)
	cleanupTenant(id)
	got := memberIDs(id)
	if len(got) != 1 || !got[creator.ID] {
		t.Fatalf("creator only: %+v", got)
	}

	code, body = post(map[string]any{
		"code": "tca-both-" + uuid.NewString()[:6], "name": "both admins", "admin_user_id": other.ID,
	})
	if code != http.StatusOK {
		t.Fatalf("create other: code=%d body=%v", code, body)
	}
	data, _ = body["data"].(map[string]any)
	id, _ = data["id"].(string)
	cleanupTenant(id)
	got = memberIDs(id)
	if len(got) != 2 || !got[creator.ID] || !got[other.ID] {
		t.Fatalf("both admins: %+v", got)
	}
	list, err := db.ListTenants()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AttachTenantAdminNames(list); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, item := range list {
		if item.ID == id {
			names = item.AdminNames
		}
	}
	joined := strings.Join(names, "、")
	if !strings.Contains(joined, creator.Username) || !strings.Contains(joined, other.Username) {
		t.Fatalf("admin names: %v", names)
	}
	putRaw, _ := json.Marshal(map[string]any{
		"name": "both admins renamed", "status": "active", "plan": "standard", "admin_user_id": other.ID,
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/tenants/"+id, bytes.NewReader(putRaw))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("update: code=%d body=%s", w.Code, w.Body.String())
	}
	got = memberIDs(id)
	if len(got) != 2 || !got[creator.ID] || !got[other.ID] {
		t.Fatalf("update must keep admins: %+v", got)
	}
	var adminIDs []string
	for _, item := range list {
		if item.ID == id {
			adminIDs = item.AdminUserIDs
		}
	}
	if len(adminIDs) != 2 {
		t.Fatalf("admin user ids: %v", adminIDs)
	}

	putRaw, _ = json.Marshal(map[string]any{
		"name": "both admins renamed", "status": "active", "plan": "standard", "admin_user_ids": []string{"no-such-user"},
	})
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/tenants/"+id, bytes.NewReader(putRaw))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing admin on update: code=%d body=%s", w.Code, w.Body.String())
	}
	got = memberIDs(id)
	if len(got) != 2 || !got[creator.ID] || !got[other.ID] {
		t.Fatalf("invalid admin must not change members: %+v", got)
	}

	putRaw, _ = json.Marshal(map[string]any{
		"name": "both admins renamed", "status": "active", "plan": "standard", "admin_user_ids": []string{},
	})
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/tenants/"+id, bytes.NewReader(putRaw))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("clear admins: code=%d body=%s", w.Code, w.Body.String())
	}
	got = memberIDs(id)
	if len(got) != 0 {
		t.Fatalf("cleared admins: %+v", got)
	}
	list, err = db.ListTenants()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AttachTenantAdminNames(list); err != nil {
		t.Fatal(err)
	}
	for _, item := range list {
		if item.ID == id && len(item.AdminNames) != 0 {
			t.Fatalf("empty admin names: %v", item.AdminNames)
		}
	}

	putRaw, _ = json.Marshal(map[string]any{
		"name": "both admins renamed", "status": "active", "plan": "standard", "admin_user_ids": []string{other.ID},
	})
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/tenants/"+id, bytes.NewReader(putRaw))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("set admin: code=%d body=%s", w.Code, w.Body.String())
	}
	got = memberIDs(id)
	if len(got) != 1 || !got[other.ID] {
		t.Fatalf("set admin members: %+v", got)
	}

	code, body = post(map[string]any{
		"code": "tca-same-" + uuid.NewString()[:6], "name": "same person", "admin_user_id": creator.ID,
	})
	if code != http.StatusOK {
		t.Fatalf("create same: code=%d body=%v", code, body)
	}
	data, _ = body["data"].(map[string]any)
	id, _ = data["id"].(string)
	cleanupTenant(id)
	got = memberIDs(id)
	if len(got) != 1 || !got[creator.ID] {
		t.Fatalf("same person should be one member: %+v", got)
	}
}
