package handler

import (
	"testing"

	"auto-dba/internal/store"
)

func TestAccountBoundDomainsPrefersRegisteredDB(t *testing.T) {
	inst := &store.Instance{DomainName: "pg.hub.restosuite.cn", Domains: []string{"pg.hub.restosuite.cn", "pg.agent.bj.restosuite.cn"}}
	db := &store.Database{Domains: []string{"pg.agent.bj.restosuite.cn"}}
	got := accountBoundDomains(db, inst)
	if got != "pg.agent.bj.restosuite.cn" {
		t.Fatalf("got %q", got)
	}
}

func TestAccountBoundDomainsUsesTagThenInstance(t *testing.T) {
	inst := &store.Instance{DomainName: "pg.hub.restosuite.cn"}
	tagged := &store.Database{Tags: []string{"domain=pg.agent.bj.restosuite.cn", "idc=beijing"}}
	if got := accountBoundDomains(tagged, inst); got != "pg.agent.bj.restosuite.cn" {
		t.Fatalf("tag got %q", got)
	}
	if got := accountBoundDomains(&store.Database{}, inst); got != "pg.hub.restosuite.cn" {
		t.Fatalf("fallback got %q", got)
	}
	multi := &store.Database{Domains: []string{"pg.agent.bj.restosuite.cn", "pg.agent.bj.restosuite.cn", "pg.extra.example"}}
	if got := accountBoundDomains(multi, inst); got != "pg.agent.bj.restosuite.cn, pg.extra.example" {
		t.Fatalf("multi got %q", got)
	}
}
