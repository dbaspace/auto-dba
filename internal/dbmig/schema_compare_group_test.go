package dbmig

import (
	"fmt"
	"strings"
	"testing"
)

func TestSameEngineFamilyStarRocks(t *testing.T) {
	family, ok := SameEngineFamily("starrocks", "starrocks")
	if !ok || family != "starrocks" {
		t.Fatalf("starrocks family: %s %v", family, ok)
	}
	if _, ok := SameEngineFamily("starrocks", "mysql"); ok {
		t.Fatal("starrocks 不应与 mysql 互比")
	}
	if _, ok := SameEngineFamily("mysql", "tidb"); !ok {
		t.Fatal("mysql 与 tidb 仍应互比")
	}
	if _, ok := SameEngineFamily("postgres", "mysql"); ok {
		t.Fatal("postgres 与 mysql 不互比")
	}
}

func TestPlanShardCompareSixteenVsSixtyFour(t *testing.T) {
	var left, right []string
	for i := 0; i < 16; i++ {
		left = append(left, fmt.Sprintf("order_%d", i))
	}
	for i := 0; i < 64; i++ {
		right = append(right, fmt.Sprintf("order_%d", i))
	}
	left = append(left, "order_20260819")
	right = append(right, "order_20260819", "dim_shop")
	buckets := PlanShardCompare(left, right, nil)
	var group *ShardBucket
	date := 0
	for i := range buckets {
		b := &buckets[i]
		if b.Grouped && b.Prefix == "order_" {
			group = b
		}
		if b.Prefix == "order_20260819" {
			date++
			if b.Grouped {
				t.Fatal("8 位日期后缀不应并进分片组")
			}
		}
	}
	if group == nil {
		t.Fatal("缺少 order_ 分表组")
	}
	if len(group.Left) != 16 || len(group.Right) != 64 {
		t.Fatalf("张数 left=%d right=%d", len(group.Left), len(group.Right))
	}
	if date != 1 {
		t.Fatalf("日期表应单独成组，得到 %d", date)
	}
	items := LogicalItems(buckets)
	rightOnly := 0
	for _, it := range items {
		if it.Status == "right_only" {
			rightOnly++
			if strings.HasPrefix(it.Table, "order_") && it.Table != "order_" {
				t.Fatalf("多出的分表不应记为仅目标: %s", it.Table)
			}
		}
	}
	if rightOnly != 1 {
		t.Fatalf("仅目标应只有 dim_shop，得到 %d", rightOnly)
	}
	text := ExplainCompare("测试/db_ods", "生产/db_ods", buckets, items)
	for _, want := range []string{"比较库：测试/db_ods 对 生产/db_ods", "分表 order_：测试/db_ods 16 张，生产/db_ods 64 张", "张数不同，按同一前缀比较，多出的分表不算缺表"} {
		if !strings.Contains(text, want) {
			t.Fatalf("说明缺少 %q\n%s", want, text)
		}
	}
}

func TestPlanShardCompareExactTableDoesNotExpandGroup(t *testing.T) {
	var left, right []string
	for i := 0; i < 4; i++ {
		left = append(left, fmt.Sprintf("order_%d", i))
		right = append(right, fmt.Sprintf("order_%d", i))
	}
	buckets := PlanShardCompare(left, right, []string{"order_0"})
	if len(buckets) != 1 || buckets[0].Grouped || len(buckets[0].Left) != 1 {
		t.Fatalf("点名物理表应只比一张: %+v", buckets)
	}
	prefix := PlanShardCompare(left, right, []string{"order_"})
	if len(prefix) != 1 || !prefix[0].Grouped || len(prefix[0].Left) != 4 {
		t.Fatalf("前缀应比整组: %+v", prefix)
	}
	miss := PlanShardCompare(left, right, []string{"dwd_order_view"})
	if len(miss) != 1 || miss[0].Lookup != "dwd_order_view" {
		t.Fatalf("点名视图应单独查找: %+v", miss)
	}
}

func TestResolveCompareSideAmbiguous(t *testing.T) {
	entries := []CompareCatalogDB{
		{DBName: "db_ods", EnvLabel: "测试", Qualifiers: []string{"测试", "test"}, IDC: "test"},
		{DBName: "db_ods", EnvLabel: "生产", Qualifiers: []string{"生产", "prod"}, IDC: "prod"},
	}
	if _, msg, ok := ResolveCompareSide(entries, "db_ods"); ok || !strings.Contains(msg, "db_ods 在 测试、生产 都有") || !strings.Contains(msg, "--left 测试/db_ods --right 生产/db_ods") || !strings.Contains(msg, CompareUsage) {
		t.Fatalf("同名库应返回用法: ok=%v %s", ok, msg)
	}
	side, _, ok := ResolveCompareSide(entries, "测试/db_ods")
	if !ok || side.Entry.IDC != "test" || side.Label != "测试/db_ods" {
		t.Fatalf("写明环境后应命中测试: %+v", side)
	}
	if _, msg, ok := ResolveCompareSide(entries, "uat/db_ods"); ok || !strings.Contains(msg, "目录里没有") {
		t.Fatalf("环境对不上应提示: ok=%v %s", ok, msg)
	}
	if _, msg, ok := ResolveCompareSide(nil, ""); ok || !strings.Contains(msg, CompareUsage) {
		t.Fatalf("空请求应返回用法: %s", msg)
	}
}

func TestFormatDiffLineKeepsSensitiveName(t *testing.T) {
	line := FormatDiffLine(SchemaDiffItem{Kind: "column", Name: "phone", Left: "varchar null=true", Right: "varchar null=false", Message: "列定义不一致"})
	if !strings.Contains(line, "phone") || strings.Contains(line, "触发敏感数据脱敏") {
		t.Fatal(line)
	}
}

func TestIntraGroupNote(t *testing.T) {
	note := IntraGroupNote("tbl_order_save_fail_", "db_order_master_000", "tbl_order_save_fail_0", "tbl_order_save_fail_15", []SchemaDiffItem{{
		Kind: "column", Name: "id", Left: "bigint null=false", Right: "smallint null=false", Message: "列定义不一致",
	}})
	for _, want := range []string{"列 id", "tbl_order_save_fail_0", "tbl_order_save_fail_15", "bigint 不可空", "smallint 不可空"} {
		if !strings.Contains(note, want) {
			t.Fatalf("缺少 %q\n%s", want, note)
		}
	}
	if strings.Contains(note, "结构") {
		t.Fatal(note)
	}
	if IntraGroupNote("order_", "测试/db_ods", "order_0", "order_15", nil) != "" {
		t.Fatal("没有具体差异时不应写组内说明")
	}
	a := []SchemaDiffItem{{Kind: "column", Name: "id", Left: "int", Right: "bigint", Message: "列定义不一致"}}
	b := []SchemaDiffItem{{Kind: "column", Name: "id", Left: "int", Right: "int", Message: "列定义不一致"}}
	if SameDiffShape(a, b) {
		t.Fatal("首尾定义不同")
	}
}

func TestShardFixCommentDirection(t *testing.T) {
	cmt := ShardFixComment("order_", "测试/db_ods", "生产/db_ods", "order_0", 16, 64)
	if !strings.Contains(cmt, "让目标对齐源") || !strings.Contains(cmt, "不为多出的分表建表或删表") {
		t.Fatal(cmt)
	}
}
