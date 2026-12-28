package handler

import (
	"fmt"
	"slices"
	"strings"

	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
)

func (b *releaseBoard) registrationProblem(t store.ReleaseDDL) string {
	key := t.InstanceID + "\x00" + t.DBName
	switch {
	case b.instanceOwners[t.InstanceID] != t.TenantID:
		return "实例不归工单原租户，请核实共享实例或划转记录"
	case b.registered[key] == "":
		return "原租户未找到唯一登记库，请核实库划转或登记变化"
	case b.owners[key] != t.TenantID:
		return "登记库不归工单原租户"
	case t.DatabaseID != "" && t.DatabaseID != b.registered[key]:
		return "同名库登记 ID 已变化，需核对执行时的登记库"
	}
	return ""
}

func (b *releaseBoard) productionProblem(test, r releaseRow) string {
	switch {
	case r.Referenced || r.StatementTotal > 0:
		return "该生产单已有发布来源，不能重复补关联"
	case r.Change != nil:
		return "该生产单已加入变更组"
	case r.Kind != "prod" || len(r.members) != 1:
		return "该生产单已有测试关联或已归组"
	case b.blockedHistory[r.TestTicketID]:
		return "该生产单已有来源或发布占用"
	case r.Engine != test.Engine:
		return "两单数据库引擎不同"
	}
	if msg := b.registrationProblem(r.members[0]); msg != "" {
		return msg
	}
	return "生产目标未全部包含在测试单的登记范围内，请核对各实例与分库"
}

func compareHistorySQL(a, b string) string {
	x, err := ddlmatch.Proof(a)
	y, err2 := ddlmatch.Proof(b)
	if err != nil || err2 != nil || len(x) == 0 || len(y) == 0 {
		return "无法可靠解析，请核对原文"
	}
	if len(x) != len(y) {
		return fmt.Sprintf("语句数量不同，测试 %d 条，生产 %d 条", len(x), len(y))
	}
	for i := range x {
		if x[i].Key != y[i].Key {
			return fmt.Sprintf("第 %d 条语句或顺序不同", i+1)
		}
	}
	return fmt.Sprintf("逐句一致 %d/%d", len(x), len(y))
}

func (item *historyItem) describe(test, r releaseRow, p store.ReleaseDDL) {
	item.sha = r.LogicalSHA
	item.verified = r.ProdDone > 0
	if len(test.members) > 0 {
		src := test.members[0]
		item.equivalent = ddlsvc.NormalizeServiceSet(src.EffectiveServices()) == ddlsvc.NormalizeServiceSet(p.EffectiveServices())
		if ddlsvc.NormalizeServiceSet(src.BizServiceID) != ddlsvc.NormalizeServiceSet(p.BizServiceID) {
			if item.equivalent {
				item.Notes = append(item.Notes, "服务已更正，原归组依据不同")
			} else {
				item.Notes = append(item.Notes, "提交时服务不同")
			}
		}
	}
	if r.independent {
		item.Notes = append(item.Notes, "原单已独立提交，请核实用途")
	}
	if test.unlinked[p.ID] {
		item.Notes = append(item.Notes, "曾手动解除关联")
	}
	if p.CreatedAt < test.TestCreatedAt {
		item.Notes = append(item.Notes, "生产提交早于测试，请核对版本")
	}
}

// Index only server-side evidence. Caller projects hints after checking both
// tickets' visibility. Never infer a release from this advisory match.
type productionIndex map[[3]string][]releaseSide

func productionLeads(rows []releaseSide) productionIndex {
	idx := productionIndex{}
	for _, s := range rows {
		if s.group != ticketenv.CodeProd || s.sha == "" {
			continue
		}
		switch s.issue.Status {
		case store.StatusRejected, store.StatusStopped, store.StatusCanceled:
			continue
		}
		for _, key := range []string{"sha:" + s.sha, "text:" + s.textKey} {
			if key == "text:" {
				continue
			}
			k := [3]string{s.issue.TenantID, s.engine, key}
			idx[k] = append(idx[k], s)
		}
	}
	return idx
}
func (i productionIndex) find(r releaseRow) []string {
	var ids []string
	seen := map[string]bool{}
	for _, key := range []string{"sha:" + r.LogicalSHA, "text:" + r.sqlKey} {
		for _, s := range i[[3]string{r.TenantID, r.Engine, key}] {
			if seen[s.issue.ID] {
				continue
			}
			seen[s.issue.ID] = true
			if s.issue.DBName == r.TestDB && r.ProdScope == 0 || slices.ContainsFunc(r.Databases, func(db releaseDB) bool {
				return coversTarget(s, releaseTarget{Tenant: r.TenantID, Engine: r.Engine, Instance: db.InstanceID, DB: db.DBName})
			}) {
				ids = append(ids, s.issue.ID)
			}
		}
	}
	slices.Sort(ids)
	return ids
}

func (b *releaseBoard) describeHistory(admin bool) {
	visible := map[string]*releaseRow{}
	for j := range b.Data {
		r := &b.Data[j]
		if r.Restricted || r.Removed {
			continue
		}
		for _, p := range r.ProdTickets {
			if !p.Restricted {
				visible[p.TicketID] = r
			}
		}
	}
	for i := range b.Data {
		r := &b.Data[i]
		if r.Kind == "prod" && !r.Restricted {
			switch {
			case r.Referenced || b.blockedHistory[r.TestTicketID]:
				r.HistoryHint = "已有发布来源或占用，请按原关联核对"
			case r.independent:
				r.HistoryHint = "原单已选择独立提交，需在测试单详情核对后补关联"
			default:
				r.HistoryHint = "当前未关联测试单，请核对提交时服务、执行目标和原提交记录"
			}
		}
		if !r.singleExecutedTest() || r.Removed {
			continue
		}
		if len(r.ProdTickets) > 0 {
			if r.Intent == "已废弃" {
				r.HistoryHint = "已废弃的测试单仍有生产记录，请核实实际关联"
			}
			continue
		}
		for _, id := range r.leads {
			p, ok := visible[id]
			if !ok || p.TenantID != r.TenantID {
				continue
			}
			for _, t := range p.members {
				if t.ID != id {
					continue
				}
				item := historyTicket(t)
				item.describe(*r, *p, t)
				if p.Kind != "prod" || p.Referenced || b.blockedHistory[id] {
					item.Notes = append(item.Notes, "已有其他发布来源")
				}
				if r.LogicalSHA != p.LogicalSHA {
					item.Notes = append(item.Notes, "请核对分库规则")
				} else if r.sqlKey != p.sqlKey {
					item.Notes = append(item.Notes, "逻辑摘要相同，原文需核对")
				}
				r.HistoryMatches = append(r.HistoryMatches, strings.Join(append([]string{t.TicketNo, boardTicketStatus(t.Status)}, item.Notes...), " · "))
			}
		}
		switch {
		case len(r.HistoryMatches) > 0:
			r.HistoryHint = "发现 SQL 原文或逻辑摘要相同的生产工单，请先核对原文、关联与实际执行库"
		case r.ProdScope == 0 || r.Review:
			r.HistoryHint = "生产范围或关联待核实，请分别核对目标登记与 SQL 差异"
		default:
			r.HistoryHint = "当前可见范围内未找到对应的生产记录"
		}
		if admin {
			switch {
			case b.blockedHistory[r.TestTicketID]:
				r.HistoryHint += "。已有发布或变更组占用"
			case b.registrationProblem(r.members[0]) != "":
				r.HistoryHint += "。" + b.registrationProblem(r.members[0])
			case r.HistorySwitch:
				r.HistoryHint += "。补关联需在工单原租户操作"
			case !r.HistoryLink && !r.Closed:
				r.HistoryHint += "。当前意图、状态或范围不满足历史补关联条件"
			}
		}
	}
}
