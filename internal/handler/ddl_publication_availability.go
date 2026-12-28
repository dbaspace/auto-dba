package handler

import (
	"context"
	"errors"
	"slices"
	"strings"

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
	used    map[int]bool
	perDB   map[string]map[int]bool
	pending map[string]bool
	unknown bool
	links   []*store.Publication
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

// Only the actual targets of an event count. A new registration ID
// must not turn the same physical database into a fresh execution target.
type publicationRegistrations struct {
	ids      map[string][2]string
	physical map[[2]string]string
}

// Build once per event. A plan may contain hundreds of unselected peers.
func registrationsFor(e store.DDLEvent) publicationRegistrations {
	r := publicationRegistrations{ids: make(map[string][2]string, len(e.Targets))}
	for _, id := range e.Targets {
		r.ids[id] = [2]string{}
	}
	if e.Publication != nil && e.Publication.ReleaseScope != nil {
		r.physical = make(map[[2]string]string, len(e.Targets))
		for _, d := range e.Publication.ReleaseScope.Matched {
			if _, selected := r.ids[d.ID]; selected {
				key := [2]string{d.Instance, d.DB}
				r.ids[d.ID] = key
				r.physical[key] = d.ID
			}
		}
	}
	return r
}

func (r publicationRegistrations) changed(d store.Database) bool {
	if r.physical == nil {
		return false
	} // old links only recorded registration IDs
	key := [2]string{d.InstanceID, d.DBName}
	old, selected := r.ids[d.ID]
	return selected && old != key || r.physical[key] != "" && r.physical[key] != d.ID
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
		registrations := registrationsFor(e)
		linked := false
		for _, d := range targets {
			hit, known := landed[[3]string{e.ProdID, d.InstanceID, d.DBName}]
			changed := registrations.changed(d)
			_, selected := registrations.ids[d.ID]
			if !changed && (!selected || canRepublish(status) && !known) {
				continue
			}
			u := result[e.TestID]
			if u == nil {
				u = &targetUse{used: map[int]bool{}, perDB: map[string]map[int]bool{}}
				result[e.TestID] = u
			}
			if !linked {
				u.links = append(u.links, p)
				linked = true
			}
			if changed || (status == store.StatusExecuted || canRepublish(status)) && !hit {
				u.unknown = true
				continue
			}
			if !canRepublish(status) && status != store.StatusExecuted {
				switch status {
				case store.StatusPending, store.StatusApproved, store.StatusRunning, store.StatusScheduled, store.StatusPaused:
					if u.pending == nil {
						u.pending = map[string]bool{}
					}
					u.pending[d.ID] = true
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
	if len(u.pending) > 0 {
		return "pending", "所选生产库已有工单处理中，请仅选择本次未占用的库"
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

// Exclusions for the owner may name only the current selection. Never
// include a previous ticket's other instances or send this with summaries.
func (u *targetUse) targetHint(it *store.Issue, targets []store.Database, state string) string {
	var labels []string
	for _, d := range targets {
		if state == "pending" && !u.pending[d.ID] || state == "mixed" && len(u.perDB[d.ID]) == 0 {
			continue
		}
		if len(labels) == 4 {
			labels = append(labels, "…")
			break
		}
		names := publicationSourceLabels(it, []string{d.InstanceID})
		labels = append(labels, strings.Join(names, " / ")+" / "+d.DBName)
	}
	if len(labels) == 0 {
		return ""
	}
	if state == "pending" {
		return "。在途库为 " + strings.Join(labels, "、")
	}
	return "。已有发布记录的库为 " + strings.Join(labels, "、")
}

func (u *targetUse) availability(t store.ReleaseDDL, parts []ddlmatch.Part, targets []store.Database, prod []ddlmatch.Part, cfg ddlmatch.Shards) (string, string) {
	return u.availabilityFor(t, parts, targets, prod, cfg, ddlmatch.Config(t.NeedRollback))
}
func (u *targetUse) availabilityFor(t store.ReleaseDDL, parts []ddlmatch.Part, targets []store.Database, prod []ddlmatch.Part, cfg, src ddlmatch.Shards) (string, string) {
	if state, reason := u.blocked(t, len(parts), targets); state != "" || u == nil {
		return state, reason
	}
	// An ordinal is available only if it is free on every selected DB.
	for i := range parts {
		parts[i].Used = u.used[parts[i].Ord]
	}
	if len(u.used) > 0 && slices.ContainsFunc(targets, func(d store.Database) bool { return len(u.perDB[d.ID]) != len(u.used) }) {
		// The union of occupied ordinals cannot prove a prerequisite landed
		// on every selected database.
		if ddlmatch.ReusesPublished(parts, src, prod, cfg) || src.MissingPrerequisite(func(ord int) bool {
			return slices.ContainsFunc(targets, func(d store.Database) bool { return !u.perDB[d.ID][ord] })
		}) != 0 {
			return "mixed", "部分库已发布本次 SQL，请按相同发布进度拆单或仅提交各库共同待发的语句"
		}
	}
	return "", ""
}

func exactPublicationContent(t store.ReleaseDDL, test, prod []ddlmatch.Part, cfg ddlmatch.Shards) bool {
	return ddlmatch.Config(t.NeedRollback) == cfg && samePublicationParts(test, prod)
}

func samePublicationParts(test, prod []ddlmatch.Part) bool {
	return len(prod) > 0 &&
		slices.EqualFunc(test, prod, func(a, b ddlmatch.Part) bool { return a.Key == b.Key && a.Ord == b.Ord })
}

func statusForMatch(t store.ReleaseDDL, state string, test, prod []ddlmatch.Part, cfg ddlmatch.Shards) (publicationStatus, bool) {
	if (state != "published" && state != "pending" && state != "mixed") || !exactPublicationContent(t, test, prod, cfg) {
		return publicationStatus{}, false
	}
	return publicationStatus{No: t.TicketNo, State: state, Total: len(test)}, true
}

// The mixed exception is local and only follows a verified family,
// service and table configuration. Never relax exact SQL disclosure.
func publicationMatchStatus(t store.ReleaseDDL, state string, test, prod []ddlmatch.Part, cfg ddlmatch.Shards, mixed bool) (publicationStatus, bool) {
	if mixed {
		original := ddlmatch.Config(t.NeedRollback)
		cfg.DB, cfg.DBPrefix = original.DB, original.DBPrefix
	}
	return statusForMatch(t, state, test, prod, cfg)
}

var errUsedStatement = errors.New("生产 SQL 含当前目标已发布的语句，请仅保留本次待发语句后重新核对")

// Freeze execution to the current ticket, never the cumulative plan.
func freezePublicationBatch(it *store.Issue, e store.DDLEvent, targets []store.Database, frozen map[string]bool) bool {
	if e.Publication == nil || e.Basis != publicationHash(it, it.CurrentVersionNo) || len(targets) == 0 || len(targets) != len(e.Targets) {
		return false
	}
	registrations := registrationsFor(e)
	for _, d := range targets {
		if _, selected := registrations.ids[d.ID]; !selected || registrations.changed(d) {
			return false
		}
		frozen[d.InstanceID+"\x00"+d.DBName] = true
	}
	return len(frozen) == len(targets)
}

func publicationOverlap(e, other store.DDLEvent) bool {
	return e.TestID == other.TestID && slices.ContainsFunc(e.Targets, func(k string) bool { return slices.Contains(other.Targets, k) }) &&
		slices.ContainsFunc(e.Publication.Ordinals, func(n int) bool { return slices.Contains(other.Publication.Ordinals, n) })
}
