package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/store"
)

const copiedSQL = "ALTER TABLE tbl_approver_templates ADD COLUMN IF NOT EXISTS scope TEXT NOT NULL DEFAULT 'tenant'; COMMENT on column tbl_approver_templates.scope is '模版可见性';"

func TestOfflineDDLRepeatedPublication(t *testing.T) {
	orig, err := ddlmatch.Proof(copiedSQL)
	if err != nil || len(orig) != 2 {
		t.Fatal(err)
	}
	prod, err := ddlmatch.Proof(strings.Replace(copiedSQL, "on column", "ON\n COLUMN", 1))
	if err != nil {
		t.Fatal(err)
	}
	candidate := store.ReleaseDDL{ID: "hidden", TicketNo: "T46ce81ccbe98", DBName: "db_autosql", Submitter: "admin"}
	a := store.Database{ID: "a", InstanceID: "x", DBName: "db_autosql"}
	b := store.Database{ID: "b", InstanceID: "y", DBName: "db_autosql"}
	for _, tc := range []struct {
		name, status string
		targets      []store.Database
		ord          []int
		landed       bool
		state        string
		available    int
	}{
		{"other database", store.StatusExecuted, []store.Database{b}, []int{1, 2}, false, "", 2},
		{"two landed", store.StatusExecuted, []store.Database{a}, []int{1, 2}, false, "published", 0},
		{"one landed", store.StatusExecuted, []store.Database{a}, []int{1}, false, "", 1},
		{"pending", store.StatusPending, []store.Database{a}, []int{1, 2}, false, "pending", 0},
		{"missing", "", []store.Database{a}, []int{1, 2}, false, "unknown", 0},
		{"mixed", store.StatusExecuted, []store.Database{a, b}, []int{1, 2}, false, "mixed", 0},
		{"canceled", store.StatusCanceled, []store.Database{a}, []int{1, 2}, false, "", 2},
		{"failed but landed", store.StatusFailed, []store.Database{a}, []int{1, 2}, true, "published", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := store.DDLEvent{Kind: store.PublicationKind, ProdID: "p", TestID: "hidden", Targets: []string{"a"}, Publication: &store.Publication{Total: 2, Ordinals: tc.ord, TestHash: changeKey(releaseSide{issue: candidate})}}
			evidence := landedTargets{}
			if tc.landed || tc.status == store.StatusExecuted {
				evidence[[3]string{"p", "x", "db_autosql"}] = true
			}
			u := publicationUses([]store.DDLEvent{event}, map[string]string{"p": tc.status}, tc.targets, evidence)["hidden"]
			state, _ := u.blocked(candidate, 2, tc.targets)
			if state != tc.state {
				t.Fatal(state)
			}
			summary, ok := statusForMatch(candidate, state, orig, prod, ddlmatch.Shards{})
			if ok != (state != "" && state != "unknown") {
				t.Fatal(summary)
			}
			if ok {
				data, _ := json.Marshal(summary)
				if strings.Contains(string(data), "admin") || strings.Contains(string(data), "hidden") || strings.Contains(string(data), "db_autosql") {
					t.Fatal(string(data))
				}
				for _, raw := range []string{strings.Replace(copiedSQL, "模版", "模板", 1), orig[0].SQL, orig[1].SQL + orig[0].SQL, ""} {
					p, _ := ddlmatch.Proof(raw)
					if _, ok := statusForMatch(candidate, state, orig, p, ddlmatch.Shards{}); ok {
						t.Fatal("leaked status")
					}
				}
				return
			}
			if state != "" {
				return
			}
			parts := append([]ddlmatch.Part(nil), orig...)
			for i := range parts {
				parts[i].Used = u != nil && u.used[i+1]
			}
			cfg := ddlmatch.Shards{}
			_, matched, _ := ddlmatch.Scorer(prod, cfg)(parts, cfg)
			if matched != tc.available || ddlmatch.ReusesPublished(parts, cfg, prod, cfg) != (tc.available == 1) || ddlmatch.ReusesPublished(parts, cfg, prod[1:], cfg) {
				t.Fatal("wrong remaining", matched)
			}
		})
	}
}

func TestOfflineDDLPerTargetEvidence(t *testing.T) {
	a := store.Database{ID: "A", InstanceID: "a", DBName: "db_autosql"}
	b := store.Database{ID: "B", InstanceID: "b", DBName: a.DBName}
	targets := []store.Database{a, b}
	ticket := store.ReleaseDDL{ID: "test", TicketNo: "T46ce81ccbe98", SQLContent: copiedSQL, CurrentVersionNo: 1}
	key := changeKey(releaseSide{issue: ticket})
	p := &store.Publication{TestVersion: 1, TestHash: key, Total: 2, Ordinals: []int{1, 2}}
	e := store.DDLEvent{Kind: store.PublicationKind, TestID: "test", ProdID: "prior", Targets: []string{"A", "B"}, Publication: p}
	evidence := landedTargets{}
	recordAttempt(evidence, "prior", store.StatusFailed, `{"records":[{"instance_id":"a","db":"db_autosql","status":"success"},{"instance_id":"b","db":"db_autosql","status":"failed"}]}`, targets)
	check := func(tks []store.Database, status, want string) {
		t.Helper()
		u := publicationUses([]store.DDLEvent{e}, map[string]string{"prior": status}, tks, evidence)["test"]
		if state, _ := u.blocked(ticket, 2, tks); state != want {
			t.Fatal(status, state, want)
		}
	}
	check(targets, store.StatusFailed, "mixed")
	check(targets[:1], store.StatusFailed, "published")
	check(targets[1:], store.StatusFailed, "")
	check(targets, store.StatusExecuted, "unknown")
	check(targets, store.StatusScheduled, "pending")
	check(targets, store.StatusPaused, "pending")
	p.TestVersion++
	check(targets[:1], store.StatusFailed, "unknown")
	p.TestVersion--
	p.TestHash = "stale"
	check(targets[:1], store.StatusExecuted, "unknown")
	p.TestHash = key
	p.Ordinals = []int{0, 2}
	check(targets[:1], store.StatusExecuted, "unknown")
	p.Ordinals = []int{1, 2}
	evidence = landedTargets{}
	recordAttempt(evidence, "prior", store.StatusFailed, `{"statement_count":2,"records":[{"instance_id":"a","db":"db_autosql","status":"success"}]}`, targets)
	check(targets[:1], store.StatusFailed, "unknown")
	evidence = landedTargets{}
	recordAttempt(evidence, "prior", store.StatusFailed, `{"rolled_back":true}`, targets)
	check(targets[:1], store.StatusFailed, "")
	recordAttempt(evidence, "prior", store.StatusFailed, "corrupt", targets)
	check(targets, store.StatusFailed, "unknown")
}

func TestOfflineDDLServiceFreeze(t *testing.T) {
	in, r, inv, meta := autoFixture(t, 1)
	family, err := productionFamily(in, inv, meta)
	if err != nil {
		t.Fatal(err)
	}
	original := r.tests[0]
	before := changeKey(releaseSide{issue: original})
	r.tests[0].BizServiceID = ""
	hash := changeKey(releaseSide{issue: r.tests[0]})
	correction := &store.ServiceBasis{Rule: store.ServiceBasisRule, IDs: in.it.BizServiceID, Seq: 7}
	r.tests[0].Correction = correction
	if hash != changeKey(releaseSide{issue: r.tests[0]}) || hash == before {
		t.Fatal("source fingerprint changed")
	}
	match := func(executing bool) []referenceMatch {
		m, err := automaticMatches(t.Context(), r, in, family, referenceChoice{}, executing, nil)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	fresh := match(false)
	if len(fresh) != 1 {
		t.Fatal("service edit not applied")
	}
	event, err := referenceEvent(in, fresh[0], "confirmed")
	if err != nil || event.Publication.ServiceBasis != correction {
		t.Fatal("missing frozen basis", err)
	}
	r.tests[0].Correction = &store.ServiceBasis{Rule: store.ServiceBasisRule, IDs: "other", Seq: 8}
	if len(match(false)) > 0 {
		t.Fatal("new order matched old service")
	}
	in.frozenService = event.Publication.ServiceBasis
	if got := match(true); len(got) != 1 || got[0].policy != fresh[0].policy {
		t.Fatal("approved basis lost")
	}
	in.frozenService = nil
	r.tests[0].BizServiceID = original.BizServiceID
	if len(match(true)) != 1 {
		t.Fatal("legacy order should use original service")
	}
}
