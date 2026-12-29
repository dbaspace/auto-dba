package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"auto-dba/internal/clientaccess"
	"auto-dba/internal/hostlog"
	"auto-dba/internal/middleware"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

type bindingTarget struct {
	Token string `json:"token_id"`
	Ref   string `json:"policy_ref"`
	Days  int    `json:"days"`
}

type bindingRequest struct {
	bindingTarget
	Mode      string   `json:"mode"`
	Reason    string   `json:"reason"`
	Preview   string   `json:"preview_version"`
	Assignees []string `json:"approval_assignees"`
}

var errBindingRequest = errors.New("申请参数无效，请刷新后重试")
var errBindingUnavailable = errors.New("令牌或日志授权范围不可用，请重新预览")
var bindingID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}$`)

func (r bindingTarget) valid() bool {
	return bindingID.MatchString(r.Token) && bindingID.MatchString(r.Ref) &&
		!strings.Contains(r.Token, store.PATPrefix) && !strings.Contains(r.Ref, store.PATPrefix) && r.Days >= 1 && r.Days <= 90
}

// Keep the legacy decoder's accepted fields and defaults. Binding requests
// use a disjoint schema, including when a conflicting flag is false or null.
func decodeApplication(c *gin.Context, old *clientApplyRequest) (*bindingRequest, error) {
	var data json.RawMessage
	if err := decodeClientRequest(c, &data); err != nil {
		return nil, err
	}
	defer clear(data)
	var kind struct {
		Mode json.RawMessage `json:"mode"`
	}
	if json.Unmarshal(data, &kind) != nil {
		return nil, errBindingRequest
	}
	if kind.Mode == nil {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if dec.Decode(old) != nil {
			return nil, errBindingRequest
		}
		return nil, nil
	}
	var req bindingRequest
	if !hostlog.IsJSON(c.Request) || hostlog.Strict(data, &req) != nil || req.Mode != hostlog.BindMode || !req.valid() || req.Preview == "" || !slices.Contains(bindingReasons, req.Reason) {
		return nil, errBindingRequest
	}
	return &req, nil
}

// Only store a purpose category. A free-text log sample, token or query
// must not become part of approval history or notifications.
var bindingReasons = []string{"故障排查", "性能分析", "安全审计", "运行巡检"}

func bindingBrowser(c *gin.Context) bool {
	kind := middleware.ClientType(c)
	return clientBrowser(c) && middleware.AuthKind(c) == "jwt" && (kind == "" || kind == "browser") && middleware.TenantID(c) != ""
}

type bindingPreview struct {
	options     clientApplyOptions
	snapshot    store.LogBindingSnapshot
	baseSources string
	rule        hostlog.Binding
}

func (h *TicketHandler) prepareLogBinding(c *gin.Context, target bindingTarget) (*bindingPreview, error) {
	if !bindingBrowser(c) || !target.valid() {
		return nil, errBindingRequest
	}
	ctx := c.Request.Context()
	uid, tid, name := middleware.UserID(c), middleware.TenantID(c), middleware.Username(c)
	u, err := h.clientApplicant(uid, name, tid)
	if err != nil {
		return nil, err
	}
	if err = h.Store.CheckTicketSubmitAllowed(name); err != nil {
		return nil, err
	}
	tpl, err := h.Store.ClientApplyTemplate(ctx, tid)
	if err != nil {
		return nil, clientTemplateError
	}
	p := &bindingPreview{}
	o := &p.options
	o.Username = name
	if err := o.resolveReviewers(u, tpl, h.Store.GetUserByUsername); err != nil {
		return nil, err
	}
	policy, err := readLogPolicy()
	if err != nil {
		return nil, errBindingUnavailable
	}
	p.rule, err = policy.Preview(tid, uid, target.Token, target.Ref, time.Now())
	if err != nil {
		return nil, errBindingUnavailable
	}
	sources, err := clientaccess.NormalizeSourceCIDRs(p.rule.Sources)
	if err != nil {
		return nil, errBindingUnavailable
	}
	p.snapshot, p.baseSources, err = h.Store.LogBindingPreview(ctx, p.rule)
	if err != nil {
		return nil, errBindingUnavailable
	}
	o.Defaults = store.ClientApplyDefaults{Scopes: store.ClientScopeHostLog, Sources: sources}
	o.Preview = store.ClientPreviewVersion(hostlog.BindMode, p.snapshot, target.Days, tpl, tpl.ClientBindingID, o.Stages, o.ids, o.Defaults)
	return p, nil
}

func bindingScope(b hostlog.Binding) gin.H {
	return gin.H{"scope": store.ClientScopeHostLog, "policy_ref": b.Ref, "host_instance_id": b.Host, "agent_id": b.Agent,
		"source_id": b.Source, "directory": b.Directory, "manifest": b.Manifest, "revision": b.Revision,
		"files": b.Files, "source_cidrs": b.Sources, "policy_expires_at": b.Expires}
}

func (h *TicketHandler) HostLogPreview(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	if !bindingBrowser(c) {
		c.JSON(403, gin.H{"message": "仅限本人登录申请"})
		return
	}
	var data json.RawMessage
	target := bindingTarget{Days: 90}
	if !hostlog.IsJSON(c.Request) || decodeClientRequest(c, &data) != nil || hostlog.Strict(data, &target) != nil || !target.valid() {
		c.JSON(400, gin.H{"message": errBindingRequest.Error()})
		return
	}
	p, err := h.prepareLogBinding(c, target)
	if err != nil {
		c.JSON(409, gin.H{"message": err.Error()})
		return
	}
	until, err := store.BindingDeadline(time.Now().UTC().Format(time.RFC3339), target.Days, p.snapshot.Expires)
	if err != nil || !until.After(time.Now()) {
		c.JSON(409, gin.H{"message": errBindingUnavailable.Error()})
		return
	}
	assignees := make([]string, len(p.options.Stages))
	for i, s := range p.options.Stages {
		assignees[i] = s.Approvers[0]
	}
	c.JSON(200, gin.H{"data": gin.H{"mode": hostlog.BindMode, "token_id": target.Token, "policy_ref": target.Ref,
		"days": target.Days, "expires_at": until, "base_source_cidrs": p.baseSources, "resource": bindingScope(p.rule),
		"approval_assignees": assignees, "preview_version": p.options.Preview, "reasons": bindingReasons}})
}

func (h *TicketHandler) submitLogBinding(c *gin.Context, req *bindingRequest) {
	c.Header("Cache-Control", "private, no-store")
	if !bindingBrowser(c) {
		c.JSON(403, gin.H{"message": "仅限本人登录申请"})
		return
	}
	p, err := h.prepareLogBinding(c, req.bindingTarget)
	if err != nil {
		c.JSON(409, gin.H{"message": err.Error()})
		return
	}
	o := p.options
	f, ids, err := o.selection(clientApplyRequest{Days: req.Days, Reason: req.Reason, Preview: req.Preview, Assignees: req.Assignees})
	if err != nil {
		c.JSON(409, gin.H{"message": err.Error()})
		return
	}
	it := &store.Issue{TenantID: p.snapshot.Tenant, Submitter: o.Username, AssignedTo: f.Stages[0].Assignee}
	a := &store.ClientApplication{Version: hostlog.BindingVersion, Mode: hostlog.BindMode, Binding: &p.snapshot, UserID: p.snapshot.User,
		Days: req.Days, Reason: req.Reason, Defaults: o.Defaults, ReviewerIDs: ids, ReviewedAt: make([]string, len(ids))}
	if err := h.Store.CreateClientApplication(c.Request.Context(), it, a, f, o.template, readLogPolicy); err != nil {
		c.JSON(409, gin.H{"message": store.ClientApplyMessage(err)})
		return
	}
	it.SQLContent = ""
	NotifyIssueCreatedAsync(h.Store, h.Secret, it)
	c.JSON(200, gin.H{"data": gin.H{"id": it.ID, "ticket_no": it.TicketNo, "mode": hostlog.BindMode}})
}

// Resolve from the approved definition on demand. Never copy paths into
// the ticket or expose the Agent endpoint or TLS configuration.
func (h *TicketHandler) bindingReviewScope(c *gin.Context, it *store.Issue, a *store.ClientApplication) (gin.H, bool) {
	s := a.Binding
	p, err := readLogPolicy()
	if err != nil {
		return nil, false
	}
	b, err := p.Draft(s.Identity, s.Ref, time.Now())
	if err != nil || b.Fingerprint() != s.ResourceVersion {
		return nil, false
	}
	snapshot, base, e := h.Store.LogBindingReview(c.Request.Context(), b, it.ID)
	until, expiryErr := store.BindingDeadline(it.CreatedAt, a.Days, s.Expires)
	if e != nil || snapshot != *s || expiryErr != nil || !until.After(time.Now()) {
		return nil, false
	}
	scope := bindingScope(b)
	scope["base_source_cidrs"], scope["expires_at"] = base, until
	return scope, true
}
