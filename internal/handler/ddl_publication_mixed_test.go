package handler

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"

	"github.com/gin-gonic/gin"
)

const memberPrefix = `{"shard_db":true,"shard_db_prefix":"db_member_"}`
const memberSQL = "ALTER TABLE public.member ADD COLUMN flag boolean; COMMENT ON COLUMN public.member.flag IS 'member';"

func memberTest(name, raw, service string) store.ReleaseDDL {
	return store.ReleaseDDL{ID: "ff091f19-32bf-49ab-a2c1-44b802f79101", TicketNo: "T46ce81ccbe98", TenantID: "t", InstanceID: "test", DatabaseID: "source",
		DBName: name, SQLContent: memberSQL, NeedRollback: raw, BizServiceID: service, Status: store.StatusExecuted, CurrentVersionNo: 1, Submitter: "other"}
}

func TestOfflineDDLMixedEligibility(t *testing.T) {
	for _, tc := range []struct {
		test, target, raw, prod, svc, prodSvc string
		ok                                    bool
	}{
		{"db_member_00", "db_member", "", "", "s", "s", true},
		{"db_member", "db_member_01", "", memberPrefix, "s", "s", true},
		{"db_member_00", "db_member", memberPrefix, "", "", "", true},
		{"db_member_00", "db_member", memberPrefix, "", "s", "other", false},
		{"db_member_00", "db_member", "", "", "", "", false},
		{"db_member_00", "db_members", "", "", "s", "s", false},
		{"db_member_00", "db_member_log", "", "", "s", "s", false},
		{"db_member_order_01", "db_member", "", "", "s", "s", false},
		{"db_member_20261221", "db_member", memberPrefix, "", "s", "s", false},
		{"db_member_2026", "db_member", "", "", "s", "s", false},
		{"db_member01", "db_member", "", "", "s", "s", false},
		{"db_member01", "db_member", `{"shard_db":true,"shard_db_prefix":"db_member"}`, "", "", "", true},
		{"db_member", "db_member_01", "", `{"shard_db":true,"shard_db_prefix":"other_"}`, "s", "s", false},
		{"db_member_00", "db_member", `{"shard_db":true,"shard_db_prefix":"other_"}`, "", "s", "s", false},
		{"db_member_00", "db_member", memberPrefix, `{"shard_table":true,"shard_table_prefix":"x_"}`, "s", "s", false},
	} {
		test := memberTest(tc.test, tc.raw, tc.svc)
		target := []store.Database{{ID: "A", InstanceID: "eu", DBName: tc.target}}
		proof, err := mixedTest(test).proof(target, tc.prod, tc.prodSvc, nil, nil)
		if (err == nil && proof != "") != tc.ok {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	src := store.Database{ID: "T", DBName: "db_member_00"}
	targets := []store.Database{{ID: "eu", DBName: "db_member"}, {ID: "us", DBName: "db_member"}}
	for _, tc := range []struct {
		groups map[string]string
		mapped []string
		basis  string
		ok     bool
	}{
		{nil, nil, mixedShardBasis, true},
		{nil, []string{"eu"}, "人工映射", false},
		{nil, []string{"eu", "us"}, "人工映射", true},
		{map[string]string{"us": "G"}, nil, "逻辑库", false},
		{map[string]string{"T": "G", "us": "G", "eu": "G"}, nil, "逻辑库", true},
	} {
		method, ok := publicationSourceBasis(src, targets, tc.groups, tc.mapped, "")
		if method != tc.basis || ok != tc.ok {
			t.Fatal(tc, method, ok)
		}
	}
	targets[1].DBName = "db_member_other"
	if _, ok := publicationSourceBasis(src, targets, nil, nil, ""); ok {
		t.Fatal("partial target match")
	}
}

func TestOfflineDDLMixedSQL(t *testing.T) {
	parts, err := ddlmatch.Proof(memberSQL)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{parts[1].SQL + parts[0].SQL, memberSQL + parts[1].SQL,
		strings.ReplaceAll(memberSQL, "public.", "private."), strings.ReplaceAll(memberSQL, "member", "member_01"),
		strings.ReplaceAll(memberSQL, "'member'", "'MEMBER'")} {
		prod, err := ddlmatch.Proof(raw)
		if err != nil {
			t.Fatal(err)
		}
		a, _ := ddlmatch.Analyze([]ddlmatch.Source{{ID: "T", Parts: parts}}, nil, prod, ddlmatch.Shards{})
		if mixedCandidate(parts, prod) && len(a.Extra) == 0 && mixedHitsValid(parts, prod, a.Hits["T"]) {
			t.Fatal(raw)
		}
	}
	parts[0].Used = true
	if mixedCandidate(parts, parts) || !mixedCandidate(parts, parts[1:]) {
		t.Fatal("used SQL counted")
	}
	parts[0].Used = false
	dupe, err := ddlmatch.Proof(memberSQL + memberSQL)
	if err != nil || !mixedCandidate(dupe, dupe) || mixedCandidate(parts, dupe) {
		t.Fatal("multiplicity", err)
	}
	// Multiple local tests can collectively cover a single production ticket.
	second := []ddlmatch.Part{parts[1]}
	second[0].Ord = 1
	sources := []ddlmatch.Source{{ID: "a", Parts: parts[:1]}, {ID: "b", Parts: second}}
	a, err := ddlmatch.Analyze(sources, nil, parts, ddlmatch.Shards{})
	if err != nil {
		t.Fatal(err)
	}
	items := []publicationCandidate{{ID: "a", mixedBasis: "proof", proof: parts[:1], Total: 1}, {ID: "b", proof: second, Total: 1}}
	it := &store.Issue{SQLContent: memberSQL, TenantID: "t"}
	if _, err := bindPublication(it, items, parts, a, []string{"eu"}, "postgres", "dev", "", gin.H{}); err != nil || len(it.Publications) != 2 || !validMixedAnalysis(it.Publications, sources, parts, a) {
		t.Fatal(err)
	}
	a.Extra = []string{"unmatched"}
	if _, err := bindPublication(it, items, parts, a, []string{"eu"}, "postgres", "dev", "", gin.H{}); err != errMixedSQL {
		t.Fatal(err)
	}
}

func TestOfflineDDLBatchOverlap(t *testing.T) {
	test := memberTest("db_member_00", memberPrefix, "")
	a := store.Database{ID: "a", InstanceID: "cn", DBName: "db_member_00"}
	b := store.Database{ID: "b", InstanceID: "cn", DBName: "db_member_01"}
	targets := []store.Database{a, b}
	snap := &store.PublicationScope{Matched: []store.PublicationTarget{{ID: a.ID, Instance: a.InstanceID, DB: a.DBName}, {ID: b.ID, Instance: b.InstanceID, DB: b.DBName}}}
	e := store.DDLEvent{Kind: store.PublicationKind, TenantID: "t", TestID: test.ID, ProdID: "p", Targets: []string{"a"},
		Publication: &store.Publication{TestVersion: 1, Total: 2, TestHash: changeKey(releaseSide{issue: test}), Ordinals: []int{1}, ReleaseScope: snap}}
	events := []store.DDLEvent{e}
	states := map[string]string{"p": store.StatusExecuted}
	landed := landedTargets{{"p", a.InstanceID, a.DBName}: true}
	parts, err := ddlmatch.Proof(memberSQL)
	if err != nil {
		t.Fatal(err)
	}
	use := publicationUses(events, states, targets, landed)[test.ID]
	if state, _ := use.availability(test, slices.Clone(parts), targets, parts, ddlmatch.Shards{}); state != "mixed" {
		t.Fatal(state)
	}
	hint := use.targetHint(&store.Issue{InstanceID: "cn", Domain: "cn.example"}, targets, "mixed")
	if !strings.Contains(hint, "cn.example / db_member_00") || strings.Contains(hint, b.DBName) {
		t.Fatal(hint)
	}
	common := slices.Clone(parts)
	if state, _ := use.availability(test, common, targets, parts[1:], ddlmatch.Shards{}); state != "" || !common[0].Used || common[1].Used {
		t.Fatal(state, common)
	}
	if publicationUses(events, states, targets[1:], landed)[test.ID] != nil {
		t.Fatal("excluded shard blocked")
	}
	for _, d := range []store.Database{{ID: "new", InstanceID: a.InstanceID, DBName: a.DBName}, {ID: a.ID, InstanceID: "other", DBName: a.DBName}} {
		selection := []store.Database{d}
		if state, _ := publicationUses(events, states, selection, landed)[test.ID].blocked(test, 2, selection); state != "unknown" {
			t.Fatal(d, state)
		}
	}
	if !publicationOverlap(e, e) {
		t.Fatal("double submit")
	}
	other := e
	other.Targets = []string{"b"}
	if publicationOverlap(e, other) {
		t.Fatal("adjacent shard")
	}
	other = e
	other.Publication = &store.Publication{Ordinals: []int{2}}
	if publicationOverlap(e, other) {
		t.Fatal("remaining statement")
	}
}

// All tickets, registrations, approvals, event snapshots and landings are
// in memory. The executor records keys only and never opens a database.
func TestOfflineDDLManyProductionBatches(t *testing.T) {
	for _, tc := range []struct {
		name, testName, raw, svc string
		batches                  [][]string
		delayed                  bool
	}{
		{"CN then four", "db_member_00", memberPrefix, "member-system", [][]string{{"CN"}, {"EU", "US", "SEA", "POBEICE"}}, false},
		{"four then CN", "db_member_00", "", "member-system", [][]string{{"EU", "US", "SEA", "POBEICE"}, {"CN"}}, false},
		{"five individual with earlier pending", "db_member_00", "", "member-system", [][]string{{"CN"}, {"EU"}, {"US"}, {"SEA"}, {"POBEICE"}}, true},
		{"service optional prior shard", "db_member_00", "", "", [][]string{{"CN"}, {"EU"}, {"US"}}, false},
		{"base test to shards", "db_member", "", "member-system", [][]string{{"EU"}, {"CN"}, {"SEA"}}, true},
		{"base only", "db_member", "", "", [][]string{{"EU"}, {"US"}, {"SEA"}, {"POBEICE"}, {"EU2"}, {"NEW"}}, false},
		{"shards only", "db_member_00", memberPrefix, "", [][]string{{"CN"}, {"CN2"}, {"CN3"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			test := releaseSide{issue: memberTest(tc.testName, tc.raw, tc.svc), group: ticketenv.CodeTest, engine: "postgres", sha: "test"}
			test.fingerprint = changeKey(test)
			src := test.issue
			dbs := []store.Database{{ID: src.DatabaseID, TenantID: src.TenantID, DBName: src.DBName, InstanceID: src.InstanceID}}
			var inventory []releaseTarget
			add := func(id, db string) {
				env := id
				if id == "EU2" {
					env = "EU"
				}
				key := id + "-" + db
				dbs = append(dbs, store.Database{ID: key, TenantID: "t", InstanceID: id, DBName: db})
				inventory = append(inventory, releaseTarget{ID: key, Tenant: "t", Instance: id, DB: db, Env: env, Engine: "postgres", Name: id})
			}
			for _, id := range []string{"CN", "CN2", "CN3"} {
				add(id, "db_member_00")
				add(id, "db_member_01")
			}
			for _, id := range []string{"EU", "US", "SEA", "POBEICE", "EU2"} {
				add(id, "db_member")
			}
			var events []store.DDLEvent
			states := map[string]string{}
			prior := map[string]releaseSide{}
			tickets := map[string]*store.Issue{}
			landed := landedTargets{}
			lookup := func(id string) releaseSide { return prior[id] }
			executed := map[string]int{}
			expected := 0
			pick := func(it *store.Issue) []store.Database {
				targets, engine, err := registeredPublicationTargets(it, dbs, func(id string) (*store.Instance, error) { return &store.Instance{ID: id, DBType: "postgres"}, nil })
				if err != nil || engine != "postgres" {
					t.Fatal(err)
				}
				return targets
			}
			sql, err := ddlmatch.Proof(memberSQL)
			if err != nil {
				t.Fatal(err)
			}
			config := map[string]ddlmatch.Shards{src.ID: ddlmatch.Config(src.NeedRollback)}
			for batch, ids := range tc.batches {
				if ids[0] == "NEW" {
					add("NEW", "db_member")
				}
				shard := strings.HasPrefix(ids[0], "CN")
				db := "db_member"
				if shard {
					db += "_00"
				}
				raw, err := json.Marshal(map[string]any{"shard_db": shard, "shard_db_prefix": "db_member_", "data_source_ids": ids})
				if err != nil {
					t.Fatal(err)
				}
				id := fmt.Sprintf("P%d", batch+1)
				it := &store.Issue{ID: id, InstanceID: ids[0], DatabaseID: ids[0] + "-" + db, DBName: db, TenantID: "t", NeedRollback: string(raw), CurrentVersionNo: 1,
					SQLContent: memberSQL, BizServiceID: tc.svc, Submitter: fmt.Sprintf("dev%d", batch)}
				tickets[id] = it
				targets := pick(it)
				want := len(ids)
				if shard {
					want *= 2
				}
				if len(targets) != want {
					t.Fatal(id, targets)
				}
				expected += want
				allowed, basis := resolvePublicationSources("t", "postgres", targets, events, ddlShardDBPrefix(it.NeedRollback), dbs, nil)
				method := basis[src.DatabaseID]
				if allowed[src.DatabaseID].ID == "" {
					t.Fatal("filtered candidate", id, method)
				}
				var keys []string
				for _, d := range targets {
					keys = append(keys, d.ID)
				}
				parts := slices.Clone(sql)
				cfg := ddlmatch.Config(it.NeedRollback)
				use := publicationUses(events, states, targets, landed)[src.ID]
				if state, reason := use.availability(src, parts, targets, sql, cfg); state != "" || parts[0].Used || parts[1].Used {
					t.Fatal(id, state, reason)
				}
				candidate := publicationCandidate{ID: src.ID, No: src.TicketNo, DB: src.DBName, ticket: src, Total: 2, Available: 2, proof: parts}
				if method == mixedShardBasis {
					candidate.mixedBasis, err = mixedTest(src).proof(targets, it.NeedRollback, it.BizServiceID, events, lookup)
					if err != nil || !mixedCandidate(parts, sql) {
						t.Fatal(id, err)
					}
				}
				candidate.Score, candidate.Matched, candidate.Production = ddlmatch.Scorer(sql, cfg)(parts, config[src.ID])
				items := filterPublicationItems([]publicationCandidate{candidate}, nil)
				if len(items) != 1 || items[0].Score != 100 {
					t.Fatal("unavailable", id)
				}
				sources := []ddlmatch.Source{{ID: src.ID, Parts: parts}}
				analysis, err := ddlmatch.Analyze(sources, config, sql, cfg)
				if err != nil {
					t.Fatal(err)
				}
				warnings := publicationWarnings(nil, src.TicketNo, src.BizServiceID, it.BizServiceID, method, src.DBName, it.DBName)
				analysis.Warnings = append(analysis.Warnings, warnings...)
				preview := gin.H{}
				selected, err := bindPublication(it, items, sql, analysis, keys, "postgres", it.Submitter, "", preview)
				if err != nil {
					t.Fatal(err)
				}
				board := newBoardIndex(selected, inventory, events)
				_, decision, err := board.computeScopes(it, it.Submitter, prior)
				if err != nil {
					t.Fatal(id, err)
				}
				token, _ := preview["confirmation"].(string)
				if method == mixedShardBasis && token == "" {
					t.Fatal("missing confirmation")
				}
				it.Publications = nil
				if _, err = bindPublication(it, items, sql, analysis, keys, "postgres", it.Submitter, token, nil); err != nil {
					t.Fatal(err)
				}
				scopes, repeat, err := board.computeScopes(it, it.Submitter, prior)
				if err != nil || applyScopeChoice(it, scopes, repeat, &scopeChoice{Basis: decision.Basis, Confirmed: decision.Required}) != nil {
					t.Fatal("scope drift", id, err)
				}
				e, p := saveScopeFixture(t, it, id)
				e.Seq = int64(batch + 1)
				p.engine = "postgres"
				p.issue.BizServiceID = tc.svc
				p.fingerprint = changeKey(p)
				if len(e.Publication.ReleaseScope.Planned) != expected || !slices.Equal(e.Targets, keys) {
					t.Fatal("plan", id, e)
				}
				for _, old := range events {
					if publicationOverlap(e, old) {
						t.Fatal("duplicate", id)
					}
				}
				states[id] = store.StatusPending
				events = append(events, e)
				prior[id] = p
				if state, _ := publicationUses(events, states, targets, landed)[src.ID].blocked(src, 2, targets); state != "pending" {
					t.Fatal(state)
				}
				// Pending / scheduled on a different batch must not consume this batch.
				if tc.delayed && batch+1 < len(tc.batches) {
					continue
				}
				for _, link := range events {
					if states[link.ProdID] == store.StatusExecuted {
						continue
					}
					issue := tickets[link.ProdID]
					states[issue.ID] = store.StatusScheduled
					dest := pick(issue)
					_, methods := resolvePublicationSources("t", "postgres", dest, events, ddlShardDBPrefix(issue.NeedRollback), dbs, nil)
					m := methods[src.DatabaseID]
					frozen := map[string]bool{}
					if !freezePublicationBatch(issue, link, dest, frozen) {
						t.Fatal("wrong frozen targets")
					}
					if m == mixedShardBasis {
						if !mixedTest(src).verify(link, m, issue, dest, events, lookup) {
							t.Fatal("proof", issue.ID)
						}
						stale := src
						stale.CurrentVersionNo++
						if mixedTest(stale).verify(link, m, issue, dest, events, lookup) || mixedTest(src).verify(link, "人工映射", issue, dest, events, lookup) {
							t.Fatal("stale basis")
						}
					}
					warn := publicationWarnings(nil, src.TicketNo, src.BizServiceID, issue.BizServiceID, m, src.DBName, issue.DBName)
					if err := validatePublicationAnalysis(issue, []store.DDLEvent{link}, sources, config, warn); err != nil {
						t.Fatal("recheck", err)
					}
					for _, d := range dest {
						physical := d.InstanceID + "\x00" + d.DBName
						if !frozen[physical] || executed[physical] != 0 {
							t.Fatal("expanded or duplicate target", physical)
						}
						executed[physical]++
						landed[[3]string{issue.ID, d.InstanceID, d.DBName}] = true
					}
					states[issue.ID] = store.StatusExecuted
					if state, _ := publicationUses(events, states, dest, landed)[src.ID].blocked(src, 2, dest); state != "published" {
						t.Fatal(issue.ID, state)
					}
				}
				if len(executed) != expected {
					t.Fatal(id, executed)
				}
			}
			rows := []releaseSide{test}
			evidence := boardEvidence{revisions: map[[4]string]bool{}}
			for _, e := range events {
				p := prior[e.ProdID]
				rows = append(rows, p)
				for key := range landed {
					if key[0] == e.ProdID {
						evidence.revisions[[4]string{e.ProdID, key[1], key[2], p.sha}] = true
					}
				}
			}
			board := newBoardIndex(rows, inventory, events)
			groups, _ := board.publicationGroups(rows, events)
			if len(groups) != 1 || len(groups[0].prods) != len(tc.batches) || groups[0].review {
				t.Fatal("grouping", groups)
			}
			targets, problem := board.scopeTargets(test, groups[0].prods)
			if problem != "" {
				t.Fatal(problem)
			}
			r := releaseRow{ProdScope: len(targets)}
			for _, d := range targets {
				r.Databases = append(r.Databases, releaseDB{RegisteredID: d.ID, InstanceID: d.Instance, DBName: d.DB, Env: d.Env})
			}
			r.publicationProgress(groups[0], &evidence)
			if r.Review || r.ProdDone != expected || r.StatementDone != expected*2 || (r.Plan != nil && (r.Plan.Total != expected || r.Plan.Done != expected)) {
				t.Fatal("coverage", r.ProdDone, r.StatementDone, r.Plan, r.Reasons)
			}
		})
	}
}

func TestOfflineDDLMixedVisibilityAndScope(t *testing.T) {
	src := memberTest("db_member_00", memberPrefix, "s")
	parts, err := ddlmatch.Proof(src.SQLContent)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := publicationMatchStatus(src, "published", parts, parts, ddlmatch.Shards{}, false); ok {
		t.Fatal("ordinary mismatch")
	}
	status, ok := publicationMatchStatus(src, "pending", parts, parts, ddlmatch.Shards{}, true)
	if !ok || status.No != src.TicketNo || status.Total != 2 {
		t.Fatal(status)
	}
	if _, ok := publicationMatchStatus(src, "pending", parts, parts[:1], ddlmatch.Shards{}, true); ok {
		t.Fatal("partial SQL disclosed")
	}
	if _, ok := publicationMatchStatus(src, "pending", parts, parts, ddlmatch.Shards{Table: true}, true); ok {
		t.Fatal("table mismatch")
	}
	test := releaseSide{issue: src, engine: "postgres", group: ticketenv.CodeTest}
	inventory := []releaseTarget{
		{ID: "a", Tenant: "t", Engine: "postgres", Instance: "cn", DB: "db_member_00"},
		{ID: "b", Tenant: "t", Engine: "postgres", Instance: "cn", DB: "db_member_log"},
		{ID: "c", Tenant: "foreign", Engine: "postgres", Instance: "cn", DB: "db_member_01"},
		{ID: "d", Tenant: "t", Engine: "mysql", Instance: "cn", DB: "db_member_02"},
	}
	e := store.DDLEvent{Kind: store.PublicationKind, TenantID: "t", TestID: src.ID, Publication: &store.Publication{MixedBasis: "private-proof"}}
	b := newBoardIndex([]releaseSide{test}, inventory, []store.DDLEvent{e})
	if dbs, msg := b.scopeTargets(test, nil); msg != "" || len(dbs) != 1 || dbs[0].ID != "a" {
		t.Fatal(dbs, msg)
	}
	var row releaseRow
	row.addBoardEvent(e)
	raw, err := json.Marshal(row)
	if err != nil || strings.Contains(string(raw), "private-proof") || e.Publication.MixedBasis == "" {
		t.Fatal("proof redaction", err)
	}
	foreign := e
	foreign.Publication = &store.Publication{SourceTenantID: "other"}
	if len(localPublications([]store.DDLEvent{foreign}, "t")) != 0 || len(localPublications([]store.DDLEvent{e}, "other")) != 0 {
		t.Fatal("tenant isolation")
	}
}
