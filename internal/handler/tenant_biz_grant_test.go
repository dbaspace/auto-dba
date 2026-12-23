package handler

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestTenantBizGrantPostgres(t *testing.T) {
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
	owner := store.DefaultTenantID
	key := uuid.NewString()[:8]
	target := store.Tenant{Name: key, Code: key, Status: store.TenantStatusActive, DDLRequireService: 1}
	must(db.CreateTenant(&target))
	defer db.Exec("DELETE FROM tbl_tenants WHERE id=?", target.ID)
	inst := store.Instance{TenantID: target.ID, Name: "ddl-" + key, DomainName: key + ".local", Host: "127.0.0.1", DBType: "mysql", Port: 3306, IDC: "default"}
	must(db.CreateInstance(&inst))
	defer db.DeleteInstance(inst.ID)
	database := store.Database{TenantID: target.ID, DBName: "db_" + key, InstanceID: inst.ID}
	must(db.CreateDatabase(&database))
	defer db.DeleteDatabase(database.ID)
	svc := store.BizService{TenantID: owner, Name: "授权测试" + key, Code: "api-" + key}
	must(db.CreateBizService(&svc))
	defer db.Exec("DELETE FROM tbl_tenant_grants WHERE resource_type=? AND resource_id=?", store.ResourceTypeBizService, svc.ID)
	defer db.DeleteBizService(svc.ID, owner)
	actor := uuid.NewString()
	defer db.Exec("DELETE FROM tbl_tenant_audit_logs WHERE actor_user_id=?", actor)
	h := TenantHandler{Store: db}
	biz := BizServiceHandler{K8s: &K8sHandler{Store: db}}
	call := func(fn gin.HandlerFunc, from string, body gin.H, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		b, err := json.Marshal(body)
		must(err)
		c.Request = httptest.NewRequest("POST", "/?type=biz_service", strings.NewReader(string(b)))
		c.Params = gin.Params{{Key: "id", Value: from}}
		c.Set(middleware.CtxTenantID, from)
		c.Set(middleware.CtxUserID, actor)
		fn(c)
		if w.Code != want {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	labels := call(h.ListGrantResources, owner, nil, 200)
	if !strings.Contains(labels, svc.Name+"（"+svc.Code+"）") || strings.Contains(call(h.ListGrantResources, target.ID, nil, 200), svc.ID) {
		t.Fatal(labels)
	}
	ids := []string{svc.ID}
	grant := gin.H{"resource_type": "biz_service", "resource_ids": ids, "to_tenant_id": target.ID, "permission": "read"}
	call(h.CreateGrantBatch, owner, gin.H{"resource_type": "biz_service", "resource_ids": ids, "to_user_id": actor}, 400)
	call(h.CreateGrant, owner, gin.H{"resource_type": "biz_service", "resource_id": svc.ID, "to_tenant_id": target.ID, "permission": "write"}, 400)
	if !strings.Contains(call(h.CreateGrantBatch, owner, grant, 200), `"created":1`) {
		t.Fatal("not granted")
	}
	if !strings.Contains(call(biz.BatchGrant, owner, gin.H{"ids": ids, "to_tenant_id": target.ID}, 200), `"skipped":1`) {
		t.Fatal("duplicate not skipped")
	}
	g, err := db.FindActiveTenantGrant(target.ID, "", store.ResourceTypeBizService, svc.ID)
	must(err)
	if g == nil || g.Permission != "read" || g.FromTenantID != owner {
		t.Fatal(g)
	}
	tickets := TicketHandler{Store: db}
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Set(middleware.CtxTenantID, target.ID)
	ddl := ticketSubmitReq{Type: store.IssueTypeDDL, InstanceID: inst.ID, DBName: database.DBName, BizServiceID: bizServiceIDValue(svc.ID)}
	if id, err := tickets.ddlServiceSaveID(ctx, ddl); err != nil || id != svc.ID {
		t.Fatalf("DDL service %q: %v", id, err)
	}
	revoke := gin.H{"ids": []string{g.ID}}
	if !strings.Contains(call(h.DeleteGrantBatch, target.ID, revoke, 200), `"deleted":0`) {
		t.Fatal("wrong owner revoked")
	}
	if !strings.Contains(call(h.DeleteGrantBatch, owner, revoke, 200), `"deleted":1`) {
		t.Fatal("revoke failed")
	}
	if _, err := tickets.ddlServiceSaveID(ctx, ddl); err == nil {
		t.Fatal("revoked service accepted by DDL")
	}
	if _, err = db.CreateBizServiceGrant(&store.TenantGrant{ResourceType: store.ResourceTypeBizService, ResourceID: svc.ID, FromTenantID: target.ID, ToTenantID: owner}); err == nil {
		t.Fatal("wrong owner granted")
	}

	if !strings.Contains(call(biz.BatchGrant, owner, gin.H{"ids": ids, "to_tenant_id": target.ID}, 200), `"created":1`) {
		t.Fatal("service grant not created")
	}
	live, err := db.FindActiveTenantGrant(target.ID, "", store.ResourceTypeBizService, svc.ID)
	must(err)
	if live == nil {
		t.Fatal("missing grant")
	}
	must(db.DeleteBizService(svc.ID, owner))
	liveGrant, err := db.FindActiveTenantGrant(target.ID, "", store.ResourceTypeBizService, svc.ID)
	must(err)
	history, err := db.GetTenantGrant(live.ID)
	must(err)
	if liveGrant != nil || history == nil || history.ExpiresAt == "" || strings.Contains(call(h.ListGrantResources, owner, nil, 200), svc.ID) {
		t.Fatal("expected expired history only")
	}
}
