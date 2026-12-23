package handler

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestResourceOperatorModesPostgres(t *testing.T) {
	dsn := os.Getenv("AUTO_DBA_TEST_DSN")
	if dsn == "" {
		t.Skip("set AUTO_DBA_TEST_DSN")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open("postgres", dsn)
	must(err)
	defer db.Close()
	key := uuid.NewString()[:8]
	owner := store.Tenant{Code: "src" + key, Name: "src" + key, Status: store.TenantStatusActive}
	must(db.CreateTenant(&owner))
	defer db.Exec("DELETE FROM tbl_tenants WHERE id=?", owner.ID)
	defer db.Exec("DELETE FROM tbl_tenant_audit_logs WHERE tenant_id=?", owner.ID)
	work := store.Tenant{Code: "work" + key, Name: "work" + key, Status: store.TenantStatusActive}
	must(db.CreateTenant(&work))
	defer db.Exec("DELETE FROM tbl_tenants WHERE id=?", work.ID)
	defer db.Exec("DELETE FROM tbl_tenant_audit_logs WHERE tenant_id=?", work.ID)
	retired := store.BizService{Name: "old" + key, TenantID: owner.ID, Status: store.BizServiceRetired}
	must(db.CreateBizService(&retired))
	defer db.DeleteBizService(retired.ID, owner.ID)
	svc := store.BizService{Name: "svc" + key, TenantID: owner.ID, Code: "code" + key}
	must(db.CreateBizService(&svc))
	defer db.Exec("DELETE FROM tbl_tenant_grants WHERE resource_id=?", svc.ID)
	defer db.DeleteBizService(svc.ID, owner.ID)
	inst := store.Instance{TenantID: owner.ID, Name: "op-" + key, DomainName: key + ".local", Host: "127.0.0.1", DBType: "mysql", Port: 3306, IDC: "default"}
	must(db.CreateInstance(&inst))
	defer db.DeleteInstance(inst.ID)
	instances := InstanceHandler{Store: db}
	target := store.DefaultTenantID
	dba, err := db.GetTenantByCode(store.DBATenantCode)
	must(err)
	if dba == nil {
		dba = &store.Tenant{Code: store.DBATenantCode, Name: "DBA" + key, Status: store.TenantStatusActive}
		must(db.CreateTenant(dba))
		defer db.Exec("DELETE FROM tbl_tenants WHERE id=?", dba.ID)
	}
	admin, err := db.GetUserByUsername("admin")
	must(err)
	if admin == nil {
		t.Fatal("seed admin missing")
	}
	role := mustTestRole(t, db)
	if role.Code == "admin" {
		t.Fatal("non-admin role required")
	}
	prev, err := db.GetGlobalArg(store.ArgIssueGlobalApproverWhitelist)
	must(err)
	defer db.SetGlobalArg(store.ArgIssueGlobalApproverWhitelist, prev, "restore")
	must(db.SetGlobalArg(store.ArgIssueGlobalApproverWhitelist, prev+",wl"+key, "test"))
	h := TenantHandler{Store: db}
	b := BizServiceHandler{K8s: &K8sHandler{Store: db}}
	for _, kind := range []string{"admin", "wl", "dba", "ordinary"} {
		t.Run(kind, func(t *testing.T) {
			u := admin
			if kind != "admin" {
				u = &store.User{Username: kind + key, DisplayName: kind, Role: role.Code, RoleID: role.ID}
				if err := db.CreateUser(u, "test"); err != nil {
					t.Fatal(err)
				}
				defer db.DeleteUser(u.ID)
				defer db.Exec("DELETE FROM tbl_tenant_members WHERE user_id=?", u.ID)
				home := target
				if kind == "dba" {
					home = dba.ID
				}
				if err := db.UpsertTenantMember(&store.TenantMember{TenantID: home, UserID: u.ID, RoleIDs: []string{role.ID}, Status: store.MemberStatusActive}); err != nil {
					t.Fatal(err)
				}
			}
			imp := false
			tid := target
			// 工单路由没有资源管理标记。仅已核实的三类用户沿用数据库归属方的服务范围。
			tickets := TicketHandler{Store: db}
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Set(middleware.CtxTenantID, work.ID)
			ctx.Set(middleware.CtxUserID, u.ID)
			want := []string{owner.ID}
			if kind == "ordinary" {
				want = append(want, work.ID)
			}
			if got := tickets.ddlServiceTenants(ctx, owner.ID, ""); !slices.Equal(got, want) {
				t.Fatalf("DDL service scope %q, want %q", got, want)
			}
			ctx.Set(middleware.CtxAuthKind, "pat")
			if !slices.Equal(tickets.ddlServiceTenants(ctx, owner.ID, ""), []string{owner.ID, work.ID}) {
				t.Fatal("PAT must retain the bound tenant scope")
			}
			r := gin.New()
			r.Use(func(c *gin.Context) {
				c.Set(middleware.CtxUserID, u.ID)
				c.Set(middleware.CtxUsername, u.Username)
				c.Set(middleware.CtxTenantID, tid)
				c.Set(middleware.CtxImpersonate, imp)
			})
			r.Use(middleware.ResourceScope(db), middleware.TenantGuard(db, "/api/v1/tenants"))
			grants := middleware.RequireURN(db, store.URNTenantsGrants)
			r.GET("/api/v1/tenants/:id/grant-resources", grants, h.ListGrantResources)
			r.GET("/api/v1/tenants/:id/grants", grants, h.ListGrants)
			r.POST("/api/v1/tenants/:id/grants/batch", grants, h.CreateGrantBatch)
			r.POST("/api/v1/tenants/:id/grants/batch-delete", grants, h.DeleteGrantBatch)
			r.GET("/api/v1/config/services", b.List)
			r.GET("/api/v1/instances", instances.List)
			r.GET("/api/v1/tenants/grant-users", grants, h.GrantUsers)
			r.POST("/api/v1/instances/:id/assign-tenant", middleware.RequireURN(db, store.URNTenantsImpersonate), func(c *gin.Context) {
				if !platformAdminAuditing(db, c) {
					c.AbortWithStatus(403)
					return
				}
				c.Status(200)
			})
			r.POST("/api/v1/config/services/batch/grant", middleware.RequireURN(db, store.URNBizServicesGrant), b.BatchGrant)
			r.POST("/api/v1/config/services/batch/revoke", middleware.RequireURN(db, store.URNBizServicesGrant), b.BatchRevoke)
			r.POST("/api/v1/tenants/:id/impersonate", middleware.RequireURN(db, store.URNTenantsImpersonate), h.Impersonate)
			call := func(path string, body gin.H, status int) string {
				t.Helper()
				method := "GET"
				if body != nil {
					method = "POST"
				}
				raw, _ := json.Marshal(body)
				w := httptest.NewRecorder()
				req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(string(raw)))
				req.Header.Set(middleware.HeaderTenantID, tid)
				r.ServeHTTP(w, req)
				if w.Code != status {
					t.Fatalf("%s got %d: %s", path, w.Code, w.Body.String())
				}
				return w.Body.String()
			}
			source := "/tenants/" + owner.ID
			opts := source + "/grant-resources?type=biz_service"
			platformList := "/instances?scope=platform&q=" + inst.Name
			if kind == "ordinary" {
				if strings.Contains(call(platformList, nil, 200), inst.ID) {
					t.Fatal("scope param bypassed membership")
				}
				call(opts, nil, 403)
				call(source+"/impersonate", gin.H{}, 403)
				return
			}
			if kind == "dba" {
				tid = dba.ID
			}
			if strings.Contains(call("/instances?q="+inst.Name, nil, 200), inst.ID) {
				t.Fatal("tenant picker exposed foreign resource")
			}
			if !strings.Contains(call(platformList, nil, 200), inst.ID) {
				t.Fatal("management list missing resource")
			}
			if !strings.Contains(call(opts, nil, 200), svc.ID) || !strings.Contains(call("/config/services?q="+svc.Name, nil, 200), svc.ID) {
				t.Fatal("platform scope")
			}
			if kind == "admin" {
				call("/instances/sample/assign-tenant", gin.H{}, 200)
			} else {
				call("/instances/sample/assign-tenant", gin.H{}, 403)
			}
			access, err := db.BootstrapUserAccess(u.ID, tid, true, false)
			if err != nil || !slices.Contains(access.PlatformPermissions, store.URNTenantsGrants) || !slices.Contains(access.Permissions, store.URNBizServicesGrant) {
				t.Fatalf("missing permissions %v", err)
			}
			if !strings.Contains(call("/tenants/"+work.ID+"/impersonate", gin.H{}, 200), store.URNTenantsGrants) {
				t.Fatal("session permissions")
			}
			imp = true
			// 工作租户、资源方、接收方各不相同。授权、查看和撤销期间不切换工作租户。
			tid = work.ID
			adminMode := kind == "admin"
			if adminMode {
				call("/instances/sample/assign-tenant", gin.H{}, 200)
			} else {
				call("/instances/sample/assign-tenant", gin.H{}, 403)
			}
			call("/tenants/grant-users", nil, 200)
			if strings.Contains(call(platformList, nil, 200), inst.ID) != adminMode {
				t.Fatal("tenant mode instance scope")
			}
			if !strings.Contains(call(opts, nil, 200), svc.ID) {
				t.Fatal("cannot select foreign owner")
			}
			var empty struct {
				Data   []store.GrantResourceOption `json:"data"`
				Counts map[string]int              `json:"service_counts"`
			}
			if err := json.Unmarshal([]byte(call("/tenants/"+work.ID+"/grant-resources?type=biz_service", nil, 200)), &empty); err != nil || empty.Counts[owner.ID] != 1 || empty.Counts[work.ID] != 0 || len(empty.Data) != 0 {
				t.Fatalf("owner counts %v %v", empty, err)
			}
			grant := gin.H{"resource_type": "biz_service", "resource_ids": []string{svc.ID}, "to_tenant_id": target}
			if !strings.Contains(call(source+"/grants/batch", grant, 200), `"created":1`) {
				t.Fatal("grant failed")
			}
			invalid := gin.H{"resource_type": "instance", "resource_ids": []string{inst.ID}, "to_tenant_id": dba.ID}
			if !strings.Contains(call("/tenants/"+target+"/grants/batch", invalid, 200), `"created":0`) {
				t.Fatal("foreign instance granted")
			}
			if !strings.Contains(call(source+"/grants/batch", grant, 200), `"skipped":1`) {
				t.Fatal("duplicate grant")
			}
			var history struct {
				Data []store.TenantGrant `json:"data"`
			}
			if err := json.Unmarshal([]byte(call(source+"/grants", nil, 200)), &history); err != nil || len(history.Data) != 1 {
				t.Fatalf("source grants: %v %v", history, err)
			}
			g := history.Data[0]
			if g.FromTenantID != owner.ID || g.ToTenantID != target || g.ResourceID != svc.ID || g.Permission != "read" {
				t.Fatalf("wrong grant: %+v", g)
			}
			if !strings.Contains(call(source+"/grants/batch-delete", gin.H{"ids": []string{g.ID}}, 200), `"deleted":1`) {
				t.Fatal("revoke from source row without switching")
			}
			if !strings.Contains(call(source+"/grants/batch", grant, 200), `"created":1`) {
				t.Fatal("grant after revoke")
			}
			tid = target
			if strings.Contains(call("/config/services?q="+svc.Name, nil, 200), svc.ID) != adminMode {
				t.Fatal("tenant mode service scope")
			}
			if !strings.Contains(call("/config/services?scope=received", nil, 200), svc.ID) {
				t.Fatal("received service missing")
			}
			revoke := gin.H{"ids": []string{svc.ID}, "to_tenant_id": target}
			if !adminMode && !strings.Contains(call("/config/services/batch/revoke", revoke, 200), `"deleted":0`) {
				t.Fatal("foreign revoke")
			}
			if !adminMode {
				tid = owner.ID
			}
			if !strings.Contains(call("/config/services/batch/revoke", revoke, 200), `"deleted":1`) {
				t.Fatal("revoke")
			}
			tid = target
			if strings.Contains(call("/config/services?scope=received", nil, 200), svc.ID) {
				t.Fatal("revoked service visible")
			}
		})
	}
}
