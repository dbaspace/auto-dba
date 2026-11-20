package cdc

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestBuildAlterAddColumnSQLSourceDefinition(t *testing.T) {
	t.Parallel()
	f := false
	diff := DiffPGMinusSR([]ColumnInfo{{Name: "doc_no", DataType: "varchar", CharMaxLen: 100, IsNullable: &f, Comment: "第三方'单号"}}, nil)
	if len(diff) != 1 || diff[0].SRType != "VARCHAR(300)" || !diff[0].NotNull || diff[0].PGTypeFull != "varchar(100)" {
		t.Fatalf("diff %#v", diff)
	}
	if !strings.Contains(diff[0].Note, "回填") {
		t.Fatalf("note %q", diff[0].Note)
	}
	got := BuildAlterAddColumnSQL("db", "t", diff)
	want := "ALTER TABLE `db`.`t` ADD COLUMN `doc_no` VARCHAR(300) NOT NULL DEFAULT \"\" COMMENT '第三方''单号';"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}

	pgDef := BuildAlterAddColumnSQL("db", "t", []SchemaDiffColumn{{Name: "qty", PGType: "int4", SRType: "INT", NotNull: true, PGDefault: "0"}})
	if pgDef != "ALTER TABLE `db`.`t` ADD COLUMN `qty` INT NOT NULL DEFAULT \"0\";" {
		t.Fatalf("pg default %s", pgDef)
	}
	nullable := BuildAlterAddColumnSQL("db", "t", []SchemaDiffColumn{{Name: "a", PGType: "varchar", SRType: "VARCHAR(30)", Comment: "备注"}})
	if nullable != "ALTER TABLE `db`.`t` ADD COLUMN `a` VARCHAR(30) COMMENT '备注';" {
		t.Fatalf("nullable %s", nullable)
	}
	js := BuildAlterAddColumnSQL("db", "t", []SchemaDiffColumn{{Name: "j", PGType: "jsonb", SRType: "JSON", NotNull: true}})
	if js != "ALTER TABLE `db`.`t` ADD COLUMN `j` JSON;" {
		t.Fatalf("json %s", js)
	}
}

func TestDiffShardColumnsMergeDefinition(t *testing.T) {
	t.Parallel()
	f, tr := false, true
	groups := [][]ColumnInfo{
		{{Name: "c", DataType: "varchar", CharMaxLen: 50, IsNullable: &f, Comment: ""}},
		{{Name: "c", DataType: "varchar", CharMaxLen: 80, IsNullable: &tr, Comment: "说明"}},
	}
	out := DiffShardColumns([]string{"t0", "t1"}, groups, nil)
	if len(out) != 1 || out[0].SRType != "VARCHAR(240)" || out[0].NotNull || out[0].Comment != "说明" {
		t.Fatalf("out %#v", out)
	}
}

func TestWaitSRAlterReady(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cols := func(c ...string) func() ([]string, error) { return func() ([]string, error) { return c, nil } }
	jobs := func(s ...string) func() ([]string, bool, error) {
		return func() ([]string, bool, error) { return s, true, nil }
	}

	if err := waitSRAlterReady(ctx, jobs("FINISHED"), cols("a", "b"), "t", []string{"b"}, time.Second, time.Millisecond); err != nil {
		t.Fatalf("finished: %v", err)
	}
	if err := waitSRAlterReady(ctx, func() ([]string, bool, error) { return nil, false, nil }, cols("b"), "t", []string{"b"}, time.Second, time.Millisecond); err != nil {
		t.Fatalf("no show alter: %v", err)
	}
	if err := waitSRAlterReady(ctx, jobs("FINISHED", "RUNNING"), cols("b"), "t", []string{"b"}, 20*time.Millisecond, time.Millisecond); err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("running should time out: %v", err)
	}
	if err := waitSRAlterReady(ctx, jobs("FINISHED"), cols("a"), "t", []string{"b"}, 20*time.Millisecond, time.Millisecond); err == nil || !strings.Contains(err.Error(), "b") {
		t.Fatalf("missing column should time out: %v", err)
	}
	if err := waitSRAlterReady(ctx, jobs("CANCELLED"), cols("a"), "t", []string{"b"}, time.Second, time.Millisecond); err == nil || !strings.Contains(err.Error(), "取消") {
		t.Fatalf("cancelled: %v", err)
	}
	n := 0
	flip := func() ([]string, bool, error) {
		n++
		if n < 3 {
			return []string{"RUNNING"}, true, nil
		}
		return []string{"FINISHED"}, true, nil
	}
	if err := waitSRAlterReady(ctx, flip, cols("b"), "t", []string{"b"}, time.Second, time.Millisecond); err != nil {
		t.Fatalf("flip: %v", err)
	}
	if err := waitSRAlterReady(ctx, func() ([]string, bool, error) { return nil, true, errors.New("denied") }, cols("b"), "t", []string{"b"}, time.Second, time.Millisecond); err != nil {
		t.Fatalf("show alter error but column visible: %v", err)
	}
}
