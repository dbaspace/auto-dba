package handler

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"auto-dba/internal/dbprobe"
	"auto-dba/internal/secret"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

func TestClickHouseInstanceCredentials(t *testing.T) {
	h := InstanceHandler{Secret: "test-clickhouse-credentials"}
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	original := store.Instance{DBType: "clickhouse", Password: "previous"}
	if !h.prepareInstanceCredentials(ctx, &original, nil, false) || original.Username != "default" || !secret.IsEncrypted(original.Password) {
		t.Fatal("default user or encryption missing")
	}
	for _, tc := range []struct {
		name, user, password   string
		edit, clear            bool
		wantUser, wantPassword string
	}{
		{"new", "", "", false, false, "default", ""},
		{"custom", "reader", "", false, false, "reader", ""},
		{"keep", "reader", "", true, false, "reader", "previous"},
		{"clear", "reader", "", true, true, "reader", ""},
		{"replace", "reader", "next", true, false, "reader", "next"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var old *store.Instance
			if tc.edit {
				old = &original
			}
			it := store.Instance{DBType: "ClickHouse", Username: tc.user, Password: tc.password}
			if !h.prepareInstanceCredentials(ctx, &it, old, tc.clear) {
				t.Fatal("rejected")
			}
			plain, err := secret.Decrypt(h.Secret, it.Password)
			if err != nil || plain != tc.wantPassword || it.Username != tc.wantUser {
				t.Fatal("unexpected credentials")
			}
			redactInstance(&it)
			if it.Password != "" || it.PasswordSet != (tc.wantPassword != "") {
				t.Fatal("redaction")
			}
		})
	}
	for _, dbType := range []string{"mysql", "postgres", "postgresql", "tidb", "starrocks"} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		if h.prepareInstanceCredentials(c, &store.Instance{DBType: dbType}, nil, false) || validatePasswordClear(dbType, "") == "" {
			t.Errorf("%s validation lost", dbType)
		}
	}
	if validatePasswordClear("clickhouse", "new") == "" {
		t.Fatal("conflicting password accepted")
	}
}

func TestClickHouseInstanceHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, user, pass, wantUser string
		clear                      bool
	}{
		{"default", "", "", "default", false}, {"named", "reader", "", "reader", false}, {"password", "", "pw", "default", false}, {"clear", "reader", "", "reader", true}, {"rejected", "reader", "invalid", "reader", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-ClickHouse-User") != tc.wantUser || r.Header.Get("X-ClickHouse-Key") != tc.pass || (tc.pass == "" && len(r.Header.Values("X-ClickHouse-Key")) > 0) {
					t.Error("incorrect authentication headers")
				}
				if tc.pass == "invalid" {
					http.Error(w, "authentication failed", 403)
					return
				}

				buf := new(bytes.Buffer)
				buf.ReadFrom(r.Body)
				if buf.String() == "SELECT 1" {
					w.Write([]byte("1\n"))
					return
				}
				if r.Method == "GET" && r.URL.Query().Get("query") == "SHOW DATABASES" {
					w.Write([]byte("analytics\n"))
					return
				}
				if bytes.HasPrefix(buf.Bytes(), []byte("SHOW TABLES")) {
					w.Write([]byte("events\n"))
					return
				}
				w.Write([]byte(`{"meta":[{"name":"n","type":"UInt8"}],"data":[{"n":1}]}`))
			}))
			defer srv.Close()
			addr := srv.Listener.Addr().(*net.TCPAddr)
			req := testConnectionReq{ClickHouseProtocol: "http", Host: addr.IP.String(), Port: addr.Port, DBType: "clickhouse", Username: tc.user, Password: tc.pass, ClearPassword: tc.clear}
			if tc.clear {
				req.ID = "saved"
			}
			body, _ := json.Marshal(req)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", "/", bytes.NewReader(body))
			(&InstanceHandler{}).TestConnection(c)
			var result struct {
				OK bool `json:"ok"`
			}
			if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.OK != (tc.pass != "invalid") {
				t.Fatal(w.Body.String())
			}
			if !result.OK {
				return
			}
			inst := store.Instance{Host: req.Host, Port: req.Port, DBType: req.DBType, Username: tc.user}
			dbs, err := dbprobe.List(t.Context(), &inst, tc.pass)
			if err != nil || len(dbs) != 1 || dbs[0].Name != "analytics" {
				t.Fatal(dbs, err)
			}
			tables, err := dbprobe.ListTables(t.Context(), &inst, tc.pass, "analytics")
			if err != nil || len(tables) != 1 || tables[0] != "events" {
				t.Fatal(tables, err)
			}
			out, err := dbprobe.ExecQuery(t.Context(), &inst, tc.pass, "analytics", "SELECT 1 AS n", 10)
			if err != nil || len(out.Rows) != 1 {
				t.Fatal(err)
			}
		})
	}
}
