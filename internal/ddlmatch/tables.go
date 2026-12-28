package ddlmatch

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// TableRule is negotiated by the local picker. The comparison never changes
// the submitted SQL, execution targets or persisted shard configuration.
const (
	TableRule = "table-family-v1"
	BaseRule  = "table-base-v1"
)

type tableMapping struct {
	groups   *groupMapping
	base     string
	from     []string
	inferred bool
	strict   bool
	warning  string
}

type tableSet struct {
	schema  string
	names   []string
	steps   map[string][]string
	uniform bool
}

var numberedTable = regexp.MustCompile("^(.+_)([0-9]+)$")

func identifier(token string) bool {
	if token == "" {
		return false
	}
	if token[0] == '"' || token[0] == '`' {
		return len(token) > 2 && token[len(token)-1] == token[0]
	}
	return token[0] == '_' || token[0] >= 'a' && token[0] <= 'z' || token[0] >= 'A' && token[0] <= 'Z' || token[0] >= 128
}

// Accept a single operated table per statement for new inferences. Do not
// infer relationships for qualified paths with extra components or aliases.
func tableStep(p Part) (schema, table, key string, ok bool) {
	t := strings.Split(p.Key, "\x00")
	i := locate(t)
	if i < 0 || !identifier(t[i]) {
		return
	}
	start := i
	if i >= 2 && t[i-1] == "." {
		if !identifier(t[i-2]) {
			return
		}
		schema = t[i-2] + "."
		start -= 2
	}
	switch {
	case start == 2 && t[0] == "ALTER" && t[1] == "TABLE" && len(t) > i+4 && t[i+1] == "ADD" && t[i+2] == "COLUMN":
		depth := 0
		for _, tok := range t[i+3:] {
			switch tok {
			case "(":
				depth++
			case ")":
				depth--
			case ",":
				if depth == 0 {
					return
				}
			}
			if depth < 0 {
				return
			}
		}
		if depth != 0 {
			return
		}
	case start == 3 && t[0] == "COMMENT" && t[1] == "ON" && t[2] == "COLUMN" && len(t) == i+5 && t[i+1] == "." && identifier(t[i+2]) && t[i+3] == "IS":
	default:
		return
	}
	table = t[i]
	t[i] = "{table}"
	return schema, table, strings.Join(t, "\x00"), true
}

func inspectTables(parts []Part) *tableSet {
	if len(parts) == 0 {
		return nil
	}
	set := &tableSet{steps: map[string][]string{}, uniform: true}
	seen := map[[2]string]bool{}
	for _, p := range parts {
		schema, table, key, ok := tableStep(p)
		if !ok || len(set.names) > 0 && set.schema != schema {
			return nil
		}
		set.schema = schema
		if set.steps[table] == nil {
			set.names = append(set.names, table)
		}
		pair := [2]string{table, key}
		if seen[pair] {
			set.uniform = false
		}
		seen[pair] = true
		set.steps[table] = append(set.steps[table], key)
	}
	for _, table := range set.names[1:] {
		if !slices.Equal(set.steps[table], set.steps[set.names[0]]) {
			set.uniform = false
			break
		}
	}
	return set
}

func (s *tableSet) family() (prefix, base string) {
	for i, table := range s.names {
		v := name(table)
		m := numberedTable.FindStringSubmatch(v)
		if m == nil {
			return "", ""
		}
		if len(m[2]) == 4 && m[2] >= "1900" && m[2] <= "2199" {
			return "", ""
		}
		stem := strings.TrimSuffix(m[1], "_")
		lower := strings.ToLower(stem)
		if strings.HasSuffix(stem, "_") || strings.HasSuffix(lower, "_bak") || strings.HasSuffix(lower, "_backup") {
			return "", ""
		}
		candidate := strings.Replace(table, v, stem, 1)
		if i > 0 && (prefix != m[1] || base != candidate) {
			return "", ""
		}
		prefix, base = m[1], candidate
	}
	return
}

// TableTargets inspects the production list once per request. Always fall
// back to the existing exact path when the evidence is ambiguous.
type TableTargets struct {
	groups       *groupTargets
	set          *tableSet
	cfg          Shards
	prefix, base string
}

func InspectTargets(prod []Part, cfg Shards) TableTargets {
	dst := TableTargets{set: inspectTables(prod), cfg: cfg}
	if dst.set != nil {
		dst.prefix, dst.base = dst.set.family()
	}
	return dst
}

func (dst TableTargets) Source(parts []Part, src Shards) (Shards, string) {
	if dst.groups != nil {
		return dst.groups.source(parts, src)
	}
	d := dst.set
	if d == nil {
		return src, ""
	}
	s := inspectTables(parts)
	if s == nil {
		return src, ""
	}
	prefix, base := s.family()
	if prefix == "" {
		return src, ""
	}
	if src.Table && src.TablePrefix != prefix || s.schema != d.schema {
		return src, "测试与生产的 schema 或分表前缀不一致，请核对表名"
	}
	m := &tableMapping{from: s.names, inferred: !src.Table}
	same := s.uniform && d.uniform && slices.Equal(s.steps[s.names[0]], d.steps[d.names[0]])
	switch {
	case dst.cfg.Table && dst.cfg.TablePrefix == prefix && dst.prefix == prefix && dst.base == base:
		if !src.Table && len(s.names) == 1 && (len(d.names) < 2 || !slices.Contains(d.names, s.names[0]) || !same) {
			return src, "单张测试分表缺少同名样本或各表操作不一致，请核对分表范围"
		}
		if len(s.names) == 1 && len(d.names) < 2 {
			return src, ""
		}
		m.warning = fmt.Sprintf("测试 %d 张分表 → 生产 %d 张分表，请核对本次提交范围", len(s.names), len(d.names))
		if !d.uniform || !s.uniform {
			m.warning += "。各表操作内容、次数或顺序不一致，请逐表核对"
		}
	case !dst.cfg.Table && len(d.names) == 1 && d.names[0] == base:
		if !s.uniform || !d.uniform || len(s.names) < 2 && !src.Table {
			return src, "测试分表依据不足，或各表操作、顺序及次数不一致，无法核对生产基础表"
		}
		m.base = base
		m.strict = same
		m.warning = fmt.Sprintf("测试 %d 张分表 → 生产 1 张基础表 %s%s，请核对表名。仅执行生产原文", len(s.names), d.schema, base)
	default:
		return src, ""
	}
	src.mapping = m
	src.Table = true
	src.TablePrefix = prefix
	return src, ""
}

func (s Shards) Mapped() bool         { return s.mapping != nil }
func (s Shards) ToBase() bool         { return s.Mapped() && (s.mapping.base != "" || s.mapping.groups != nil) }
func (s Shards) EquivalentBase() bool { return s.ToBase() && s.mapping.strict }
func (s Shards) TableHint(summary bool) string {
	if !s.Mapped() {
		return ""
	}
	hint := s.mapping.warning
	if !summary && len(s.mapping.from) > 0 {
		if s.mapping.inferred {
			hint += "。按测试原文识别分表"
		}
		limit := min(8, len(s.mapping.from))
		hint += "。测试表 " + strings.Join(s.mapping.from[:limit], "、")
		if len(s.mapping.from) > limit {
			hint += " 等"
		}
	}
	return hint
}

// Compare all physical targets, including the schema. The picker should not
// replace a filled production list with a different test table list.
func (dst TableTargets) DifferentTables(parts []Part) bool {
	if dst.groups != nil {
		return dst.groups.different(parts)
	}
	if dst.set == nil {
		return false
	}
	seen := map[string]bool{}
	for _, p := range parts {
		if p.Used {
			continue
		}
		tokens := strings.Split(p.Key, "\x00")
		i := locate(tokens)
		if i < 0 {
			continue
		}
		schema := ""
		if i >= 2 && tokens[i-1] == "." {
			schema = tokens[i-2] + "."
		}
		if dst.set.schema != schema || dst.set.steps[tokens[i]] == nil {
			return true
		}
		seen[tokens[i]] = true
	}
	return len(seen) > 0 && len(seen) != len(dst.set.names)
}

// A strict database-family inference needs a complete ordered match on
// every table. Pairing by original ordinals also protects against stale or
// truncated snapshots and against reusing just one of the source shards.
func (s Shards) CompleteBaseHits(test, prod []Part, hits []Hit) bool {
	if s.Rule() == GroupRule {
		return s.EquivalentBase() && s.mapping.groups.complete(test, prod, hits)
	}
	if !s.EquivalentBase() || len(hits) != len(test) || len(prod) == 0 || len(test) != len(prod)*len(s.mapping.from) {
		return false
	}
	positions := make([]int, len(test))
	for _, hit := range hits {
		if hit.Test < 1 || hit.Test > len(test) || hit.Prod < 1 || hit.Prod > len(prod) || positions[hit.Test-1] != 0 {
			return false
		}
		positions[hit.Test-1] = hit.Prod
	}
	next := map[string]int{}
	for i, p := range test {
		if p.Used || positions[i] == 0 {
			return false
		}
		schema, table, key, ok := tableStep(p)
		ds, dt, dk, valid := tableStep(prod[positions[i]-1])
		next[table]++
		if !ok || !valid || schema != ds || dt != s.mapping.base || key != dk || next[table] != positions[i] {
			return false
		}
	}
	for _, name := range s.mapping.from {
		if next[name] != len(prod) {
			return false
		}
	}
	return true
}

func (s Shards) Rule() string {
	if s.Mapped() && s.mapping.groups != nil {
		return GroupRule
	}
	if s.ToBase() {
		return BaseRule
	}
	if s.Mapped() {
		return TableRule
	}
	return ""
}
