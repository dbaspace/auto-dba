package ddlmatch

import (
	"slices"
	"testing"
)

func TestStrict(t *testing.T) {
	s := "ALTER TABLE public.t ADD COLUMN x TEXT NOT NULL DEFAULT ''"
	if !Eligible(s + ";") {
		t.Fatal(s)
	}
	for _, q := range []string{s + ";" + s, s + " /* comment */", s + "; DROP TABLE public.t", "ALTER TABLE t ADD COLUMN x TEXT", "ALTER TABLE public.t ADD COLUMN x TEXT DEFAULT 'ABC'", "ALTER TABLE public.t ADD COLUMN x TEXT, DROP COLUMN y"} {
		if Eligible(q) {
			t.Fatal(q)
		}
	}
}
func TestStatement(t *testing.T) {
	a := Parse("ALTER TABLE public.t ADD COLUMN x TEXT; COMMENT ON COLUMN public.t.x IS 'a;b';")
	if len(a) != 2 || a[0].Object != "x" || a[1].Object != "x" || a[1].Table != "public.t" {
		t.Fatal(a)
	}
	if Grade(a, Parse("ALTER TABLE public.t ADD COLUMN y INT")) != "D" || Grade(a, Parse("ALTER TABLE public.t ALTER COLUMN x TYPE INT")) != "B" {
		t.Fatal(a)
	}
	if !slices.Equal(Coverage(a, a[:1]), []int{1}) || len(Coverage(a, a)) != 2 {
		t.Fatal(a)
	}
}

func TestSafeDDLConflicts(t *testing.T) {
	add := "ALTER TABLE public.t ADD COLUMN n INT"
	for _, sql := range []string{"ALTER TABLE public.t DROP COLUMN n", "ALTER TABLE other.t ADD COLUMN n INT", "DROP TABLE public.t"} {
		if Grade(Parse(add), Parse(sql)) != "D" {
			t.Fatal(sql)
		}
	}
	for _, sql := range []string{"ALTER TABLE public.t ADD COLUMN IF NOT EXISTS n INT", "ALTER TABLE public.t ADD COLUMN n INT;ALTER TABLE public.t ADD COLUMN N TEXT", "ALTER TABLE t ADD COLUMN n INT"} {
		if Eligible(sql) {
			t.Fatal(sql)
		}
	}
	if !EligibleFor("mysql", "ALTER TABLE t ADD COLUMN n INT") || EligibleFor("mysql", add) {
		t.Fatal("mysql scope")
	}
	if len(Coverage(Parse(add+";"+add), Parse(add))) != 1 {
		t.Fatal("counted the same production statement twice")
	}
}
