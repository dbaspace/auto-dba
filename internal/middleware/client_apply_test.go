package middleware

import (
	"net/http/httptest"
	"testing"

	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

func TestClientApplyBoundGrant(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set(CtxUserID, "owner")
	c.Set(CtxAuthKind, "pat")
	g := &store.ClientAccessGrant{ID: "client-apply-issue", UserID: "owner", QueryConcurrency: 1, AllowedTenants: "A"}
	c.Set(CtxGrantID, g.ID)
	c.Set("client_application_grant", g)
	got, err := ClientGrantForRequest(c, nil)
	if err != nil || got != g || !got.FromClientApplication() || got.EffectiveQueryConcurrency() != 1 || got.AllowedTenantIDs()[0] != "A" {
		t.Fatal("grant overwritten", err)
	}
	if (&store.ClientAccessGrant{ID: "older-manual"}).FromClientApplication() {
		t.Fatal("manual grant misclassified")
	}
}
