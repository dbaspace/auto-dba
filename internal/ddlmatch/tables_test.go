package ddlmatch

import (
	"fmt"
	"strings"
	"testing"
)

func shardFixture(start, count int, comment string) string {
	var b strings.Builder
	for i := start; i < start+count; i++ {
		name := "public.tbl_customer_order"
		if i >= 0 {
			name += fmt.Sprintf("_%d", i)
		}
		fmt.Fprintf(&b, "alter table %s\n    add column customer_identities integer[] not null default '{}'::integer[];\ncomment on column %s.customer_identities\n    is '%s';\n", name, name, comment)
	}
	return b.String()
}

func pgParts(t *testing.T, raw string) []Part {
	t.Helper()
	p, err := ProofForEngine("postgres", raw)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTableComparison(t *testing.T) {
	const old = "顾客身份类型值"
	const changed = "首次建单时的顾客身份类型值"
	for _, tc := range []struct {
		label                                string
		testCount, first, prodCount          int
		shard                                bool
		comment                              string
		matched, tests, production, physical int
	}{
		{"physical", 2, 0, 8, false, changed, 2, 4, 16, 2},
		{"member", 2, 0, 8, true, changed, 1, 2, 2, 8},
		{"same", 2, 0, 2, true, old, 2, 2, 2, 4},
		{"newline", 2, 0, 8, true, old, 2, 2, 2, 16},
		{"larger", 2, 0, 64, true, old, 2, 2, 2, 128},
		{"no common numbers", 2, 10, 64, true, old, 2, 2, 2, 128},
		{"large", 8, 0, 1024, true, old, 2, 2, 2, 2048},
		{"one", 1, 0, 64, true, old, 2, 2, 2, 128},
		{"single base", 2, -1, 1, false, old, 2, 2, 2, 2},
		{"base comment changed", 2, -1, 1, false, changed, 1, 2, 2, 1},
	} {
		t.Run(tc.label, func(t *testing.T) {
			test := pgParts(t, strings.ReplaceAll(shardFixture(0, tc.testCount, old), "\n    is ", " is "))
			prod := pgParts(t, shardFixture(tc.first, tc.prodCount, tc.comment))
			cfg := Shards{DB: true, DBPrefix: "db_member_"}
			if tc.shard {
				cfg.Table = true
				cfg.TablePrefix = "tbl_customer_order_"
			}
			dst := InspectTargets(prod, cfg)
			src, reason := dst.Source(test, Shards{DB: true, DBPrefix: "db_member_0"})
			if reason != "" || src.Mapped() != (tc.label != "physical") {
				t.Fatal(reason, src)
			}
			if dst.DifferentTables(test) != (tc.label != "same") {
				t.Fatal("refill scope")
			}
			score, m, n := Scorer(prod, cfg)(test, src)
			a, err := Analyze([]Source{{"A", test}}, map[string]Shards{"A": src}, prod, cfg)
			if err != nil || a.Matched != tc.matched || a.Tests != tc.tests || a.Production != tc.production || a.TestSQL != len(test) || a.ProdSQL != len(prod) || m != a.Matched || n != a.Production || score != 100*m/a.Tests || len(a.Extra) != n-m || len(a.Remaining) != tc.tests-m {
				t.Fatal(err, a.Matched, a.Tests, a.Production, m, n, score, len(a.Extra), len(a.Remaining))
			}
			covered := map[int]bool{}
			for _, h := range a.Hits["A"] {
				covered[h.Prod] = true
				if tc.comment == changed && (h.Test%2 == 0 || h.Prod%2 == 0) {
					t.Fatal("comment counted", h)
				}
			}
			if len(covered) != tc.physical {
				t.Fatal("covered", len(covered))
			}
			if src.ToBase() && src.CompleteBaseHits(test, prod, a.Hits["A"]) != (tc.comment == old) {
				t.Fatal("strict basis mismatch")
			}
			if tc.label == "member" || tc.label == "single base" {
				test[0].Used = true
				if !ReusesPublished(test, src, prod, cfg) {
					t.Fatal("reused via other shard")
				}
			}
		})
	}
}

func TestTableComparisonLimits(t *testing.T) {
	single := shardFixture(0, 1, "old")
	test := shardFixture(0, 2, "old")
	base := shardFixture(-1, 1, "old")
	sh := Shards{Table: true, TablePrefix: "tbl_customer_order_"}
	for _, tc := range []struct {
		a, b     string
		src, dst Shards
		ok       bool
	}{
		{single, base, Shards{}, Shards{}, false},
		{single, base, sh, Shards{}, true},
		{single, shardFixture(1, 8, "old"), Shards{}, sh, false},
		{single, shardFixture(0, 8, "new"), Shards{}, sh, false},
		{single, test + single, Shards{}, sh, false},
		{test, strings.ReplaceAll(base, "public.", "private."), sh, Shards{}, false},
		{test, strings.ReplaceAll(base, "tbl_customer_order", "tbl_customer_orders"), sh, Shards{}, false},
		{test, base + single, sh, Shards{}, false},
		{test, base, Shards{Table: true, TablePrefix: "order_"}, Shards{}, false},
		{test, base + base, sh, Shards{}, false},
		{test, strings.ReplaceAll(base, "tbl_customer_order", "\"tbl_customer_order\""), sh, Shards{}, false},
		{test + single, base, Shards{}, Shards{}, false},
		{strings.Replace(test, "integer[]", "text[]", 1), base, sh, Shards{}, false},
		{strings.Replace(test, "'old'", "'new'", 1), base, sh, Shards{}, false},
		{shardFixture(2025, 2, "old"), base, Shards{}, Shards{}, false},
		{strings.ReplaceAll(test, "order_", "order_bak_"), strings.ReplaceAll(base, "order", "order_bak"), sh, Shards{}, false},
		{strings.Replace(test, "_1", "_11", 1), base, Shards{}, Shards{}, false},
		{test, strings.ReplaceAll(base, "integer[]", "integer"), sh, Shards{}, true},
	} {
		parts := pgParts(t, tc.a)
		prod := pgParts(t, tc.b)
		cfg, _ := InspectTargets(prod, tc.dst).Source(parts, tc.src)
		if cfg.Mapped() != tc.ok {
			t.Fatalf("mapping %v: %s -> %s", cfg.Mapped(), tc.a, tc.b)
		}
		if tc.ok && strings.Contains(tc.b, " integer not") && cfg.EquivalentBase() {
			t.Fatal("array = scalar")
		}
	}
	// Do not expose the source SQL for a summary viewer.
	parts := pgParts(t, test)
	for i := range parts {
		parts[i].SummaryOnly = true
	}
	prod := pgParts(t, shardFixture(-1, 1, "new"))
	cfg, _ := InspectTargets(prod, Shards{}).Source(parts, Shards{})
	a, err := Analyze([]Source{{"A", parts}}, map[string]Shards{"A": cfg}, prod, Shards{})
	if err != nil || len(a.Remaining) != 1 || strings.Contains(fmt.Sprint(a.Remaining, a.Warnings, a.Hints), "old") {
		t.Fatal(a, err)
	}
}

func TestOneCommentDiffers(t *testing.T) {
	test := pgParts(t, shardFixture(0, 2, "old"))
	prod := pgParts(t, shardFixture(0, 7, "old")+shardFixture(7, 1, "new"))
	dst := Shards{Table: true, TablePrefix: "tbl_customer_order_"}
	cfg, _ := InspectTargets(prod, dst).Source(test, Shards{})
	a, err := Analyze([]Source{{"A", test}}, map[string]Shards{"A": cfg}, prod, dst)
	if err != nil || a.Matched != 2 || a.Tests != 2 || a.Production != 3 || len(a.Hits["A"]) != 15 || len(a.Extra) != 1 || !strings.Contains(a.Extra[0], "第 16 条") || !strings.Contains(a.Extra[0], "order_7") {
		t.Fatal(err, a)
	}
	// A single available numbered table must not be conflated with an unnumbered base.
	one := pgParts(t, shardFixture(0, 1, "old"))
	if cfg, _ := InspectTargets(one, Shards{}).Source(test, Shards{}); cfg.Mapped() {
		t.Fatal("single numbered table")
	}
	if score, n, total := Scorer(one, Shards{})(test, Shards{}); score != 50 || n != 2 || total != 2 {
		t.Fatal(score, n, total)
	}
}
