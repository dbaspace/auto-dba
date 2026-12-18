package handler

import (
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestSrReleasePatchAndAssignees(t *testing.T) {
	dsn := os.Getenv("AUTO_DBA_SR_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated postgres required")
	}
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	db, e := store.Open("postgres", dsn)
	must(e)
	defer db.Close()
	h := SrClusterHandler{Store: db}
	r := store.SrRelease{Version: "3.2.10-" + uuid.NewString(), JDKMin: "1.8", Enabled: true, Remark: "keep", Channel: "stable"}
	must(db.CreateSrRelease(&r))
	defer db.DeleteSrRelease(r.ID)
	patch := func(data string, want int) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Set(middleware.CtxTenantID, store.DefaultTenantID)
		c.Set(middleware.CtxUsername, "admin")
		c.Params = gin.Params{{Key: "id", Value: r.ID}}
		c.Request = httptest.NewRequest("PATCH", "/", strings.NewReader(data))
		h.UpdateRelease(c)
		if w.Code != want {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	patch(`{"jdk_max":"11"}`, 200)
	got, e := db.GetSrRelease(r.ID)
	must(e)
	if got.JDKMin != "8" || got.JDKMax != "11" || !got.Enabled || got.Remark != "keep" {
		t.Fatalf("%+v", got)
	}
	patch(`{"jdk_min":"17"}`, 400)
	patch(`{"enabled":false,"remark":"","jdk_max":""}`, 200)
	got, e = db.GetSrRelease(r.ID)
	must(e)
	if got.Enabled || got.Remark != "" || got.JDKMax != "" {
		t.Fatal(got)
	}
	cl := store.SrCluster{TenantID: store.DefaultTenantID, Name: uuid.NewString(), Version: r.Version, ReleaseID: r.ID}
	must(db.CreateSrCluster(&cl))
	defer db.DeleteSrCluster(cl.ID)
	patch(`{"version":"other"}`, 409)
	dba, e := db.GetTenantByCode("dba")
	must(e)
	if dba == nil {
		dba = &store.Tenant{Code: "dba", Name: "dba"}
		must(db.CreateTenant(dba))
	}
	roles, e := db.ListRoles()
	must(e)
	if len(roles) == 0 {
		t.Fatal("missing roles")
	}
	mk := func() *store.User {
		u := &store.User{Username: "sr" + uuid.NewString(), RoleID: roles[0].ID}
		must(db.CreateUser(u, "disabled-test-hash"))
		return u
	}
	a, b, c := mk(), mk(), mk()
	must(db.UpsertTenantMember(&store.TenantMember{TenantID: dba.ID, UserID: b.ID, RoleIDs: []string{roles[0].ID}}))
	key := store.ArgIssueGlobalApproverWhitelist
	old, e := db.GetGlobalArg(key)
	must(e)
	must(db.SetGlobalArg(key, strings.ToUpper(a.Username)+","+a.Username+",nobody", "test"))
	defer db.SetGlobalArg(key, old, "restore")
	for _, user := range []*store.User{a, b} {
		got, e := h.scalingAssignee(user.Username)
		must(e)
		if got != user.Username {
			t.Fatal(got)
		}
	}
	if _, err := h.scalingAssignee(c.Username); err == nil {
		t.Fatal("ordinary user allowed")
	}
	it := &store.Issue{IssueType: store.IssueTypeSrCluster, SQLContent: `{"action":"remove_node"}`}
	th := TicketHandler{Store: db}
	if th.validateTransferAssignee(it, b.Username) != "" || th.validateTransferAssignee(it, c.Username) == "" {
		t.Fatal("transfer pool mismatch")
	}
	_, e = db.Exec("UPDATE tbl_users SET login_disabled=1 WHERE id=?", a.ID)
	must(e)
	if _, err := h.scalingAssignee(a.Username); err == nil {
		t.Fatal("disabled user allowed")
	}
}
