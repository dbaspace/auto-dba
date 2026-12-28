package ddlmatch

import (
	_ "embed"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

//go:embed testdata/test_groups.sql
var groupTestSQL string

//go:embed testdata/production_groups.sql
var groupProdSQL string

func groupAnalysis(t *testing.T, raw, dst string, used ...int) (Analysis, Shards, error) {
	t.Helper()
	src, prod := pgParts(t, raw), pgParts(t, dst)
	s, reason := InspectGroupTargets(prod, Shards{}).Source(src, Shards{})
	for _, n := range used {
		src[n-1].Used = true
	}
	score, m, n := Scorer(prod, Shards{})(src, s)
	a, err := Analyze([]Source{{"T", src}}, map[string]Shards{"T": s}, prod, Shards{})
	if m != a.Matched || n != a.Production || a.Tests > 0 && score != 100*m/a.Tests {
		t.Fatalf("inconsistent %d %d %d %#v %s", score, m, n, a, reason)
	}
	return a, s, err
}

func TestPostgresGroups(t *testing.T) {
	src, prod := pgParts(t, groupTestSQL), pgParts(t, groupProdSQL)
	old, _ := InspectTargets(prod, Shards{}).Source(src, Shards{})
	a, err := Analyze([]Source{{"T", src}}, map[string]Shards{"T": old}, prod, Shards{})
	if err == nil || a.Tests != 11 || a.Production != 6 || !reflect.DeepEqual(a.Hits["T"], []Hit{{1, 1}, {2, 2}, {11, 6}}) {
		t.Fatal(a, err)
	}
	base := strings.Replace(groupProdSQL, "join_record_1", "join_record", 1)
	fixed := strings.Replace(base, "join_1_grant", "join_grant", 1)
	for _, tc := range []struct {
		name, sql           string
		matched, production int
		conflict            bool
	}{
		{"original", groupProdSQL, 5, 6, true},
		{"name differs", base, 5, 6, false},
		{"aligned", fixed, 6, 6, false},
		{"full", fixed + "\n" + src[8].SQL, 7, 7, false},
		{"predicate", strings.Replace(fixed, ">= 0", "> 0", 1), 5, 6, false},
		{"order", strings.Replace(fixed, "DESC", "ASC", 1), 5, 6, false},
		{"case", strings.NewReplacer("CONCURRENTLY", "concurrently", "DESC", "desc", "WHERE", "where", "AND", "and").Replace(fixed), 6, 6, false},
		{"default", strings.Replace(fixed, "DEFAULT 0", "DEFAULT 1", 1), 5, 6, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, s, err := groupAnalysis(t, groupTestSQL, tc.sql)
			if (err != nil) != tc.conflict || s.Rule() != GroupRule || a.Tests != 7 || a.TestSQL != 11 || a.Matched != tc.matched || a.Production != tc.production || len(a.Extra) != tc.production-tc.matched || len(a.Remaining) != 7-tc.matched {
				t.Fatalf("%+v %v", a, err)
			}
			if tc.conflict && !strings.Contains(err.Error(), "第 6 条") {
				t.Fatal(err)
			}
			if tc.matched == 6 {
				hits := []Hit{{1, 1}, {2, 2}, {3, 3}, {6, 3}, {4, 4}, {7, 4}, {5, 5}, {8, 5}, {10, 6}, {11, 6}}
				if !reflect.DeepEqual(a.Hits["T"], hits) || !s.CompleteBaseHits(src, pgParts(t, tc.sql), hits) || !strings.Contains(a.Remaining[0], "available_grants") {
					t.Fatal(a)
				}
			}
		})
	}
	a, s, err := groupAnalysis(t, groupTestSQL, fixed, 10)
	if a.Matched != 5 || !ReusesPublished(markUsed(src, 10), s, pgParts(t, fixed), Shards{}) {
		t.Fatal(a, err)
	}
	a, _, err = groupAnalysis(t, groupTestSQL, src[8].SQL, 1, 2, 3, 4, 5, 6, 7, 8, 10, 11)
	if err != nil || a.Tests != 1 || !reflect.DeepEqual(a.Hits["T"], []Hit{{9, 1}}) {
		t.Fatal(a, err)
	}
}

func TestGroupPrerequisiteAndIndependentIndex(t *testing.T) {
	src := pgParts(t, groupTestSQL)
	fixed := strings.NewReplacer("join_record_1", "join_record", "join_1_grant", "join_grant").Replace(groupProdSQL)
	simplified := strings.Replace(groupTestSQL, src[8].SQL, "", 1)
	a, _, e := groupAnalysis(t, simplified, fixed)
	if e != nil || a.TestSQL != 10 || a.Tests != 6 || a.Matched != 6 || len(a.Remaining) != 0 {
		t.Fatal(a, e)
	}
	prod := pgParts(t, fixed)
	subset := strings.Replace(fixed, prod[2].SQL, "", 1)
	for _, used := range [][]int{nil, {3}, {3, 6}} {
		a, _, err := groupAnalysis(t, groupTestSQL, subset, used...)
		if (err == nil) != (len(used) == 2) || err != nil && !strings.Contains(err.Error(), "前置变更") {
			t.Fatal(used, a, err)
		}
	}
	a, _, e = groupAnalysis(t, groupTestSQL, groupProdSQL)
	if e == nil || len(a.Remaining) != 2 || !strings.Contains(a.Remaining[0], "第 9 条") || !strings.Contains(a.Remaining[1], "第 10、11 条") || !strings.Contains(a.Extra[0], "第 6 条") {
		t.Fatal(a)
	}
	for _, h := range a.Hits["T"] {
		if h.Test >= 9 || h.Prod >= 6 {
			t.Fatal(h)
		}
	}
}

func markUsed(parts []Part, n int) []Part {
	c := append([]Part(nil), parts...)
	c[n-1].Used = true
	return c
}

func TestMultiplePostgresGroups(t *testing.T) {
	for _, prefix := range []string{"public.events", "fleet.log_v2", "\"biz\".\"Order.Book\""} {
		steps := func(tbl string) string {
			return fmt.Sprintf("ALTER TABLE %s ADD COLUMN a numeric(12,2) DEFAULT -1, ADD COLUMN b integer[] DEFAULT '{}'::integer[]; COMMENT ON COLUMN %s.b IS 'a,b;it''s';", tbl, tbl)
		}
		shard := func(tbl string, n int) string {
			return steps(strings.TrimSuffix(tbl, "\"") + fmt.Sprintf("_%02d", n) + map[bool]string{true: "\""}[strings.HasSuffix(tbl, "\"")])
		}
		raw := shard(prefix, 3) + shard("second", 0) + steps("plain") + shard(prefix, 5) + shard("second", 1) + shard("second", 2) + shard("second", 3)
		prod := steps("plain") + steps(prefix) + steps("second")
		a, s, e := groupAnalysis(t, raw, prod)
		if e != nil || !s.EquivalentBase() || a.Matched != 6 || a.Tests != 6 || a.TestSQL != 14 {
			t.Fatal(prefix, a, e)
		}
		for _, drift := range []string{strings.Replace(raw, "numeric(12,2)", "numeric(12,3)", 1), strings.Replace(raw, "_05", "_03", 1)} {
			a, _, _ := groupAnalysis(t, drift, prod)
			if a.Matched < 4 || a.Matched >= 6 {
				t.Fatal(a)
			}
		}
	}
}
