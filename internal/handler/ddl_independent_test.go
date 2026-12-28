package handler

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"github.com/gin-gonic/gin"
)

func TestOfflineDDLTenantPolicyRequest(t *testing.T) {
	for _, v := range []string{"null", "true", "false", `"0"`, `"1"`, "0.5"} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/tenants", strings.NewReader(`{"ddl_require_test_ticket":`+v+"}"))
		(&TenantHandler{}).Create(c)
		if w.Code != 400 {
			t.Fatal(v, w.Code)
		}
	}
	for _, service := range []bool{false, true} {
		for _, required := range []bool{false, true} {
			b, err := json.Marshal(ddlServiceView{Required: service, RequireTestTicket: required})
			var decoded map[string]any
			if err != nil || json.Unmarshal(b, &decoded) != nil || decoded["required"] != service || decoded["require_test_ticket"] != required {
				t.Fatal(string(b), err)
			}
		}
	}
}

func TestOfflineDDLIndependentDecision(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name                string
		required            bool
		expected            *bool
		ids                 []string
		ref, confirm, rule  string
		scope               *scopeChoice
		independent, reject bool
	}{
		{name: "on with nothing", required: true, reject: true},
		{name: "independent", expected: &off, independent: true},
		{name: "old client with no selection", independent: true},
		{name: "explicit empty", ids: []string{}, independent: true},
		{name: "stale selected", expected: &on, ids: []string{"test"}, reject: true},
		{name: "re-enabled", required: true, expected: &off, reject: true},
		{name: "enabled with test", required: true, ids: []string{"test"}},
		{name: "fixed source", ids: []string{"test"}},
		{name: "old reference", ref: "reference"},
		{name: "no scope without ticket", scope: &scopeChoice{}, reject: true},
		{name: "no confirmation without ticket", confirm: "old", reject: true},
		{name: "no table rule without ticket", rule: "old", reject: true},
		{name: "no blank ID", ids: []string{" "}, reject: true},
		{name: "no blank reference", ref: " ", reject: true},
		{name: "mixed source", ids: []string{"test"}, ref: "reference", reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := independentSubmission(tc.required, tc.expected, tc.ids, tc.ref, tc.confirm, tc.rule, tc.scope)
			if got != tc.independent || (err != nil) != tc.reject {
				t.Fatal(got, err)
			}
			if tc.expected != nil && *tc.expected != tc.required && !errors.Is(err, store.ErrDDLPolicyChanged) {
				t.Fatal(err)
			}
		})
	}
	for _, matches := range []int{2, 3, 4} {
		a := ddlmatch.Analysis{Tests: 4, Matched: matches}
		err := applyPublicationMinimum(&a, []store.DDLEvent{{Kind: "publication_minimum", TestID: "@publication", Value: "75"}})
		if (err == nil) != (matches >= 3) {
			t.Fatal(matches, err)
		}
	}
}

func TestOfflineDDLIndependentLifecycle(t *testing.T) {
	it := store.Issue{ID: "p", IssueType: store.IssueTypeDDL, Submitter: "u", TenantID: "A", InstanceID: "i", DatabaseID: "d1", DBName: "orders_1", Domain: "pg", CurrentVersionNo: 1,
		SQLContent: "test sql", NeedRollback: `{"env":"test","shard_db":true,"shard_db_prefix":"orders_","data_source_ids":["i","j"]}`}
	dbs := []store.Database{
		{TenantID: "A", ID: "d1", InstanceID: "i", DBName: "orders_1"},
		{TenantID: "A", ID: "d2", InstanceID: "j", DBName: "orders_2"},
		{TenantID: "A", ID: "d3", InstanceID: "j", DBName: "orders_3"},
	}
	instances := map[string]*store.Instance{"i": {ID: "i", DBType: "postgres", EnvID: "prod"}, "j": {ID: "j", DBType: "postgres", EnvID: "prod"}}
	group := func(i *store.Instance) string { return i.EnvID }
	snapshot, err := independentTargets(&it, dbs, instances, group)
	if err != nil || len(snapshot.Targets) != 3 {
		t.Fatal(err, snapshot)
	}
	event := store.DDLEvent{Kind: "match_decision", TestID: it.ID, ProdID: it.ID, Actor: it.Submitter, TenantID: it.TenantID, At: "now", Independent: snapshot}
	b, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	var stored store.DDLEvent
	if err = json.Unmarshal(b, &stored); err != nil {
		t.Fatal(err)
	}
	stored.TenantID = it.TenantID
	for _, status := range []string{store.StatusApproved, store.StatusScheduled, store.StatusFailed} {
		it.Status = status
		links, proof, err := publicationEvidence(&it, true, []store.DDLEvent{stored})
		if err != nil || len(links) != 0 || proof == nil {
			t.Fatal(status, links, err)
		}
		scope, err := independentScope(proof, snapshot)
		if err != nil || len(scope.frozen) != 3 || scope.checkShards("j", []string{"orders_3", "orders_2"}) != nil {
			t.Fatal(status, scope, err)
		}
		for _, names := range [][]string{nil, {"orders_2"}, {"orders_2", "orders_4"}, {"orders_2", "orders_3", "orders_3"}, {"orders_2", "orders_3", "orders_9"}} {
			if scope.checkShards("j", names) == nil {
				t.Fatal("drift allowed", names)
			}
		}
	}
	for _, change := range []func(*store.Issue){
		func(i *store.Issue) { i.TenantID = "B" }, func(i *store.Issue) { i.ID = "copy" }, func(i *store.Issue) { i.Domain = "other" },
		func(i *store.Issue) { i.CurrentVersionNo++ }, func(i *store.Issue) { i.SQLContent += "changed" }, func(i *store.Issue) { i.Submitter = "another" },
	} {
		copy := it
		change(&copy)
		if _, _, err := publicationEvidence(&copy, true, []store.DDLEvent{event}); err == nil {
			t.Fatal("stale proof")
		}
	}
	legacy := event
	legacy.Independent = nil
	link := store.DDLEvent{Kind: store.PublicationKind, ProdID: it.ID, TestID: "test"}
	for _, events := range [][]store.DDLEvent{nil, {legacy}, {event, event}, {event, link}} {
		if _, _, err := publicationEvidence(&it, true, events); err == nil {
			t.Fatal("missing or conflicting evidence", events)
		}
	}
	if links, proof, err := publicationEvidence(&it, true, []store.DDLEvent{link}); err != nil || len(links) != 1 || proof != nil {
		t.Fatal(err)
	}
	if _, _, err := publicationEvidence(&it, false, []store.DDLEvent{event}); err == nil {
		t.Fatal("environment changed")
	}
	if _, _, err := publicationEvidence(&it, false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := independentTargets(&it, dbs[:1], instances, group); err == nil {
		t.Fatal("missing registered instance")
	}
	for _, env := range []string{"", ticketenv.CodeTest} {
		instances["j"].EnvID = env
		if _, err := independentTargets(&it, dbs, instances, group); err == nil {
			t.Fatal("wrong environment", env)
		}
	}
	instances["j"].EnvID = "prod"
	instances["j"].DBType = "mysql"
	if _, err := independentTargets(&it, dbs, instances, group); err == nil {
		t.Fatal("mixed engine")
	}
	instances["j"].DBType = "postgres"
	withoutPrimary := it
	withoutPrimary.NeedRollback = `{"data_source_ids":["j"]}`
	if _, err := independentTargets(&withoutPrimary, dbs, instances, group); err == nil {
		t.Fatal("missing primary")
	}
	single := it
	single.NeedRollback = "{}"
	singleSnapshot, err := independentTargets(&single, dbs, instances, group)
	if err != nil || len(singleSnapshot.Targets) != 1 || singleSnapshot.Targets[0].Database != "d1" {
		t.Fatal(singleSnapshot, err)
	}
	dbs[2].ID = "changed"
	replaced, err := independentTargets(&it, dbs, instances, group)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := independentScope(snapshot, replaced); err == nil {
		t.Fatal("replacement allowed")
	}
	dbs[2].TenantID = "B"
	if _, err := independentTargets(&it, dbs, instances, group); err == nil {
		t.Fatal("foreign tenant")
	}
	index := newBoardIndex([]releaseSide{{issue: store.ReleaseDDL{ID: "p", TenantID: "A"}, group: ticketenv.CodeProd}}, nil, []store.DDLEvent{event})
	if !index.independent["p"] || len(index.links) != 0 {
		t.Fatal("independent order linked")
	}
}
