package handler

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"

	"auto-dba/internal/store"
 "auto-dba/internal/ticketver"
)

func boardTextKey(sql string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimSpace(strings.ReplaceAll(sql, "\r\n", "\n")))))
}
func (side releaseSide) evidenceHash() string {
	if side.evidence != "" {
		return side.evidence
	}
	return releaseHash([]string{side.group, side.issue.ID, side.issue.Status, side.issue.SQLContent, side.issue.InstanceID, side.issue.DBName, side.issue.NeedRollback, side.issue.BizServiceID})
}
func groupMatchesSQL(g releaseGroup, p releaseSide) bool {
	if len(g.tests) == 1 && p.textKey != "" {
		return g.tests[0].textKey == p.textKey
	}
	return sameDDLText(g.sql, p.issue.SQLContent)
}

type boardEvidence struct {
	revisions map[[4]string]bool
	exec      map[string]map[string]struct{}
}

func (h *TicketHandler) loadBoardEvidence(ctx context.Context, byID map[string]releaseSide, ids []string) (*boardEvidence, error) {
	e := &boardEvidence{revisions: map[[4]string]bool{}, exec: map[string]map[string]struct{}{}}
	if err := h.Store.BoardRevisions(ctx, ids, func(tenant, id, instance, name, sha string) {
		if tenant == byID[id].issue.TenantID {
			e.revisions[[4]string{id, instance, name, sha}] = true
		}
	}); err != nil {
		return nil, err
	}
	err := h.Store.BoardExecution(ctx, ids, func(tenant, id, raw string) {
		if tenant == byID[id].issue.TenantID && byID[id].issue.Status == store.StatusExecuted {
			e.exec[id] = execSuccessKeys(raw)
		}
	})
	return e, err
}
func (e *boardEvidence) hits(prods []*releaseSide) map[string]struct{} {
	result := map[string]struct{}{}
	for _, p := range prods {
		for k := range e.exec[p.issue.ID] {
			result[k] = struct{}{}
		}
	}
	return result
}

func (h *TicketHandler) releaseScripts(ctx context.Context, index map[string]releaseSide, ids []string) (map[string]string, error) {
	out := map[string]string{}
	err := h.Store.BoardSQL(ctx, ids, func(tenant, id, sql string) {
		side, ok := index[id]
		if ok && side.issue.TenantID == tenant && side.textKey == boardTextKey(sql) {
			out[id] = sql
		}
	})
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, ok := out[id]; !ok {
			return nil, errors.New("工单变更，请刷新后重试")
		}
	}
	return out, nil
}

// Fetch the actual SQL only for visible rows and candidate combinations.
func (h *TicketHandler) hydrateBoard(ctx context.Context, rows []releaseRow) error {
	var ids []string
	index := map[string]releaseSide{}
	for _, r := range rows {
		if r.Restricted || r.SQLSnippet != "" {
			continue
		}
		if r.Change != nil {
			for _, m := range r.members {
				if slices.Contains(r.Change.Tests, m.ID) && r.Change.Dispositions[m.ID] == "" {
					ids = append(ids, m.ID)
					index[m.ID] = releaseSide{issue: m, textKey: r.textKeys[m.ID]}
				}
			}
			continue
		}
		ids = append(ids, r.TestTicketID)
		index[r.TestTicketID] = releaseSide{issue: store.ReleaseDDL{TenantID: r.TenantID}, textKey: r.sqlKey}
	}
	scripts, err := h.releaseScripts(ctx, index, ids)
	if err != nil {
		return err
	}
	for i := range rows {
		if !rows[i].Restricted && rows[i].SQLSnippet == "" {
			if ch := rows[i].Change; ch != nil {
				var parts []string
				for _, id := range ch.Tests {
					if ch.Dispositions[id] == "" {
						part := strings.TrimSpace(scripts[id])
						if len(parts) > 0 && !strings.HasSuffix(parts[len(parts)-1], ";") {
							parts[len(parts)-1] += "\n;"
						}
						parts = append(parts, part)
					}
				}
				rows[i].SQLSnippet = strings.Join(parts, "\n")
				if len(rows[i].members) > 0 {
					rows[i].LogicalSHA = ticketver.LogicalSHA(store.IssueTypeDDL, rows[i].SQLSnippet, rows[i].members[0].NeedRollback)
				}
				continue
			}
			rows[i].SQLSnippet = strings.TrimSpace(scripts[rows[i].TestTicketID])
		}
	}
	return nil
}
