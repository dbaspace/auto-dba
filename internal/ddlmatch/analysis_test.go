package ddlmatch

import (
	"fmt"
	"strings"
	"testing"
)

func TestPublicationAnalysis(t *testing.T) {
	makeParts := func(n int, shard bool) []Part {
		var b strings.Builder
		for i := 0; i < n; i++ {
			if shard {
				fmt.Fprintf(&b, "ALTER TABLE t_order_%02d ADD COLUMN x int DEFAULT 12;", i)
			} else {
				fmt.Fprintf(&b, "ALTER TABLE orders ADD COLUMN x%d int;", i)
			}
		}
		p, e := Proof(b.String())
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	s := Shards{Table: true, TablePrefix: "t_order_"}
	for _, pair := range [][2]int{{8, 64}, {16, 64}, {16, 128}, {8, 1024}} {
		a, e := Analyze([]Source{{"t", makeParts(pair[0], true)}}, map[string]Shards{"t": s}, makeParts(pair[1], true), s)
		if e != nil || a.Matched != 1 || a.Production != 1 || len(a.Hits["t"]) != pair[1] {
			t.Fatal(a, e)
		}
	}
	for _, n := range []int{4, 5, 8, 12} {
		a, e := Analyze([]Source{{"t", makeParts(10, false)}}, nil, makeParts(n, false), Shards{})
		if (e != nil) != (n < 5) || a.Matched != min(n, 10) || len(a.Extra) != max(n-10, 0) {
			t.Fatal(n, a, e)
		}
	}
}

func TestPublicationScoreCountsLogicalCoverage(t *testing.T) {
	parse := func(s string) []Part {
		t.Helper()
		p, err := Proof(s)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	const index = "CREATE INDEX idx ON t(id);"
	const tables = "CREATE TABLE orders_0(id INT); CREATE TABLE orders_1(id INT);"
	prod := parse(tables + index)
	cfg := Shards{Table: true, TablePrefix: "orders_"}
	score := Scorer(prod, cfg)
	for _, parts := range [][]Part{parse(index), parse(index + index), parse(tables), parse(tables + index)} {
		percent, matched, production := score(parts, Shards{})
		a, err := Analyze([]Source{{ID: "test", Parts: parts}}, nil, prod, cfg)
		if err != nil || production != 2 || matched != a.Matched || percent != a.Matched*100/a.Tests {
			t.Fatal(percent, matched, production, a, err)
		}
	}
	used := parse(index)
	used[0].Used = true
	if percent, matched, production := score(used, Shards{}); percent != 0 || matched != 0 || production != 2 {
		t.Fatal("already published SQL counted")
	}
}

func TestPublicationDrift(t *testing.T) {
	parse := func(s string) []Part {
		p, e := Proof(s)
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	s := Shards{Table: true, TablePrefix: "orders_"}
	base := "ALTER TABLE orders_00 ADD COLUMN note VARCHAR(10) DEFAULT 'orders_00';"
	second := strings.Replace(base, "orders_00", "orders_01", 1)
	src := []Source{{"test", parse(base + second)}}
	p := parse(base + strings.Replace(second, "orders_01", "orders_02", 1) + strings.Replace(second, "(10)", "(20)", 1) + base)
	a, e := Analyze(src, nil, p, s)
	if e != nil || a.Tests != 1 || a.Matched != 1 || len(a.Extra) != 2 || !strings.Contains(strings.Join(a.Warnings, " "), "重复") {
		t.Fatal(a, e)
	}
	a, e = Analyze(src, nil, parse(base+strings.Replace(second, "orders_01", "orders_02", 1)), s)
	if e != nil || !strings.Contains(strings.Join(a.Warnings, " "), "缺少编号") {
		t.Fatal(a, e)
	}
	if _, e = Analyze(src, nil, parse(strings.Replace(base, "'orders_00'", "'orders_03'", 1)), s); e == nil {
		t.Fatal("literal rewritten")
	}
	if _, e = Analyze(src, nil, parse("ALTER TABLE payments_00 ADD COLUMN note varchar(10);"), s); e == nil {
		t.Fatal("unrelated table")
	}
}

func TestPublicationCombinedHistory(t *testing.T) {
	parts := func(cols string) []Part {
		var b strings.Builder
		for _, c := range cols {
			fmt.Fprintf(&b, "ALTER TABLE orders ADD COLUMN c%c INT;", c)
		}
		p, err := Proof(b.String())
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	src := []Source{{"first", parts("abc")}, {"second", parts("def")}, {"third", parts("ghij")}}
	for _, tc := range []struct {
		sql     string
		matched int
		ok      bool
	}{
		{"adgh", 4, false},
		{"adghix", 5, true},
		{"abcdefghxy", 8, true},
		{"abcdefghijxy", 10, true},
		{"abcdef", 6, false},   // no contribution from third
		{"aaaaddgg", 3, false}, // duplicates cannot inflate the result
	} {
		a, err := Analyze(src, nil, parts(tc.sql), Shards{})
		if (err == nil) != tc.ok || a.Tests != 10 || a.Matched != tc.matched || len(a.Extra) != len(tc.sql)-tc.matched {
			t.Fatal(tc, a, err)
		}
	}
}
