package store

import (
	"testing"
	"time"
)

func TestPATGrantQuotaDefaults(t *testing.T) {
	if got := (*ClientAccessGrant)(nil).EffectiveQueryConcurrency(); got != DefaultPATQueryConcurrency {
		t.Fatalf("nil concurrency %d", got)
	}
	if got := (&ClientAccessGrant{}).EffectiveQueryConcurrency(); got != 2 {
		t.Fatalf("zero concurrency %d", got)
	}
	if got := (&ClientAccessGrant{QueryConcurrency: 4}).EffectiveQueryConcurrency(); got != 4 {
		t.Fatalf("custom concurrency %d", got)
	}
	if got := (*ClientAccessGrant)(nil).EffectiveQueryTimeout(); got != 18*time.Second {
		t.Fatalf("nil timeout %s", got)
	}
	if got := (&ClientAccessGrant{QueryTimeoutSec: 30}).EffectiveQueryTimeout(); got != 30*time.Second {
		t.Fatalf("30s -> %s", got)
	}
	if got := (&ClientAccessGrant{QueryTimeoutSec: 300}).EffectiveQueryTimeout(); got != 120*time.Second {
		t.Fatalf("300s -> %s", got)
	}
}

func TestFilterAllowedTenantsAndPATExpiry(t *testing.T) {
	all := []string{"a", "b"}
	if got := FilterAllowedTenants(all, nil); len(got) != 2 {
		t.Fatalf("empty allow list should keep members: %v", got)
	}
	got := FilterAllowedTenants(all, []string{"b", "c"})
	if len(got) != 1 || got[0] != "b" {
		t.Fatalf("intersection: %v", got)
	}
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	exp := ClampNewPATExpiry("", 0, now)
	if exp != now.Add(90*24*time.Hour).Format(time.RFC3339) {
		t.Fatalf("default expiry %s", exp)
	}
	far := now.Add(365 * 24 * time.Hour).Format(time.RFC3339)
	capped := ClampNewPATExpiry(far, 0, now)
	if capped != now.Add(MaxNewPATLifetime).Format(time.RFC3339) {
		t.Fatalf("capped %s", capped)
	}
}

func TestNormalizeClientScopes(t *testing.T) {
	if got := NormalizeClientScopes(""); got != ClientScopeQuery {
		t.Fatalf("empty -> %q", got)
	}
	if got := NormalizeClientScopes("query,credential,query"); got != ClientScopeQuery {
		t.Fatalf("strip credential -> %q", got)
	}
	if !ScopeHas("query", "query") || ScopeHas("query", "credential") {
		t.Fatal("ScopeHas mismatch")
	}
}

func TestHashClientPATStable(t *testing.T) {
	a := HashClientPAT("adba_pat_abc")
	b := HashClientPAT("adba_pat_abc")
	if a != b || a == "" {
		t.Fatal("hash unstable")
	}
	raw, prefix, err := GenerateClientPATRaw()
	if err != nil || raw == "" || prefix == "" || !hasPrefix(raw, PATPrefix) {
		t.Fatalf("generate: raw=%q prefix=%q err=%v", raw, prefix, err)
	}
}

func hasPrefix(s, p string) bool {
	return len(s) >= len(p) && s[:len(p)] == p
}
