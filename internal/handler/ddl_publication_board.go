package handler

import (
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"auto-dba/internal/ticketver"
	"slices"
)

// Each test has its own progress, even when a release contains several tests.
func (b *boardIndex) publicationGroups(rows []releaseSide, events []store.DDLEvent) ([]boardGroup, []releaseSide) {
	index := map[string]int{}
	var groups []boardGroup
	used := map[string]bool{}
	for _, e := range events {
		if e.Kind != store.PublicationKind || e.Publication == nil {
			continue
		}
		if e.Publication.SourceTenantID != "" {
			p, ok := b.byID[e.ProdID]
			if !ok || p.issue.TenantID != e.TenantID || used[e.ProdID] {
				continue
			}
			// The representative and all visible members are production tickets in
			// the destination tenant, even when this is a platform-wide board.
			key := releaseHash([]string{e.TenantID, e.Publication.SourceTenantID, e.TestID, e.Publication.TestHash})
			i, exists := index[key]
			if !exists {
				i = len(groups)
				index[key] = i
				groups = append(groups, boardGroup{method: referenceMethod, releaseGroup: releaseGroup{tests: []releaseSide{p}, sha: p.sha, explicit: true, confirmed: true}})
			}
			g := &groups[i]
			g.links = append(g.links, e)
			g.prods = append(g.prods, p)
			used[e.ProdID] = true
			if p.group != ticketenv.CodeProd || e.Publication.SourceTenantID == e.TenantID {
				g.flag("引用工单环境或归属已变化")
			}
			continue
		}
		test, ok := b.byID[e.TestID]
		if !ok || test.issue.TenantID != e.TenantID {
			continue
		}
		i, exists := index[e.TestID]
		if !exists {
			i = len(groups)
			index[e.TestID] = i
			groups = append(groups, boardGroup{method: "关联测试工单", releaseGroup: releaseGroup{tests: []releaseSide{test}, sha: test.sha, explicit: true, confirmed: true}})
			used[e.TestID] = true
		}
		g := &groups[i]
		p, ok := b.byID[e.ProdID]
		if !ok || p.issue.TenantID != e.TenantID {
			g.flag("关联生产单已不可用")
			continue
		}
		if test.fingerprint != e.Publication.TestHash || test.group != ticketenv.CodeTest || p.group != ticketenv.CodeProd || !executedTest(test) {
			g.flag("测试版本或工单环境已变化")
		}
		g.links = append(g.links, e)
		g.prods = append(g.prods, p)
		used[e.ProdID] = true
	}
	return groups, slices.DeleteFunc(rows, func(s releaseSide) bool { return used[s.issue.ID] })
}

func (r *releaseRow) publicationProgress(g boardGroup, e *boardEvidence) {
	if len(g.links) == 0 {
		return
	}
	r.ProdDone = 0
	for i := range r.Databases {
		d := &r.Databases[i]
		d.Total = g.links[0].Publication.Total
		done := map[int]bool{}
		for j, link := range g.links {
			if !slices.Contains(link.Targets, d.RegisteredID) {
				continue
			}
			p := g.prods[j]
			_, hit := e.exec[p.issue.ID][landKey(d.InstanceID, d.DBName)]
			if !hit && !e.revisions[[4]string{p.issue.ID, d.InstanceID, d.DBName, p.sha}] {
				continue
			}
			for _, n := range link.Publication.Ordinals {
				done[n] = true
			}
		}
		d.Done = len(done)
		d.Landed = d.Total > 0 && d.Done == d.Total
		if d.Landed {
			r.ProdDone++
		} else if d.Done > 0 && d.Blocked == "已有成功工单，请核对逐库记录" {
			d.Blocked = ""
		}
		r.StatementDone += d.Done
		r.StatementTotal += d.Total
	}
	r.Conclusion = ticketver.ReleaseConclusion(true, r.ProdDone, r.ProdScope, false)
	r.applyPublicationPlan(g)
}

type publicationProgressSummary struct {
	Done           int `json:"done"`
	Total          int `json:"total"`
	Envs           int `json:"envs"`
	StatementDone  int `json:"statement_done"`
	StatementTotal int `json:"statement_total"`
	Added          int `json:"added,omitempty"`
}

// Count the plan separately so the full inventory and its landing evidence
// remain available for audit and for the original per-database actions.
func (r *releaseRow) applyPublicationPlan(g boardGroup) {
	var latest *store.PublicationScope
	for _, e := range g.links {
		if e.Publication.ReleaseScope != nil {
			latest = e.Publication.ReleaseScope
		}
	}
	if latest == nil {
		return
	}
	total := g.links[0].Publication.Total
	hash := g.tests[0].fingerprint
	if g.method == referenceMethod {
		hash = g.links[0].Publication.TestHash
	}
	trail, ok := replayScope(g.links, g.prods, hash, total)
	if !ok {
		r.Review = true
		r.Reasons = append(r.Reasons, "生产范围确认记录或关联版本已变化，请核实")
		return
	}
	if !trail.subset {
		return
	}
	matched := map[string]bool{}
	for _, d := range latest.Matched {
		matched[d.ID] = true
	}
	plan := &publicationProgressSummary{Total: len(trail.planned), StatementTotal: total * len(trail.planned)}
	envs := map[string]bool{}
	seen := map[string]bool{}
	for _, d := range r.Databases {
		id := d.RegisteredID
		if !trail.planned[id] {
			if !matched[id] {
				plan.Added++
			}
			continue
		}
		if original, exists := trail.frozen[id]; exists && !sameRegistration(original, store.PublicationTarget{ID: id, Instance: d.InstanceID, DB: d.DBName, Env: d.Env}) {
			ok = false
		}
		if seen[id] {
			ok = false
		}
		seen[id] = true
		envs[d.Env] = true
		plan.StatementDone += d.Done
		if d.Landed {
			plan.Done++
		}
	}
	if !ok || plan.Total == 0 || len(seen) != plan.Total {
		r.Review = true
		r.Reasons = append(r.Reasons, "已确认的生产库缺失或归属已变化，请核实原发布范围")
		return
	}
	for i, d := range r.Databases {
		r.Databases[i].OutsidePlan = !trail.planned[d.RegisteredID]
	}
	plan.Envs = len(envs)
	r.Plan = plan
}

const referenceMethod = "已引用跨租户测试单"

func referenceBoardScope(g boardGroup, targets []releaseTarget) ([]prodDB, string) {
	latest := g.links[len(g.links)-1]
	s := latest.Publication.ReleaseScope
	const problem = "引用时的生产范围缺失或登记信息已变化"
	if s == nil {
		return nil, problem
	}
	var out []prodDB
	for _, d := range targets {
		if d.Tenant != latest.TenantID || d.Engine != g.tests[0].engine {
			continue
		}
		if slices.ContainsFunc(s.Matched, func(t store.PublicationTarget) bool {
			return sameRegistration(t, store.PublicationTarget{ID: d.ID, Instance: d.Instance, DB: d.DB, Env: d.Env})
		}) {
			out = append(out, prodDB{InstanceID: d.Instance, InstName: d.Name, DBName: d.DB})
		}
	}
	if len(out) == 0 || len(out) != len(s.Matched) {
		return out, problem
	}
	return out, ""
}
