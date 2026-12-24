package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"auto-dba/internal/clientaccess"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

func TestOfflineFavoriteHTTP(t *testing.T) {
	const path = "/api/v1/query/favorites"
	if !clientaccess.WhitelistOK("GET", path) || clientaccess.WhitelistOK("POST", path+"/search") {
		t.Fatal("PAT access changed")
	}
	gin.SetMode(gin.TestMode)
	h := &DatabaseHandler{Store: &store.DB{}}
	for _, tc := range []struct {
		method, suffix, body string
		pat                  bool
		status               int
	}{
		{"POST", "/search", "{}", true, 403}, {"POST", "/search", `{"mode":"detail"}`, false, 400},
		{"POST", "/search", `{"user_id":"U","tenant_id":"T"}`, false, 403},
		{"POST", "", `{"operation":"delete","sql":"x"}`, false, 400}, {"PUT", "/a", `{"operation":"save","sql":"x"}`, false, 400},
		{"DELETE", "/a", "", true, 403}, {"PUT", "/a", `{"name":"a","sql":""}`, false, 400},
	} {
		r := gin.New()
		if tc.pat {
			r.Use(func(c *gin.Context) { c.Set(middleware.CtxAuthKind, "pat") })
		}
		r.POST(path+"/search", h.SearchQueryFavorites)
		r.POST(path, h.CreateQueryFavorite)
		r.PUT(path+"/:id", h.UpdateQueryFavorite)
		r.DELETE(path+"/:id", h.DeleteQueryFavorite)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, path+tc.suffix, strings.NewReader(tc.body))
		r.ServeHTTP(w, req)
		if w.Code != tc.status || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal(tc, w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	favoriteError(c, store.ErrFavoriteConflict)
	if w.Code != http.StatusConflict {
		t.Fatal(w.Code)
	}
}

func TestOfflineFavoriteContentHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &DatabaseHandler{Store: &store.DB{}}
	const path = "/api/v1/query/favorites/search"
	valid := `{"mode":"unavailable_detail","ref":"` + strings.Repeat("f", 64) + `","updated_at":"now"}`
	for _, tc := range []struct {
		auth, client, body string
		status             int
	}{
		{"pat", "browser", valid, 403}, {"jwt", "cli", valid, 403}, {"jwt", "mcp", valid, 403},
		{"jwt", "local_ai", valid, 403}, {"", "browser", valid, 403},
		{"jwt", "browser", valid, 404}, // 无本人身份，不能返回正文。
		{"jwt", "browser", `{"mode":"unavailable_detail","ref":"short","updated_at":"now"}`, 400},
		{"jwt", "browser", valid + `{}`, 400},
		{"jwt", "browser", valid[:len(valid)-1] + `,"user_id":"other"}`, 400},
		{"jwt", "browser", valid[:len(valid)-1] + `,"tenant_id":"other"}`, 400},
		{"jwt", "browser", valid[:len(valid)-1] + `,"bound_ids":["id"]}`, 400},
		{"jwt", "browser", valid[:len(valid)-1] + `,"keyword":"other"}`, 400},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
		c.Set(middleware.CtxAuthKind, tc.auth)
		c.Set(middleware.CtxClientType, tc.client)
		h.SearchQueryFavorites(c)
		if w.Code != tc.status || w.Header().Get("Cache-Control") != "private, no-store" || strings.Contains(w.Body.String(), "sql") {
			t.Fatal(tc.auth, tc.client, w.Code, w.Body.String())
		}
	}
}

func TestOfflineFavoriteLocalHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &DatabaseHandler{Store: &store.DB{}}
	const scope = `"user_id":"U","tenant_id":"T"`
	for _, tc := range []struct {
		path, auth, client, body string
		status                   int
	}{
		{"check", "pat", "browser", "{}", 403}, {"save", "jwt", "cli", "{}", 403},
		{"check", "jwt", "browser", `{"user_id":"X","tenant_id":"T","ids":["a"]}`, 403},
		{"save", "jwt", "browser", `{"user_id":"U","tenant_id":"X"}`, 403},
		{"check", "jwt", "browser", `{` + scope + `,"ids":[]}`, 400},
		{"check", "jwt", "browser", `{` + scope + `,"ids":["a"],"sql":"private"}`, 400},
		{"save", "jwt", "browser", `{` + scope + `,"source_id":"a","operation":"save"}`, 400},
		{"save", "jwt", "browser", `{` + scope + `,"id":"a","source_id":"a"}`, 400},
	} {
		path := "/api/v1/query/favorites/local/" + tc.path
		if clientaccess.WhitelistOK("POST", path) {
			t.Fatal(path)
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
		c.Set(middleware.CtxUserID, "U")
		c.Set(middleware.CtxTenantID, "T")
		c.Set(middleware.CtxAuthKind, tc.auth)
		c.Set(middleware.CtxClientType, tc.client)
		if tc.path == "save" {
			h.SaveLocalFavorite(c)
		} else {
			h.CheckLocalFavorites(c)
		}
		if w.Code != tc.status || w.Header().Get("Cache-Control") != "private, no-store" ||
			strings.Contains(w.Body.String(), "private") {
			t.Fatal(tc, w.Code, w.Body.String())
		}
	}
}
