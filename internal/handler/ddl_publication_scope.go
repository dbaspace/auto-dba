package handler

import (
	"encoding/json"
	"errors"
	"slices"

	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"auto-dba/internal/ticketver"
	"github.com/gin-gonic/gin"
)

const (
	scopeRule   = "production-scope-v1"
	scopeSubset = "confirmed_subset"
	scopeFull   = "all_selected"
)

var errScopeChanged = errors.New("生产发布范围或关联依据已变化，请重新核对后提交")

// An omitted choice keeps legacy clients on the full-inventory calculation.
type scopeChoice struct {
	Basis     string `json:"basis"`
	Confirmed bool   `json:"confirmed"`
}

type scopePreview struct {
	Basis    string         `json:"basis"`
	Required bool           `json:"required"`
	Tests    []scopeSummary `json:"tests"`
}

type scopeTrail struct {
	planned map[string]bool
	frozen  map[string]store.PublicationTarget
	subset  bool
	last    int64
}

func sameRegistration(a, b store.PublicationTarget) bool {
	return a.ID == b.ID && a.Env == b.Env && a.Instance == b.Instance && a.DB == b.DB
}

// Rebuild the plan from actual tickets in event order. Only an explicit
// confirmation can opt into subset accounting. A retry never removes a target.
func replayScope(links []store.DDLEvent, prods []releaseSide, testHash string, total int) (scopeTrail, bool) {
	trail := scopeTrail{planned: map[string]bool{}, frozen: map[string]store.PublicationTarget{}}
	if len(links) != len(prods) {
		return trail, false
	}
	for i, link := range links {
		p, pub := prods[i], link.Publication
		if pub == nil || pub.TestHash != testHash || pub.Total != total || total < 1 || len(link.Targets) == 0 ||
			p.issue.ID != link.ProdID || p.issue.TenantID != link.TenantID || p.group != ticketenv.CodeProd {
			return trail, false
		}
		if len(pub.Ordinals) == 0 || slices.ContainsFunc(pub.Ordinals, func(n int) bool { return n < 1 || n > total }) {
			return trail, false
		}
		trail.last = link.Seq
		for _, id := range link.Targets {
			trail.planned[id] = true
		}
		s := pub.ReleaseScope
		if s == nil {
			continue
		}
		if s.Rule != scopeRule || s.Basis == "" || s.ProdHash == "" || s.ProdHash != p.fingerprint ||
			link.Actor == "" || link.At == "" || !trail.validate(s) {
			return trail, false
		}
		trail.subset = trail.subset || s.Decision == scopeSubset
	}
	return trail, true
}

func (t scopeTrail) validate(s *store.PublicationScope) bool {
	seen := map[string]bool{}
	var planned, excluded []string
	for _, target := range s.Matched {
		id := target.ID
		if id == "" || seen[id] || target.Instance == "" || target.DB == "" || target.Env == "" {
			return false
		}
		seen[id] = true
		if t.planned[id] {
			if prior, ok := t.frozen[id]; ok && !sameRegistration(prior, target) {
				return false
			}
			t.frozen[id] = target
			planned = append(planned, id)
		} else {
			excluded = append(excluded, id)
		}
	}
	decision := scopeFull
	if len(excluded) > 0 {
		decision = scopeSubset
	}
	return len(planned) == len(t.planned) && s.Decision == decision &&
		slices.Equal(s.Planned, planned) && slices.Equal(s.Excluded, excluded)
}

func (t scopeTrail) next(matched []releaseTarget, selected []string, no string) (*store.PublicationScope, error) {
	if len(selected) == 0 {
		return nil, errScopeChanged
	}
	for _, id := range selected {
		t.planned[id] = true
	}
	s := &store.PublicationScope{Rule: scopeRule, Decision: scopeFull, TestNo: no, Excluded: []string{}}
	for _, d := range matched {
		target := store.PublicationTarget{ID: d.ID, Env: d.Env, Instance: d.Instance, Name: d.Name, DB: d.DB}
		s.Matched = append(s.Matched, target)
		if t.planned[d.ID] {
			s.Planned = append(s.Planned, d.ID)
		} else {
			s.Excluded = append(s.Excluded, d.ID)
			s.Decision = scopeSubset
		}
	}
	if !t.validate(s) {
		return nil, errScopeChanged
	}
	return s, nil
}

// Preview and submit carry different form-only fields in need_rollback.
// CanonicalTarget covers shard options but only includes the primary domain.
func scopeBasis(it *store.Issue, user string, decisions []any) string {
	var extra struct {
		Sources []ddlCheckSource `json:"data_sources"`
	}
	_ = json.Unmarshal([]byte(it.NeedRollback), &extra)
	return releaseHash([]any{scopeRule, it.TenantID, user, it.SQLContent, it.BizServiceID,
		ticketver.CanonicalTarget(it.InstanceID, it.Domain, it.DatabaseID, it.DBName, it.NeedRollback), extra.Sources, decisions})
}

func (b *boardIndex) computeScopes(it *store.Issue, user string, previous map[string]releaseSide) ([]*store.PublicationScope, scopePreview, error) {
	var result scopePreview
	var decisions []any
	var scopes []*store.PublicationScope
	current := releaseSide{issue: store.ReleaseDDL{TenantID: it.TenantID, InstanceID: it.InstanceID, DBName: it.DBName, NeedRollback: it.NeedRollback}}
	for _, event := range it.Publications {
		test, found := b.byID[event.TestID]
		if !found || test.issue.TenantID != it.TenantID || event.TenantID != it.TenantID || event.Publication == nil {
			return nil, result, errScopeChanged
		}
		current.engine = test.engine
		var links []store.DDLEvent
		var prods []releaseSide
		for _, e := range b.history[event.TestID] {
			if e.Kind == store.PublicationKind {
				links = append(links, e)
				prods = append(prods, previous[e.ProdID])
			}
		}
		pub := event.Publication
		trail, ok := replayScope(links, prods, pub.TestHash, pub.Total)
		if !ok {
			return nil, result, errScopeChanged
		}
		matched, problem := b.releaseTargets(test, append(prods, current), pub.MixedBasis != "")
		if problem != "" {
			return nil, result, errors.New(problem)
		}
		s, err := trail.next(matched, event.Targets, test.issue.TicketNo)
		if err != nil {
			return nil, result, err
		}
		scopes = append(scopes, s)
		result.Required = result.Required || s.Decision == scopeSubset
		if pub.MixedBasis != "" {
			decisions = append(decisions, pub.MixedBasis)
		}
		if pub.ServiceBasis != nil {
			decisions = append(decisions, pub.ServiceBasis)
		}
		decisions = append(decisions, []any{event.TestID, pub.TestHash, pub.Ordinals, event.Targets, trail.last, b.mappings[mapKey(test)], b.logical[mapKey(test)], s})
	}
	result.Basis = scopeBasis(it, user, decisions)
	return scopes, result, nil
}

func applyScopeChoice(it *store.Issue, scopes []*store.PublicationScope, result scopePreview, choice *scopeChoice) error {
	if choice == nil || result.Basis == "" || choice.Basis != result.Basis || choice.Confirmed != result.Required || len(scopes) != len(it.Publications) {
		return errScopeChanged
	}
	for i, s := range scopes {
		s.Basis = result.Basis
		s.ProdHash = store.ChangeFingerprint(it.SQLContent, it.InstanceID, it.DBName, it.NeedRollback, it.BizServiceID, 1)
		it.Publications[i].Publication.ReleaseScope = s
	}
	return nil
}

func (h *TicketHandler) reviewScopes(c *gin.Context, it *store.Issue, board *boardIndex, previous map[string]releaseSide, reader publicationReader, preview gin.H, choice *scopeChoice) error {
	scopes, result, err := board.computeScopes(it, reader.user, previous)
	if err != nil {
		return err
	}
	if preview == nil {
		return applyScopeChoice(it, scopes, result, choice)
	}
	visible, err := h.scopeVisibility(c, scopes, reader.grants)
	if err != nil {
		return err
	}
	for i, s := range scopes {
		result.Tests = append(result.Tests, summarizeScope(s, it.Publications[i], visible))
	}
	preview["release_scope"] = result
	return nil
}
