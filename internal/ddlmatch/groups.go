package ddlmatch

import (
	"fmt"
	"slices"
	"strings"
)

const GroupRule = "table-groups-v2"

type groupTargets struct {
	byTable  map[relation][]groupStep
	byKey    map[string]string
	numbered map[relation][]groupStep
}
type mappedStep struct {
	key    string
	target relation
}
type prerequisite struct {
	ords []int
	prod int
}

type groupMapping struct {
	steps         map[int]mappedStep
	problem       string
	details       []string
	prerequisites []prerequisite
}

func shardBase(r relation) (relation, string) {
	table := name(r.table)
	split := strings.LastIndexByte(table, '_')
	if split < 1 || split == len(table)-1 {
		return relation{}, ""
	}
	stem, n := table[:split], table[split+1:]
	if strings.Trim(n, "0123456789") != "" {
		return relation{}, ""
	}
	if len(n) >= 4 && n[:4] >= "1900" && n[:4] <= "2199" {
		return relation{}, ""
	}
	lower := strings.ToLower(stem)
	for _, suffix := range []string{"_", "_bak", "_backup", "_version", "_ver", "_v"} {
		if strings.HasSuffix(lower, suffix) {
			return relation{}, ""
		}
	}
	if table != r.table {
		stem = strings.Replace(r.table, table, stem, 1)
	}
	return relation{r.schema, stem}, n
}

// InspectGroupTargets is negotiated for same-tenant PostgreSQL only. Explicit
// production sharding continues to use the original family comparison.
func InspectGroupTargets(prod []Part, cfg Shards) TableTargets {
	if cfg.Table {
		return InspectTargets(prod, cfg)
	}
	g := &groupTargets{byTable: map[relation][]groupStep{}, byKey: map[string]string{}, numbered: map[relation][]groupStep{}}
	for _, p := range prod {
		step := readStep(p)
		r := step.target
		g.byTable[r] = append(g.byTable[r], step)
		if step.key != "" {
			g.byKey[step.key] = p.Key
		}
		if b, n := shardBase(r); n != "" {
			g.numbered[b] = append(g.numbered[b], step)
		}
	}
	return TableTargets{cfg: cfg, groups: g}
}

func (g *groupTargets) different(parts []Part) bool {
	seen := map[relation]bool{}
	for _, p := range parts {
		if p.Used {
			continue
		}
		r := readStep(p).target
		if r.table == "" || g.byTable[r] == nil {
			return true
		}
		seen[r] = true
	}
	return len(seen) != len(g.byTable)
}

type shardStep struct {
	key  string
	slot int
}
type shardSample struct {
	name relation
	ops  []shardStep
	ords []int
}
type familySample struct {
	members     []*shardSample
	numbers     map[string]bool
	invalid     bool
	unsupported bool
	raw         map[string][]int
}

func (f *familySample) uniform(explicit bool) bool {
	if f.invalid || len(f.members) < 2 && !explicit {
		return false
	}
	first := f.members[0].ops
	if len(first) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, op := range first {
		if op.key == "" || seen[op.key] || len(f.members) == 1 && op.slot > 0 {
			return false
		}
		seen[op.key] = true
	}
	for _, member := range f.members[1:] {
		if !slices.Equal(first, member.ops) {
			return false
		}
	}
	return true
}

func (g *groupTargets) source(parts []Part, src Shards) (Shards, string) {
	families := map[relation]*familySample{}
	var order []relation
	samples := map[relation]*shardSample{}
	present := map[relation]bool{}
	for _, p := range parts {
		st := readStep(p)
		r := st.target
		present[r] = true
		b, n := shardBase(r)
		if n == "" || len(g.byTable[b]) == 0 {
			continue
		}
		f := families[b]
		if f == nil {
			f = &familySample{numbers: map[string]bool{}}
			order = append(order, b)
			families[b] = f
		}
		sample := samples[r]
		if sample == nil {
			canon := strings.TrimLeft(n, "0")
			if f.numbers[canon] {
				f.invalid = true
			}
			f.numbers[canon] = true
			sample = &shardSample{name: r}
			samples[r] = sample
			f.members = append(f.members, sample)
		}
		// Unsupported statements remain physical, including their ordinals.
		// Never use them to establish a strict group equivalence.
		if st.key == "" {
			f.unsupported = true
			continue
		}
		key, slot := st.baseKey(b, n)
		sample.ops = append(sample.ops, shardStep{key, slot})
		sample.ords = append(sample.ords, p.Ord)
		if len(g.numbered[b]) > 0 {
			if f.raw == nil {
				f.raw = map[string][]int{}
			}
			f.raw[st.key] = append(f.raw[st.key], p.Ord)
		}
	}
	if len(order) == 0 {
		return src, ""
	}
	gm := &groupMapping{steps: make(map[int]mappedStep, len(parts))}
	m := &tableMapping{groups: gm, strict: true, inferred: !src.Table}
	var notes []string
	for _, b := range order {
		f := families[b]
		// The source also names the base explicitly. Keep its physical matches.
		if present[b] {
			continue
		}
		explicit := src.Table && src.TablePrefix == name(b.table)+"_"
		if (len(f.members) >= 2 || explicit) && len(g.numbered[b]) > 0 {
			gm.checkTargets(b, g.byTable[b], g.numbered[b], f)
		}
		if src.Table && !explicit || !f.uniform(explicit) {
			m.strict = false
			notes = append(notes, "测试分表依据不足，或前缀、定义、次数及顺序不一致，保留逐条比对")
			continue
		}
		dst := g.byTable[b]
		ops := f.members[0].ops
		m.strict = m.strict && !f.unsupported && len(dst) == len(ops)
		for j, op := range ops {
			key := g.byKey[op.key]
			if j >= len(dst) || dst[j].key != op.key {
				m.strict = false
			}
			if key == "" {
				// An unsupported or absent production operation cannot
				// consume even a byte-identical physical shard statement.
				key = "\x00" + op.key
			}
			for _, member := range f.members {
				gm.steps[member.ords[j]] = mappedStep{key, b}
			}
		}
		for _, member := range f.members {
			m.from = append(m.from, member.name.String())
		}
		notes = append(notes, fmt.Sprintf("测试 %d 张分表 → 生产 1 张基础表 %s，请核对表名。仅执行生产原文", len(f.members), b))
		gm.checkDependencies(dst, f)
	}
	if len(gm.steps) == 0 && gm.problem == "" {
		return src, strings.Join(notes, "。")
	}
	m.warning = strings.Join(notes, "。")
	src.mapping = m
	return src, ""
}

// indexShape is used only to explain name differences, never for scoring.
func indexShape(step groupStep) string {
	if step.index == 0 || step.key == "" {
		return ""
	}
	return strings.Join(step.tokens[:step.index], "\x00") + "\x00\x00" + strings.Join(step.tokens[step.index+1:], "\x00")
}

// Check dependencies before exact scoring. A column added on a base table
// does not establish its existence on a numbered table.
func (m *groupMapping) checkTargets(base relation, dst, numbered []groupStep, f *familySample) {
	added := addedOrdinals(dst)
	for _, st := range numbered {
		for _, col := range st.refs {
			n := added[col]
			if n == 0 {
				continue
			}
			if m.problem == "" {
				m.problem = fmt.Sprintf("第 %d 条%s与新增列指向不同表", st.ord, st.action())
			}
			m.details = append(m.details, fmt.Sprintf("第 %d 条在 %s 新增列 %s，第 %d 条%s指向 %s，请核对目标。原 SQL 保持不变", n, base, col, st.ord, st.action(), st.target))
			// Even a non-uniform group cannot use an exact match to
			// consume the conflicting physical index or comment.
			for _, ord := range f.raw[st.key] {
				m.steps[ord] = mappedStep{key: fmt.Sprintf("\x00conflict%d", ord), target: st.target}
			}
			break
		}
	}
}

func addedOrdinals(dst []groupStep) map[string]int {
	adds := map[string]int{}
	for _, st := range dst {
		for _, col := range st.adds {
			adds[col] = st.ord
		}
	}
	return adds
}

func (m *groupMapping) checkDependencies(dst []groupStep, f *familySample) {
	adds := addedOrdinals(dst)
	tested := map[string]int{}
	indexes := map[string]string{}
	for j, op := range f.members[0].ops {
		step := readStep(Part{Key: op.key})
		for _, col := range step.adds {
			tested[col] = j
		}
		if shape := indexShape(step); shape != "" {
			indexes[shape] = step.key
		}
	}
	for _, st := range dst {
		for _, col := range st.refs {
			n := adds[col]
			if n > st.ord && m.problem == "" {
				m.problem = fmt.Sprintf("第 %d 条%s在第 %d 条新增列之前，请核对执行顺序", st.ord, st.action(), n)
			}
			if j, required := tested[col]; required && n == 0 {
				dep := prerequisite{prod: st.ord}
				for _, member := range f.members {
					dep.ords = append(dep.ords, member.ords[j])
				}
				m.prerequisites = append(m.prerequisites, dep)
			}
		}
		if key := indexes[indexShape(st)]; key != "" && key != st.key {
			m.details = append(m.details, fmt.Sprintf("生产第 %d 条索引名与分表样本推导的名称不一致，请核对索引名", st.ord))
		}
	}
}

// MissingPrerequisite returns the first production ordinal missing
// evidence for a column that was introduced in the same test group.
func (s Shards) MissingPrerequisite(missing func(int) bool) int {
	if s.Rule() == GroupRule {
		for _, dep := range s.mapping.groups.prerequisites {
			if slices.ContainsFunc(dep.ords, missing) {
				return dep.prod
			}
		}
	}
	return 0
}

// Check earlier batches only after per-target availability has been resolved.
func (s Shards) GroupProblem(parts []Part) string {
	if s.Rule() != GroupRule {
		return ""
	}
	if problem := s.mapping.groups.problem; problem != "" {
		return problem
	}
	if prod := s.MissingPrerequisite(func(ord int) bool { return ord <= 0 || ord > len(parts) || !parts[ord-1].Used }); prod != 0 {
		return fmt.Sprintf("第 %d 条依赖的新增列未在本批提交，且缺少完整发布记录，请核对前置变更", prod)
	}
	return ""
}

func (g *groupMapping) complete(test, prod []Part, hits []Hit) bool {
	if len(prod) == 0 || g.problem != "" {
		return false
	}
	taken := map[int]bool{}
	plain := map[relation]int{}
	last := map[relation]int{}
	for _, h := range hits {
		if h.Test < 1 || h.Test > len(test) || h.Prod < 1 || h.Prod > len(prod) || taken[h.Test] {
			return false
		}
		p := test[h.Test-1]
		if p.Used || p.Ord != h.Test || prod[h.Prod-1].Ord != h.Prod {
			return false
		}
		key := p.Key
		if v, ok := g.steps[p.Ord]; ok {
			key = v.key
		} else {
			// Unmapped operations still need exact, ordered evidence.
			r := readStep(p).target
			if plain[r] >= p.Ord || last[r] >= h.Prod {
				return false
			}
			plain[r], last[r] = p.Ord, h.Prod
		}
		if key != prod[h.Prod-1].Key {
			return false
		}
		taken[h.Test] = true

	}
	for ord := range g.steps {
		if !taken[ord] {
			return false
		}
	}
	// Other selected sources can cover independent production tables.
	// The caller also requires the combined analysis to have no extra SQL.
	return len(taken) > 0
}
