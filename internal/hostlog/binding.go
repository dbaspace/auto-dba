package hostlog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"time"
)

// Version 2 only affects platform policy. The Agent contract remains version 1.
// Rules are reserved for legacy credentials. Bindings never participate in that lookup.
const (
	BindingVersion = 2
	BindMode       = "bind_host_log"
	BindingPrefix  = "log-binding-"
	PreviewRoute   = "/api/v1/client-access/host-log-preview"
)

type Binding struct {
	Rule
	Mode     string `json:"mode"`
	Ref      string `json:"policy_ref"`
	LogGrant string `json:"log_grant_id,omitempty"`
	Sources  string `json:"source_cidrs"`
}

// The two identifiers below are assigned only after approval. Every other
// field, including the TLS peer, file mappings and field sets, is frozen.
func (b Binding) Fingerprint() string {
	b.Approval, b.LogGrant = "", ""
	data, err := json.Marshal(b)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (b Binding) Active() bool {
	return identifier.MatchString(b.Approval) && b.LogGrant == BindingPrefix+b.Approval && identifier.MatchString(b.LogGrant)
}

func (p Policy) Ready() bool {
	if !p.Audit {
		return false
	}
	switch p.Version {
	case Version:
		return len(p.Bindings) == 0
	case BindingVersion:
		return len(p.Bindings) > 0
	default:
		return false
	}
}

func (b Binding) validate(now time.Time) error {
	if b.Mode != BindMode || !identifier.MatchString(b.Ref) || !b.Identity.valid() || b.Sources == "" ||
		(!b.Active() && (b.Approval != "" || b.LogGrant != "")) || !identifier.MatchString(b.Peer) {
		return ErrPolicy
	}
	u, e := url.Parse(b.Endpoint)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || b.Endpoint != "https://"+u.Host {
		return ErrPolicy
	}
	// Run the same manifest checks as the eventual dispatch. A draft can
	// only be previewed and can never be resolved as an active rule.
	rule := b.Rule
	if !b.Active() {
		rule.Approval = "preview"
	}
	_, _, e = (Policy{Version: Version, Audit: true, Rules: []Rule{rule}}).Resolve(b.Identity, Query{Host: b.Host, Source: b.Source, Directory: b.Directory}, Filter{}, "preview", now)
	return e
}

// Pending and active entries for the same credential and target must never
// compete. No grant may point to multiple resource definitions.
func (p Policy) binding(i Identity, match func(Binding) bool, now time.Time) (Binding, error) {
	var selected Binding
	if !p.Ready() || p.Version != BindingVersion || !i.valid() {
		return selected, ErrPolicy
	}
	for _, b := range p.Bindings {
		if b.Identity == i && match(b) {
			if selected.Ref != "" || b.validate(now) != nil {
				return Binding{}, ErrPolicy
			}
			selected = b
		}
	}
	if selected.Ref == "" {
		return Binding{}, ErrScope
	}
	for _, b := range p.Bindings {
		if b.Identity == i && match(b) {
			continue
		}
		if (b.Identity == i && (b.Ref == selected.Ref || b.Host == selected.Host && b.Source == selected.Source && b.Directory == selected.Directory)) ||
			selected.Active() && (b.Approval == selected.Approval || b.LogGrant == selected.LogGrant) {
			return Binding{}, ErrPolicy
		}
	}
	return selected, nil
}

// Preview resolves an opaque reference only within the signed-in owner's tenant.
func (p Policy) Preview(tenant, user, token, ref string, now time.Time) (Binding, error) {
	var id Identity
	for _, b := range p.Bindings {
		if b.Tenant == tenant && b.User == user && b.Token == token && b.Ref == ref {
			if id.Token != "" {
				return Binding{}, ErrPolicy
			}
			id = b.Identity
		}
	}
	return p.Draft(id, ref, now)
}

func (p Policy) Draft(i Identity, ref string, now time.Time) (Binding, error) {
	b, err := p.binding(i, func(b Binding) bool { return b.Ref == ref }, now)
	if err != nil || b.Active() {
		return Binding{}, ErrPolicy
	}
	return b, nil
}

func (p Policy) BoundTarget(i Identity, q Query, now time.Time) (Binding, error) {
	b, e := p.binding(i, func(b Binding) bool { return b.Host == q.Host && b.Source == q.Source && b.Directory == q.Directory }, now)
	if e != nil {
		return Binding{}, e
	}
	if !b.Active() {
		return Binding{}, ErrScope
	}
	return b, nil
}

func (b Binding) Job(q Query, f Filter, id string, at, until time.Time) (Job, error) {
	if !b.Active() || !until.After(at) || until.After(b.Expires) {
		return Job{}, ErrPolicy
	}
	j, _, err := (Policy{Version: Version, Audit: true, Rules: []Rule{b.Rule}}).Resolve(b.Identity, q, f, id, at)
	if err != nil {
		return Job{}, err
	}
	j.Expires = until
	return j, nil
}
