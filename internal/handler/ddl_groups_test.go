package handler

import (
	"os"
	"slices"
	"strings"
	"testing"

	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

func groupFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../ddlmatch/testdata/" + name + "_groups.sql")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestOfflineDDLGroupNegotiation(t *testing.T) {
	r := ticketSubmitReq{TableRule: ddlmatch.TableRule}
	if previewTableRule(r) != ddlmatch.TableRule {
		t.Fatal("legacy client")
	}
	r.TableGroups = true
	if previewTableRule(r) != ddlmatch.GroupRule {
		t.Fatal("capability missing")
	}
	r.DDLTestRef = "ref.x"
	if previewTableRule(r) == ddlmatch.GroupRule {
		t.Fatal("cross tenant")
	}
	r.DDLTestRef = ""
	r.TableRule = ""
	if previewTableRule(r) != "" {
		t.Fatal("unnegotiated rule")
	}
	test, _ := ddlmatch.ProofForEngine("postgres", groupFixture(t, "test"))
	prod, _ := ddlmatch.ProofForEngine("postgres", groupFixture(t, "production"))
	for _, tc := range []struct {
		engine, rule string
		want         int
	}{
		{"postgres", ddlmatch.GroupRule, 5}, {"mysql", ddlmatch.GroupRule, 3}, {"postgres", ddlmatch.TableRule, 3}, {"postgres", "", 3},
	} {
		cfg := ddlmatch.Shards{}
		s, _ := publicationTableTargets(tc.rule, tc.engine, prod, cfg).Source(test, cfg)
		_, hits, _ := ddlmatch.Scorer(prod, cfg)(test, s)
		if hits != tc.want {
			t.Fatal(tc, hits)
		}
	}
}

func TestOfflineDDLGroupPublication(t *testing.T) {
	raw, original := groupFixture(t, "test"), groupFixture(t, "production")
	corrected := strings.NewReplacer("join_record_1", "join_record", "join_1_grant", "join_grant").Replace(original)
	test, err := ddlmatch.ProofForEngine("postgres", raw)
	if err != nil {
		t.Fatal(err)
	}
	src := store.ReleaseDDL{ID: "sample", TicketNo: "T1", TenantID: "tenant", SQLContent: raw, CurrentVersionNo: 1}
	db := store.Database{ID: "A", InstanceID: "p", DBName: "db_a"}
	cfg := ddlmatch.Shards{}
	source := []ddlmatch.Source{{ID: src.ID, Parts: test}}
	for _, tc := range []struct {
		name, sql      string
		strict, accept bool
	}{
		{"conflict", original, false, false}, {"mixed conflict", original, true, false},
		{"mixed name mismatch", strings.Replace(original, "join_record_1", "join_record", 1), true, false},
		{"mixed", corrected, true, true}, {"ordinary", corrected, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prod, err := ddlmatch.ProofForEngine("postgres", tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			dst := ddlmatch.InspectGroupTargets(prod, cfg)
			mapped, _ := dst.Source(test, cfg)
			if !dst.DifferentTables(test) {
				t.Fatal("would overwrite production SQL")
			}
			a, err := ddlmatch.Analyze(source, map[string]ddlmatch.Shards{src.ID: mapped}, prod, cfg)
			if (err != nil) != (tc.sql == original) {
				t.Fatal(err)
			}
			it := &store.Issue{TenantID: src.TenantID, InstanceID: db.InstanceID, DatabaseID: db.ID, DBName: db.DBName, SQLContent: tc.sql, CurrentVersionNo: 1}
			c := publicationCandidate{ID: src.ID, ticket: src, proof: test, Total: len(test), tableConfig: mapped}
			if tc.strict {
				c.mixedBasis = "strict"
			}
			bind := func(p gin.H, token string) error {
				_, e := bindPublication(it, []publicationCandidate{c}, prod, a, []string{db.ID}, "postgres", "admin", token, p)
				return e
			}
			preview := gin.H{}
			if !tc.accept {
				if bind(preview, "") == nil || bind(nil, "forged") == nil || len(it.Publications) != 0 || preview["confirmation"] != nil {
					t.Fatal("conflict accepted")
				}
				return
			}
			if err := bind(preview, ""); err != nil {
				t.Fatal(err)
			}
			token, _ := preview["confirmation"].(string)
			if token == "" || preview["table_rule"] != ddlmatch.GroupRule || bind(nil, "") == nil {
				t.Fatal("missing confirmation")
			}
			it.SQLContent = original
			if bind(nil, token) == nil {
				t.Fatal("changed SQL")
			}
			it.SQLContent = tc.sql
			c.ticket.CurrentVersionNo++
			if bind(nil, token) == nil {
				t.Fatal("changed version")
			}
			c.ticket.CurrentVersionNo--
			db.ID = "B"
			if bind(nil, token) == nil {
				t.Fatal("changed target")
			}
			db.ID = "A"
			if err := bind(nil, token); err != nil {
				t.Fatal(err)
			}
			link := it.Publications[0]
			link.ProdID = "first"
			p := link.Publication
			if !slices.Equal(p.Ordinals, []int{1, 2, 3, 6, 4, 7, 5, 8, 10, 11}) || !slices.Equal(p.Production, []int{1, 2, 3, 3, 4, 4, 5, 5, 6, 6}) || it.SQLContent != tc.sql {
				t.Fatal(p)
			}
			replay := func() error {
				return validatePublicationAnalysis(it, it.Publications, source, map[string]ddlmatch.Shards{src.ID: cfg}, nil, "postgres")
			}
			if err := replay(); err != nil {
				t.Fatal(err)
			}
			p.Ordinals[3] = 9
			if replay() == nil {
				t.Fatal("modified ordinals")
			}
			p.Ordinals[3] = 6
			p.TableRule = ddlmatch.BaseRule
			if replay() == nil {
				t.Fatal("downgrade")
			}
			p.TableRule = ddlmatch.GroupRule
			it.SQLContent = original
			if replay() == nil {
				t.Fatal("conflicting target accepted on replay")
			}
			it.SQLContent = tc.sql
			if err := replay(); err != nil {
				t.Fatal(err)
			}
			if !tc.strict {
				checkGroupBatches(t, link, db, src, test, prod, mapped)
			}
		})
	}
}

func TestOfflineDDLGroupSources(t *testing.T) {
	const first = "alter table a_0 add column x int; alter table a_1 add column x int;"
	const second = "alter table b add column y int;"
	const dst = "alter table a add column x int;" + second
	prod, err := ddlmatch.ProofForEngine("postgres", dst)
	if err != nil {
		t.Fatal(err)
	}
	it := &store.Issue{TenantID: "t", SQLContent: dst, CurrentVersionNo: 1}
	cfg := ddlmatch.Shards{}
	targets := ddlmatch.InspectGroupTargets(prod, cfg)
	var sources []ddlmatch.Source
	var items []publicationCandidate
	configs := map[string]ddlmatch.Shards{}
	for i, sql := range []string{first, second} {
		parts, err := ddlmatch.ProofForEngine("postgres", sql)
		if err != nil {
			t.Fatal(err)
		}
		id := []string{"first", "second"}[i]
		ticket := store.ReleaseDDL{ID: id, TicketNo: id, SQLContent: sql, CurrentVersionNo: 1}
		src, _ := targets.Source(parts, cfg)
		configs[id] = src
		sources = append(sources, ddlmatch.Source{ID: id, Parts: parts})
		items = append(items, publicationCandidate{ID: id, ticket: ticket, proof: parts, Total: len(parts), tableConfig: src, mixedBasis: "strict"})
	}
	a, err := ddlmatch.Analyze(sources, configs, prod, cfg)
	if err != nil || a.Matched != 2 || len(a.Hits["first"]) != 2 || len(a.Hits["second"]) != 1 {
		t.Fatal(a, err)
	}
	preview := gin.H{}
	bind := func(token string, p gin.H) error {
		_, err := bindPublication(it, items, prod, a, []string{"A"}, "postgres", "user", token, p)
		return err
	}
	if err := bind("", preview); err != nil {
		t.Fatal(err)
	}
	if err := bind(preview["confirmation"].(string), nil); err != nil {
		t.Fatal(err)
	}
	if it.Publications[0].Publication.TableRule != ddlmatch.GroupRule || it.Publications[1].Publication.TableRule != "" {
		t.Fatal("wrong source rule")
	}
	if err := validatePublicationAnalysis(it, it.Publications, sources, map[string]ddlmatch.Shards{}, nil, "postgres"); err != nil {
		t.Fatal(err)
	}
}

func TestOfflineDDLGroupPrerequisites(t *testing.T) {
	const sql = "alter table a_0 add column x int; comment on column a_0.x is 'a'; alter table a_1 add column x int; comment on column a_1.x is 'a';"
	test, err := ddlmatch.ProofForEngine("postgres", sql)
	if err != nil {
		t.Fatal(err)
	}
	prod, err := ddlmatch.ProofForEngine("postgres", "comment on column a.x is 'a';")
	if err != nil {
		t.Fatal(err)
	}
	cfg := ddlmatch.Shards{}
	mapped, _ := ddlmatch.InspectGroupTargets(prod, cfg).Source(test, cfg)
	dbs := []store.Database{{ID: "A"}, {ID: "B"}}
	used := map[int]bool{1: true, 3: true}
	u := targetUse{used: used, perDB: map[string]map[int]bool{"A": used, "B": {1: true}}}
	if state, _ := u.availabilityFor(store.ReleaseDDL{}, test, dbs, prod, cfg, mapped); state != "mixed" {
		t.Fatal(state)
	}
	u.perDB["B"] = used
	if state, _ := u.availabilityFor(store.ReleaseDDL{}, test, dbs, prod, cfg, mapped); state != "" || mapped.GroupProblem(test) != "" {
		t.Fatal(state)
	}
}

func checkGroupBatches(t *testing.T, first store.DDLEvent, db store.Database, src store.ReleaseDDL, test, prod []ddlmatch.Part, mapped ddlmatch.Shards) {
	t.Helper()
	other := db
	other.ID, other.InstanceID = "B", "other"
	one := []store.Database{db}
	all := []store.Database{db, other}
	landed := landedTargets{[3]string{"first", db.InstanceID, db.DBName}: true}
	var remaining []ddlmatch.Part
	for _, tc := range []struct {
		status  string
		targets []store.Database
		proof   landedTargets
		state   string
		reuse   bool
	}{
		{store.StatusPending, one, nil, "pending", false},
		{store.StatusExecuted, one, nil, "unknown", false},
		{store.StatusExecuted, all, landed, "mixed", false},
		{store.StatusExecuted, all[1:], landed, "", false},
		{store.StatusCanceled, one, nil, "", false},
		{store.StatusFailed, one, landed, "", true},
		{store.StatusExecuted, one, landed, "", true},
	} {
		u := publicationUses([]store.DDLEvent{first}, map[string]string{"first": tc.status}, tc.targets, tc.proof)[src.ID]
		remaining = slices.Clone(test)
		state, _ := u.availabilityFor(src, remaining, tc.targets, prod, ddlmatch.Shards{}, mapped)
		if state != tc.state || state == "" && ddlmatch.ReusesPublished(remaining, mapped, prod, ddlmatch.Shards{}) != tc.reuse {
			t.Fatal(tc, state)
		}
	}
	last, err := ddlmatch.ProofForEngine("postgres", test[8].SQL)
	if err != nil {
		t.Fatal(err)
	}
	a, err := ddlmatch.Analyze([]ddlmatch.Source{{ID: src.ID, Parts: remaining}}, nil, last, ddlmatch.Shards{})
	if err != nil || a.Tests != 1 || a.Matched != 1 || !slices.Equal(a.Hits[src.ID], []ddlmatch.Hit{{Test: 9, Prod: 1}}) {
		t.Fatal(a, err)
	}
	next := first
	next.ProdID = "next"
	next.Publication = &store.Publication{TestHash: first.Publication.TestHash, TestVersion: 1, Total: 11, Ordinals: []int{9}, Production: []int{1}}
	// Model serialized writes against the same frozen source and target.
	var accepted []store.DDLEvent
	reserve := func(e store.DDLEvent) bool {
		if slices.ContainsFunc(accepted, func(other store.DDLEvent) bool { return publicationOverlap(other, e) }) {
			return false
		}
		accepted = append(accepted, e)
		return true
	}
	if !reserve(first) || reserve(first) || reserve(first) || !reserve(next) || reserve(next) {
		t.Fatal("duplicate or remaining batch")
	}
	group := boardGroup{links: accepted}
	group.prods = []releaseSide{{issue: store.ReleaseDDL{ID: "first"}, sha: "v1"}, {issue: store.ReleaseDDL{ID: "next"}, sha: "v2"}}
	evidence := boardEvidence{revisions: map[[4]string]bool{}}
	for _, want := range []int{0, 10, 11} {
		if want == 10 {
			evidence.revisions[[4]string{"first", db.InstanceID, db.DBName, "v1"}] = true
		}
		if want == 11 {
			evidence.revisions[[4]string{"next", db.InstanceID, db.DBName, "v2"}] = true
		}
		r := releaseRow{ProdScope: 1, Databases: []releaseDB{{RegisteredID: db.ID, InstanceID: db.InstanceID, DBName: db.DBName}}}
		r.publicationProgress(group, &evidence)
		if r.StatementDone != want || r.StatementTotal != 11 || r.Databases[0].Landed != (want == 11) {
			t.Fatal(want, r.StatementDone, r.StatementTotal)
		}
	}
}
