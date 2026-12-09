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

func TestPATDisplayStatus(t *testing.T) {
	now := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour).Format(time.RFC3339)
	if got := PATDisplayStatus("", past, now); got != "expired" {
		t.Fatalf("未吊销但已过期: %s", got)
	}
	if got := PATDisplayStatus("", "", now); got != ClientAccessStatusActive {
		t.Fatalf("过期时间为空: %s", got)
	}
	if got := PATDisplayStatus(now.Format(time.RFC3339), past, now); got != ClientAccessStatusRevoked {
		t.Fatalf("已吊销优先: %s", got)
	}
}

func TestSelectClientPATsActiveExcludesExpired(t *testing.T) {
	now := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)
	rows := []ClientPAT{
		{Name: "old", TokenPrefix: "adba_pat_old", ExpiresAt: now.Add(-time.Hour).Format(time.RFC3339)},
		{Name: "keep", TokenPrefix: "adba_pat_keep"},
		{Name: "gone", TokenPrefix: "adba_pat_gone", RevokedAt: now.Format(time.RFC3339), ExpiresAt: now.Add(-time.Hour).Format(time.RFC3339)},
	}
	got := SelectClientPATs(rows, "active", "", false, now)
	if len(got) != 1 || got[0].Name != "keep" || got[0].Status != ClientAccessStatusActive {
		t.Fatalf("有效应只剩未过期: %+v", got)
	}
	all := SelectClientPATs(rows, "", "", false, now)
	if len(all) != 3 {
		t.Fatalf("空状态应保留全部: %d", len(all))
	}
}

func TestMatchPATKeyword(t *testing.T) {
	if !MatchPATKeyword("mcp", "adba_pat_0a18", "cli", "alice", "0a18", false) {
		t.Fatal("前缀应匹配")
	}
	if MatchPATKeyword("mcp", "adba_pat_0a18", "cli", "alice", "alice", false) {
		t.Fatal("非管理员不按用户名匹配")
	}
	if !MatchPATKeyword("mcp", "adba_pat_0a18", "cli", "alice", "alice", true) {
		t.Fatal("管理员按用户名匹配")
	}
	if MatchPATKeyword("mcp", "adba_pat_0a18", "cli", "alice", "deadbeefhash", true) {
		t.Fatal("不匹配哈希")
	}
	if !MatchPATKeyword("mcp", "adba_pat_0a18", "cli", "alice", "", true) {
		t.Fatal("空关键字应保留")
	}
	got := SelectClientPATs([]ClientPAT{
		{Name: "mcp", TokenPrefix: "adba_pat_0a18", ClientType: "cli", Username: "alice"},
		{Name: "other", TokenPrefix: "adba_pat_ffff", ClientType: "mcp", Username: "bob"},
	}, "active", "0a18", true, time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC))
	if len(got) != 1 || got[0].TokenPrefix != "adba_pat_0a18" {
		t.Fatalf("搜索应先于分页收窄: %+v", got)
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
