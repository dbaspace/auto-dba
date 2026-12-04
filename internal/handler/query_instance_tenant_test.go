package handler

import "testing"

func TestQueryInstanceTenantUsesAcceptedMemberTenant(t *testing.T) {
	if got := queryInstanceTenant("test-tenant", "bigdata"); got != "bigdata" {
		t.Fatalf("accepted tenant %s", got)
	}
	if got := queryInstanceTenant("test-tenant", " test-tenant "); got != "test-tenant" {
		t.Fatalf("same tenant %s", got)
	}
	if got := queryInstanceTenant("test-tenant", ""); got != "test-tenant" {
		t.Fatalf("request tenant %s", got)
	}
	if got := queryInstanceTenant(" test-tenant ", "  "); got != "test-tenant" {
		t.Fatalf("blank accepted %s", got)
	}
}
