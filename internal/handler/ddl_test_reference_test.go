package handler

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"auto-dba/internal/config"
	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
)

func referenceFixture(t testing.TB) (referenceInput, referenceMatch) {
	t.Helper()
	const sql = "ALTER TABLE shop ADD x int DEFAULT 1; CREATE INDEX idx ON shop(x);"
	it := &store.Issue{TenantID: "A", InstanceID: "prod", DatabaseID: "Y", DBName: "shop", SQLContent: sql, BizServiceID: "service", IssueType: store.IssueTypeDDL, CurrentVersionNo: 1}
	parts, err := ddlmatch.Proof(sql)
	if err != nil {
		t.Fatal(err)
	}
	in := referenceInput{it: it, parts: parts, engine: "pg", user: "a", uid: "uid-a", targets: []store.Database{{ID: "Y", TenantID: "A", InstanceID: "prod", DBName: "shop"}}}
	m := referenceMatch{test: store.ReleaseDDL{TenantID: "tenant-private", DatabaseID: "private-source", InstanceID: "secret-instance", ID: "secret-test-id", TicketNo: "T123456789abc", SQLContent: sql, Submitter: "b", CurrentVersionNo: 2}, at: "2026-11-01T00:00:00Z", policy: "rule", stamp: "private-revision", matched: []releaseTarget{{ID: "Y", Tenant: "A", Engine: "pg", Instance: "prod", DB: "shop", Env: "prod"}, {ID: "Z", Tenant: "A", Engine: "pg", Instance: "prod-2", DB: "shop", Env: "prod"}}}
	var ok bool
	m.analysis, ok = referenceAnalysis(parts, ddlmatch.Shards{}, m.test)
	if !ok {
		t.Fatal("identical reference did not match")
	}
	return in, m
}
func TestOfflineDDLReferenceBoundaries(t *testing.T) {
	in, m := referenceFixture(t)
	rules := []config.DDLTestReference{{TestTenantID: "B", TestDatabaseID: "X", ProductionTenantID: "A", ProductionDatabaseIDs: []string{"Y", "Z"}}}
	if len(referenceRules(rules, "A", in.targets)) != 1 || len(referenceRules(nil, "A", in.targets)) != 0 || len(referenceRules(rules, "B", in.targets)) != 0 || len(referenceRules(rules, "A", append(in.targets, store.Database{ID: "W", TenantID: "A"}))) != 0 {
		t.Fatal("direction or database scope")
	}
	x, y := in.parts[0].SQL, in.parts[1].SQL
	for _, s := range []string{"", x, x + y + x, y + x, x + x, strings.Replace(x+y, "DEFAULT 1", "DEFAULT 2", 1), strings.Replace(x+y, "shop", "Shop", 1)} {
		candidate := m.test
		candidate.SQLContent = s
		if _, ok := referenceAnalysis(in.parts, ddlmatch.Shards{}, candidate); ok {
			t.Fatalf("non-exact %s", s)
		}
	}
	if _, ok := referenceAnalysis(in.parts, ddlmatch.Shards{Table: true, TablePrefix: "shop"}, m.test); ok {
		t.Fatal("shard mismatch")
	}
	for _, sql := range []string{"", "-- comment", "'bad quote"} {
		_, err := ddlmatch.Proof(sql)
		items := filterPublicationItems([]publicationCandidate{{Mine: true}, {Matched: 1}, {Matched: 0}}, err)
		if len(items) != 1 || !items[0].Mine {
			t.Fatal("other ticket shown before valid SQL")
		}
	}
	if items := filterPublicationItems([]publicationCandidate{{Mine: true}, {Matched: 1}, {Matched: 0}}, nil); len(items) != 2 {
		t.Fatal("other ticket filter")
	}
	now := time.Unix(1800000000, 0)
	aead, err := referenceCipher("secret")
	if err != nil {
		t.Fatal(err)
	}
	token, err := sealReference(aead, referenceAAD(in), m, now)
	if err != nil || strings.Contains(token, m.test.ID) {
		t.Fatal("invalid token")
	}
	if _, err := openReference(aead, referenceAAD(in), token, now.Add(9*time.Minute)); err != nil {
		t.Fatal("premature expiry")
	}
	if _, err := openReference(aead, referenceAAD(in), token, now.Add(10*time.Minute)); err == nil {
		t.Fatal("expired token")
	}
	for _, change := range []func(*referenceInput, *referenceMatch){
		func(i *referenceInput, m *referenceMatch) { i.uid = "another" }, func(i *referenceInput, m *referenceMatch) { i.it.TenantID = "B" },
		func(i *referenceInput, m *referenceMatch) { i.it.SQLContent = x }, func(i *referenceInput, m *referenceMatch) { i.it.BizServiceID = "alt" },
		func(i *referenceInput, m *referenceMatch) { i.it.DatabaseID = "Z" }, func(i *referenceInput, m *referenceMatch) { m.test.CurrentVersionNo++ },
		func(i *referenceInput, m *referenceMatch) { m.policy = "changed" },
	} {
		a, b := referenceFixture(t)
		change(&a, &b)
		if c, err := openReference(aead, referenceAAD(a), token, now); err == nil && c.Evidence == choiceEvidence(b) {
			t.Fatal("stale token accepted")
		}
	}
	var limit referenceLimiter
	for range 60 {
		if !limit.allow("a", now) {
			t.Fatal("unexpected limit")
		}
	}
	if limit.allow("a", now) || !limit.allow("b", now) || !limit.allow("a", now.Add(time.Minute)) {
		t.Fatal("request limits")
	}
}

func TestOfflineDDLReferenceLifecycle(t *testing.T) {
	in, m := referenceFixture(t)
	s, preview, err := referenceScope(in, m, nil)
	if err != nil || !preview.Required || !slices.Equal(s.Excluded, []string{"Z"}) {
		t.Fatal(s, err)
	}
	e, err := referenceEvent(in, m, "confirmation")
	if err != nil {
		t.Fatal(err)
	}
	in.it.Publications = []store.DDLEvent{e}
	if applyScopeChoice(in.it, []*store.PublicationScope{s}, preview, nil) == nil {
		t.Fatal("no approval")
	}
	if err := applyScopeChoice(in.it, []*store.PublicationScope{s}, preview, &scopeChoice{Basis: preview.Basis, Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	e.ProdID = "prod-ticket"
	e.At = m.at
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var stored store.DDLEvent
	if err = json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	stored.TenantID = "A"
	frozen, err := verifyFrozenReference(in, stored, m)
	if err != nil || len(frozen) != 1 || !frozen["prod\x00shop"] {
		t.Fatal("scope", frozen, err)
	}
	changed := m
	changed.policy = "revoked"
	if _, err := verifyFrozenReference(in, stored, changed); err == nil {
		t.Fatal("policy changed")
	}
	changed = m
	changed.test.CurrentVersionNo++
	if _, err := verifyFrozenReference(in, stored, changed); err == nil {
		t.Fatal("version changed")
	}
	prod := releaseSide{issue: store.ReleaseDDL{ID: e.ProdID, TenantID: "A", TicketNo: "P1"}, engine: "pg", group: ticketenv.CodeProd, fingerprint: s.ProdHash}
	foreign := releaseSide{issue: m.test, group: ticketenv.CodeTest}
	local := foreign
	local.issue.ID = "local"
	local.issue.TenantID = "A"
	sides := []releaseSide{prod, foreign, local}
	events := []store.DDLEvent{stored}
	board := newBoardIndex(sides, m.matched, events)
	groups, left := board.publicationGroups(sides, events)
	if len(groups) != 1 || len(left) != 2 || groups[0].method != referenceMethod || groups[0].tests[0].issue.TenantID != "A" {
		t.Fatal("merged tenants")
	}
	scope, problem := referenceBoardScope(groups[0], m.matched)
	if problem != "" || len(scope) != 2 {
		t.Fatal(problem)
	}
	row := releaseRow{Kind: "prod", Referenced: true, ProdTickets: []prodTicket{{TicketID: "prod-ticket"}}, Databases: []releaseDB{{RegisteredID: "Y", Env: "prod", InstanceID: "prod", DBName: "shop"}, {RegisteredID: "Z", Env: "prod", InstanceID: "prod-2", DBName: "shop"}}, ProdScope: 2}
	row.addBoardEvent(stored)
	row.publicationProgress(groups[0], &boardEvidence{exec: map[string]map[string]struct{}{"prod-ticket": {"prod\x00shop": {}}}})
	row.resolveCompleteness()
	if row.Plan == nil || row.Plan.Done != 1 || row.Plan.Total != 1 || row.automaticStatus() != "已上线" || row.Completeness != "完整" {
		t.Fatalf("wrong coverage %+v", row)
	}
	wire, err := json.Marshal([]any{row, summarizeScope(s, e, nil), m.analysis})
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private-", "tenant-private", "secret-", "T123456789abc", "uid-a", "ALTER TABLE"} {
		if strings.Contains(string(wire), private) {
			t.Fatal("leaked", private, string(wire))
		}
	}
}
