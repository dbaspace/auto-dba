package colmask

import (
	"testing"

	"auto-dba/internal/dbprobe"
)

func TestApplySelectStarUsesResultNames(t *testing.T) {
	res := &dbprobe.QueryResult{
		ValidSQL: "select * from admin_user LIMIT 500",
		Columns:  []string{"id", "username", "email"},
		Rows:     [][]any{{1, "ada", "a@b.c"}, {2, "bob", nil}},
	}
	Apply(res, []string{"username"})
	if res.Rows[0][1] != "***" || res.Rows[0][0] != 1 || res.Rows[0][2] != "a@b.c" {
		t.Fatalf("star mask: %#v", res.Rows)
	}
	if res.Rows[1][1] != "***" || res.Rows[1][2] != nil {
		t.Fatalf("nil stays: %#v", res.Rows[1])
	}
}

func TestApplySkipsWhenNoColumns(t *testing.T) {
	res := &dbprobe.QueryResult{Columns: []string{"username"}, Rows: [][]any{{"ada"}}}
	Apply(res, nil)
	if res.Rows[0][0] != "ada" {
		t.Fatalf("got %v", res.Rows[0][0])
	}
}

func TestMatchExport(t *testing.T) {
	mask := []string{"username"}
	names, uncertain := MatchExport("select * from admin_user LIMIT 500", []string{"id", "username"}, mask)
	if uncertain || len(names) != 1 || names[0] != "username" {
		t.Fatalf("star known: %v %v", names, uncertain)
	}
	names, uncertain = MatchExport("select id, name from admin_user LIMIT 10", []string{"id", "username", "name"}, mask)
	if uncertain || len(names) != 0 {
		t.Fatalf("explicit miss: %v %v", names, uncertain)
	}
	names, uncertain = MatchExport("select username from admin_user LIMIT 10", nil, mask)
	if uncertain || len(names) != 1 || names[0] != "username" {
		t.Fatalf("explicit hit: %v %v", names, uncertain)
	}
	names, uncertain = MatchExport("select * from admin_user LIMIT 10", nil, mask)
	if !uncertain {
		t.Fatalf("star without columns should be uncertain: %v", names)
	}
	names, uncertain = MatchExport("select id from t LIMIT 10", nil, nil)
	if uncertain || len(names) != 0 {
		t.Fatalf("empty mask: %v %v", names, uncertain)
	}
}

func TestExportTables(t *testing.T) {
	got := ExportTables("select * from admin_user u join `other` o on u.id = o.id LIMIT 1")
	if len(got) != 2 || got[0] != "admin_user" || got[1] != "other" {
		t.Fatalf("%v", got)
	}
}
