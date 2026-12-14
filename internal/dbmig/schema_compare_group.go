package dbmig

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const CompareUsage = "用法：keeplus compare --left <环境或域名>/<库名> --right <环境或域名>/<库名>"

// CompareUsageText 信息不完整时返回的比较用法。点了表或前缀时带上 --tables。
func CompareUsageText(withTables bool) string {
	if withTables {
		return CompareUsage + " --tables <表名或前缀>"
	}
	return CompareUsage
}

// EngineFamilyMessage 两侧引擎不能互比时的说明。
func EngineFamilyMessage() string {
	return "两侧数据库类型须同属一类（PostgreSQL 互比，MySQL/TiDB/OceanBase 互比，或 StarRocks 与 StarRocks 互比）"
}

// CompareCatalogDB 是查询目录里的一条库，用于把「环境/库名」收成实例。
type CompareCatalogDB struct {
	ID         string
	DBName     string
	InstanceID string
	IDC        string
	DBType     string
	TenantID   string
	EnvLabel   string
	Domains    []string
	Qualifiers []string
}

// ResolvedSide 是已经对上目录的一侧。Label 形如 测试/db_ods。
type ResolvedSide struct {
	Entry CompareCatalogDB
	Label string
}

// ResolveCompareSide 按环境或域名加库名匹配目录。对不上时不挑选，返回用法说明。
func ResolveCompareSide(entries []CompareCatalogDB, raw string) (ResolvedSide, string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ResolvedSide{}, CompareUsageText(false), false
	}
	env, db := splitEnvDB(raw)
	if db == "" {
		return ResolvedSide{}, CompareUsageText(false), false
	}
	var hits []CompareCatalogDB
	for _, e := range entries {
		if !strings.EqualFold(strings.TrimSpace(e.DBName), db) {
			continue
		}
		if env != "" && !qualifierMatch(e, env) {
			continue
		}
		hits = append(hits, e)
	}
	switch len(hits) {
	case 0:
		target := db
		if env != "" {
			target = env + "/" + db
		}
		return ResolvedSide{}, fmt.Sprintf("目录里没有 %s。\n%s", target, CompareUsageText(false)), false
	case 1:
		if env == "" && countDBName(entries, db) > 1 {
			return ResolvedSide{}, ambiguousCompareMessage(db, entries), false
		}
		label := sideLabel(hits[0], env)
		return ResolvedSide{Entry: hits[0], Label: label}, "", true
	default:
		return ResolvedSide{}, ambiguousCompareMessage(db, hits), false
	}
}

func splitEnvDB(raw string) (env, db string) {
	raw = strings.TrimSpace(raw)
	i := strings.Index(raw, "/")
	if i < 0 {
		return "", raw
	}
	return strings.TrimSpace(raw[:i]), strings.TrimSpace(raw[i+1:])
}

func qualifierMatch(e CompareCatalogDB, env string) bool {
	env = strings.TrimSpace(env)
	if env == "" {
		return false
	}
	for _, q := range e.Qualifiers {
		if strings.EqualFold(strings.TrimSpace(q), env) {
			return true
		}
	}
	if strings.EqualFold(strings.TrimSpace(e.EnvLabel), env) || strings.EqualFold(strings.TrimSpace(e.IDC), env) {
		return true
	}
	for _, d := range e.Domains {
		if strings.EqualFold(strings.TrimSpace(d), env) {
			return true
		}
	}
	return false
}

func countDBName(entries []CompareCatalogDB, db string) int {
	n := 0
	for _, e := range entries {
		if strings.EqualFold(strings.TrimSpace(e.DBName), db) {
			n++
		}
	}
	return n
}

func sideLabel(e CompareCatalogDB, env string) string {
	qual := strings.TrimSpace(env)
	if qual == "" {
		qual = strings.TrimSpace(e.EnvLabel)
	}
	if qual == "" {
		qual = strings.TrimSpace(e.IDC)
	}
	if qual == "" && len(e.Domains) > 0 {
		qual = e.Domains[0]
	}
	if qual == "" {
		return e.DBName
	}
	return qual + "/" + e.DBName
}

func ambiguousCompareMessage(db string, entries []CompareCatalogDB) string {
	labels := uniqueLabels(entries)
	shown := strings.Join(labels, "、")
	exampleLeft, exampleRight := "测试", "生产"
	if len(labels) > 0 {
		exampleLeft = labels[0]
	}
	if len(labels) > 1 {
		exampleRight = labels[1]
	}
	return fmt.Sprintf("%s 在 %s 都有，请写成 --left %s/%s --right %s/%s\n%s",
		db, shown, exampleLeft, db, exampleRight, db, CompareUsageText(false))
}

func uniqueLabels(entries []CompareCatalogDB) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, e := range entries {
		label := strings.TrimSpace(e.EnvLabel)
		if label == "" {
			label = strings.TrimSpace(e.IDC)
		}
		if label == "" && len(e.Domains) > 0 {
			label = e.Domains[0]
		}
		if label == "" {
			continue
		}
		key := strings.ToLower(label)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, label)
	}
	return out
}

// ShardBucket 是一对逻辑表。短数字分片收成一组，日期后缀和普通表各占一组。
type ShardBucket struct {
	Key      string
	Prefix   string
	Grouped  bool
	Left     []string
	Right    []string
	LeftRep  string
	RightRep string
	LeftMin  string
	LeftMax  string
	RightMin string
	RightMax string
	Lookup   string
}

var (
	shardUnderscore = regexp.MustCompile(`^(.*)_(\d+)$`)
	shardTrailing   = regexp.MustCompile(`^(.*[^\d_])(\d+)$`)
)

// ShardLogicalName 用和结构比较相同的分组，把分片物理名收成逻辑前缀。
func ShardLogicalName(name string) (logical string, grouped bool) {
	prefix, _, grouped := classifyTableName(name)
	if !grouped {
		return strings.TrimSpace(name), false
	}
	return prefix, true
}

func classifyTableName(name string) (prefix string, suffix int, grouped bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", 0, false
	}
	if m := shardUnderscore.FindStringSubmatch(name); m != nil {
		if len(m[2]) == 8 || len(m[2]) > 4 {
			return name, 0, false
		}
		n, _ := strconv.Atoi(m[2])
		return m[1] + "_", n, true
	}
	if m := shardTrailing.FindStringSubmatch(name); m != nil {
		if len(m[2]) == 8 || len(m[2]) > 4 {
			return name, 0, false
		}
		n, _ := strconv.Atoi(m[2])
		return m[1], n, true
	}
	return name, 0, false
}

type namedTable struct {
	Name    string
	Prefix  string
	Suffix  int
	Grouped bool
	Key     string
}

func nameTable(raw string) namedTable {
	prefix, suffix, grouped := classifyTableName(raw)
	key := strings.ToLower(raw)
	if grouped {
		key = "g:" + strings.ToLower(prefix)
	} else {
		key = "e:" + strings.ToLower(raw)
	}
	return namedTable{Name: raw, Prefix: prefix, Suffix: suffix, Grouped: grouped, Key: key}
}

// PlanShardCompare 把两侧表名收成逻辑组。一组只留代表表，张数留在 Left/Right。
// filters 为空时比整库。filters 里的物理表名只比这一张；前缀比整组。对不上基表的名字记为 Lookup，交给调用方查视图。
func PlanShardCompare(left, right, filters []string) []ShardBucket {
	leftN := indexNames(left)
	rightN := indexNames(right)
	filters = cleanFilters(filters)
	if len(filters) == 0 {
		return capBuckets(mergeBuckets(leftN, rightN, nil))
	}
	exact := map[string]struct{}{}
	var prefixes []string
	for _, f := range filters {
		if _, ok := leftN.byName[strings.ToLower(f)]; ok {
			exact[strings.ToLower(f)] = struct{}{}
			continue
		}
		if _, ok := rightN.byName[strings.ToLower(f)]; ok {
			exact[strings.ToLower(f)] = struct{}{}
			continue
		}
		prefixes = append(prefixes, f)
	}
	keys := map[string]struct{}{}
	for _, p := range prefixes {
		for _, nt := range append(append([]namedTable{}, leftN.list...), rightN.list...) {
			if prefixMatch(nt, p) {
				keys[nt.Key] = struct{}{}
			}
		}
	}
	var out []ShardBucket
	if len(exact) > 0 {
		out = append(out, exactBuckets(leftN, rightN, exact)...)
	}
	if len(prefixes) > 0 {
		out = append(out, mergeBuckets(leftN, rightN, keys)...)
	}
	if len(out) == 0 {
		for _, f := range filters {
			out = append(out, ShardBucket{Key: "lookup:" + strings.ToLower(f), Prefix: f, Lookup: f})
		}
	}
	return capBuckets(out)
}

func prefixMatch(nt namedTable, filter string) bool {
	filter = strings.TrimSpace(filter)
	if filter == "" {
		return false
	}
	if strings.EqualFold(nt.Name, filter) {
		return true
	}
	if !nt.Grouped {
		return false
	}
	p := strings.TrimSuffix(nt.Prefix, "_")
	f := strings.TrimSuffix(filter, "_")
	return strings.EqualFold(nt.Prefix, filter) || strings.EqualFold(p, f)
}

type nameIndex struct {
	list   []namedTable
	byName map[string]namedTable
	byKey  map[string][]namedTable
}

func indexNames(names []string) nameIndex {
	idx := nameIndex{byName: map[string]namedTable{}, byKey: map[string][]namedTable{}}
	seen := map[string]struct{}{}
	for _, raw := range names {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		k := strings.ToLower(raw)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		nt := nameTable(raw)
		idx.list = append(idx.list, nt)
		idx.byName[k] = nt
		idx.byKey[nt.Key] = append(idx.byKey[nt.Key], nt)
	}
	return idx
}

func exactBuckets(left, right nameIndex, exact map[string]struct{}) []ShardBucket {
	var names []string
	for n := range exact {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []ShardBucket
	for _, n := range names {
		var ln, rn string
		if t, ok := left.byName[n]; ok {
			ln = t.Name
		}
		if t, ok := right.byName[n]; ok {
			rn = t.Name
		}
		display := ln
		if display == "" {
			display = rn
		}
		b := ShardBucket{Key: "exact:" + n, Prefix: display, Grouped: false}
		if ln != "" {
			b.Left = []string{ln}
			b.LeftRep, b.LeftMin, b.LeftMax = ln, ln, ln
		}
		if rn != "" {
			b.Right = []string{rn}
			b.RightRep, b.RightMin, b.RightMax = rn, rn, rn
		}
		out = append(out, b)
	}
	return out
}

func mergeBuckets(left, right nameIndex, only map[string]struct{}) []ShardBucket {
	keys := map[string]struct{}{}
	for k := range left.byKey {
		keys[k] = struct{}{}
	}
	for k := range right.byKey {
		keys[k] = struct{}{}
	}
	var ordered []string
	for k := range keys {
		if only != nil {
			if _, ok := only[k]; !ok {
				continue
			}
		}
		ordered = append(ordered, k)
	}
	sort.Strings(ordered)
	var out []ShardBucket
	for _, k := range ordered {
		b := bucketOf(left.byKey[k], right.byKey[k])
		out = append(out, b)
	}
	return out
}

func bucketOf(left, right []namedTable) ShardBucket {
	b := ShardBucket{}
	if len(left) > 0 {
		b.Grouped = left[0].Grouped
		b.Prefix = left[0].Prefix
		b.Key = left[0].Key
	} else if len(right) > 0 {
		b.Grouped = right[0].Grouped
		b.Prefix = right[0].Prefix
		b.Key = right[0].Key
	}
	b.Left = sortedTableNames(left)
	b.Right = sortedTableNames(right)
	b.LeftRep, b.LeftMin, b.LeftMax = repNames(left)
	b.RightRep, b.RightMin, b.RightMax = repNames(right)
	if !b.Grouped {
		if b.LeftRep != "" {
			b.Prefix = b.LeftRep
		} else {
			b.Prefix = b.RightRep
		}
	}
	return b
}

func sortedTableNames(list []namedTable) []string {
	out := make([]string, 0, len(list))
	for _, n := range list {
		out = append(out, n.Name)
	}
	sort.Strings(out)
	return out
}

func repNames(list []namedTable) (rep, minName, maxName string) {
	if len(list) == 0 {
		return "", "", ""
	}
	sorted := append([]namedTable{}, list...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Grouped && sorted[j].Grouped && sorted[i].Suffix != sorted[j].Suffix {
			return sorted[i].Suffix < sorted[j].Suffix
		}
		return sorted[i].Name < sorted[j].Name
	})
	rep = sorted[0].Name
	minName = sorted[0].Name
	maxName = sorted[len(sorted)-1].Name
	return rep, minName, maxName
}

func capBuckets(in []ShardBucket) []ShardBucket {
	if len(in) <= SchemaCompareMaxTables {
		return in
	}
	return in[:SchemaCompareMaxTables]
}

func cleanFilters(in []string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		k := strings.ToLower(s)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, s)
	}
	return out
}

// LogicalItems 把分表组收成一条结果。张数不同不拆成仅目标存在。
func LogicalItems(buckets []ShardBucket) []TableSchemaDiff {
	var out []TableSchemaDiff
	for _, b := range buckets {
		table := b.Prefix
		if table == "" {
			table = b.Lookup
		}
		switch {
		case b.Lookup != "" && len(b.Left) == 0 && len(b.Right) == 0:
			out = append(out, TableSchemaDiff{Table: table, Status: "differ", Message: "未在基表名单中，将按点名对象比较"})
		case len(b.Left) > 0 && len(b.Right) == 0:
			out = append(out, TableSchemaDiff{Table: table, Status: "left_only", Message: "仅源端存在"})
		case len(b.Left) == 0 && len(b.Right) > 0:
			out = append(out, TableSchemaDiff{Table: table, Status: "right_only", Message: "仅目标端存在"})
		default:
			out = append(out, TableSchemaDiff{Table: table, Status: "match", Message: "列一致"})
		}
	}
	return out
}

// ExplainCompare 写出两侧库名、分表张数和列级差异。一致的对象不展开。
func ExplainCompare(leftLabel, rightLabel string, buckets []ShardBucket, items []TableSchemaDiff) string {
	var b strings.Builder
	fmt.Fprintf(&b, "比较库：%s 对 %s\n", leftLabel, rightLabel)
	match, differ, leftOnly, rightOnly := 0, 0, 0, 0
	for _, it := range items {
		switch it.Status {
		case "match":
			match++
		case "differ":
			differ++
		case "left_only":
			leftOnly++
		case "right_only":
			rightOnly++
		}
	}
	fmt.Fprintf(&b, "一致 %d，差异 %d，仅源 %d，仅目标 %d\n", match, differ, leftOnly, rightOnly)
	for _, bucket := range buckets {
		if !bucket.Grouped || len(bucket.Left) == 0 || len(bucket.Right) == 0 {
			continue
		}
		if len(bucket.Left) == len(bucket.Right) {
			continue
		}
		fmt.Fprintf(&b, "分表 %s：%s %d 张，%s %d 张。张数不同，按同一前缀比较，多出的分表不算缺表。\n",
			bucket.Prefix, leftLabel, len(bucket.Left), rightLabel, len(bucket.Right))
	}
	for _, it := range items {
		detail := messageHasIntraDetail(it.Message)
		if it.Status == "match" && !detail {
			continue
		}
		if it.Status != "differ" {
			if strings.TrimSpace(it.Message) == "" {
				continue
			}
			if it.Status == "match" {
				fmt.Fprintf(&b, "%s：%s\n", it.Table, it.Message)
			} else {
				fmt.Fprintf(&b, "%s %s：%s\n", statusLabel(it.Status), it.Table, it.Message)
			}
			continue
		}
		fmt.Fprintf(&b, "差异 %s", it.Table)
		if strings.TrimSpace(it.Message) != "" {
			fmt.Fprintf(&b, "：%s", it.Message)
		}
		b.WriteByte('\n')
		for _, d := range it.Diffs {
			if d.Kind == "uncollected" {
				fmt.Fprintf(&b, "%s\n", d.Message)
				continue
			}
			b.WriteString(FormatDiffLine(d))
			b.WriteByte('\n')
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func statusLabel(status string) string {
	switch status {
	case "left_only":
		return "仅源"
	case "right_only":
		return "仅目标"
	case "differ":
		return "差异"
	default:
		return "一致"
	}
}

// FormatDiffLine 写出一条列、索引或约束差异。列名原样返回，不走脱敏拒绝。
func FormatDiffLine(d SchemaDiffItem) string {
	kind := d.Kind
	switch kind {
	case "column":
		kind = "列"
	case "index":
		kind = "索引"
	case "constraint":
		kind = "约束"
	case "foreign_key":
		kind = "外键"
	}
	left := strings.TrimSpace(d.Left)
	right := strings.TrimSpace(d.Right)
	if left == "" {
		left = "-"
	}
	if right == "" {
		right = "-"
	}
	name := strings.TrimSpace(d.Name)
	if name == "" {
		name = kind
	}
	return fmt.Sprintf("%s %s：左侧 %s，右侧 %s。%s", kind, name, left, right, strings.TrimSpace(d.Message))
}

func messageHasIntraDetail(msg string) bool {
	return strings.Contains(msg, "无法采集") || strings.Contains(msg, "列 ") || strings.Contains(msg, "索引 (") || strings.Contains(msg, "唯一索引")
}

// IntraGroupNote 同一侧首尾分表的列或索引差异。没有具体差异时返回空。
func IntraGroupNote(prefix, sideLabel, minName, maxName string, diffs []SchemaDiffItem) string {
	if minName == "" || maxName == "" || strings.EqualFold(minName, maxName) {
		return ""
	}
	var lines []string
	for _, d := range diffs {
		if d.Kind == "uncollected" {
			continue
		}
		if line := formatIntraDiff(minName, maxName, d); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return fmt.Sprintf("分表 %s 在 %s 内，%s 与 %s 相比：%s", prefix, sideLabel, minName, maxName, strings.Join(lines, "；"))
}

func formatIntraDiff(minName, maxName string, d SchemaDiffItem) string {
	switch d.Kind {
	case "column":
		left := humanColDef(d.Left)
		right := humanColDef(d.Right)
		name := strings.TrimSpace(d.Name)
		if name == "" {
			name = "未命名列"
		}
		if left == "" {
			return fmt.Sprintf("列 %s：仅 %s 有，是 %s", name, maxName, right)
		}
		if right == "" {
			return fmt.Sprintf("列 %s：仅 %s 有，是 %s", name, minName, left)
		}
		return fmt.Sprintf("列 %s：%s 是 %s，%s 是 %s", name, minName, left, maxName, right)
	case "index":
		label := indexIntraLabel(d)
		switch {
		case strings.TrimSpace(d.Left) != "" && strings.TrimSpace(d.Right) == "":
			return fmt.Sprintf("%s：仅 %s 有", label, minName)
		case strings.TrimSpace(d.Right) != "" && strings.TrimSpace(d.Left) == "":
			return fmt.Sprintf("%s：仅 %s 有", label, maxName)
		default:
			return fmt.Sprintf("%s：%s 与 %s 的列清单不同", label, minName, maxName)
		}
	default:
		return ""
	}
}

func humanColDef(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	raw = strings.ReplaceAll(raw, "null=false", "不可空")
	raw = strings.ReplaceAll(raw, "null=true", "可空")
	return strings.Join(strings.Fields(raw), " ")
}

func indexIntraLabel(d SchemaDiffItem) string {
	name := strings.TrimSpace(d.Name)
	if name == "" {
		name = "()"
	}
	if strings.Contains(d.Message, "唯一") {
		return "唯一索引 " + name
	}
	return "索引 " + name
}

// SameDiffShape 比较两次结构差异是否相同。无法采集项不参与。
func SameDiffShape(a, b []SchemaDiffItem) bool {
	return diffShape(a) == diffShape(b)
}

func diffShape(items []SchemaDiffItem) string {
	var parts []string
	for _, d := range items {
		if d.Kind == "uncollected" {
			continue
		}
		parts = append(parts, strings.ToLower(d.Kind)+"|"+strings.ToLower(d.Name)+"|"+d.Left+"|"+d.Right+"|"+d.Message)
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

// ShardFixComment 注明修复 SQL 代表哪一组分表，方向是源到目标。
func ShardFixComment(prefix, leftLabel, rightLabel, rep string, leftN, rightN int) string {
	return fmt.Sprintf("-- 分表组 %s：源 %s %d 张，目标 %s %d 张。以下按代表表 %s 生成，让目标对齐源。不为多出的分表建表或删表。\n",
		prefix, leftLabel, leftN, rightLabel, rightN, rep)
}
