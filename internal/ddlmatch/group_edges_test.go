package ddlmatch

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestGroupEvidence(t *testing.T) {
	plain := "ALTER TABLE log ADD COLUMN x INT;"
	pair := func(names ...string) string {
		var s string
		for _, n := range names {
			s += strings.Replace(plain, "log", n, 1)
		}
		return s
	}
	for _, tc := range []struct {
		raw, prod    string
		explicit, ok bool
	}{
		{pair("log_3", "log_5"), plain, false, true},
		{pair("log_00", "log_01"), plain, false, true},
		{pair("log_1", "log_01"), plain, false, false},
		{pair("log_1"), plain, false, false},
		{pair("log_1"), plain, true, true},
		{pair("log_0", "log_1"), pair("logs"), false, false},
		{pair("a.log_0", "b.log_1"), pair("a.log"), false, false},
		{pair("a.log_0", "a.log_1"), plain, false, false},
		{pair("log_2026", "log_2027"), plain, false, false},
		{pair("log_202612", "log_202611"), plain, false, false},
		{pair("log_bak_0", "log_bak_1"), pair("log_bak"), false, false},
		{pair("log_v_0", "log_v_1"), pair("log_v"), false, false},
		{pair("log_0", "log_1", "log_1"), plain, false, false},
		{pair("log", "log_0", "log_1"), plain, false, false},
	} {
		src := Shards{}
		if tc.explicit {
			src = Shards{Table: true, TablePrefix: "log_"}
		}
		s, _ := InspectGroupTargets(pgParts(t, tc.prod), Shards{}).Source(pgParts(t, tc.raw), src)
		if s.Mapped() != tc.ok {
			t.Fatal(tc, s)
		}
	}
	dst := InspectGroupTargets(pgParts(t, plain), Shards{})
	raw := pgParts(t, pair("log_1", "log_2"))
	if bad, _ := dst.Source(raw, Shards{Table: true, TablePrefix: "logs_"}); bad.Mapped() {
		t.Fatal("conflicting prefix")
	}
	for _, unsupported := range []string{
		"ALTER TABLE log ADD COLUMN x INT, DROP COLUMN y;",
		"ALTER TABLE log ADD COLUMN x INT REFERENCES other(id);",
		"ALTER TABLE log RENAME TO other;",
		"CREATE INDEX ix ON log ((lower(x)));",
		"CREATE INDEX ix ON log (x) INCLUDE (a);",
		"CREATE INDEX ix ON log (x COLLATE custom);",
		"COMMENT ON TABLE log IS 'log_0';",
		"CREATE TABLE log (id INT);",
	} {
		raw := strings.Replace(unsupported, "log", "log_0", 1) + strings.Replace(unsupported, "log", "log_1", 1)
		a, s, _ := groupAnalysis(t, raw, unsupported)
		if s.Mapped() || a.Matched != 0 || a.Tests != 2 || len(a.Remaining) != 2 {
			t.Fatal(unsupported, a)
		}
		a, _, e := groupAnalysis(t, raw, raw)
		if e != nil || a.Matched != 2 {
			t.Fatal(unsupported, a)
		}
	}
	for _, bad := range []string{"COMMENT ON COLUMN log.x IS 'open", "DO $$ BEGIN SELECT 1; END $$;", "ALTER TABLE log ADD COLUMN x int[3]"} {
		if _, err := ProofForEngine("postgres", plain+bad); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestGroupDependencies(t *testing.T) {
	const add = "ALTER TABLE log ADD COLUMN x int DEFAULT coalesce(1,2);"
	const note = "COMMENT ON COLUMN log.x IS 'x_0';"
	const idx = "CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS i_log_v3_x ON log USING btree (x DESC) WHERE x >= 0 AND id > 5;"
	base := add + note + idx
	raw := ""
	for _, n := range []string{"0", "1"} {
		raw += strings.NewReplacer("TABLE log ", "TABLE log_"+n+" ", "COLUMN log.", "COLUMN log_"+n+".", "i_log_v3_x", "i_log_v3_"+n+"_x", "ON log ", "ON log_"+n+" ").Replace(base)
	}
	for _, prod := range []string{add + strings.Replace(note, "log.", "log_1.", 1) + idx, add + note + strings.Replace(idx, "ON log ", "ON log_0 ", 1), idx + add + note, note + add + idx} {
		a, s, e := groupAnalysis(t, raw, prod)
		if e == nil || s.GroupProblem(nil) == "" || a.Tests != 3 {
			t.Fatal(prod, a, e)
		}
	}
	for _, change := range [][2]string{{"UNIQUE ", ""}, {"CONCURRENTLY ", ""}, {"IF NOT EXISTS ", ""}, {"btree", "hash"}, {"DESC", "ASC"}, {" AND id > 5", ""}, {"v3", "v4"}, {"x_0", "x_1"}, {"coalesce(1,2)", "coalesce(2,1)"}} {
		a, s, e := groupAnalysis(t, raw, strings.Replace(base, change[0], change[1], 1))
		if e != nil || s.EquivalentBase() || a.Matched != 2 || len(a.Extra) != 1 {
			t.Fatal(change, a, e)
		}
	}
	for _, x := range []string{strings.Replace(raw, "_0_x", "_0_0_x", 1), strings.Replace(raw, "_0_x", "_7_x", 1), strings.Replace(raw, "x DESC", "x ASC", 1), strings.Replace(raw, "x_0", "x_1", 1)} {
		a, _, _ := groupAnalysis(t, x, base)
		if a.Matched == 3 {
			t.Fatal("drift", x)
		}
	}
	independent := base + strings.Replace(idx, "ON log ", "ON log_1 ", 1)
	a, s, e := groupAnalysis(t, independent, independent)
	if e != nil || a.Matched != 4 || s.Mapped() {
		t.Fatal(a, e)
	}
}

func TestPartialGroupEvidence(t *testing.T) {
	const one = "alter table foo_0 add column x int; comment on column foo_0.x is 'test';"
	const two = "alter table foo_1 add column x int; comment on column foo_1.x is 'test';"
	const base = "alter table foo add column x int; comment on column foo.x is 'test';"
	raw := one + "comment on table foo_0 is 'keep';" + two
	a, s, e := groupAnalysis(t, raw, base)
	if e != nil || s.EquivalentBase() || a.Matched != 2 || a.Tests != 3 || len(a.Remaining) != 1 || !strings.Contains(a.Remaining[0], "keep") {
		t.Fatal(a, e)
	}
	drift := one + strings.Replace(two, "int", "text", 1)
	a, _, e = groupAnalysis(t, drift, base+"comment on column foo_1.x is 'test';")
	if e == nil || !strings.Contains(e.Error(), "不同表") || len(a.Hits["T"]) != 0 {
		t.Fatal(a, e)
	}
}

func TestGroupIsolation(t *testing.T) {
	for _, table := range []string{"tbl_customer_order", "orders2", "archive2021"} {
		rename := func(s string) string { return strings.ReplaceAll(s, "tbl_customer_order", table) }
		src := pgParts(t, rename(shardFixture(0, 2, "secret")))
		base := pgParts(t, rename(shardFixture(-1, 1, "changed")))
		targets := InspectGroupTargets(base, Shards{})
		for _, one := range [][]Part{src[:2], src[2:]} {
			if s, _ := targets.Source(one, Shards{}); s.Mapped() {
				t.Fatal("single evidence")
			}
		}
		cfg, _ := targets.Source(src, Shards{})
		for i := range src {
			src[i].SummaryOnly = true
		}
		combined := []Source{{"first", src}, {"second", src}}
		a, e := Analyze(combined, map[string]Shards{"first": cfg, "second": cfg}, base, Shards{})
		if e == nil || a.Matched != 1 || len(a.Hits["second"]) != 0 || strings.Contains(strings.Join(a.Remaining, " "), "secret") {
			t.Fatal(a, e)
		}
		dst := Shards{Table: true, TablePrefix: table + "_"}
		many := pgParts(t, rename(shardFixture(0, 8, "secret")))
		infer, _ := InspectGroupTargets(many, dst).Source(src, Shards{})
		a, e = Analyze(combined[:1], map[string]Shards{"first": infer}, many, dst)
		if e != nil || a.Matched != 2 || a.Tests != 2 || len(a.Hits["first"]) != 16 {
			t.Fatal(a, e)
		}
	}
	fixed := strings.NewReplacer("join_record_1", "join_record", "join_1_grant", "join_grant").Replace(groupProdSQL)
	var last Analysis
	for i := 0; i < 10; i++ {
		a, _, e := groupAnalysis(t, groupTestSQL, fixed)
		if e != nil || i > 0 && !reflect.DeepEqual(a, last) {
			t.Fatal("unstable", a, e)
		}
		last = a
	}
}

func BenchmarkDDLGroupPreview(b *testing.B) {
	for _, n := range []int{2, 8, 64, 1024} {
		raw, err := ProofForEngine("postgres", shardFixture(0, n, "note"))
		if err != nil {
			b.Fatal(err)
		}
		prod, _ := ProofForEngine("postgres", shardFixture(-1, 1, "note"))
		for _, tc := range []struct {
			label   string
			count   int
			inspect func([]Part, Shards) TableTargets
		}{
			{"legacy", 1, InspectTargets}, {"group", 1, InspectGroupTargets}, {"group8", 8, InspectGroupTargets},
		} {
			b.Run(fmt.Sprintf("%d/%s", n, tc.label), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					dst := tc.inspect(prod, Shards{})
					score := Scorer(prod, Shards{})
					for k := 0; k < tc.count; k++ {
						s, _ := dst.Source(raw, Shards{})
						if _, hits, _ := score(raw, s); hits != 2 {
							b.Fatal(hits)
						}
					}
				}
			})
		}
	}
}
