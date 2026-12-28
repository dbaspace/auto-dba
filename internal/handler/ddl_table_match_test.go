package handler

import (
	"auto-dba/internal/store"
	"encoding/json"
	"fmt"
	"github.com/gin-gonic/gin"
	"slices"
	"strings"
	"testing"

	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/ticketexec"
)

const memberArraySQL = `alter table public.tbl_customer_order_0
    add column customer_identities integer[] not null default '{}'::integer[];
comment on column public.tbl_customer_order_0.customer_identities is '顾客身份类型值';

alter table public.tbl_customer_order_1
    add column customer_identities integer[] not null default '{}'::integer[];
comment on column public.tbl_customer_order_1.customer_identities is '顾客身份类型值';`

func TestOfflineDDLMemberEvidence(t *testing.T) {
	parts, err := ddlmatch.ProofForEngine("postgres", memberArraySQL)
	if err != nil || len(parts) != 4 {
		t.Fatal(err)
	}
	r := ticketexec.Result{Success: true, EndedAt: "2026-12-03T10:01:38Z", StatementCount: 8, SuccessCount: 8}
	for _, db := range []string{"db_member_000", "db_member_001"} {
		for _, p := range parts {
			r.Records = append(r.Records, ticketexec.Record{InstanceID: "test", DB: db, SQL: p.SQL, Status: "success"})
		}
	}
	check := func(raw, engine, want string) {
		t.Helper()
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		at, msg := legacyEvidence(engine, "test", "db_member_000", raw, string(b))
		if (want == "") != (at != "") || !strings.Contains(msg, want) {
			t.Fatal(want, at, msg)
		}
	}
	check(memberArraySQL, "postgres", "")
	check(memberArraySQL, "mysql", "测试原文")
	check(strings.ReplaceAll(memberArraySQL, "顾客身份", "首次建单时的顾客身份"), "postgres", "内容")
	for _, tc := range []struct {
		why    string
		mutate func(*ticketexec.Result)
	}{
		{"不足", func(r *ticketexec.Result) { r.Records = nil }},
		{"不匹配", func(r *ticketexec.Result) { r.Records = r.Records[4:] }},
		{"次数", func(r *ticketexec.Result) { r.Records = append(r.Records, r.Records[0]) }},
		{"压缩", func(r *ticketexec.Result) { r.Compacted = true }},
		{"顺序", func(r *ticketexec.Result) { r.Records[0], r.Records[1] = r.Records[1], r.Records[0] }},
		{"解析", func(r *ticketexec.Result) { r.Records[1].SQL = "invalid[" }},
		{"未成功", func(r *ticketexec.Result) { r.Records[0].Status = "failed" }},
		{"不足", func(r *ticketexec.Result) { r.Records = r.Records[:3] }},
		{"不足", func(r *ticketexec.Result) { r.RolledBack = true }},
		{"不足", func(r *ticketexec.Result) { r.Skipped = true }},
		{"不足", func(r *ticketexec.Result) { r.EndedAt = "" }},
	} {
		saved := r
		r.Records = append([]ticketexec.Record(nil), saved.Records...)
		tc.mutate(&r)
		check(memberArraySQL, "postgres", tc.why)
		r = saved
	}
}

func TestOfflineDDLMemberPicker(t *testing.T) {
	const no = "Teb57cb457e18"
	ticket := memberTest("db_member_000", memberNumericPrefix, "member-card")
	ticket.TicketNo = no
	r := publicationReader{tenant: "t", user: "admin", admin: true}
	allowed := map[string]store.Database{ticket.DatabaseID: {InstanceID: ticket.InstanceID, DBName: ticket.DBName}}
	mine := publicationCandidate{Mine: true, No: "T6967857bea94", Reason: "测试执行失败"}
	candidate := publicationCandidate{No: no, Matched: 1}
	if rows := filterPublicationItems([]publicationCandidate{candidate, mine}, fmt.Errorf("invalid")); len(rows) != 1 || !rows[0].Mine {
		t.Fatal(rows)
	}
	if rows := filterPublicationItems([]publicationCandidate{candidate}, nil); len(rows) != 1 {
		t.Fatal(rows)
	}
	for _, lookup := range []string{"", no[:7], "T6967857bea94", strings.ToLower(no)} {
		why := localRejection(r, lookup, ticket, allowed, "测试目标第 1 条秘密 SQL", false)
		if (why != nil) != (lookup == strings.ToLower(no)) {
			t.Fatal(lookup)
		}
		if why != nil {
			b, _ := json.Marshal(why)
			if strings.Contains(string(b), "秘密") || strings.Contains(string(b), ticket.Submitter) || strings.Contains(string(b), ticket.DBName) || !strings.Contains(why.Reason, "执行明细") {
				t.Fatal(string(b))
			}
		}
	}
	if localRejection(r, no, ticket, nil, "失败", false) != nil {
		t.Fatal("unrelated target")
	}
	r.tenant = "other"
	if localRejection(r, no, ticket, allowed, "失败", false) != nil {
		t.Fatal("cross tenant")
	}
	r.tenant = "t"
	r.admin = false
	if localRejection(r, no, ticket, allowed, "失败", false) != nil {
		t.Fatal("not readable")
	}
}

func TestOfflineDDLMemberBatches(t *testing.T) {
	const newComment = "首次建单时的顾客身份类型值"
	const shardTables = `{"shard_db":true,"shard_db_prefix":"db_member_","shard_table":true,"shard_table_prefix":"tbl_customer_order_"}`
	const testTables = `{"shard_db":true,"shard_db_prefix":"db_member_0","shard_table":true,"shard_table_prefix":"tbl_customer_order_"}`
	const prefix = "tbl_customer_order"
	first := strings.Split(memberArraySQL, "\n\n")[0]
	base := strings.ReplaceAll(first, prefix+"_0", prefix)
	var many string
	for i := 0; i < 8; i++ {
		many += strings.ReplaceAll(strings.ReplaceAll(first, prefix+"_0", fmt.Sprintf("%s_%d", prefix, i)), "顾客身份类型值", newComment) + "\n"
	}
	test, err := ddlmatch.ProofForEngine("postgres", memberArraySQL)
	if err != nil {
		t.Fatal(err)
	}
	var batches []store.DDLEvent
	for _, tc := range []struct {
		label, raw, sql, source string
		mixed, accept           bool
	}{
		{"CN", shardTables, many, memberNumericPrefix, false, true},
		{"EU", "", base, testTables, true, true},
		{"US", "", base, memberNumericPrefix, true, true},
		{"SEA", memberPrefix, base, memberNumericPrefix, false, true},
		{"changed local", "", strings.Replace(base, "顾客身份类型值", newComment, 1), memberNumericPrefix, false, true},
		{"changed mixed", "", strings.Replace(base, "顾客身份类型值", newComment, 1), memberNumericPrefix, true, false},
		{"extra mixed", "", base + "alter table public.tbl_customer_order add column price int;", memberNumericPrefix, true, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			src := memberTest("db_member_000", tc.source, "member-card")
			src.SQLContent = memberArraySQL
			dest := store.Database{ID: tc.label, InstanceID: "p", DBName: "db_member"}
			it := &store.Issue{TenantID: "t", InstanceID: "p", DatabaseID: dest.ID, DBName: dest.DBName, SQLContent: tc.sql, NeedRollback: tc.raw, BizServiceID: "member-card", CurrentVersionNo: 1}
			prod, err := ddlmatch.ProofForEngine("postgres", tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			cfg := ddlmatch.Config(tc.raw)
			original := ddlmatch.Config(tc.source)
			mapped, reason := ddlmatch.InspectTargets(prod, cfg).Source(test, original)
			if !mapped.Mapped() {
				t.Fatal(reason)
			}
			source := []ddlmatch.Source{{ID: src.ID, Parts: test}}
			a, err := ddlmatch.Analyze(source, map[string]ddlmatch.Shards{src.ID: mapped}, prod, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(tc.sql, newComment) && (a.Tests != 2 || a.Matched != 1 || len(a.Remaining) != 1 || len(a.Extra) != 1) {
				t.Fatal(a)
			}
			c := publicationCandidate{ID: src.ID, ticket: src, proof: test, Total: len(test), tableConfig: mapped}
			if tc.mixed {
				m := mixedTest(src)
				m.equivalentBase = mapped.EquivalentBase()
				c.mixedBasis, err = m.proof([]store.Database{dest}, tc.raw, it.BizServiceID, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			bind := func(preview gin.H, token string) error {
				_, e := bindPublication(it, []publicationCandidate{c}, prod, a, []string{dest.ID}, "postgres", "admin", token, preview)
				return e
			}
			preview := gin.H{}
			if err := bind(preview, ""); (err == nil) != tc.accept {
				t.Fatal(err)
			}
			if !tc.accept {
				return
			}
			token, ok := preview["confirmation"].(string)
			if !ok || token == "" || preview["table_rule"] != ddlmatch.TableRule || bind(nil, "") == nil {
				t.Fatal("missing confirmation")
			}
			it.SQLContent += " "
			if bind(nil, token) == nil {
				t.Fatal("stale SQL accepted")
			}
			it.SQLContent = tc.sql
			it.BizServiceID = "changed"
			if bind(nil, token) == nil {
				t.Fatal("stale service")
			}
			it.BizServiceID = "member-card"
			dest.ID += "other"
			if bind(nil, token) == nil {
				t.Fatal("stale target")
			}
			dest.ID = tc.label
			c.ticket.CurrentVersionNo++
			if bind(nil, token) == nil {
				t.Fatal("stale test version")
			}
			c.ticket.CurrentVersionNo--
			if err := bind(nil, token); err != nil {
				t.Fatal(err)
			}
			e := it.Publications[0]
			e.ProdID = tc.label
			if e.Publication.TableRule != mapped.Rule() || e.Publication.Confirmation != token || it.SQLContent != tc.sql {
				t.Fatal(e)
			}
			replay := func() error {
				return validatePublicationAnalysis(it, it.Publications, source, map[string]ddlmatch.Shards{src.ID: original}, nil, "postgres")
			}
			if err := replay(); err != nil {
				t.Fatal(err)
			}
			if tc.label == "CN" && !slices.Equal(e.Publication.Production, []int{1, 3, 5, 7, 9, 11, 13, 15}) {
				t.Fatal(e.Publication.Production)
			}
			if tc.label == "EU" && !slices.Equal(e.Publication.Production, []int{1, 1, 2, 2}) {
				t.Fatal(e.Publication.Production)
			}
			saved := e.Publication.Production[0]
			e.Publication.Production[0]++
			if replay() == nil {
				t.Fatal("stale statement mapping")
			}
			e.Publication.Production[0] = saved
			e.Publication.TableRule = ""
			if replay() == nil {
				t.Fatal("missing version")
			}
			e.Publication.TableRule = mapped.Rule()
			if replay() != nil {
				t.Fatal("retry")
			}
			batches = append(batches, e)
		})
	}
	if len(batches) < 2 {
		t.Fatal(len(batches))
	}
	for _, pair := range [][2]int{{0, 1}, {1, 0}} {
		a, b := batches[pair[0]], batches[pair[1]]
		if publicationOverlap(a, b) {
			t.Fatal("distinct targets")
		}
		b.Targets = a.Targets
		if !publicationOverlap(a, b) {
			t.Fatal("overlap missed")
		}
	}
}

func TestOfflineDDLMemberPolicyAndBoard(t *testing.T) {
	a := ddlmatch.Analysis{Matched: 1, Tests: 2, Production: 2}
	if applyPublicationMinimum(&a, nil) != nil || a.Minimum != 50 {
		t.Fatal(a)
	}
	for _, value := range []string{"51", "80", "100"} {
		if err := applyPublicationMinimum(&a, []store.DDLEvent{{Kind: "publication_minimum", TestID: "@publication", Value: value}}); err == nil {
			t.Fatal(value)
		}
	}
	for _, tc := range []struct {
		ord  []int
		done int
	}{
		{[]int{1, 3, 1, 3, 1, 3, 1, 3}, 2},
		{[]int{1, 3, 2, 4}, 4},
	} {
		g := boardGroup{links: []store.DDLEvent{{Publication: &store.Publication{Ordinals: tc.ord, Total: 4}, Targets: []string{"p"}}}}
		g.prods = []releaseSide{{issue: store.ReleaseDDL{ID: "prod"}, sha: "rev"}}
		for _, landed := range []bool{false, true} {
			r := releaseRow{ProdScope: 1, Databases: []releaseDB{{RegisteredID: "p", InstanceID: "i", DBName: "d"}}}
			e := boardEvidence{revisions: map[[4]string]bool{{"prod", "i", "d", "rev"}: landed}}
			r.publicationProgress(g, &e)
			want := 0
			if landed {
				want = tc.done
			}
			if r.StatementTotal != 4 || r.StatementDone != want || r.Databases[0].Landed != (want == 4) {
				t.Fatal(r.StatementDone, r.StatementTotal, r.Databases)
			}
		}
	}
}
