package ddlmatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type Shards struct {
	mapping     *tableMapping // transient, never accepted from request JSON
	DB          bool          `json:"shard_db"`
	Table       bool          `json:"shard_table"`
	DBPrefix    string        `json:"shard_db_prefix"`
	TablePrefix string        `json:"shard_table_prefix"`
}

func Config(raw string) Shards { var s Shards; _ = json.Unmarshal([]byte(raw), &s); return s }

type Analysis struct {
	Minimum                                      int
	Hints                                        []string
	Tests, Production, Matched, TestSQL, ProdSQL int
	Extra, Remaining, Warnings                   []string
	Hits                                         map[string][]Hit
}
type unit struct {
	key, table string
	parts      []Part
	seen       map[string]bool
}

var suffix = regexp.MustCompile("^(.+?)([0-9]+)$")

func name(s string) string { return strings.Trim(s, "\"`") }
func number(s, prefix string) string {
	if prefix == "" || !strings.HasPrefix(name(s), prefix) {
		return ""
	}
	n := strings.TrimPrefix(name(s), prefix)
	if n == "" || strings.Trim(n, "0123456789") != "" {
		return ""
	}
	return n
}

// Locate only the operated table. Never rewrite literals, column names or arbitrary numeric suffixes.
func locate(t []string) int {
	if len(t) < 3 {
		return -1
	}
	i := -1
	switch {
	case t[1] == "TABLE" && (t[0] == "ALTER" || t[0] == "CREATE" || t[0] == "DROP"):
		i = 2
	case t[0] == "COMMENT" && t[1] == "ON" && (t[2] == "COLUMN" || t[2] == "TABLE"):
		i = 3
	case t[0] == "CREATE" && (t[1] == "INDEX" || t[1] == "UNIQUE"):
		if n := slices.Index(t, "ON"); n > 0 {
			i = n + 1
		}
	}
	if i < 0 {
		return -1
	}
	for i < len(t) && (t[i] == "IF" || t[i] == "NOT" || t[i] == "EXISTS" || strings.EqualFold(t[i], "ONLY")) {
		i++
	}
	if i >= len(t) {
		return -1
	}
	end := i
	for end+2 < len(t) && t[end+1] == "." {
		end += 2
	}
	if t[0] == "COMMENT" && t[2] == "COLUMN" && end > i {
		end -= 2
	}
	return end
}
func Suggest(parts []Part) string {
	counts := map[string]map[string]bool{}
	for _, p := range parts {
		t := strings.Split(p.Key, "\x00")
		i := locate(t)
		if i < 0 {
			continue
		}
		m := suffix.FindStringSubmatch(name(t[i]))
		if m == nil {
			continue
		}
		if counts[m[1]] == nil {
			counts[m[1]] = map[string]bool{}
		}
		counts[m[1]][m[2]] = true
	}
	var result string
	for k, v := range counts {
		if len(v) >= 2 {
			if result != "" {
				return ""
			}
			result = k
		}
	}
	return result
}
func units(parts []Part, s Shards, a *Analysis) []unit {
	var out []unit
	indexes := map[string]int{}
	all := map[string]bool{}
	nums := map[int]bool{}
	// Keep the unconsumed physical ordinals visible, but don't award a
	// partial sample when any member of that logical group was used.
	var group *groupMapping
	var unavailable map[string]bool
	if s.Rule() == GroupRule {
		group = s.mapping.groups
		unavailable = map[string]bool{}
		for _, p := range parts {
			if step, ok := group.steps[p.Ord]; ok && p.Used {
				unavailable[step.key] = true
			}
		}
	}
	for _, p := range parts {
		if p.Used {
			continue
		}
		if group != nil {
			if v, ok := group.steps[p.Ord]; ok {
				if unavailable[v.key] {
					v.key = "\x00used\x00" + v.key
				}
				if j, found := indexes[v.key]; found {
					out[j].parts = append(out[j].parts, p)
				} else {
					indexes[v.key] = len(out)
					out = append(out, unit{key: v.key, table: v.target.String(), parts: []Part{p}})
				}
				continue
			}
		}
		t := strings.Split(p.Key, "\x00")
		i := locate(t)
		table, physical := "", ""
		if i >= 0 {
			if s.DB && i >= 2 && t[i-1] == "." && number(t[i-2], s.DBPrefix) != "" {
				physical = t[i-2] + "."
				t[i-2] = s.DBPrefix + "{db}"
			}
			if n := number(t[i], s.TablePrefix); s.Table && group == nil && n != "" {
				physical += t[i]
				t[i] = s.TablePrefix + "{table}"
				if s.ToBase() {
					t[i] = s.mapping.base
				}
				if v, e := strconv.Atoi(n); e == nil {
					nums[v] = true
				}
				if t[0] == "CREATE" && i >= 2 && slices.Contains(t[:i], "INDEX") {
					j := slices.Index(t, "ON") - 1
					if j > 0 && strings.HasSuffix(name(t[j]), "_"+n) {
						t[j] = strings.TrimSuffix(name(t[j]), n) + "{table}"
					}
				}
			}
			table = strings.Join(t[max(0, i-2):i+1], "")
			if i < 2 || t[i-1] != "." {
				table = t[i]
			}
		}
		key := strings.Join(t, "\x00")
		if physical != "" {
			all[physical] = true
			if j, ok := indexes[key]; ok {
				if !out[j].seen[physical] {
					out[j].parts = append(out[j].parts, p)
					out[j].seen[physical] = true
					continue
				}
				if a != nil {
					a.Warnings = append(a.Warnings, fmt.Sprintf("第 %d 条重复操作 %s", p.Ord, physical))
				}
			}
			indexes[key] = len(out)
		}
		out = append(out, unit{key, table, []Part{p}, map[string]bool{physical: true}})
	}
	if a != nil && s.Table {
		a.Warnings = append(a.Warnings, fmt.Sprintf("识别 %d 个分片目标，仅检查提交范围，实际分表总数未核实", len(all)))
		if len(nums) > 1 {
			lo, hi := int(^uint(0)>>1), 0
			for v := range nums {
				lo = min(lo, v)
				hi = max(hi, v)
			}
			if hi-lo > len(nums)-1 {
				missing := []string{}
				for v := lo; v < hi && len(missing) < 20; v++ {
					if !nums[v] {
						missing = append(missing, strconv.Itoa(v))
					}
				}
				a.Warnings = append(a.Warnings, "分表编号不连续，缺少编号（最多显示 20 个）"+strings.Join(missing, "、"))
			}
		}
		for _, u := range out {
			if len(u.seen) < len(all) && !u.seen[""] {
				a.Warnings = append(a.Warnings, fmt.Sprintf("第 %d 条对应变更仅覆盖 %d/%d 个提交目标，请检查遗漏或结构差异", u.parts[0].Ord, len(u.seen), len(all)))
			}
		}
	}
	return out
}

var risky = regexp.MustCompile("(?i)\\b(drop|truncate|modify|alter\\s+column|change\\s+column)\\b")

func Analyze(src []Source, config map[string]Shards, prod []Part, s Shards) (Analysis, error) {
	a := Analysis{Minimum: 50, Hits: map[string][]Hit{}, ProdSQL: len(prod)}
	dest := units(prod, s, &a)
	a.Production = len(dest)
	avail := map[string][]int{}
	for i, u := range dest {
		avail[u.key] = append(avail[u.key], i)
	}
	taken := map[int]bool{}
	last := map[string]int{}
	changes := map[string][]string{}
	unrelated := false
	mapped := false
	var problem string
	for _, x := range src {
		cfg := sourceConfig(x.Parts, config[x.ID], s)
		if cfg.Table && !config[x.ID].Table {
			a.Warnings = append(a.Warnings, "历史测试单按本次确认的分表前缀 "+cfg.TablePrefix+" 归并，请核对")
		}
		if cfg.Mapped() {
			mapped = true
			a.Warnings = append(a.Warnings, cfg.TableHint(true))
			if cfg.Rule() == GroupRule {
				if problem == "" {
					problem = cfg.GroupProblem(x.Parts)
				}
				a.Warnings = append(a.Warnings, cfg.mapping.groups.details...)
			}
		}
		group := units(x.Parts, cfg, nil)
		a.Tests += len(group)
		for _, u := range group {
			a.TestSQL += len(u.parts)
			if len(src) > 1 {
				for _, st := range Parse(u.parts[0].SQL) {
					if st.Table != "" && st.Object != "" {
						k := st.Table + "." + st.Object
						changes[k] = append(changes[k], st.Action)
					}
				}
			}
			q := avail[u.key]
			if len(q) == 0 {
				part := u.parts[0]
				text := part.SQL
				if part.SummaryOnly {
					text = fmt.Sprintf("第 %d 条测试 SQL（仅显示摘要）", part.Ord)
				}
				if cfg.Rule() == GroupRule && !part.SummaryOnly {
					ords := make([]string, len(u.parts))
					for i, p := range u.parts {
						ords[i] = strconv.Itoa(p.Ord)
					}
					text = "测试第 " + strings.Join(ords, "、") + " 条 · " + text
				}
				a.Remaining = append(a.Remaining, x.ID+" · "+text)
				continue
			}
			j := q[0]
			avail[u.key] = q[1:]
			taken[j] = true
			a.Matched++
			if cfg.Mapped() {
				first := dest[j].parts[0]
				action := "加列"
				if cfg.Rule() == GroupRule {
					step := readStep(first)
					action = step.action()
					if step.index > 0 {
						action = "建索引"
					}
				}
				if strings.HasPrefix(first.Key, "COMMENT\x00") {
					action = "列注释"
				}
				a.Hints = append(a.Hints, fmt.Sprintf("生产 %d 条%s与测试一致（首条序号 %d）", len(dest[j].parts), action, first.Ord))
			}
			if u.table != "" && last[u.table] > j {
				a.Warnings = append(a.Warnings, "同表变更顺序与测试不同，请核对依赖")
			}
			last[u.table] = j
			for k := 0; k < max(len(u.parts), len(dest[j].parts)); k++ {
				a.Hits[x.ID] = append(a.Hits[x.ID], Hit{u.parts[k%len(u.parts)].Ord, dest[j].parts[k%len(dest[j].parts)].Ord})
			}
		}
		unrelated = unrelated || len(a.Hits[x.ID]) == 0
	}
	for j, u := range dest {
		if !taken[j] {
			p := u.parts[0]
			a.Extra = append(a.Extra, fmt.Sprintf("第 %d 条等 %d 条 · %s", p.Ord, len(u.parts), p.SQL))
			if mapped && strings.HasPrefix(p.Key, "COMMENT\x00") {
				a.Hints = append(a.Hints, fmt.Sprintf("生产有 %d 条列注释未匹配，请核对注释内容及目标列", len(u.parts)))
			}
			for _, st := range Parse(p.SQL) {
				k := st.Table + "." + st.Object
				if len(changes[k]) > 1 {
					a.Hints = append(a.Hints, k+" 在测试中多次变更（"+strings.Join(changes[k], " → ")+"），请核对最终定义，不计为已匹配")
				}
			}
			if risky.MatchString(p.SQL) {
				a.Warnings = append(a.Warnings, fmt.Sprintf("第 %d 条含高风险差异，请重点审核", p.Ord))
			}
		}
	}
	if problem != "" {
		return a, errors.New(problem)
	}
	if a.Tests == 0 || a.Matched*2 < a.Tests {
		return a, errors.New("工单关联性低，关联度不足 50%，请核对所选测试工单")
	}
	if unrelated {
		return a, errors.New("请移除完全未匹配的测试工单")
	}
	return a, nil
}

// Never infer a family from a single suffix. Require the explicitly selected
// production prefix as well as a matching series in the historical SQL.
func sourceConfig(parts []Part, test, prod Shards) Shards {
	if !test.Table && prod.Table && prod.TablePrefix != "" && Suggest(parts) == prod.TablePrefix {
		test.Table = true
		test.TablePrefix = prod.TablePrefix
	}
	return test
}

// Build the production index once per preview, independent of history size.
func Scorer(prod []Part, d Shards) func([]Part, Shards) (score, matched, production int) {
	keys := map[string]int{}
	dest := units(prod, d, nil)
	for _, u := range dest {
		keys[u.key]++
	}
	count := len(dest)
	return func(test []Part, s Shards) (int, int, int) {
		a := units(test, sourceConfig(test, s, d), nil)
		if len(a) == 0 {
			return 0, 0, count
		}
		seen := map[string]int{}
		n := 0
		for _, u := range a {
			if keys[u.key] > seen[u.key] {
				seen[u.key]++
				n++
			}
		}
		return n * 100 / len(a), n, count
	}
}

// ReusesPublished reports an extra occurrence of an already consumed test
// statement. Repeated identical statements that are still available count first.
func ReusesPublished(test []Part, src Shards, prod []Part, dst Shards) bool {
	cfg := sourceConfig(test, src, dst)
	remaining := map[string]int{}
	consumed := map[string]bool{}
	for _, u := range units(test, cfg, nil) {
		remaining[u.key]++
	}
	for _, p := range test {
		if !p.Used {
			continue
		}
		p.Used = false
		for _, u := range units([]Part{p}, cfg, nil) {
			consumed[u.key] = true
		}
	}
	for _, u := range units(prod, dst, nil) {
		remaining[u.key]--
		if (remaining[u.key] < 0 || cfg.Mapped()) && consumed[u.key] {
			return true
		}
	}
	return false
}
