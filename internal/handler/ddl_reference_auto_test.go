package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"auto-dba/internal/config"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
)

// The store and the executor in these tests only handle in-memory fixtures.
type referenceMemory struct {
	sources     []store.ReferenceDatabase
	tests       []store.ReleaseDDL
	at          string
	reads, rows int
	filter      store.ReferenceFilter
	only        string
}

func (r *referenceMemory) ReferenceDatabases(ctx context.Context, f store.ReferenceFilter) ([]store.ReferenceDatabase, error) {
	r.reads++
	r.filter = f
	var out []store.ReferenceDatabase
	for _, d := range r.sources {
		if (f.Source == "" || f.Source == d.Tenant && f.Database == d.ID) && (slices.Contains(f.Names, d.Name) || f.Prefix != "") {
			out = append(out, d)
		}
	}
	return out, ctx.Err()
}

func (r *referenceMemory) VisitReferenceBatch(ctx context.Context, keys []store.ReferenceKey, id string, visit func(store.ReleaseDDL, string, string)) error {
	r.reads++
	r.only = id
	allowed := map[store.ReferenceKey]bool{}
	for _, key := range keys {
		allowed[key] = true
	}
	for _, test := range r.tests {
		if (id == "" || id == test.ID) && allowed[store.ReferenceKey{Tenant: test.TenantID, Database: test.DatabaseID}] {
			r.rows++
			visit(test, r.at, "")
		}
	}
	return ctx.Err()
}

func autoFixture(t testing.TB, n int) (referenceInput, *referenceMemory, releaseInventory, map[string]*store.Instance) {
	t.Helper()
	in, m := referenceFixture(t)
	in.it.ID = "production"
	in.it.Submitter = in.user
	in.it.Status = store.StatusPending
	m.test.DBName = "shop"
	m.test.Status = store.StatusExecuted
	m.test.BizServiceID = in.it.BizServiceID
	// Equivalent proof, distinct source text: the executor must keep A's version.
	m.test.SQLContent = "/* source only */ " + in.it.SQLContent
	d := store.ReferenceDatabase{Tenant: m.test.TenantID, ID: m.test.DatabaseID, Instance: m.test.InstanceID, Name: "shop", Known: true, Code: "test"}
	r := &referenceMemory{sources: []store.ReferenceDatabase{d}, tests: []store.ReleaseDDL{m.test}, at: m.at}
	inv := releaseInventory{}
	byID := map[string]*store.Instance{}
	for i := range n {
		target := m.matched[0]
		if i > 0 {
			target.Instance = fmt.Sprint("prod-", i)
			target.ID = fmt.Sprint("P", i)
		}
		target.Env = fmt.Sprint("prod", i%7)
		inv.targets = append(inv.targets, target)
		byID[target.Instance] = &store.Instance{TenantID: "A", ID: target.Instance, DBType: in.engine, EnvID: target.Env}
		in.databases = append(in.databases, store.Database{ID: target.ID, TenantID: "A", InstanceID: target.Instance, DBName: target.DB})
	}
	return in, r, inv, byID
}

func TestOfflineDDLAutoDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*referenceInput, *referenceMemory)
		want   int
	}{
		{"no configuration", func(_ *referenceInput, _ *referenceMemory) {}, 1},
		{"failed", func(_ *referenceInput, r *referenceMemory) { r.tests[0].Status = store.StatusFailed }, 0},
		{"missing evidence", func(_ *referenceInput, r *referenceMemory) { r.at = "" }, 0},
		{"wrong service", func(_ *referenceInput, r *referenceMemory) { r.tests[0].BizServiceID = "another" }, 0},
		{"missing service", func(_ *referenceInput, r *referenceMemory) { r.tests[0].BizServiceID = "" }, 0},
		{"wrong environment", func(_ *referenceInput, r *referenceMemory) { r.sources[0].Code = "prod" }, 0},
		{"unknown IDC", func(_ *referenceInput, r *referenceMemory) { r.sources[0].Known = false }, 0},
		{"another database", func(_ *referenceInput, r *referenceMemory) { r.sources[0].Name = "shop_private" }, 0},
		{"unbound tenant", func(_ *referenceInput, r *referenceMemory) { r.sources[0].Tenant = "" }, 0},
		{"conflicting service", func(_ *referenceInput, r *referenceMemory) { r.sources[0].Services = []string{"other"} }, 0},
		{"wrong number", func(in *referenceInput, _ *referenceMemory) { in.lookup = "Tother" }, 0},
		{"wrong registration", func(_ *referenceInput, r *referenceMemory) { r.tests[0].InstanceID = "another" }, 0},
		{"additional statement", func(_ *referenceInput, r *referenceMemory) { r.tests[0].SQLContent += " ALTER TABLE shop DROP x;" }, 0},
		{"only local", func(_ *referenceInput, r *referenceMemory) { r.sources[0].Tenant = "A"; r.tests[0].TenantID = "A" }, 0},
		{"same group multiple", func(_ *referenceInput, r *referenceMemory) {
			other := r.tests[0]
			other.ID = "other"
			r.tests = append(r.tests, other)
		}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, r, inv, byID := autoFixture(t, 14)
			tc.change(&in, r)
			family, err := productionFamily(in, inv, byID)
			if err != nil {
				t.Fatal(err)
			}
			got, err := automaticMatches(t.Context(), r, in, family, referenceChoice{}, false, nil)
			if err != nil || len(got) != tc.want {
				t.Fatalf("matches=%d error=%v", len(got), err)
			}
			if len(got) > 0 {
				summary := matchSummary(got[0], "opaque", len(in.parts))
				if summary.User != "b" || summary.No != "T…9abc" || summary.Count != 2 {
					t.Fatal(summary)
				}
				occupied := map[string]bool{changeKey(releaseSide{issue: r.tests[0]}) + ":" + got[0].test.ID: true}
				retry, err := automaticMatches(t.Context(), r, in, family, referenceChoice{}, false, occupied)
				if err != nil || len(retry) != tc.want-1 {
					t.Fatal("duplicate occupancy")
				}
			}
		})
	}
}

func TestOfflineDDLAutoAnonymous(t *testing.T) {
	in, r, inv, meta := autoFixture(t, 1)
	in.it.BizServiceID = ""
	r.tests[0].BizServiceID = ""
	family, err := productionFamily(in, inv, meta)
	if err != nil {
		t.Fatal(err)
	}
	orig := r.tests[0]
	r.tests = nil
	for i := range 1001 {
		unrelated := orig
		unrelated.ID = fmt.Sprint("newer", i)
		unrelated.SQLContent = "ALTER TABLE other ADD x int;"
		r.tests = append(r.tests, unrelated)
	}
	r.tests = append(r.tests, orig)
	got, err := automaticMatches(t.Context(), r, in, family, referenceChoice{}, false, nil)
	if err != nil || len(got) != 1 || matchSummary(got[0], "opaque", 2).User != "" {
		t.Fatal("lost anonymous match", err)
	}
	choice := referenceChoice{Tenant: orig.TenantID, Database: orig.DatabaseID, Ticket: orig.ID, Evidence: choiceEvidence(got[0])}
	src := r.sources[0]
	src.ID, src.Tenant = "C-db", "C"
	other := orig
	other.TenantID, other.DatabaseID, other.ID, other.TicketNo = "C", "C-db", "other", "T999"
	r.sources = append(r.sources, src)
	r.tests = append(r.tests, other)
	in.lookup = orig.TicketNo
	for _, c := range []referenceChoice{{}, choice} {
		if ms, err := automaticMatches(t.Context(), r, in, family, c, false, nil); !errors.Is(err, errReference) || len(ms) > 0 {
			t.Fatal("filter or preselected token bypassed ambiguity")
		}
	}
	// A new candidate after approval cannot select a different source.
	if ms, err := automaticMatches(t.Context(), r, in, family, choice, true, nil); err != nil || len(ms) != 1 || r.only != orig.ID {
		t.Fatal("execution rescanned candidates")
	}
	r.sources[1].Tenant = orig.TenantID
	r.tests[len(r.tests)-1].TenantID = orig.TenantID
	if _, err := automaticMatches(t.Context(), r, in, family, choice, false, nil); err == nil {
		t.Fatal("ambiguous independent databases")
	}
	r.sources[0].Logical = "one"
	r.sources[1].Logical = "one"
	in.lookup = ""
	if ms, err := automaticMatches(t.Context(), r, in, family, referenceChoice{}, false, nil); err != nil || len(ms) != 2 {
		t.Fatal("same logical group", err)
	}
}

func TestOfflineDDLAutoFamily(t *testing.T) {
	in, _, inv, meta := autoFixture(t, 14)
	in.targets = in.databases[:3]
	family, err := productionFamily(in, inv, meta)
	if err != nil || len(family.matched) != 14 {
		t.Fatal(err)
	}
	in.logical = []store.LogicalDatabase{{Tenant: "A", Engine: "pg", ID: "L", Members: []string{"Y", "P1", "P2", "P3", "T"}, Services: []string{"service"}}}
	inv.other = []releaseTarget{{Tenant: "A", ID: "T", DB: "shop_test", Engine: "pg", Instance: "test"}}
	meta["test"] = &store.Instance{TenantID: "A", ID: "test"}
	family, err = productionFamily(in, inv, meta)
	if err != nil || len(family.matched) != 4 || !slices.Contains(family.filter.Names, "shop_test") {
		t.Fatal("logical membership", err)
	}
	key := mapKey(releaseSide{engine: "pg", issue: store.ReleaseDDL{TenantID: "A", InstanceID: "test", DBName: "shop_test"}})
	in.events = []store.DDLEvent{{Kind: "map", TenantID: "A", Source: key, Targets: []string{"Y", "P1", "P2"}}}
	family, err = productionFamily(in, inv, meta)
	if err != nil || len(family.matched) != 3 {
		t.Fatal("explicit mapping", err)
	}
	in.events[0].Targets = []string{"Y"}
	if _, err = productionFamily(in, inv, meta); err == nil {
		t.Fatal("partial mapping")
	}
	in.events = nil
	in.logical[0].Services = []string{"different"}
	if _, err = productionFamily(in, inv, meta); err == nil {
		t.Fatal("incompatible target service")
	}
	in.logical = nil
	meta["prod"].TenantID = "other"
	if _, err = productionFamily(in, inv, meta); err == nil {
		t.Fatal("moved target")
	}
	cfg := []config.TicketEnvGroup{{Code: "test", Codes: []string{"blue"}}}
	f := store.ReferenceFilter{Tenant: "A", Prefix: "shop", Services: []string{"s"}}
	d := store.ReferenceDatabase{Tenant: "B", Instance: "i", ID: "db", Name: "shop_01", Code: "blue"}
	if !sourceEligible(f, d, cfg) {
		t.Fatal("configured environment and numeric shard")
	}
	d.Name = "shop_private"
	if sourceEligible(f, d, cfg) {
		t.Fatal("fuzzy prefix")
	}
}

func TestOfflineDDLAutoExecution(t *testing.T) {
	for _, mode := range []string{"immediate", "scheduled", "retry", "revoked", "source version", "moved target", "production version", "unknown rule", "missing link", "old policy"} {
		t.Run(mode, func(t *testing.T) {
			in, r, inv, meta := autoFixture(t, 15)
			in.targets = in.databases[:3]
			in.it.NeedRollback = `{"data_source_ids":["prod","prod-1","prod-2"]}`
			inv.targets = inv.targets[:14]
			now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
			family, err := productionFamily(in, inv, meta)
			if err != nil {
				t.Fatal(err)
			}
			ms, err := automaticMatches(t.Context(), r, in, family, referenceChoice{}, false, nil)
			if err != nil || len(ms) != 1 {
				t.Fatal(err)
			}
			aead, err := referenceCipher("shared between workers")
			if err != nil {
				t.Fatal(err)
			}
			token, err := sealReference(aead, referenceAAD(in), ms[0], now)
			if err != nil {
				t.Fatal(err)
			}
			// Different worker, independently reconstructed form and key.
			next, err := referenceCipher("shared between workers")
			if err != nil {
				t.Fatal(err)
			}
			pick, err := openReference(next, referenceAAD(in), token, now.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			ms, err = automaticMatches(t.Context(), r, in, family, pick, false, nil)
			if err != nil || len(ms) != 1 || r.only != pick.Ticket {
				t.Fatal("selection did not narrow source", err)
			}
			s, preview, err := referenceScope(in, ms[0], nil)
			if err != nil || !preview.Required || len(s.Planned) != 3 || len(s.Excluded) != 11 {
				t.Fatal("bad preview", err)
			}
			e, err := referenceEvent(in, ms[0], "confirmed")
			if err != nil {
				t.Fatal(err)
			}
			in.it.Publications = []store.DDLEvent{e}
			if err = applyScopeChoice(in.it, []*store.PublicationScope{s}, preview, &scopeChoice{Basis: preview.Basis, Confirmed: true}); err != nil {
				t.Fatal(err)
			}
			e.ProdID = in.it.ID
			e.At = r.at
			raw, err := json.Marshal(e)
			if err != nil || strings.Contains(string(raw), token) {
				t.Fatal("persisted page selection")
			}
			var stored store.DDLEvent
			if err = json.Unmarshal(raw, &stored); err != nil {
				t.Fatal(err)
			}
			stored.TenantID = in.it.TenantID
			in.it.Publications = nil
			in.events = []store.DDLEvent{stored}
			if in.it.AutomaticExecutionDue(now) || ticketexec.CanRetry(in.it.Status) {
				t.Fatal("pending ticket launched")
			}
			in.it.Status = store.StatusApproved
			if mode == "scheduled" {
				in.it.ScheduledAt = now.Add(time.Hour).Format(time.RFC3339)
				if in.it.AutomaticExecutionDue(now) {
					t.Fatal("early launch")
				}
				now = now.Add(time.Hour)
				if _, err = openReference(next, referenceAAD(in), token, now); err == nil {
					t.Fatal("expired choice still accepted")
				}
			}
			if !in.it.AutomaticExecutionDue(now) || !ticketexec.ShouldAutoRun(in.it.IssueType) {
				t.Fatal("not due")
			}
			inv.targets = inv.targets[:15]
			inv.targets[0].Name = "renamed"
			slices.Reverse(inv.targets)
			slices.Reverse(in.targets)
			r.tests[0].Submitter = "former user"
			var prior ticketexec.Result
			expected := 0
			switch mode {
			case "immediate", "scheduled":
				expected = 3
			case "retry":
				expected = 1
				in.it.Status = store.StatusFailed
				if !ticketexec.CanRetry(in.it.Status) {
					t.Fatal("retry rejected")
				}
				for _, d := range in.targets[:2] {
					for _, part := range in.parts {
						prior.Records = append(prior.Records, ticketexec.Record{InstanceID: d.InstanceID, DB: d.DBName, SQL: part.SQL, Status: "success"})
					}
				}
			case "source version":
				r.tests[0].CurrentVersionNo++
			case "moved target":
				meta["prod"].TenantID = "C"
			case "production version":
				in.it.CurrentVersionNo++
			case "unknown rule":
				stored.Publication.Rule = "unrecognized"
			case "missing link":
				stored.Publication.SourceTenantID = ""
			case "old policy":
				stored.Publication.Rule = referenceRule
				if _, err := validateStoredReference(t.Context(), in, stored, (&TicketHandler{}).resolveStoredReference); err == nil {
					t.Fatal("missing v1 rules silently upgraded")
				}
				return
			}
			resolver := func(ctx context.Context, check referenceInput, event store.DDLEvent) (referenceMatch, error) {
				if mode == "revoked" {
					return referenceMatch{}, errReference
				}
				current, err := productionFamily(check, inv, meta)
				if err != nil {
					return referenceMatch{}, err
				}
				c := referenceChoice{Tenant: event.Publication.SourceTenantID, Database: event.Publication.SourceDatabaseID, Ticket: event.TestID}
				ms, err := automaticMatches(ctx, r, check, current, c, true, nil)
				if err != nil || len(ms) != 1 {
					return referenceMatch{}, errReference
				}
				return ms[0], nil
			}
			frozen, err := validateStoredReference(t.Context(), in, stored, resolver)
			if expected == 0 {
				if err == nil || len(frozen) != 0 {
					t.Fatal("invalid proof authorized execution")
				}
				return
			}
			if err != nil || len(frozen) != 3 || r.only != stored.TestID || r.filter.Source != pick.Tenant {
				t.Fatal("cannot execute", err)
			}
			// Use the production retry and job grouping logic with an in-memory sink.
			var jobs []ddlExecJob
			for _, d := range in.targets {
				if !frozen[d.InstanceID+"\x00"+d.DBName] || d.TenantID != "A" {
					t.Fatal("unapproved destination")
				}
				jobs = append(jobs, ddlExecJob{id: d.InstanceID, dbName: d.DBName, skip: ddlDoneSource(&prior, d.InstanceID, d.DBName, len(in.parts)) != nil})
			}
			sent := map[string]string{}
			for _, lane := range ddlJobsByInstance(jobs) {
				for _, job := range lane {
					if sent[job.id] != "" || job.id == r.sources[0].Instance || strings.Contains(in.it.SQLContent, "source only") {
						t.Fatal("duplicate or foreign SQL")
					}
					sent[job.id] = in.it.SQLContent
				}
			}
			if len(sent) != expected || expected == 1 && sent[in.targets[2].InstanceID] == "" {
				t.Fatal("incorrect dispatch", sent)
			}
		})
	}
}

func scaleFixture(t testing.TB, n int) (referenceInput, *referenceMemory, releaseInventory, map[string]*store.Instance) {
	in, r, inv, meta := autoFixture(t, 1000)
	for i := 1; i < n; i++ {
		d := r.sources[0]
		d.Tenant = fmt.Sprint("tenant", i)
		d.ID = fmt.Sprint("db", i)
		r.sources = append(r.sources, d)
	}
	return in, r, inv, meta
}

func BenchmarkOfflineDDLAuto(b *testing.B) {
	for _, n := range []int{10, 100} {
		b.Run(fmt.Sprintf("%d_tenants_1000_instances", n), func(b *testing.B) {
			in, r, inv, meta := scaleFixture(b, n)
			b.ReportAllocs()
			for b.Loop() {
				family, err := productionFamily(in, inv, meta)
				if err != nil {
					b.Fatal(err)
				}
				ms, err := automaticMatches(b.Context(), r, in, family, referenceChoice{}, false, nil)
				if err != nil || len(ms) != 1 {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(r.reads)/float64(b.N), "source_reads/op")
			b.ReportMetric(float64(r.rows)/float64(b.N), "evidence_rows/op")
		})
	}
}

func TestOfflineDDLAutoScale(t *testing.T) {
	for _, n := range []int{10, 100} {
		in, r, inv, meta := scaleFixture(t, n)
		start := time.Now()
		family, err := productionFamily(in, inv, meta)
		if err != nil || len(family.matched) != 1000 {
			t.Fatal(err)
		}
		ms, err := automaticMatches(t.Context(), r, in, family, referenceChoice{}, false, nil)
		if err != nil || len(ms) != 1 || r.reads != 2 || r.rows != 1 {
			t.Fatal("per-tenant queries", err)
		}
		t.Logf("tenants=%d production=%d source calls=%d evidence rows=%d elapsed=%v", n, len(family.matched), r.reads, r.rows, time.Since(start))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := automaticMatches(ctx, r, in, family, referenceChoice{}, false, nil); !errors.Is(err, context.Canceled) {
			t.Fatal("request not cancelled")
		}
	}
}

func TestOfflineDDLAutoReservations(t *testing.T) {
	in, r, inv, meta := autoFixture(t, 3)
	family, err := productionFamily(in, inv, meta)
	if err != nil {
		t.Fatal(err)
	}
	pub := &store.Publication{Rule: autoReferenceRule, SourceTenantID: "another", ReferenceContent: productionContent(in)}
	event := store.DDLEvent{Kind: store.PublicationKind, ProdID: "other-production", TestID: "other-test", Targets: []string{"Y"}, Publication: pub}
	in.events = []store.DDLEvent{event}
	if got := referenceReservations(in, ""); got[event.ProdID] != reservedContent {
		t.Fatal("alternative test bypasses occupancy")
	}
	if _, err := automaticMatches(t.Context(), r, in, family, referenceChoice{}, false, map[string]bool{reservedContent: true}); !errors.Is(err, errReference) || r.reads != 0 {
		t.Fatal("duplicate discovery")
	}
	in.events[0].ProdID = in.it.ID
	if len(referenceReservations(in, "")) != 0 {
		t.Fatal("ticket blocks its own execution")
	}
	in.events[0].ProdID = event.ProdID
	in.events[0].Targets = []string{"P1"}
	if len(referenceReservations(in, "")) != 0 {
		t.Fatal("blocked disjoint batch")
	}
	in.events[0].Targets = event.Targets
	in.parts[0].Key += "different literal"
	if referenceReservations(in, "")[event.ProdID] == reservedContent {
		t.Fatal("overbroad content lock")
	}
	if len(referenceReservations(in, "legacy-tenant")) != 0 {
		t.Fatal("changed legacy behavior")
	}
}

// Simulate reading the original v1 JSON after an upgrade. v1 has no
// content digest and still requires the original full inventory and policy.
func TestOfflineDDLReferenceUpgrade(t *testing.T) {
	in, m := referenceFixture(t)
	in.it.ID = "prod-ticket"
	in.it.Submitter = in.user
	s, preview, err := referenceScope(in, m, nil)
	if err != nil {
		t.Fatal(err)
	}
	e, err := referenceEvent(in, m, "v1-confirmation")
	if err != nil {
		t.Fatal(err)
	}
	e.ProdID = in.it.ID
	e.Publication.Rule = referenceRule
	e.Publication.ReferenceContent = ""
	in.it.Publications = []store.DDLEvent{e}
	if err = applyScopeChoice(in.it, []*store.PublicationScope{s}, preview, &scopeChoice{Basis: preview.Basis, Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(e)
	if err != nil || strings.Contains(string(raw), "reference_content") {
		t.Fatal("not a legacy event")
	}
	var prior store.DDLEvent
	if err = json.Unmarshal(raw, &prior); err != nil {
		t.Fatal(err)
	}
	prior.TenantID = in.it.TenantID
	resolve := func(context.Context, referenceInput, store.DDLEvent) (referenceMatch, error) { return m, nil }
	if allowed, err := validateStoredReference(t.Context(), in, prior, resolve); err != nil || !allowed["prod\x00shop"] {
		t.Fatal("valid old snapshot rejected", err)
	}
	m.matched = m.matched[:1]
	if _, err := validateStoredReference(t.Context(), in, prior, resolve); err == nil {
		t.Fatal("v1 full inventory no longer validated")
	}
}

func TestOfflineDDLAutoFormAndScope(t *testing.T) {
	in, m := referenceFixture(t)
	in.it.NeedRollback = `{"data_source_ids":["prod"],"data_sources":[{"instance_id":"prod","domain":"a"}]}`
	now := time.Now()
	aead, err := referenceCipher("shared")
	if err != nil {
		t.Fatal(err)
	}
	token, err := sealReference(aead, referenceAAD(in), m, now)
	if err != nil {
		t.Fatal(err)
	}
	in.it.NeedRollback = `{"env":"prod","is_debug":false,"instance_type":"pg","data_sources":[{"instance_id":"prod","domain":"a"}],"data_source_ids":["prod"]}`
	if _, err := openReference(aead, referenceAAD(in), token, now); err != nil {
		t.Fatal("form-only fields broke submission")
	}
	if _, err := openReference(aead, referenceAAD(in), token+"bad", now); err == nil {
		t.Fatal("tampered selection")
	}
	in.it.NeedRollback = strings.Replace(in.it.NeedRollback, `"domain":"a"`, `"domain":"b"`, 1)
	if _, err := openReference(aead, referenceAAD(in), token, now); err == nil {
		t.Fatal("changed production domain")
	}
	_, before, err := referenceScope(in, m, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.matched = append(m.matched, releaseTarget{Tenant: "A", ID: "new", DB: "shop", Instance: "added", Env: "prod"})
	_, after, err := referenceScope(in, m, nil)
	if err != nil || before.Basis == after.Basis {
		t.Fatal("stale scope accepted")
	}
}
