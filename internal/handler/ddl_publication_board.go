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
}
