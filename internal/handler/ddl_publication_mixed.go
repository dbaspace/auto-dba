package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"auto-dba/internal/cdc"
	"auto-dba/internal/dbmig"
	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
)

const (
	mixedShardBasis   = "分库与基础库匹配"
	mixedNumericBasis = "mixed-db-v2:numeric:"
	mixedTraceBasis   = "mixed-db-v2:trace:"
)

// This family is only a candidate for comparing test evidence. Never use
// the inferred name to enumerate production databases or rewrite SQL.
type mixedFamily struct {
	base, shard string
	ambiguous   bool
}

func mixedNames(test, target, prodPrefix string) (mixedFamily, bool) {
	base, shard := test, target
	if len(test) > len(target) {
		base, shard = target, test
	}
	prefix, ok := dbmig.ShardLogicalName(shard)
	if !ok || base == "" || strings.TrimSuffix(prefix, "_") != base || strings.HasSuffix(base, "_") ||
		prodPrefix != "" && (target != shard || strings.TrimSuffix(prodPrefix, "_") != base || !cdc.MatchNumericShardName(target, prodPrefix)) {
		return mixedFamily{}, false
	}
	digits := strings.TrimPrefix(shard, prefix)
	return mixedFamily{base, shard, prefix == base || len(digits) == 4 && digits >= "1900" && digits <= "2199"}, true
}

// Keep local history separate from cross-tenant references. The latter
// require their own authorization and exact configuration match.
func localPublications(events []store.DDLEvent, tenant string) map[string][]store.DDLEvent {
	byTest := map[string][]store.DDLEvent{}
	for _, e := range events {
		if e.Kind == store.PublicationKind && e.TenantID == tenant && e.Publication != nil && e.Publication.SourceTenantID == "" {
			byTest[e.TestID] = append(byTest[e.TestID], e)
		}
	}
	return byTest
}

type mixedSource struct {
	equivalentBase                                 bool
	tenant, id, database, name, raw, service, hash string
	version                                        int
	traceAt                                        string
}

func mixedTest(t store.ReleaseDDL) mixedSource {
	return mixedSource{tenant: t.TenantID, id: t.ID, database: t.DatabaseID, name: t.DBName, raw: t.NeedRollback,
		service: t.EffectiveServices(), hash: changeKey(releaseSide{issue: t}), version: t.CurrentVersionNo}
}

// Keep the internal proof and the physical DB comparison out of summary labels.
func candidateBasis(method, proof, testDB, prodDB string, fallback, summaryOnly bool) string {
	trace := strings.HasPrefix(proof, mixedTraceBasis)
	if !summaryOnly && (trace || strings.HasPrefix(proof, mixedNumericBasis)) {
		return publicationBasis(fmt.Sprintf("测试分库 %s → 生产单库 %s", testDB, prodDB), fallback || trace)
	}
	return publicationBasis(method, fallback)
}

// Only credit an actual sharded production submission for this version.
// Excluded databases, cumulative plans and another inferred match cannot
// become evidence of a shard relationship.
func (s mixedSource) priorShard(family mixedFamily, history []store.DDLEvent, lookup func(string) releaseSide) string {
	for _, e := range history {
		p := e.Publication
		if e.TestID != s.id || e.TenantID != s.tenant || e.Kind != store.PublicationKind || e.ProdID == "" || e.At == "" || e.Actor == "" ||
			p == nil || p.SourceTenantID != "" || p.MixedBasis != "" || p.TestVersion != s.version || p.TestHash != s.hash ||
			p.ReleaseScope == nil || p.ReleaseScope.Rule != scopeRule || p.ReleaseScope.Basis == "" || p.ReleaseScope.ProdHash == "" ||
			len(e.Targets) == 0 || len(p.Ordinals) == 0 || slices.ContainsFunc(p.Ordinals, func(n int) bool { return n < 1 || n > p.Total }) {
			continue
		}
		// Reject unrelated snapshots before any ticket lookup during execution.
		if !slices.ContainsFunc(p.ReleaseScope.Matched, func(d store.PublicationTarget) bool {
			return cdc.MatchNumericShardName(d.DB, family.base) && slices.Contains(e.Targets, d.ID)
		}) {
			continue
		}
		prior := lookup(e.ProdID)
		prefix := ddlShardDBPrefix(prior.issue.NeedRollback)
		if prior.group != ticketenv.CodeProd || prior.issue.ID != e.ProdID || prior.issue.TenantID != s.tenant || prior.fingerprint != p.ReleaseScope.ProdHash ||
			strings.TrimSuffix(prefix, "_") != family.base || !cdc.MatchNumericShardName(family.shard, prefix) {
			continue
		}
		if slices.ContainsFunc(p.ReleaseScope.Matched, func(d store.PublicationTarget) bool {
			return slices.Contains(e.Targets, d.ID) && d.Instance != "" && cdc.MatchNumericShardName(d.DB, prefix)
		}) {
			return releaseHash([]string{e.ProdID, p.ReleaseScope.Basis, prior.fingerprint})
		}
	}
	return ""
}

// A missing prefix or a full representative name cannot prove a shard range.
// Fetch statement evidence only for these candidates, in the existing ID batches.
func mixedTraces(ctx context.Context, tenant string, tests []store.ReleaseDDL, basis map[string]string,
	read func(context.Context, []string, func(string, string, string)) error, engine string) (map[string]string, error) {
	var ids []string
	byID := make(map[string]*store.ReleaseDDL)
	for i := range tests {
		t := &tests[i]
		if basis[t.DatabaseID] != mixedShardBasis || t.TenantID != tenant || t.CurrentVersionNo < 1 || t.EffectiveServices() == "" {
			continue
		}
		cfg := ddlmatch.Config(t.NeedRollback)
		if prefix := strings.TrimSpace(cfg.DBPrefix); cfg.DB && (prefix == "" || prefix == t.DBName) {
			ids = append(ids, t.ID)
			byID[t.ID] = t
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	traces := make(map[string]string, len(ids))
	err := read(ctx, ids, func(tid, id, result string) {
		if t := byID[id]; tid == tenant && t != nil {
			traces[id], _ = legacyEvidence(engine, t.InstanceID, t.DBName, t.SQLContent, result)
		}
	})
	if err != nil {
		return nil, err
	}
	return traces, nil
}

// This fallback is directional. A test prefix may include the first digits
// of the shard number, but never determines the production target set.
func (s mixedSource) singleDBProof(f mixedFamily, prodRaw, prefix, testSvc, prodSvc string) (string, error) {
	var test ddlmatch.Shards
	if f.ambiguous || f.shard != s.name || !strings.HasPrefix(s.name, f.base+"_") ||
		json.Unmarshal([]byte(s.raw), &test) != nil || !test.DB {
		return "", errors.New("测试工单分库前缀与所选目标不一致")
	}
	if strings.TrimSpace(prodRaw) != "" {
		var prod *ddlmatch.Shards
		if json.Unmarshal([]byte(prodRaw), &prod) != nil || prod == nil || prod.DB {
			return "", errors.New("测试工单分库前缀与所选目标不一致")
		}
	}
	kind := mixedNumericBasis
	switch {
	case prefix == "" || prefix == s.name:
		if s.version < 1 || s.traceAt == "" || testSvc == "" || testSvc != prodSvc {
			return "", fmt.Errorf("测试库 %s 的分库前缀 %q 无法确认到生产库 %s 的关联，请核对当前版本逐条成功记录及两端服务", s.name, prefix, f.base)
		}
		kind = mixedTraceBasis
	case !strings.HasPrefix(prefix, f.base+"_") || !cdc.MatchNumericShardName(s.name, prefix):
		return "", fmt.Errorf("测试分库前缀 %q 无法匹配测试库 %s 与生产单库 %s，请核对分片编号和库名", prefix, s.name, f.base)
	}
	return kind + releaseHash([]any{kind, s.tenant, s.id, s.database, s.name, s.version, s.hash, prefix, f.base, testSvc, prodSvc, s.traceAt}), nil
}

// A trace proves one physical test DB, never a prefix to expand. For this
// case only, use the current selection and the actual earlier batch IDs.
// computeScopes separately replays and validates the frozen registrations.
func traceScopeTargets(test releaseSide, history []store.DDLEvent, current *store.DDLEvent) []string {
	var ids []string
	verified := false
	hash := test.fingerprint
	if current != nil {
		if !strings.HasPrefix(current.Publication.MixedBasis, mixedTraceBasis) {
			return nil
		}
		hash = current.Publication.TestHash
		ids = append(ids, current.Targets...)
		verified = true
	}
	for _, e := range history {
		p := e.Publication
		if e.Kind != store.PublicationKind || p == nil || p.SourceTenantID != "" || e.TenantID != test.issue.TenantID ||
			e.TestID != test.issue.ID || p.TestHash != hash || p.TestVersion != test.issue.CurrentVersionNo {
			continue
		}
		ids = append(ids, e.Targets...)
		if strings.HasPrefix(p.MixedBasis, mixedTraceBasis) && p.ReleaseScope != nil && p.ReleaseScope.Rule == scopeRule && p.ReleaseScope.Basis != "" {
			verified = true
		}
	}
	if !verified {
		return nil
	}
	return ids
}

// Caller already checked the tenant, engine, grants, effective service
// policy and explicit mappings. Bind the additional evidence into both
// confirmations and re-evaluate it before every execution.
func (s mixedSource) proof(targets []store.Database, prodRaw, service string, history []store.DDLEvent, lookup func(string) releaseSide) (string, error) {
	testSvc, prodSvc := ddlsvc.NormalizeServiceSet(s.service), ddlsvc.NormalizeServiceSet(service)
	if testSvc != "" && prodSvc != "" && testSvc != prodSvc {
		return "", errors.New("测试与生产服务不一致，无法确认分库归属")
	}
	a, b := ddlmatch.Config(s.raw), ddlmatch.Config(prodRaw)
	if (a.Table != b.Table || a.Table && a.TablePrefix != b.TablePrefix) && !(s.equivalentBase && a.Table && !b.Table) {
		return "", errors.New("测试与生产分表规则不一致")
	}
	var family mixedFamily
	prefix := ddlShardDBPrefix(prodRaw)
	for _, d := range targets {
		f, ok := mixedNames(s.name, d.DBName, prefix)
		if !ok || family.base != "" && family.base != f.base {
			return "", errors.New("所选目标不属于同一分库，请核对库名和前缀")
		}
		if family.base == "" || f.ambiguous {
			family = f
		}
	}
	if family.base == "" || s.hash == "" || s.tenant == "" || s.database == "" {
		return "", store.ErrChangeConflict
	}
	evidence := "service"
	if a.DB {
		testPrefix := ddlShardDBPrefix(s.raw)
		if strings.TrimSuffix(testPrefix, "_") != family.base || !cdc.MatchNumericShardName(family.shard, testPrefix) {
			return s.singleDBProof(family, prodRaw, testPrefix, testSvc, prodSvc)
		}
		evidence = "test-prefix"
	} else if family.ambiguous || testSvc == "" || prodSvc == "" {
		evidence = s.priorShard(family, history, lookup)
		if evidence == "" {
			return "", errors.New("分库归属依据不足，请核对服务、测试分库设置或已有分库发布记录")
		}
	}
	return releaseHash([]string{"mixed-db-v1", s.tenant, s.id, s.database, s.hash, family.base, testSvc, prodSvc, evidence}), nil
}

var errMixedSQL = errors.New("分库与基础库关联需逐条匹配待发 SQL，请核对语句顺序、重复次数及分表规则")

// Analyze may fold physical shards into logical operations. For an inferred
// source, require a one-to-one mapping of the original statement keys too.
func mixedHitsValid(test, prod []ddlmatch.Part, hits []ddlmatch.Hit) bool {
	if len(hits) == 0 {
		return false
	}
	positions := make([]int, len(test))
	for _, h := range hits {
		if h.Test < 1 || h.Test > len(test) || h.Prod < 1 || h.Prod > len(prod) || positions[h.Test-1] != 0 ||
			test[h.Test-1].Used || test[h.Test-1].Key != prod[h.Prod-1].Key {
			return false
		}
		positions[h.Test-1] = h.Prod
	}
	last := 0
	for _, n := range positions {
		if n == 0 {
			continue
		}
		if n <= last {
			return false
		}
		last = n
	}
	return true
}

// Other statements may belong to another selected test. At submission
// Analyze must account for every one of them across the selected sources.
func mixedCandidate(test, prod []ddlmatch.Part) bool {
	keys := make(map[string]bool, len(test))
	for _, p := range test {
		keys[p.Key] = true
	}
	next := 0
	for _, p := range prod {
		if !keys[p.Key] {
			continue
		}
		for next < len(test) && (test[next].Used || test[next].Key != p.Key) {
			next++
		}
		if next == len(test) {
			return false
		}
		next++
	}
	return next > 0
}

func (s mixedSource) verify(e store.DDLEvent, method string, it *store.Issue, targets []store.Database, history []store.DDLEvent, lookup func(string) releaseSide) bool {
	p := e.Publication
	if p == nil || method != mixedShardBasis || p.MixedBasis == "" || p.Rule != "logical-v2" || p.ReleaseScope == nil || p.ReleaseScope.Rule != scopeRule ||
		p.ReleaseScope.Basis == "" || p.TestVersion != s.version || p.TestHash != s.hash ||
		p.ReleaseScope.ProdHash != store.ChangeFingerprint(it.SQLContent, it.InstanceID, it.DBName, it.NeedRollback, it.BizServiceID, it.CurrentVersionNo) {
		return false
	}
	// The frozen tag alone cannot authorize execution. validMixedAnalysis also
	// reconstructs the full mapping and checks every pair of ordinals.
	s.equivalentBase = p.TableRule == ddlmatch.BaseRule || p.TableRule == ddlmatch.GroupRule
	proof, err := s.proof(targets, it.NeedRollback, it.BizServiceID, history, lookup)
	return err == nil && proof == p.MixedBasis
}

func validMappedHits(cfg ddlmatch.Shards, test, prod []ddlmatch.Part, hits []ddlmatch.Hit) bool {
	if cfg.ToBase() {
		return cfg.CompleteBaseHits(test, prod, hits)
	}
	return mixedHitsValid(test, prod, hits)
}

func validMixedAnalysis(links []store.DDLEvent, sources []ddlmatch.Source, prod []ddlmatch.Part, a ddlmatch.Analysis, configs map[string]ddlmatch.Shards) bool {
	for i, e := range links {
		p := e.Publication
		if p.MixedBasis == "" && p.TableRule == "" {
			continue
		}
		hits := a.Hits[e.TestID]
		if i >= len(sources) || sources[i].ID != e.TestID || p.Total != len(sources[i].Parts) ||
			p.MixedBasis != "" && (len(a.Extra) > 0 || !validMappedHits(configs[e.TestID], sources[i].Parts, prod, hits)) || len(hits) != len(p.Ordinals) || len(hits) != len(p.Production) {
			return false
		}
		for j, h := range hits {
			if h.Test != p.Ordinals[j] || h.Prod != p.Production[j] {
				return false
			}
		}
	}
	return true
}
