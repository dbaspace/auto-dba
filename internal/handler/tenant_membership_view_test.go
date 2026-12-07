package handler

import "testing"

func TestViewerCanSeeAllTenantRoles(t *testing.T) {
	if !viewerCanSeeAllTenantRoles("admin", "developer") {
		t.Fatal("username admin should see tenant roles")
	}
	if !viewerCanSeeAllTenantRoles("chen", "platform_admin") {
		t.Fatal("platform admin should see tenant roles")
	}
	if !viewerCanSeeAllTenantRoles("chen", "super_admin") {
		t.Fatal("super admin should see tenant roles")
	}
	if viewerCanSeeAllTenantRoles("chen", "developer") {
		t.Fatal("developer should stay on the current tenant")
	}
	if viewerCanSeeAllTenantRoles("  ", "管理员") {
		t.Fatal("tenant role name should not open every membership")
	}
}
