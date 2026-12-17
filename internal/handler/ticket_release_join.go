package handler

import (
	"encoding/json"
	"sort"
	"strings"

	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"auto-dba/internal/ticketver"
)

// releaseGroup 是版本页的一行。tests 按创建时间从早到晚。单张对上时只有一张测试单。
type releaseGroup struct {
	explicit, confirmed bool
	tests               []releaseSide
	prods               []releaseSide
	sha                 string
	sql                 string
}

func (g releaseGroup) prodPtrs() []*releaseSide {
	out := make([]*releaseSide, len(g.prods))
	for i := range g.prods {
		out[i] = &g.prods[i]
	}
	return out
}

// assembleReleaseGroups 先做单张对照，再把没对上的测试单按目标和服务组拼接。
// 单张已经对上的测试单、未执行的测试单不参与拼接。创建者不参与分组。
func assembleReleaseGroups(rows []releaseSide) []releaseGroup {
	consumed := make([]bool, len(rows))
	matchedProd := make([]bool, len(rows))
	type placed struct {
		at int
		g  releaseGroup
	}
	var out []placed
	seen := map[string]struct{}{}
	for i := range rows {
		t := rows[i]
		if !executedTest(t) {
			continue
		}
		if _, ok := seen[t.sha]; ok {
			consumed[i] = true
			continue
		}
		seen[t.sha] = struct{}{}
		var prodIdx []int
		for j := range rows {
			p := rows[j]
			if p.group == ticketenv.CodeProd && p.sha == t.sha && p.engine == t.engine {
				prodIdx = append(prodIdx, j)
			}
		}
		if len(prodIdx) == 0 {
			continue
		}
		consumed[i] = true
		prods := make([]releaseSide, 0, len(prodIdx))
		for _, j := range prodIdx {
			matchedProd[j] = true
			prods = append(prods, rows[j])
		}
		out = append(out, placed{at: i, g: releaseGroup{
			tests: []releaseSide{t}, prods: prods, sha: t.sha, sql: t.issue.SQLContent,
		}})
	}

	type pool struct {
		tests []int
		prods []int
	}
	pools := map[string]*pool{}
	touch := func(key string) *pool {
		if p, ok := pools[key]; ok {
			return p
		}
		p := &pool{}
		pools[key] = p
		return p
	}
	for i := range rows {
		if executedTest(rows[i]) && !consumed[i] {
			touch(releaseJoinKey(rows[i])).tests = append(touch(releaseJoinKey(rows[i])).tests, i)
		}
		if rows[i].group == ticketenv.CodeProd && rows[i].sha != "" && !matchedProd[i] {
			touch(releaseJoinKey(rows[i])).prods = append(touch(releaseJoinKey(rows[i])).prods, i)
		}
	}

	type prodRef struct {
		key string
		idx int
	}
	var prodRefs []prodRef
	sortedTests := map[string][]int{}
	type window struct {
		start int
		end   int
		sha   string
	}
	windows := map[string][]window{}
	for key, p := range pools {
		ids := append([]int(nil), p.tests...)
		sort.Slice(ids, func(a, b int) bool {
			return earlierRelease(rows[ids[a]], rows[ids[b]])
		})
		sortedTests[key] = ids
		for _, idx := range p.prods {
			prodRefs = append(prodRefs, prodRef{key: key, idx: idx})
		}
		var wins []window
		for s := 0; s < len(ids); s++ {
			for e := s + 1; e < len(ids); e++ {
				parts := make([]releaseSide, 0, e-s+1)
				for k := s; k <= e; k++ {
					parts = append(parts, rows[ids[k]])
				}
				sha := joinedLogicalSHA(parts)
				if sha == "" {
					continue
				}
				wins = append(wins, window{start: s, end: e, sha: sha})
			}
		}
		windows[key] = wins
	}
	sort.Slice(prodRefs, func(a, b int) bool {
		return earlierRelease(rows[prodRefs[a].idx], rows[prodRefs[b].idx])
	})

	stitchedTest := map[int]bool{}
	stitchedProd := map[int]bool{}
	for _, pr := range prodRefs {
		if stitchedProd[pr.idx] {
			continue
		}
		prod := rows[pr.idx]
		ids := sortedTests[pr.key]
		var hit *window
		for i := range windows[pr.key] {
			w := &windows[pr.key][i]
			if w.sha != prod.sha {
				continue
			}
			blocked := false
			for k := w.start; k <= w.end; k++ {
				if stitchedTest[ids[k]] {
					blocked = true
					break
				}
			}
			if blocked {
				continue
			}
			hit = w
			break
		}
		if hit == nil {
			continue
		}
		var tests []releaseSide
		firstAt := -1
		for k := hit.start; k <= hit.end; k++ {
			id := ids[k]
			stitchedTest[id] = true
			tests = append(tests, rows[id])
			if firstAt < 0 || id < firstAt {
				firstAt = id
			}
		}
		var prodIdx []int
		for j := range rows {
			p := rows[j]
			if p.group != ticketenv.CodeProd || p.engine != prod.engine || p.sha != prod.sha || p.sha == "" {
				continue
			}
			if matchedProd[j] || stitchedProd[j] {
				continue
			}
			prodIdx = append(prodIdx, j)
			stitchedProd[j] = true
		}
		sort.Slice(prodIdx, func(a, b int) bool {
			return earlierRelease(rows[prodIdx[a]], rows[prodIdx[b]])
		})
		prods := make([]releaseSide, 0, len(prodIdx))
		for _, j := range prodIdx {
			prods = append(prods, rows[j])
		}
		out = append(out, placed{at: firstAt, g: releaseGroup{
			tests: tests, prods: prods, sha: prod.sha, sql: joinedSQL(tests),
		}})
	}

	for _, ids := range sortedTests {
		for _, id := range ids {
			if stitchedTest[id] {
				continue
			}
			t := rows[id]
			out = append(out, placed{at: id, g: releaseGroup{
				tests: []releaseSide{t}, sha: t.sha, sql: t.issue.SQLContent,
			}})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at < out[j].at })
	groups := make([]releaseGroup, 0, len(out))
	for _, p := range out {
		groups = append(groups, p.g)
	}
	return groups
}

func executedTest(s releaseSide) bool {
	return s.group == ticketenv.CodeTest && s.issue.Status == store.StatusExecuted && s.sha != ""
}

func earlierRelease(a, b releaseSide) bool {
	if a.issue.CreatedAt != b.issue.CreatedAt {
		return a.issue.CreatedAt < b.issue.CreatedAt
	}
	return a.issue.TicketNo < b.issue.TicketNo
}

// releaseJoinKey 用引擎、目标和同一组服务把候选放在一起。都没有服务时服务段为空。
func releaseJoinKey(s releaseSide) string {
	return s.engine + "\x00" + releaseTargetKey(s.issue) + "\x00" + ddlsvc.NormalizeServiceSet(s.issue.BizServiceID)
}

func releaseTargetKey(it store.ReleaseDDL) string {
	var extra struct {
		ShardDB          bool   `json:"shard_db"`
		ShardDBPrefix    string `json:"shard_db_prefix"`
		ShardTable       bool   `json:"shard_table"`
		ShardTablePrefix string `json:"shard_table_prefix"`
	}
	_ = json.Unmarshal([]byte(strings.TrimSpace(it.NeedRollback)), &extra)
	dbPrefix := strings.ToLower(strings.TrimSpace(extra.ShardDBPrefix))
	tablePrefix := strings.ToLower(strings.TrimSpace(extra.ShardTablePrefix))
	shardDB := extra.ShardDB && dbPrefix != ""
	shardTable := extra.ShardTable && tablePrefix != ""
	if shardDB || shardTable {
		if !shardDB {
			dbPrefix = ""
		}
		if !shardTable {
			tablePrefix = ""
		}
		return "p\x00" + dbPrefix + "\x00" + tablePrefix
	}
	return "d\x00" + strings.ToLower(strings.TrimSpace(it.DBName))
}

func joinedSQL(tests []releaseSide) string {
	parts := make([]string, 0, len(tests))
	for _, t := range tests {
		parts = append(parts, t.issue.SQLContent)
	}
	return strings.Join(parts, "\n")
}

func joinedLogicalSHA(tests []releaseSide) string {
	if len(tests) == 0 {
		return ""
	}
	return ticketver.LogicalSHA(store.IssueTypeDDL, joinedSQL(tests), tests[0].issue.NeedRollback)
}

func groupRep(g releaseGroup) releaseSide {
	rep := g.tests[0]
	rep.sha = g.sha
	rep.issue.SQLContent = g.sql
	for _, t := range g.tests {
		if t.issue.CurrentVersionNo != 0 {
			rep.issue.CurrentVersionNo = t.issue.CurrentVersionNo
			break
		}
	}
	return rep
}

func testTicketRefs(tests []releaseSide) []prodTicket {
	out := make([]prodTicket, 0, len(tests))
	for _, t := range tests {
		if strings.TrimSpace(t.issue.TicketNo) == "" {
			continue
		}
		out = append(out, prodTicket{TicketNo: t.issue.TicketNo, TicketID: t.issue.ID})
	}
	return out
}

func distinctSubmitters(tests []releaseSide) string {
	seen := map[string]struct{}{}
	var names []string
	for _, t := range tests {
		name := strings.TrimSpace(t.issue.Submitter)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		names = append(names, name)
	}
	return strings.Join(names, "、")
}

func groupHasTicket(g releaseGroup, ticketNo string) bool {
	ticketNo = strings.TrimSpace(ticketNo)
	if ticketNo == "" {
		return false
	}
	for _, t := range g.tests {
		if strings.EqualFold(t.issue.TicketNo, ticketNo) {
			return true
		}
	}
	for _, p := range g.prods {
		if strings.EqualFold(p.issue.TicketNo, ticketNo) {
			return true
		}
	}
	return false
}
