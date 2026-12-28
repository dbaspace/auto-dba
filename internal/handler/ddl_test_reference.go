package handler

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"auto-dba/internal/config"
	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
	"github.com/gin-gonic/gin"
)

const referenceRule = "ddl-reference-v1"

var errReferenceUnavailable = errors.New("匹配查询暂未完成，请稍后重试")
var errReference = errors.New("测试工单已不匹配或不可用，请重新选择")

type referenceRequest struct {
	tableRule string
	include   bool
	token     string
}
type referenceInput struct {
	frozenService             *store.ServiceBasis
	it                        *store.Issue
	targets, databases        []store.Database
	logical                   []store.LogicalDatabase
	engine, user, uid, lookup string
	events                    []store.DDLEvent
	parts                     []ddlmatch.Part
	submitting                bool
}
type referenceMatch struct {
	test              store.ReleaseDDL
	at, policy, stamp string
	evidence          string
	matched           []releaseTarget
	analysis          ddlmatch.Analysis
}

// Deliberately separate from publicationCandidate. No source identifiers,
// addresses, SQL or ticket links belong in the wire representation.
type referenceSummary struct {
	Ref   string `json:"ref"`
	No    string `json:"no"`
	User  string `json:"user"`
	At    string `json:"at"`
	Count int    `json:"count"`
}

func filterPublicationItems(items []publicationCandidate, parseErr error) []publicationCandidate {
	return slices.DeleteFunc(items, func(t publicationCandidate) bool { return !t.Mine && (parseErr != nil || t.Matched == 0) })
}

type referenceLimiter struct {
	mu     sync.Mutex
	minute int64
	calls  map[string]int
}

func (l *referenceLimiter) allow(uid string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.calls == nil || now.Unix()/60 != l.minute {
		l.calls = map[string]int{}
		l.minute = now.Unix() / 60
	}
	if uid == "" || len(l.calls) >= 10000 && l.calls[uid] == 0 || l.calls[uid] >= 60 {
		return false
	}
	l.calls[uid]++
	return true
}

func referenceRules(rules []config.DDLTestReference, tid string, targets []store.Database) []config.DDLTestReference {
	var out []config.DDLTestReference
	for _, r := range rules {
		if tid == "" || r.ProductionTenantID != tid || r.TestTenantID == "" || r.TestTenantID == tid || r.TestDatabaseID == "" || len(targets) == 0 {
			continue
		}
		if slices.ContainsFunc(targets, func(d store.Database) bool {
			return d.TenantID != tid || d.ID == "" || !slices.Contains(r.ProductionDatabaseIDs, d.ID)
		}) {
			continue
		}
		r.ProductionDatabaseIDs = uniqueTrimmedIDs(r.ProductionDatabaseIDs)
		slices.Sort(r.ProductionDatabaseIDs)
		out = append(out, r)
	}
	return out
}

func referenceAnalysis(parts []ddlmatch.Part, cfg ddlmatch.Shards, t store.ReleaseDDL) (ddlmatch.Analysis, bool) {
	var zero ddlmatch.Analysis
	if len(parts) == 0 || ddlmatch.Config(t.NeedRollback) != cfg {
		return zero, false
	}
	src, err := ddlmatch.Proof(t.SQLContent)
	if err != nil || len(src) != len(parts) {
		return zero, false
	}
	for i, p := range src {
		if p.Key != parts[i].Key || p.Ord != parts[i].Ord {
			return zero, false
		}
		src[i].SummaryOnly = true
	}
	a, err := ddlmatch.Analyze([]ddlmatch.Source{{ID: "reference", Parts: src}}, map[string]ddlmatch.Shards{"reference": cfg}, parts, cfg)
	a.Minimum = 100
	return a, err == nil && a.Matched > 0 && a.Tests == a.Matched && a.Matched == a.Production && len(a.Hits["reference"]) == len(parts) && len(a.Extra)+len(a.Remaining) == 0
}

func (h *TicketHandler) referenceApplicant(ctx context.Context, in referenceInput) bool {
	tid := in.it.TenantID
	u, err := h.Store.GetUserByID(in.uid)
	if err != nil || u == nil || u.Username != in.user || u.IsLoginBlocked() {
		return false
	}
	member, err := h.Store.GetTenantMember(tid, in.uid)
	if err != nil {
		return false
	}
	if member == nil || member.Status != store.MemberStatusActive {
		if ok, err := h.Store.UserIsPlatformAdmin(in.uid); err != nil || !ok {
			return false
		}
	}
	if !h.referenceDomains(in) {
		return false
	}
	var ids []string
	for _, d := range in.targets {
		ids = append(ids, d.ID)
	}
	dbs, err := h.Store.GetDatabasesByIDsContext(ctx, ids)
	if err != nil {
		return false
	}
	viewer := h.Store.ViewerOfInTenant(in.user, u.Role, tid)
	for _, target := range in.targets {
		d := dbs[target.ID]
		if d == nil || d.TenantID != tid || d.InstanceID != target.InstanceID || d.DBName != target.DBName {
			return false
		}
		if d.VisibleTo(viewer) {
			continue
		}
		granted, err := h.Store.HasResourceGrant(tid, in.uid, "database", d.ID)
		if err != nil {
			return false
		}
		if !granted {
			via, err := h.Store.DatabaseVisibleViaInstanceAccess(tid, in.uid, d)
			if err != nil || !via {
				return false
			}
		}
	}
	for _, d := range in.targets {
		if ok, _, _, err := h.canActOnTarget(tid, d.InstanceID, d.DBName, in.uid); err != nil || !ok {
			return false
		}
	}
	return true
}

// Execution has no browser session. Check the actual dial domains against
// the stored production applicant instead of the scheduler's identity.
func (h *TicketHandler) referenceDomains(in referenceInput) bool {
	it := in.it
	for _, instance := range ddlDataSourceIDs(it.NeedRollback, it.InstanceID) {
		domain := ddlDomainForInstance(it.NeedRollback, instance, it.Domain)
		if domain == "" {
			continue
		}
		inst, err := h.Store.GetInstance(instance)
		if err != nil || !instanceContainsDomain(inst, domain) {
			return false
		}
		ad, err := h.Store.GetAccessDomainByDomainType(domain, inst.DBType)
		if err != nil || ad == nil || ad.InstanceID != "" && ad.InstanceID != instance {
			return false
		}
		if ad.TenantID != it.TenantID {
			ok, err := h.Store.HasResourceGrant(it.TenantID, in.uid, "domain", ad.ID)
			if err != nil || !ok {
				return false
			}
		}
	}
	return true
}

func (h *TicketHandler) referenceServices(r config.DDLTestReference, service string) bool {
	for _, tid := range []string{r.TestTenantID, r.ProductionTenantID} {
		tenant, err := h.Store.GetTenant(tid)
		if err != nil || tenant == nil || tenant.Status != store.TenantStatusActive {
			return false
		}
		strict, err := h.publicationServiceStrict(tid)
		if err != nil || strict && service == "" {
			return false
		}
	}
	if service == "" {
		return true
	}
	grants, err := h.Store.ListCommonGrantedBizServices(r.TestTenantID, r.ProductionTenantID)
	if err != nil {
		return false
	}
	for _, id := range ddlsvc.SplitServiceIDs(service) {
		if !slices.ContainsFunc(grants, func(s store.BizService) bool { return s.ID == id }) {
			return false
		}
	}
	return true
}

func (h *TicketHandler) referenceMatches(ctx context.Context, in referenceInput, r config.DDLTestReference, only string) ([]referenceMatch, error) {

	if !h.referenceServices(r, ddlsvc.NormalizeServiceSet(in.it.BizServiceID)) {
		return nil, nil
	}
	regs, err := h.Store.GetDatabasesByIDsContext(ctx, append([]string{r.TestDatabaseID}, r.ProductionDatabaseIDs...))
	if err != nil {
		return nil, err
	}
	source := regs[r.TestDatabaseID]
	if source == nil || source.TenantID != r.TestTenantID {
		return nil, nil
	}
	instances := []string{source.InstanceID}
	var dbs []store.Database
	for _, id := range r.ProductionDatabaseIDs {
		d := regs[id]
		if d == nil || d.TenantID != in.it.TenantID {
			return nil, nil
		}
		dbs = append(dbs, *d)
		instances = append(instances, d.InstanceID)
	}
	byID, err := h.Store.GetInstancesByIDsPageContext(ctx, instances)
	if err != nil {
		return nil, err
	}
	src := byID[source.InstanceID]
	if src == nil || src.TenantID != r.TestTenantID || src.DBType != in.engine || h.tenantEnvGroup(r.TestTenantID)(src) != ticketenv.CodeTest {
		return nil, nil
	}
	for _, d := range dbs {
		inst := byID[d.InstanceID]
		if inst == nil || inst.TenantID != in.it.TenantID || inst.DBType != in.engine {
			return nil, nil
		}
	}
	envs, err := h.Store.ListEnvironmentsContext(ctx)
	if err != nil {
		return nil, err
	}
	matched := buildReleaseInventory(dbs, byID, envs, h.tenantEnvGroup(in.it.TenantID)).targets
	if len(matched) != len(dbs) {
		return nil, nil
	}
	policy := releaseHash([]any{referenceRule, r, src.ID, src.EnvID, src.IDC, source.DBName, in.engine, matched})
	var matches []referenceMatch
	err = h.Store.VisitReferenceTests(ctx, r.TestTenantID, source.ID, only, func(t store.ReleaseDDL, at, trace string) {
		t.Correction = nil // Legacy rules always use the original service.
		if in.lookup != "" && !strings.EqualFold(in.lookup, t.TicketNo) || t.DBName != source.DBName || t.InstanceID != source.InstanceID || serviceDiff(t.BizServiceID, in.it.BizServiceID) {
			return
		}
		if ids := ddlDataSourceIDs(t.NeedRollback, t.InstanceID); len(ids) != 1 || ids[0] != t.InstanceID {
			return
		}
		a, ok := referenceAnalysis(in.parts, ddlmatch.Config(in.it.NeedRollback), t)
		if !ok {
			return
		}
		if at == "" {
			at = legacyDDLTime(t.InstanceID, t.DBName, t.SQLContent, trace)
		}
		if at != "" {
			matches = append(matches, referenceMatch{test: t, at: at, policy: policy, matched: matched, analysis: a})
		}
	})
	return matches, err
}

// Different successful tests may prove exactly the same production change.
// Reserve the ordered proof on overlapping targets, independently of which
// source was picked. Do not use LogicalSHA, which folds literal case.
func productionContent(in referenceInput) string {
	keys := make([]string, len(in.parts))
	for i, part := range in.parts {
		keys[i] = part.Key
	}
	return releaseHash([]any{keys, ddlmatch.Config(in.it.NeedRollback)})
}

const reservedContent = "same production DDL"

func referenceReservations(in referenceInput, source string) map[string]string {
	content := productionContent(in)
	targets := map[string]bool{}
	for _, d := range in.targets {
		targets[d.ID] = true
	}
	pending := map[string]string{}
	for _, e := range in.events {
		p := e.Publication
		if e.Kind != store.PublicationKind || p == nil || p.SourceTenantID == "" || e.ProdID == in.it.ID || (source != "" && p.SourceTenantID != source) {
			continue
		}
		if !slices.ContainsFunc(e.Targets, func(id string) bool { return targets[id] }) {
			continue
		}
		key := p.TestHash + ":" + e.TestID
		if source == "" && p.Rule == autoReferenceRule && p.ReferenceContent == content {
			key = reservedContent
		}
		pending[e.ProdID] = key
	}
	return pending
}

// All ordinals are required. A failed release frees only databases for
// which it never recorded a successful landing.
func (h *TicketHandler) referenceOccupied(ctx context.Context, in referenceInput, source string) (map[string]bool, error) {
	occupied := map[string]bool{}
	retries := map[string]string{}
	pending := referenceReservations(in, source)
	var ids []string
	for id := range pending {
		ids = append(ids, id)
	}
	if err := h.Store.ReferenceProductionStates(ctx, ids, func(tid, id, status, trace string) {
		key := pending[id]
		if tid != in.it.TenantID || !canRepublish(status) {
			return
		}
		hits := execSuccessKeys(trace)
		for _, d := range in.targets {
			if _, ok := hits[landKey(d.InstanceID, d.DBName)]; ok {
				return
			}
		}
		retries[id] = key
		delete(pending, id)
	}); err != nil {
		return nil, err
	}
	for _, key := range pending {
		occupied[key] = true
	}
	ids = nil
	for id := range retries {
		ids = append(ids, id)
	}
	err := h.Store.BoardRevisions(ctx, ids, func(tenant, id, inst, db, sha string) {
		if tenant == in.it.TenantID && slices.ContainsFunc(in.targets, func(d store.Database) bool { return inst == d.InstanceID && d.DBName == db }) {
			if key, ok := retries[id]; ok {
				occupied[key] = true
			}
		}
	})
	return occupied, err
}

// Old, already submitted v1 events must still pass the original allowlist.
// Never fall through to automatic discovery when a rule has been revoked.
func (h *TicketHandler) legacyReference(ctx context.Context, in referenceInput, e store.DDLEvent) (referenceMatch, error) {
	p := e.Publication
	rules := referenceRules(config.Snapshot().Ticket.DDLTestReferences, in.it.TenantID, in.targets)
	if len(rules) == 0 || !h.referenceApplicant(ctx, in) {
		return referenceMatch{}, errReference
	}
	for _, r := range rules {
		if r.TestTenantID != p.SourceTenantID || r.TestDatabaseID != p.SourceDatabaseID {
			continue
		}
		ms, err := h.referenceMatches(ctx, in, r, e.TestID)
		if err != nil {
			return referenceMatch{}, err
		}
		if len(ms) != 1 || ms[0].policy != p.ReferencePolicy {
			continue
		}
		occupied, err := h.referenceOccupied(ctx, in, p.SourceTenantID)
		if err != nil || occupied[p.TestHash+":"+e.TestID] {
			return referenceMatch{}, errReference
		}
		return ms[0], nil
	}
	return referenceMatch{}, errReference
}

func referenceScope(in referenceInput, m referenceMatch, previous map[string]releaseSide) (*store.PublicationScope, scopePreview, error) {
	var links []store.DDLEvent
	var prods []releaseSide
	hash := changeKey(releaseSide{issue: m.test})
	for _, e := range in.events {
		if e.Kind == store.PublicationKind && e.Publication != nil && e.TestID == m.test.ID && e.Publication.SourceTenantID == m.test.TenantID && e.Publication.TestHash == hash {
			links = append(links, e)
			prods = append(prods, previous[e.ProdID])
		}
	}
	trail, ok := replayScope(links, prods, hash, len(in.parts))
	if !ok {
		return nil, scopePreview{}, errScopeChanged
	}
	var ids []string
	for _, d := range in.targets {
		ids = append(ids, d.ID)
	}
	s, err := trail.next(m.matched, ids, "跨租户测试单")
	if err != nil {
		return nil, scopePreview{}, err
	}
	basis := scopeBasis(in.it, in.uid, []any{m.policy, m.test.ID, hash, trail.last, ids, s})
	return s, scopePreview{Basis: basis, Required: s.Decision == scopeSubset}, nil
}

func referenceEvent(in referenceInput, m referenceMatch, confirmation string) (store.DDLEvent, error) {
	t := m.test
	report, err := json.Marshal(m.analysis)
	if err != nil {
		return store.DDLEvent{}, err
	}
	p := &store.Publication{ServiceBasis: t.Correction, Rule: autoReferenceRule, ReferenceContent: productionContent(in), SourceTenantID: t.TenantID, SourceDatabaseID: t.DatabaseID, SourceStamp: m.stamp, ReferenceUser: in.uid, ReferencePolicy: m.policy,
		TestHash: changeKey(releaseSide{issue: t}), TestVersion: t.CurrentVersionNo, Total: len(in.parts), SummaryOnly: true, Analysis: report, Confirmation: confirmation}
	for i := range in.parts {
		p.Ordinals = append(p.Ordinals, i+1)
		p.Production = append(p.Production, i+1)
	}
	e := store.DDLEvent{TenantID: in.it.TenantID, TestID: t.ID, Kind: store.PublicationKind, Publication: p, Actor: in.user, Reason: "已引用跨租户测试单", Basis: publicationHash(in.it, 1)}
	for _, d := range in.targets {
		e.Targets = append(e.Targets, d.ID)
	}
	return e, nil
}

func referenceConfigCheck() func() bool {
	stamp := releaseHash(config.Snapshot().Ticket.EnvGroups)
	return func() bool { return stamp == releaseHash(config.Snapshot().Ticket.EnvGroups) }
}

func (h *TicketHandler) reviewReferences(c *gin.Context, in referenceInput, req referenceRequest, previous map[string]releaseSide, reader publicationReader, preview gin.H, choice *scopeChoice, confirmation string) error {
	now := time.Now()
	if !h.referenceLimit.allow(in.uid, now) {
		return errReferenceUnavailable
	}
	if h.Store.CheckTicketSubmitAllowed(in.user) != nil {
		return errReference
	}
	aead, err := referenceCipher(h.Secret)
	if err != nil {
		return errReference
	}
	aad := referenceAAD(in)
	var selection referenceChoice
	if req.token != "" {
		selection, err = openReference(aead, aad, req.token, now)
		if err != nil {
			return errReference
		}
		in.lookup = ""
	}
	in.submitting = preview == nil
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	matches, err := h.autoReferences(ctx, in, selection, false)
	if err != nil && (ctx.Err() != nil || !errors.Is(err, errReference)) {
		return errReferenceUnavailable
	}
	if err != nil {
		return errReference
	}
	if preview != nil {
		var summaries []referenceSummary
		for _, m := range matches {
			token := req.token
			if token == "" {
				token, err = sealReference(aead, aad, m, now)
				if err != nil {
					return errReference
				}
			}
			summaries = append(summaries, matchSummary(m, token, len(in.parts)))
		}
		preview["references"] = summaries
	}
	if req.token == "" {
		return nil
	}
	if len(matches) != 1 {
		return errReference
	}
	selected := matches[0]
	if t := selected.test; t.Correction != nil && !h.Store.ValidServiceBasis(ctx, t.TenantID, t.ID, t.CurrentVersionNo, t.Correction) {
		return errReference
	}
	s, result, err := referenceScope(in, selected, previous)
	if err != nil {
		return err
	}
	confirm := releaseHash([]any{autoReferenceRule, req.token, result.Basis, selected.analysis})
	e, err := referenceEvent(in, selected, confirm)
	if err != nil {
		return errReference
	}
	scopes := []*store.PublicationScope{s}
	if preview != nil {
		visible, err := h.scopeVisibility(c, scopes, reader.grants)
		if err != nil {
			return errReference
		}
		result.Tests = []scopeSummary{summarizeScope(s, e, visible)}
		preview["analysis"] = selected.analysis
		preview["confirmation"] = confirm
		preview["release_scope"] = result
		preview["referenced"] = true
	} else if confirmation != confirm {
		return errReference
	}
	in.it.Publications = []store.DDLEvent{e}
	if preview == nil {
		if err := applyScopeChoice(in.it, scopes, result, choice); err != nil {
			in.it.Publications = nil
			return err
		}
	}
	return nil
}

type storedReferenceResolver func(context.Context, referenceInput, store.DDLEvent) (referenceMatch, error)

func validateStoredReference(ctx context.Context, in referenceInput, e store.DDLEvent, resolve storedReferenceResolver) (map[string]bool, error) {
	p := e.Publication
	if p == nil || e.TestID == "" || p.SourceTenantID == "" || p.SourceTenantID == in.it.TenantID || p.SourceDatabaseID == "" || p.ReferenceUser == "" ||
		e.TenantID != in.it.TenantID || e.Actor != in.user || p.Confirmation == "" ||
		p.ReleaseScope == nil || p.ReleaseScope.Rule != scopeRule || p.ReleaseScope.Basis == "" ||
		e.Basis != publicationHash(in.it, in.it.CurrentVersionNo) ||
		p.ReleaseScope.ProdHash != store.ChangeFingerprint(in.it.SQLContent, in.it.InstanceID, in.it.DBName, in.it.NeedRollback, in.it.BizServiceID, in.it.CurrentVersionNo) {
		return nil, errReference
	}
	var err error
	in.parts, err = ddlmatch.Proof(in.it.SQLContent)
	if err != nil {
		return nil, errReference
	}
	if p.Rule != referenceRule && p.Rule != autoReferenceRule || e.Kind != store.PublicationKind || e.ProdID == "" || e.ProdID != in.it.ID || in.it.IssueType != store.IssueTypeDDL || in.uid != p.ReferenceUser || in.user != in.it.Submitter || len(in.targets) == 0 {
		return nil, errReference
	}
	m, err := resolve(ctx, in, e)
	if err != nil {
		return nil, errReference
	}
	return verifyFrozenReference(in, e, m)
}

func (h *TicketHandler) resolveStoredReference(ctx context.Context, in referenceInput, e store.DDLEvent) (referenceMatch, error) {
	p := e.Publication
	if p.Rule == referenceRule {
		if p.ServiceBasis != nil {
			return referenceMatch{}, errReference
		}
		return h.legacyReference(ctx, in, e)
	}
	if p.ServiceBasis != nil && !h.Store.ValidServiceBasis(ctx, p.SourceTenantID, e.TestID, p.TestVersion, p.ServiceBasis) {
		return referenceMatch{}, errReference
	}
	in.frozenService = p.ServiceBasis
	var err error
	in.logical, err = h.Store.LogicalDatabases(in.it.TenantID)
	if err != nil {
		return referenceMatch{}, err
	}
	choice := referenceChoice{Tenant: p.SourceTenantID, Database: p.SourceDatabaseID, Ticket: e.TestID}
	matches, err := h.autoReferences(ctx, in, choice, true)
	if err != nil || len(matches) != 1 {
		return referenceMatch{}, errReference
	}
	return matches[0], nil
}

func matchSummary(m referenceMatch, token string, count int) referenceSummary {
	no := []rune(m.test.TicketNo)
	suffix := ""
	if len(no) > 4 {
		suffix = string(no[len(no)-4:])
	}
	user := ""
	if ddlsvc.NormalizeServiceSet(m.test.EffectiveServices()) != "" {
		user = m.test.Submitter
	}
	return referenceSummary{token, "T…" + suffix, user, m.at, count}
}

func verifyFrozenReference(in referenceInput, e store.DDLEvent, m referenceMatch) (map[string]bool, error) {
	p := e.Publication
	if p == nil || p.ReleaseScope == nil {
		return nil, errReference
	}
	expected, err := referenceEvent(in, m, p.Confirmation)
	if err != nil {
		return nil, errReference
	}
	expected.Publication.ReleaseScope = p.ReleaseScope
	switch p.Rule {
	case referenceRule:
		expected.Publication.Rule = referenceRule
		expected.Publication.ReferenceContent = ""
		if !slices.Equal(matchedLabels(m.matched), p.ReleaseScope.Matched) {
			return nil, errReference
		}
	case autoReferenceRule:
		// Validate the original decision and the selected registrations. Later
		// expansion of the unselected inventory must not change this ticket.
		trail := scopeTrail{planned: map[string]bool{}, frozen: map[string]store.PublicationTarget{}}
		for _, id := range p.ReleaseScope.Planned {
			trail.planned[id] = true
		}
		if !trail.validate(p.ReleaseScope) {
			return nil, errReference
		}
		current := map[string]store.PublicationTarget{}
		for _, t := range matchedLabels(m.matched) {
			current[t.ID] = t
		}
		for _, d := range in.targets {
			if !sameRegistration(trail.frozen[d.ID], current[d.ID]) || current[d.ID].ID == "" {
				return nil, errReference
			}
		}
		expected.Targets = referenceIDs(in.targets)
		e.Targets = slices.Clone(e.Targets)
		slices.Sort(e.Targets)
	default:
		return nil, errReference
	}
	if e.TestID != expected.TestID || releaseHash(expected.Publication) != releaseHash(p) || !slices.Equal(e.Targets, expected.Targets) {
		return nil, errReference
	}
	frozen := map[string]bool{}
	for _, d := range in.targets {
		if !slices.Contains(p.ReleaseScope.Planned, d.ID) || !slices.ContainsFunc(m.matched, func(t releaseTarget) bool { return t.ID == d.ID && t.Instance == d.InstanceID && t.DB == d.DBName }) {
			return nil, errReference
		}
		frozen[d.InstanceID+"\x00"+d.DBName] = true
	}
	return frozen, nil
}

func matchedLabels(targets []releaseTarget) []store.PublicationTarget {
	var labels []store.PublicationTarget
	for _, t := range targets {
		labels = append(labels, store.PublicationTarget{ID: t.ID, Env: t.Env, Instance: t.Instance, Name: t.Name, DB: t.DB})
	}
	return labels
}
