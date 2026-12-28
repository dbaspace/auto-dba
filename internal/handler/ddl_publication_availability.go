package handler

import (
	"context"
	"errors"
	"slices"

	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketexec"
)

// Keep status rows outside the selectable ticket contract. They have no ID,
// source SQL, author, production ticket or hidden target identifiers.
type publicationStatus struct {
	No    string `json:"no"`
	State string `json:"state"`
	Total int    `json:"total"`
}

type targetUse struct {
	used             map[int]bool
	perDB            map[string]map[int]bool
	pending, unknown bool
	links            []*store.Publication
}

type landedTargets map[[3]string]bool

// An explicit false means the attempt cannot be classified safely. An
// absent key on a retryable ticket means the target was not landed.
func recordAttempt(hits landedTargets, id, status, raw string, targets []store.Database) {
	result := ticketexec.Parse(raw)
	if result != nil && (result.RolledBack || result.Skipped) {
		return
	}
	for _, d := range targets {
		key := [3]string{id, d.InstanceID, d.DBName}
		if hits[key] {
			continue
		}
		if result == nil {
			if raw != "" || status == store.StatusFailed || status == store.StatusExecuted {
				hits[key] = false
			}
			continue
		}
		good, bad, ambiguous := 0, 0, false
		for _, rec := range result.Records {
			if rec.DB != d.DBName {
				continue
			}
			if rec.InstanceID == "" {
				ambiguous = true
				continue
			}
			if rec.InstanceID != d.InstanceID {
				continue
			}
			if rec.Status == "success" {
				good++
			} else {
				bad++
			}
		}
		switch {
		case ambiguous || result.Compacted || good > 0 && (bad > 0 || result.StatementCount > 0 && good < result.StatementCount):
			hits[key] = false
		case good > 0:
			hits[key] = true
		case status == store.StatusExecuted || len(result.Records) == 0 && (result.SuccessCount > 0 || len(result.TargetStats) > 0 || len(result.SuccessSQLs) > 0):
			hits[key] = false
		}
	}
}

func (h *TicketHandler) publicationLandings(ctx context.Context, tenant string, ids []string, targets []store.Database, states map[string]string) (landedTargets, error) {
	hits := landedTargets{}
	ids = uniqueTrimmedIDs(ids)
	if len(ids) == 0 {
		return hits, nil
	}
	if err := h.Store.PublicationRevisions(ctx, ids, func(tid, id, inst, db, sha string) {
		if tid == tenant && sha != "" {
			hits[[3]string{id, inst, db}] = true
		}
	}); err != nil {
		return nil, err
	}
	var retries, missing []string
	for _, id := range ids {
		if canRepublish(states[id]) {
			retries = append(retries, id)
		} else if states[id] == store.StatusExecuted && slices.ContainsFunc(targets, func(d store.Database) bool { return !hits[[3]string{id, d.InstanceID, d.DBName}] }) {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		if err := h.Store.BoardExecution(ctx, missing, func(tid, id, raw string) {
			if tid == tenant {
				recordAttempt(hits, id, store.StatusExecuted, raw, targets)
			}
		}); err != nil {
			return nil, err
		}
	}
	if len(retries) > 0 {
		stable := map[string]bool{}
		if err := h.Store.ReferenceProductionStates(ctx, retries, func(tid, id, status, raw string) {
			if tid == tenant && status == states[id] {
				stable[id] = true
				recordAttempt(hits, id, status, raw, targets)
			}
		}); err != nil {
			return nil, err
		}
		if len(stable) != len(retries) {
			return nil, store.ErrChangeConflict
		}
	}
	return hits, nil
}

// A statement must be free on every selected database. Scope.Matched and
// Scope.Planned can include other releases and are never execution evidence.
func publicationUses(events []store.DDLEvent, states map[string]string, targets []store.Database, landed landedTargets) map[string]*targetUse {
	result := map[string]*targetUse{}
	for _, e := range events {
		p := e.Publication
		if e.Kind != store.PublicationKind || p == nil || p.SourceTenantID != "" {
			continue
		}
		status := states[e.ProdID]
		for _, d := range targets {
			hit, known := landed[[3]string{e.ProdID, d.InstanceID, d.DBName}]
			if !slices.Contains(e.Targets, d.ID) || canRepublish(status) && !known {
				continue
			}
			u := result[e.TestID]
			if u == nil {
				u = &targetUse{used: map[int]bool{}, perDB: map[string]map[int]bool{}}
				result[e.TestID] = u
			}
			u.links = append(u.links, p)
			if (status == store.StatusExecuted || canRepublish(status)) && !hit {
				u.unknown = true
				continue
			}
			if p.ReleaseScope != nil && !slices.ContainsFunc(p.ReleaseScope.Matched, func(v store.PublicationTarget) bool {
				return v.ID == d.ID && v.Instance == d.InstanceID && v.DB == d.DBName
			}) {
				u.unknown = true
				continue
			}
			if !canRepublish(status) && status != store.StatusExecuted {
				switch status {
				case store.StatusPending, store.StatusApproved, store.StatusRunning, store.StatusScheduled, store.StatusPaused:
					u.pending = true
				default:
					u.unknown = true
				}
				continue
			}
			if u.perDB[d.ID] == nil {
				u.perDB[d.ID] = map[int]bool{}
			}
			if len(p.Ordinals) == 0 {
				u.unknown = true
			}
			for _, n := range p.Ordinals {
				if n < 1 || n > p.Total {
					u.unknown = true
					continue
				}
				u.used[n] = true
				u.perDB[d.ID][n] = true
			}
		}
	}
	return result
}

func (u *targetUse) blocked(test store.ReleaseDDL, total int, targets []store.Database) (state, reason string) {
	if u == nil {
		return "", ""
	}
	hash := changeKey(releaseSide{issue: test})
	for _, p := range u.links {
		if p.TestHash != hash || p.TestVersion != test.CurrentVersionNo || p.Total != total || len(p.Ordinals) == 0 || slices.ContainsFunc(p.Ordinals, func(n int) bool { return n <= 0 || n > total }) {
			return "unknown", "测试版本或已发布语句发生变化，请核实发布记录"
		}
	}
	if u.unknown {
		return "unknown", "生产执行结果待核实"
	}
	if u.pending {
		return "pending", "当前生产库已有工单处理中"
	}
	if total == 0 || len(u.used) < total {
		return "", ""
	}
	for _, d := range targets {
		if len(u.perDB[d.ID]) != len(u.used) {
			return "mixed", "部分目标已发布，请按发布进度分开选择生产库"
		}
	}
	return "published", "当前目标全部语句已发布"
}

func exactPublicationContent(t store.ReleaseDDL, test, prod []ddlmatch.Part, cfg ddlmatch.Shards) bool {
	return len(prod) > 0 && ddlmatch.Config(t.NeedRollback) == cfg &&
		slices.EqualFunc(test, prod, func(a, b ddlmatch.Part) bool { return a.Key == b.Key && a.Ord == b.Ord })
}

func statusForMatch(t store.ReleaseDDL, state string, test, prod []ddlmatch.Part, cfg ddlmatch.Shards) (publicationStatus, bool) {
	if (state != "published" && state != "pending" && state != "mixed") || !exactPublicationContent(t, test, prod, cfg) {
		return publicationStatus{}, false
	}
	return publicationStatus{No: t.TicketNo, State: state, Total: len(test)}, true
}

var errUsedStatement = errors.New("生产 SQL 含当前目标已发布的语句，请仅保留本次待发语句后重新核对")
