package handler

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"auto-dba/internal/cdc"
	"auto-dba/internal/config"
	"auto-dba/internal/ddlmatch"
	"auto-dba/internal/ddlsvc"
	"auto-dba/internal/store"
	"auto-dba/internal/ticketenv"
)

const autoReferenceRule = "ddl-reference-v2"

// The client can round-trip a selection across workers without seeing any
// source IDs. This token is never used by the background executor.
type referenceChoice struct {
	Tenant, Database, Ticket, Evidence string
	Expires                            int64
}

func referenceCipher(secret string) (cipher.AEAD, error) {
	if secret == "" {
		return nil, errReference
	}
	key := sha256.Sum256([]byte(autoReferenceRule + "\x00" + secret))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func referenceAAD(in referenceInput) []byte {
	return []byte(scopeBasis(in.it, in.uid, []any{autoReferenceRule, in.user, referenceIDs(in.targets)}))
}

func referenceIDs(targets []store.Database) []string {
	ids := make([]string, 0, len(targets))
	for _, d := range targets {
		ids = append(ids, d.ID)
	}
	slices.Sort(ids)
	return ids
}

func choiceEvidence(m referenceMatch) string {
	if m.evidence != "" {
		return m.evidence
	}
	return releaseHash([]any{m.policy, changeKey(releaseSide{issue: m.test}), m.test.TicketNo, m.test.Submitter, m.at})
}

func sealReference(aead cipher.AEAD, aad []byte, m referenceMatch, now time.Time) (string, error) {
	c := referenceChoice{m.test.TenantID, m.test.DatabaseID, m.test.ID, choiceEvidence(m), now.Add(10 * time.Minute).Unix()}
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return "ref." + base64.RawURLEncoding.EncodeToString(aead.Seal(nil, nil, raw, aad)), nil
}

func openReference(aead cipher.AEAD, aad []byte, token string, now time.Time) (referenceChoice, error) {
	var c referenceChoice
	if len(token) > 4096 || !strings.HasPrefix(token, "ref.") {
		return c, errReference
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token[4:])
	if err != nil {
		return c, errReference
	}
	raw, err = aead.Open(nil, nil, raw, aad)
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Tenant == "" || c.Database == "" || c.Ticket == "" || c.Evidence == "" ||
		c.Expires <= now.Unix() || c.Expires > now.Add(10*time.Minute).Unix() {
		return referenceChoice{}, errReference
	}
	return c, nil
}

// Derive a single production family in the applicant's tenant. Local mappings
// supply aliases, never cross-tenant IDs. Unbound databases cannot bridge two
// different logical groups by name.
type referenceFamily struct {
	filter   store.ReferenceFilter
	matched  []releaseTarget
	identity string
}

func servicesCompatible(bound, selected []string) bool {
	if len(bound) == 0 {
		return true
	}
	if len(selected) == 0 {
		return false
	}
	for _, id := range selected {
		if !slices.Contains(bound, id) {
			return false
		}
	}
	return true
}

func productionFamily(in referenceInput, inventory releaseInventory, byID map[string]*store.Instance) (referenceFamily, error) {
	var family referenceFamily
	if len(in.targets) == 0 || in.it.TenantID == "" || in.it.IssueType != store.IssueTypeDDL {
		return family, errReference
	}
	tid := in.it.TenantID
	services := ddlsvc.SplitServiceIDs(in.it.BizServiceID)
	prefix := ddlShardDBPrefix(in.it.NeedRollback)
	wanted := map[string]bool{}
	for _, d := range in.targets {
		if d.TenantID != tid || d.ID == "" || d.DBName == "" || wanted[d.ID] {
			return family, errReference
		}
		wanted[d.ID] = true
	}
	groups := map[string]string{}
	var group string
	for _, g := range in.logical {
		if g.Engine != in.engine || g.Tenant != tid {
			continue
		}
		for _, id := range g.Members {
			if groups[id] != "" && groups[id] != g.ID {
				return family, errReference
			}
			groups[id] = g.ID
			if wanted[id] {
				if group != "" && group != g.ID || !servicesCompatible(g.Services, services) {
					return family, errReference
				}
				group = g.ID
			}
		}
	}
	for id := range wanted {
		if groups[id] != group {
			return family, errReference
		}
	}
	mappings := map[string][]string{}
	for _, e := range in.events {
		if e.Kind == "map" && e.TenantID == tid && e.Source != "" {
			mappings[e.Source] = e.Targets
		}
	}
	aliases := map[string]bool{in.it.DBName: true}
	var mapped []string
	for _, d := range inventory.other {
		if d.Tenant != tid || d.Engine != strings.ToLower(in.engine) || byID[d.Instance] == nil || byID[d.Instance].TenantID != tid {
			continue
		}
		key := mapKey(releaseSide{engine: d.Engine, issue: store.ReleaseDDL{TenantID: tid, InstanceID: d.Instance, DBName: d.DB}})
		ids := mappings[key]
		if len(ids) == 0 {
			if group != "" && groups[d.ID] == group && len(services) > 0 {
				aliases[d.DB] = true
			}
			continue
		}
		intersects := slices.ContainsFunc(ids, func(id string) bool { return wanted[id] })
		if !intersects {
			if d.DB == in.it.DBName {
				return family, errReference
			}
			continue
		}
		ids = slices.Clone(ids)
		slices.Sort(ids)
		if mapped != nil && !slices.Equal(ids, mapped) {
			return family, errReference
		}
		mapped = ids
		if len(services) > 0 {
			aliases[d.DB] = true
		}
	}
	mappedIDs := map[string]bool{}
	for _, id := range mapped {
		mappedIDs[id] = true
	}
	seen := map[string]bool{}
	selected := map[string]releaseTarget{}
	for _, d := range inventory.targets {
		inst := byID[d.Instance]
		if d.Tenant != tid || d.Engine != strings.ToLower(in.engine) || inst == nil || inst.TenantID != tid || d.Env == "" {
			continue
		}
		eligible := d.DB == in.it.DBName
		if prefix != "" {
			eligible = cdc.MatchNumericShardName(d.DB, prefix)
		}
		switch {
		case len(mapped) > 0:
			eligible = mappedIDs[d.ID]
		case group != "":
			eligible = groups[d.ID] == group
		}
		if !eligible || groups[d.ID] != group {
			continue
		}
		key := landKey(d.Instance, d.DB)
		if seen[key] {
			return family, errReference
		}
		seen[key] = true
		family.matched = append(family.matched, d)
		if wanted[d.ID] {
			selected[d.ID] = d
		}
	}
	if len(mapped) > 0 && len(family.matched) != len(mapped) || len(selected) != len(wanted) {
		return family, errReference
	}
	var registrations [][4]string
	for _, id := range referenceIDs(in.targets) {
		d := selected[id]
		registrations = append(registrations, [4]string{id, d.Instance, d.DB, byID[d.Instance].EnvID})
	}
	for _, d := range in.targets {
		target := selected[d.ID]
		if target.Instance != d.InstanceID || target.DB != d.DBName || len(services) == 0 && d.DBName != in.it.DBName {
			return family, errReference
		}
	}
	f := store.ReferenceFilter{Tenant: tid, Engine: in.engine, Services: services}
	for name := range aliases {
		f.Names = append(f.Names, name)
	}
	slices.Sort(f.Names)
	if len(services) > 0 {
		f.Prefix = prefix
	}
	family.filter = f
	family.identity = releaseHash([]any{autoReferenceRule, tid, group, in.engine, services, registrations})
	slices.SortFunc(family.matched, func(a, b releaseTarget) int { return strings.Compare(a.ID, b.ID) })
	return family, nil
}

func (h *TicketHandler) referenceFamily(ctx context.Context, in referenceInput) (referenceFamily, error) {
	ids := make([]string, 0, len(in.databases))
	for _, d := range in.databases {
		ids = append(ids, d.InstanceID)
	}
	byID, err := h.Store.GetInstancesByIDsPageContext(ctx, ids)
	if err != nil {
		return referenceFamily{}, err
	}
	envs, err := h.Store.ListEnvironmentsContext(ctx)
	if err != nil {
		return referenceFamily{}, err
	}
	groupOf := h.tenantEnvGroup(in.it.TenantID)
	inventory := buildReleaseInventory(in.databases, byID, envs, groupOf)
	inventory.other = slices.DeleteFunc(inventory.other, func(d releaseTarget) bool { return groupOf(byID[d.Instance]) != ticketenv.CodeTest })
	return productionFamily(in, inventory, byID)
}

type referenceReader interface {
	ReferenceDatabases(context.Context, store.ReferenceFilter) ([]store.ReferenceDatabase, error)
	VisitReferenceBatch(context.Context, []store.ReferenceKey, string, func(store.ReleaseDDL, string, string)) error
}

func sourceEligible(f store.ReferenceFilter, d store.ReferenceDatabase, groups []config.TicketEnvGroup) bool {
	if d.ID == "" || d.Tenant == "" || d.Tenant == f.Tenant || d.Instance == "" || d.Code == "" || !servicesCompatible(d.Services, f.Services) {
		return false
	}
	if !slices.Contains(f.Names, d.Name) && !cdc.MatchNumericShardName(d.Name, f.Prefix) {
		return false
	}
	// An IDC fallback is valid only if the code is configured or known in
	// this tenant. Resolve uses the same precedence as tenantEnvGroup.
	var known []string
	if d.Known {
		known = []string{d.Code}
	}
	for _, g := range ticketenv.Resolve(groups, known).Groups {
		for _, code := range g.Codes {
			if strings.EqualFold(code, d.Code) {
				return g.Code == ticketenv.CodeTest
			}
		}
	}
	return false
}

// Only a discovery request or an anonymous selection needs the complete set
// of matching sources. Execution checks the recorded source, never a replacement.
func automaticMatches(ctx context.Context, reader referenceReader, in referenceInput, family referenceFamily,
	choice referenceChoice, executing bool, occupied map[string]bool) ([]referenceMatch, error) {
	if occupied[reservedContent] {
		return nil, errReference
	}
	f := family.filter
	anon := len(f.Services) == 0
	only := ""
	if choice.Ticket != "" && (executing || !anon) {
		f.Source, f.Database, only = choice.Tenant, choice.Database, choice.Ticket
	}
	rows, err := reader.ReferenceDatabases(ctx, f)
	if err != nil {
		return nil, err
	}
	sources := map[store.ReferenceKey]store.ReferenceDatabase{}
	var keys []store.ReferenceKey
	groups := config.Snapshot().Ticket.EnvGroups
	for _, d := range rows {
		if !sourceEligible(f, d, groups) {
			continue
		}
		key := store.ReferenceKey{Tenant: d.Tenant, Database: d.ID}
		if _, exists := sources[key]; exists {
			return nil, errReference
		}
		sources[key] = d
		keys = append(keys, key)
	}
	cfg := ddlmatch.Config(in.it.NeedRollback)
	var matches []referenceMatch
	var origin [3]string
	ambiguous := false
	err = reader.VisitReferenceBatch(ctx, keys, only, func(t store.ReleaseDDL, at, trace string) {
		if ambiguous || ctx.Err() != nil {
			return
		}
		if executing {
			t.Correction = in.frozenService
		}
		d, ok := sources[store.ReferenceKey{Tenant: t.TenantID, Database: t.DatabaseID}]
		if !ok || t.ID == "" || t.Status != store.StatusExecuted || t.InstanceID != d.Instance || t.DBName != d.Name || serviceDiff(t.EffectiveServices(), in.it.BizServiceID) {
			return
		}
		if ids := ddlDataSourceIDs(t.NeedRollback, t.InstanceID); len(ids) != 1 || ids[0] != t.InstanceID {
			return
		}
		analysis, ok := referenceAnalysis(in.parts, cfg, t)
		if !ok {
			return
		}
		if at == "" {
			at = legacyDDLTime(t.InstanceID, t.DBName, t.SQLContent, trace)
		}
		if at == "" {
			return
		}
		if anon {
			group := [3]string{d.Tenant, d.Logical, ""}
			if d.Logical == "" {
				group[2] = d.ID
			}
			if origin[0] != "" && origin != group {
				ambiguous = true
				return
			}
			origin = group
		}
		if choice.Ticket != "" && (choice.Tenant != d.Tenant || choice.Database != d.ID || choice.Ticket != t.ID) {
			return
		}
		if in.lookup != "" && !strings.EqualFold(in.lookup, t.TicketNo) || occupied[changeKey(releaseSide{issue: t})+":"+t.ID] {
			return
		}
		policy := releaseHash([]any{family.identity, d.Tenant, d.ID, d.Instance, d.Name, d.EnvID, d.Code, d.Logical, at})
		if t.Correction != nil {
			policy = releaseHash([]any{policy, t.Correction})
		}
		m := referenceMatch{test: t, at: at, policy: policy, matched: family.matched, analysis: analysis}
		if choice.Evidence != "" && choice.Evidence != choiceEvidence(m) {
			return
		}
		// Discovery retains only the summary and the encrypted choice basis.
		// Selected requests re-read the full proof and execution evidence.
		if choice.Ticket == "" {
			m.evidence = choiceEvidence(m)
			m.test.SQLContent = ""
			m.test.NeedRollback = ""
			m.analysis = ddlmatch.Analysis{}
		}
		matches = append(matches, m)
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ambiguous {
		return nil, errReference
	}
	slices.SortFunc(matches, func(a, b referenceMatch) int {
		if a.at == b.at {
			return strings.Compare(a.test.ID, b.test.ID)
		}
		return strings.Compare(b.at, a.at)
	})
	return matches, nil
}

func (h *TicketHandler) autoReferences(ctx context.Context, in referenceInput, choice referenceChoice, executing bool) ([]referenceMatch, error) {
	if len(in.parts) == 0 || choice.Tenant == in.it.TenantID || executing && choice.Ticket == "" {
		return nil, errReference
	}
	var stamp string
	var err error
	if in.submitting {
		if choice.Ticket == "" {
			return nil, errReference
		}
		stamp, err = h.Store.ReferenceRevision(ctx, choice.Tenant, in.it.TenantID, in.uid)
		if err != nil {
			return nil, err
		}
	}
	if !h.referenceApplicant(ctx, in) {
		return nil, errReference
	}
	family, err := h.referenceFamily(ctx, in)
	if err != nil {
		return nil, err
	}
	occupied, err := h.referenceOccupied(ctx, in, "")
	if err != nil {
		return nil, err
	}
	matches, err := automaticMatches(ctx, h.Store, in, family, choice, executing, occupied)
	if err != nil {
		return nil, err
	}
	if choice.Ticket != "" {
		if len(matches) != 1 {
			return nil, errReference
		}
		matches[0].stamp = stamp
	}
	return matches, nil
}
