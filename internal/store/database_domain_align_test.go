package store

import (
	"strings"
	"testing"
)

func TestAlignDatabaseDomainBinding_TagDomainReplacesDomains(t *testing.T) {
	domains, tags := AlignDatabaseDomainBinding(
		[]string{"idc=test", "domain=pg.test.restosuite.ai", "alias=pg.test"},
		[]string{"idc=test", "domain=pg.other.restosuite.ai", "alias=pg.test"},
		[]string{"pg.test.restosuite.ai"},
	)
	if len(domains) != 1 || domains[0] != "pg.other.restosuite.ai" {
		t.Fatalf("domains=%v", domains)
	}
	if !containsAll(tags, "idc=test", "alias=pg.test", "domain=pg.other.restosuite.ai") {
		t.Fatalf("tags=%v", tags)
	}
	if hasTagValue(tags, "domain", "pg.test.restosuite.ai") {
		t.Fatalf("old domain tag kept: %v", tags)
	}
}

func TestAlignDatabaseDomainBinding_SelectChangeRewritesTag(t *testing.T) {
	domains, tags := AlignDatabaseDomainBinding(
		[]string{"idc=test", "domain=pg.test", "alias=pg.test"},
		[]string{"idc=test", "domain=pg.test", "alias=pg.test"},
		[]string{"pg.other"},
	)
	if len(domains) != 1 || domains[0] != "pg.other" {
		t.Fatalf("domains=%v", domains)
	}
	if hasTagValue(tags, "domain", "pg.test") {
		t.Fatalf("stale domain tag kept: %v", tags)
	}
	if !hasTagValue(tags, "domain", "pg.other") || !containsAll(tags, "idc=test", "alias=pg.test") {
		t.Fatalf("tags=%v", tags)
	}
}

func TestAlignDatabaseDomainBinding_KeepsAddedTagDomain(t *testing.T) {
	domains, tags := AlignDatabaseDomainBinding(
		[]string{"domain=pg.test", "alias=pay"},
		[]string{"domain=pg.test", "domain=pg.other", "alias=pay"},
		[]string{"pg.test"},
	)
	if len(domains) != 2 || domains[0] != "pg.test" || domains[1] != "pg.other" {
		t.Fatalf("domains=%v", domains)
	}
	if !containsAll(tags, "domain=pg.test", "domain=pg.other", "alias=pay") {
		t.Fatalf("tags=%v", tags)
	}
}

func TestAlignDatabaseDomainBinding_InvalidDomainStillRejected(t *testing.T) {
	domains, _ := AlignDatabaseDomainBinding(
		[]string{"domain=pg.test"},
		[]string{"domain=pg.other"},
		[]string{"pg.test"},
	)
	inst := &Instance{DomainName: "pg.test", Domains: []string{"pg.test"}}
	_, err := ValidateDatabaseDomains(inst, domains)
	if err == nil || !strings.Contains(err.Error(), "pg.other") {
		t.Fatalf("err=%v domains=%v", err, domains)
	}
}

func containsAll(got []string, want ...string) bool {
	set := map[string]struct{}{}
	for _, s := range got {
		set[s] = struct{}{}
	}
	for _, s := range want {
		if _, ok := set[s]; !ok {
			return false
		}
	}
	return true
}

func hasTagValue(tags []string, key, value string) bool {
	prefix := strings.ToLower(key) + "="
	for _, t := range tags {
		lower := strings.ToLower(strings.TrimSpace(t))
		if strings.HasPrefix(lower, prefix) && strings.TrimSpace(t[len(prefix):]) == value {
			return true
		}
	}
	return false
}
