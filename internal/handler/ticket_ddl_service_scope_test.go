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

func TestDDLServiceGrantScopePostgres(t *testing.T) {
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
	t.Cleanup(func() { db.Close() })
	h := TicketHandler{Store: db}
	key := uuid.NewString()[:8]
	tenant := func(code string, required int) string {
		ten := store.Tenant{Name: code + key, Code: code + key, Status: store.TenantStatusActive, DDLRequireService: required}
		must(db.CreateTenant(&ten))
		t.Cleanup(func() {
			db.Exec("DELETE FROM tbl_ddl_release_events WHERE tenant_id=?", ten.ID)
			db.Exec("DELETE FROM tbl_tenant_grants WHERE to_tenant_id=?", ten.ID)
			db.Exec("DELETE FROM tbl_tenants WHERE id=?", ten.ID)
		})
		return ten.ID
	}
	owner, viewer := tenant("orders", 1), tenant("bigdata", 0)
	inst := store.Instance{TenantID: owner, Name: key, DomainName: key + ".local", Host: "127.0.0.1", DBType: "postgresql", Port: 5432, IDC: "default"}
	must(db.CreateInstance(&inst))
	defer db.DeleteInstance(inst.ID)
	data := store.Database{TenantID: owner, InstanceID: inst.ID, DBName: "db_data_front"}
	must(db.CreateDatabase(&data))
	defer db.DeleteDatabase(data.ID)
	must(db.CreateTenantGrant(&store.TenantGrant{FromTenantID: owner, ToTenantID: viewer, ResourceType: "database", ResourceID: data.ID}))
	service := func(name string, targets ...string) store.BizService {
		s := store.BizService{TenantID: store.DefaultTenantID, Name: name + key, Code: name + key}
		must(db.CreateBizService(&s))
		t.Cleanup(func() { db.DeleteBizService(s.ID, s.TenantID) })
		for _, tid := range targets {
			must(db.CreateTenantGrant(&store.TenantGrant{FromTenantID: s.TenantID, ToTenantID: tid, ResourceType: store.ResourceTypeBizService, ResourceID: s.ID}))
		}
		return s
	}
	common := service("data-doctor", owner, viewer)
	ownerOnly := service("invoice-core", owner)
	viewerOnly := service("viewer-only", viewer)
	uid := uuid.NewString()
	ok, _, msg, err := h.canActOnTarget(viewer, inst.ID, data.DBName, uid)
	must(err)
	if !ok {
		t.Fatal(msg)
	}
	req := ticketSubmitReq{Type: store.IssueTypeDDL, InstanceID: inst.ID, DatabaseID: data.ID, DBName: data.DBName}
	context := func(w *httptest.ResponseRecorder, user string) *gin.Context {
		c, _ := gin.CreateTestContext(w)
		c.Set(middleware.CtxTenantID, viewer)
		c.Set(middleware.CtxUserID, user)
		return c
	}
	member := context(httptest.NewRecorder(), uid)
	preview := func(query string) ddlServiceView {
		t.Helper()
		w := httptest.NewRecorder()
		c := context(w, uid)
		raw, err := json.Marshal(req)
		must(err)
		c.Request = httptest.NewRequest("POST", "/tickets/ddl-service"+query, strings.NewReader(string(raw)))
		h.DDLServiceRequirement(c)
		var res struct{ Data ddlServiceView }
		must(json.Unmarshal(w.Body.Bytes(), &res))
		for _, value := range []string{ownerOnly.Name, ownerOnly.ID, viewerOnly.Name, viewerOnly.ID} {
			if w.Code != 200 || strings.Contains(w.Body.String(), value) {
				t.Fatalf("unexpected preview %d: %s", w.Code, w.Body.String())
			}
		}
		return res.Data
	}
	if v := preview(""); !v.Required || v.OwnerTenantID != owner || len(v.Services) != 1 || v.Services[0].ID != common.ID {
		t.Fatalf("expected only the shared service: %+v", v)
	}
	for _, selection := range []string{ownerOnly.ID, viewerOnly.ID, common.ID + "," + ownerOnly.ID} {
		req.BizServiceID = bizServiceIDValue(selection)
		if id, err := h.ddlServiceSaveID(member, req); err == nil || id != "" {
			t.Fatalf("unexpected selection %q saved as %q", selection, id)
		}
	}
	admin, err := db.GetUserByUsername("admin")
	must(err)
	if admin == nil {
		t.Fatal("missing admin fixture")
	}
	adminCtx := context(httptest.NewRecorder(), admin.ID)
	adminCtx.Set(middleware.CtxImpersonate, true)
	if v, _, err := h.previewDDLService(adminCtx, req, false); err != nil || len(v.Services) != 2 || v.activeNames[ownerOnly.ID] == "" || v.activeNames[viewerOnly.ID] != "" {
		t.Fatalf("unexpected privileged scope: %+v %v", v, err)
	}
	req.BizServiceID = bizServiceIDValue(common.ID)
	if id, err := h.ddlServiceSaveID(member, req); err != nil || id != common.ID {
		t.Fatalf("shared service rejected: %q %v", id, err)
	}
	// 只有库所属租户获授权的服务即使是唯一绑定，也不能被推荐或自动选中。
	logical := store.LogicalDatabase{Tenant: owner, Name: key, Engine: inst.DBType, Members: []string{data.ID}, Services: []string{ownerOnly.ID}}
	must(db.SaveLogicalDatabase(logical, "save", "u", false))
	defer db.Exec("DELETE FROM tbl_logical_databases WHERE tenant_id=?", owner)
	defer db.Exec("DELETE FROM tbl_ddl_binding_policy WHERE tenant_id=?", owner)
	if v := preview(""); len(v.Suggested) != 0 || len(v.Services) != 1 {
		t.Fatal(v)
	}
	must(db.SaveLogicalDatabase(logical, "policy", "u", true))
	if v := preview(""); v.Message == "" || len(v.Services) != 0 {
		t.Fatal(v)
	}
	if _, err := h.ddlServiceSaveID(member, req); err == nil {
		t.Fatal("strict binding ignored")
	}
	must(db.SaveLogicalDatabase(logical, "policy", "u", false))
	req.SQLContent = "ALTER TABLE orders ADD price INT;"
	anchor := store.Issue{TenantID: owner, InstanceID: inst.ID, DatabaseID: data.ID, DBName: data.DBName, IssueType: store.IssueTypeDDL, SQLContent: req.SQLContent, BizServiceID: ownerOnly.ID, Status: store.StatusExecuted, Submitter: "u"}
	must(db.CreateIssue(&anchor))
	defer db.Exec("DELETE FROM tbl_issues WHERE id=?", anchor.ID)
	defer db.Exec("DELETE FROM tbl_issue_sql_versions WHERE issue_id=?", anchor.ID)
	if v := preview(""); !v.Locked || v.Message == "" || v.ServiceID != "" || v.ServiceName != "" {
		t.Fatalf("invalid historical lock: %+v", v)
	}
	preview("?recommend=1")
	preview("?ticket_no=" + anchor.TicketNo)
	if _, err := h.ddlServiceSaveID(member, req); err == nil {
		t.Fatal("unauthorized historical lock accepted")
	}
	req.SQLContent = ""
	issue := store.Issue{TenantID: viewer, IssueType: store.IssueTypeDDL, BizServiceID: common.ID}
	must(h.alignRevisedDDLService(member, &issue, req))
	_, err = db.Exec("UPDATE tbl_tenant_grants SET expires_at=? WHERE resource_id=? AND to_tenant_id=?", "2000-01-01T00:00:00Z", common.ID, owner)
	must(err)
	if v := preview(""); len(v.Services) != 0 || v.Message == "" {
		t.Fatal("expired owner grant was accepted", v)
	}
	_, err = db.Exec("UPDATE tbl_tenant_grants SET expires_at=NULL WHERE resource_id=? AND to_tenant_id=?", common.ID, owner)
	must(err)
	_, err = db.Exec("DELETE FROM tbl_tenant_grants WHERE resource_id=? AND to_tenant_id=?", common.ID, viewer)
	must(err)
	if v := preview(""); len(v.Services) != 0 || v.Message == "" {
		t.Fatal("empty intersection fell back to owner services", v)
	}
	if _, err := h.ddlServiceSaveID(member, req); err == nil {
		t.Fatal("revoked service accepted on submit")
	}
	if err := h.alignRevisedDDLService(member, &issue, req); err == nil {
		t.Fatal("revoked service retained on revision")
	}
	member.Set(middleware.CtxTenantID, owner)
	if err := h.alignRevisedDDLService(member, &issue, req); err == nil {
		t.Fatal("switching tenants bypassed the original ticket tenant's revocation")
	}
	if id, err := h.ddlServiceSaveID(member, req); err != nil || id != common.ID {
		t.Fatal("viewer revocation affected the database owner's own submission", id, err)
	}
}
