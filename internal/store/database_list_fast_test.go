package store

import "testing"

func TestResolveListedDatabaseTenant(t *testing.T) {
	if got := ResolveListedDatabaseTenant("tenant-a", true, "tenant-b", DefaultTenantID, ""); got != "tenant-a" {
		t.Fatalf("raw column wins, got %s", got)
	}
	if got := ResolveListedDatabaseTenant("", true, "tenant-b", DefaultTenantID, ""); got != "tenant-b" {
		t.Fatalf("empty column inherits instance, got %s", got)
	}
	if got := ResolveListedDatabaseTenant("", false, "tenant-b", DefaultTenantID, "fallback"); got != "tenant-b" {
		t.Fatalf("lookup failure still inherits instance, got %s", got)
	}
	if got := ResolveListedDatabaseTenant("", true, "", "tenant-scanned", ""); got != "tenant-scanned" {
		t.Fatalf("no instance falls back to scanned, got %s", got)
	}
	if got := ResolveListedDatabaseTenant("", true, "", "", "fallback"); got != "fallback" {
		t.Fatalf("last fallback, got %s", got)
	}
}

func TestApproverIDsReferencedOnce(t *testing.T) {
	raw := `{"dql":"tpl-1","ddl":"tpl-2"}`
	got := approverIDsReferenced("tpl-1", raw)
	if len(got) != 2 {
		t.Fatalf("legacy and typed id count once each, got %d", len(got))
	}
	if _, ok := got["tpl-1"]; !ok {
		t.Fatal("missing legacy id")
	}
	if _, ok := got["tpl-2"]; !ok {
		t.Fatal("missing typed id")
	}
	if len(approverIDsReferenced("", `{"other":"tpl-3"}`)) != 0 {
		t.Fatal("unknown type key is ignored")
	}
}
