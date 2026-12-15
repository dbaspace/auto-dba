package handler

import (
	"testing"

	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"auto-dba/internal/ticketver"
)

func releaseSideOf(group, ticket, sql, created, submitter, service, db, rollback string) releaseSide {
	return releaseSide{
		issue: store.ReleaseDDL{
			ID: ticket, TicketNo: ticket, Status: store.StatusExecuted, DBName: db,
			SQLContent: sql, NeedRollback: rollback, CreatedAt: created, Submitter: submitter,
			BizServiceID: service,
		},
		engine: "postgresql", group: group,
		sha: ticketver.LogicalSHA(store.IssueTypeDDL, sql, rollback),
	}
}

func ticketNos(groups []releaseGroup) [][]string {
	var out [][]string
	for _, g := range groups {
		var nos []string
		for _, t := range g.tests {
			nos = append(nos, t.issue.TicketNo)
		}
		out = append(out, nos)
	}
	return out
}

func TestAssembleJoinsConsecutiveTests(t *testing.T) {
	createSQL := "CREATE TABLE t (a int)"
	alterSQL := "ALTER TABLE t ADD COLUMN b int"
	prodSQL := createSQL + "\n" + alterSQL
	rows := []releaseSide{
		releaseSideOf(ticketenv.CodeTest, "T2", alterSQL, "2026-01-02T00:00:00Z", "bob", "", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "T1", createSQL, "2026-01-01T00:00:00Z", "ada", "", "app", ""),
		releaseSideOf(ticketenv.CodeProd, "P1", prodSQL, "2026-01-03T00:00:00Z", "sam", "", "app", ""),
	}
	groups := assembleReleaseGroups(rows)
	if len(groups) != 1 {
		t.Fatalf("groups %v", ticketNos(groups))
	}
	g := groups[0]
	if g.sha != rows[2].sha {
		t.Fatalf("joined sha %s prod %s", g.sha, rows[2].sha)
	}
	if len(g.tests) != 2 || g.tests[0].issue.TicketNo != "T1" || g.tests[1].issue.TicketNo != "T2" {
		t.Fatalf("tests %+v", ticketNos(groups))
	}
	if len(g.prods) != 1 || g.prods[0].issue.TicketNo != "P1" {
		t.Fatalf("prods %+v", g.prods)
	}
	if distinctSubmitters(g.tests) != "ada、bob" {
		t.Fatalf("submitters %s", distinctSubmitters(g.tests))
	}
}

func TestAssembleKeepsSingleMatchOutOfJoin(t *testing.T) {
	sql := "CREATE TABLE t (a int)"
	extra := "ALTER TABLE t ADD COLUMN b int"
	rows := []releaseSide{
		releaseSideOf(ticketenv.CodeTest, "T1", sql, "2026-01-02T00:00:00Z", "ada", "", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "T2", extra, "2026-01-01T00:00:00Z", "ada", "", "app", ""),
		releaseSideOf(ticketenv.CodeProd, "P1", sql, "2026-01-03T00:00:00Z", "sam", "", "app", ""),
	}
	groups := assembleReleaseGroups(rows)
	if len(groups) != 2 {
		t.Fatalf("groups %v", ticketNos(groups))
	}
	if len(groups[0].tests) != 1 || groups[0].tests[0].issue.TicketNo != "T1" || len(groups[0].prods) != 1 {
		t.Fatalf("single %+v", groups[0])
	}
	if len(groups[1].tests) != 1 || groups[1].tests[0].issue.TicketNo != "T2" || len(groups[1].prods) != 0 {
		t.Fatalf("leftover %+v", groups[1])
	}
}

func TestAssembleDoesNotReverseOrSkip(t *testing.T) {
	a := "CREATE TABLE t (a int)"
	b := "ALTER TABLE t ADD COLUMN b int"
	c := "ALTER TABLE t ADD COLUMN c int"
	rows := []releaseSide{
		releaseSideOf(ticketenv.CodeTest, "T3", c, "2026-01-03T00:00:00Z", "ada", "", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "T2", b, "2026-01-02T00:00:00Z", "ada", "", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "T1", a, "2026-01-01T00:00:00Z", "ada", "", "app", ""),
		releaseSideOf(ticketenv.CodeProd, "Prev", b+"\n"+a, "2026-01-04T00:00:00Z", "sam", "", "app", ""),
		releaseSideOf(ticketenv.CodeProd, "Skip", a+"\n"+c, "2026-01-05T00:00:00Z", "sam", "", "app", ""),
	}
	groups := assembleReleaseGroups(rows)
	if len(groups) != 3 {
		t.Fatalf("reversed or skipped must stay separate: %v", ticketNos(groups))
	}
	for _, g := range groups {
		if len(g.prods) != 0 {
			t.Fatalf("unexpected prod on %+v", g.tests)
		}
	}
}

func TestAssembleJoinsThreeAndListsEveryProd(t *testing.T) {
	a := "CREATE TABLE t (a int)"
	b := "ALTER TABLE t ADD COLUMN b int"
	c := "ALTER TABLE t ADD COLUMN c int"
	prodSQL := a + "\n" + b + "\n" + c
	rows := []releaseSide{
		releaseSideOf(ticketenv.CodeProd, "P2", prodSQL, "2026-01-06T00:00:00Z", "sam", "", "app", ""),
		releaseSideOf(ticketenv.CodeProd, "P1", prodSQL, "2026-01-05T00:00:00Z", "sam", "", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "T3", c, "2026-01-03T00:00:00Z", "cy", "", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "T2", b, "2026-01-02T00:00:00Z", "bob", "", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "T1", a, "2026-01-01T00:00:00Z", "ada", "", "app", ""),
	}
	groups := assembleReleaseGroups(rows)
	if len(groups) != 1 {
		t.Fatalf("groups %v", ticketNos(groups))
	}
	g := groups[0]
	if len(g.tests) != 3 || g.tests[0].issue.TicketNo != "T1" || g.tests[2].issue.TicketNo != "T3" {
		t.Fatalf("tests %+v", ticketNos(groups))
	}
	if len(g.prods) != 2 || g.prods[0].issue.TicketNo != "P1" || g.prods[1].issue.TicketNo != "P2" {
		t.Fatalf("prods %s %s", g.prods[0].issue.TicketNo, g.prods[1].issue.TicketNo)
	}
	if g.sha != rows[0].sha {
		t.Fatal("sha should be the joined value")
	}
}

func TestAssembleEarliestProdWinsOverlap(t *testing.T) {
	a := "CREATE TABLE t (a int)"
	b := "ALTER TABLE t ADD COLUMN b int"
	c := "ALTER TABLE t ADD COLUMN c int"
	rows := []releaseSide{
		releaseSideOf(ticketenv.CodeTest, "T3", c, "2026-01-03T00:00:00Z", "ada", "", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "T2", b, "2026-01-02T00:00:00Z", "ada", "", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "T1", a, "2026-01-01T00:00:00Z", "ada", "", "app", ""),
		releaseSideOf(ticketenv.CodeProd, "Late", b+"\n"+c, "2026-01-08T00:00:00Z", "sam", "", "app", ""),
		releaseSideOf(ticketenv.CodeProd, "Early", a+"\n"+b, "2026-01-04T00:00:00Z", "sam", "", "app", ""),
	}
	groups := assembleReleaseGroups(rows)
	var joined releaseGroup
	var leftover []string
	for _, g := range groups {
		if len(g.tests) > 1 {
			joined = g
			continue
		}
		leftover = append(leftover, g.tests[0].issue.TicketNo)
	}
	if len(joined.tests) != 2 || joined.tests[0].issue.TicketNo != "T1" || joined.prods[0].issue.TicketNo != "Early" {
		t.Fatalf("joined %+v", joined.tests)
	}
	if len(leftover) != 1 || leftover[0] != "T3" {
		t.Fatalf("leftover %v", leftover)
	}
}

func TestAssembleServiceAndTargetSplitGroups(t *testing.T) {
	a := "CREATE TABLE t (a int)"
	b := "ALTER TABLE t ADD COLUMN b int"
	prodSQL := a + "\n" + b
	mixed := []releaseSide{
		releaseSideOf(ticketenv.CodeTest, "Tsvc", b, "2026-01-02T00:00:00Z", "ada", "svc-1", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "Tnone", a, "2026-01-01T00:00:00Z", "bob", "", "app", ""),
		releaseSideOf(ticketenv.CodeProd, "P", prodSQL, "2026-01-03T00:00:00Z", "sam", "", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "Other", b, "2026-01-02T00:00:00Z", "ada", "", "other", ""),
	}
	for _, g := range assembleReleaseGroups(mixed) {
		if len(g.prods) > 0 {
			t.Fatalf("mixed service or another database must not join: %v", ticketNos([]releaseGroup{g}))
		}
	}
	same := []releaseSide{
		releaseSideOf(ticketenv.CodeTest, "T2", b, "2026-01-02T00:00:00Z", "bob", "svc-1,svc-2", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "T1", a, "2026-01-01T00:00:00Z", "ada", "svc-2,svc-1", "app", ""),
		releaseSideOf(ticketenv.CodeProd, "Psvc", prodSQL, "2026-01-03T00:00:00Z", "sam", "svc-1,svc-2", "app", ""),
	}
	groups := assembleReleaseGroups(same)
	if len(groups) != 1 || len(groups[0].prods) != 1 || groups[0].prods[0].issue.TicketNo != "Psvc" {
		t.Fatalf("same service set should join: %v", ticketNos(groups))
	}
}

func TestAssembleShardPrefixGroupsTogether(t *testing.T) {
	rollback := `{"shard_db":true,"shard_db_prefix":"db_order_"}`
	a := "CREATE TABLE db_order_000.t (a int)"
	b := "ALTER TABLE db_order_001.t ADD COLUMN b int"
	prodSQL := "CREATE TABLE db_order_003.t (a int)\nALTER TABLE db_order_004.t ADD COLUMN b int"
	rows := []releaseSide{
		releaseSideOf(ticketenv.CodeTest, "T2", b, "2026-01-02T00:00:00Z", "ada", "", "db_order_000", rollback),
		releaseSideOf(ticketenv.CodeTest, "T1", a, "2026-01-01T00:00:00Z", "ada", "", "db_order_001", rollback),
		releaseSideOf(ticketenv.CodeProd, "P", prodSQL, "2026-01-03T00:00:00Z", "sam", "", "db_order_009", rollback),
	}
	groups := assembleReleaseGroups(rows)
	if len(groups) != 1 || len(groups[0].prods) != 1 {
		t.Fatalf("same prefix should join: %v", ticketNos(groups))
	}
}

func TestAssembleSkipsPendingAndDifferentPrefix(t *testing.T) {
	a := "CREATE TABLE t (a int)"
	b := "ALTER TABLE t ADD COLUMN b int"
	c := "ALTER TABLE t ADD COLUMN c int"
	pending := releaseSideOf(ticketenv.CodeTest, "Tpend", b, "2026-01-02T00:00:00Z", "ada", "", "app", "")
	pending.issue.Status = store.StatusPending
	rows := []releaseSide{
		pending,
		releaseSideOf(ticketenv.CodeTest, "T3", c, "2026-01-03T00:00:00Z", "cy", "", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "T1", a, "2026-01-01T00:00:00Z", "ada", "", "app", ""),
		releaseSideOf(ticketenv.CodeProd, "P", a+"\n"+c, "2026-01-04T00:00:00Z", "sam", "", "app", ""),
	}
	groups := assembleReleaseGroups(rows)
	if len(groups) != 1 || len(groups[0].tests) != 2 {
		t.Fatalf("pending test is not part of the sequence: %v", ticketNos(groups))
	}
	for _, test := range groups[0].tests {
		if test.issue.TicketNo == "Tpend" {
			t.Fatal("pending test joined")
		}
	}
	otherPrefix := `{"shard_db":true,"shard_db_prefix":"db_pay_"}`
	split := []releaseSide{
		releaseSideOf(ticketenv.CodeTest, "T1", a, "2026-01-01T00:00:00Z", "ada", "", "app", ""),
		releaseSideOf(ticketenv.CodeTest, "Tpre", b, "2026-01-02T00:00:00Z", "ada", "", "pay", otherPrefix),
		releaseSideOf(ticketenv.CodeProd, "P", a+"\n"+b, "2026-01-03T00:00:00Z", "sam", "", "app", ""),
	}
	for _, g := range assembleReleaseGroups(split) {
		if len(g.prods) > 0 {
			t.Fatal("different prefix must not join")
		}
	}
}
