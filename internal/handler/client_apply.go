package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"auto-dba/internal/middleware"
	"auto-dba/internal/notify"
	"auto-dba/internal/store"
	"github.com/gin-gonic/gin"
)

type clientApplyRequest struct {
	HostLog         bool     `json:"host_log,omitempty"`
	ConfirmDelivery bool     `json:"confirm_personal_delivery,omitempty"`
	Days            int      `json:"days"`
	Reason          string   `json:"reason"`
	Preview         string   `json:"preview_version"`
	Assignees       []string `json:"approval_assignees"`
	CustomSources   string   `json:"custom_source_cidrs"`
}

type clientApplyOptions struct {
	Username           string                    `json:"username"`
	Tenant             string                    `json:"tenant"`
	Defaults           store.ClientApplyDefaults `json:"defaults"`
	TemplateName       string                    `json:"template_name,omitempty"`
	Stages             []store.ApproverStage     `json:"stages,omitempty"`
	Destinations       []string                  `json:"destinations,omitempty"`
	Preview            string                    `json:"preview_version,omitempty"`
	Blocked            string                    `json:"blocked,omitempty"`
	BlockedCode        string                    `json:"blocked_code,omitempty"`
	ActivePATCount     *int                      `json:"active_pat_count"`
	ExistingGrantCount int                       `json:"existing_grant_count,omitempty"`
	CurrentExpiresAt   string                    `json:"current_expires_at,omitempty"`
	existing           []store.ClientApplyGrantSnapshot
	template           *store.ApproverTemplate
	recipients         map[string]string
	ids                map[string]string
}

func (h *TicketHandler) clientApplicant(uid, name, tid string) (*store.User, error) {
	if uid == "" || name == "" || tid == "" {
		return nil, errors.New("请选择有效的申请租户")
	}
	u, err := h.Store.GetUserByID(uid)
	if err != nil || u == nil || u.Username != name || u.IsLoginBlocked() {
		return nil, errors.New("申请账号不可用")
	}
	if ok, err := h.Store.IsActiveTenantMember(tid, uid); err != nil || !ok {
		return nil, errors.New("申请人不是有效租户成员")
	}
	if ok, err := h.Store.UserHasURNInTenant(uid, tid, store.URNClientApply); err != nil || !ok {
		return nil, errors.New("申请人无客户端访问申请权限")
	}
	if _, err := h.Store.GetGlobalArg(store.ArgClientAccessEnabled); err != nil || !h.Store.ClientAccessEnabled() {
		return nil, errors.New("客户端访问已关闭或配置不可用")
	}
	return u, nil
}

func clientBrowser(c *gin.Context) bool {
	return !middleware.IsPATAuth(c) && !middleware.IsImpersonating(c) && middleware.UserID(c) != "" && middleware.Username(c) != ""
}

func (h *TicketHandler) prepareClientApply(c *gin.Context, o *clientApplyOptions, logOnly bool) error {
	uid, tid := middleware.UserID(c), middleware.TenantID(c)
	ctx := c.Request.Context()
	if !clientBrowser(c) {
		return errors.New("请用本人账号登录并退出代入模式")
	}
	o.Username = middleware.Username(c)
	u, err := h.clientApplicant(uid, o.Username, tid)
	if err != nil {
		return err
	}
	tenant, err := h.Store.GetTenant(tid)
	if err != nil || tenant == nil {
		return errors.New("无法读取申请租户")
	}
	o.Tenant = tenant.Name
	if o.Defaults, err = store.ClientDefaults(); err != nil {
		return err
	}
	if logOnly {
		o.Defaults.Scopes = store.ClientScopeHostLog
	}
	o.existing, err = h.Store.ClientApplyGrantsFor(ctx, uid, logOnly)
	if err != nil {
		return errors.New("授权状态读取失败，请稍后重试")
	}
	o.ExistingGrantCount = len(o.existing)
	if len(o.existing) == 1 {
		o.CurrentExpiresAt = o.existing[0].ExpiresAt
	}
	pending, err := h.Store.PendingClientApplyFor(ctx, uid, logOnly)
	if err != nil {
		return errors.New("待审工单读取失败，请稍后重试")
	}
	if pending != nil {
		name := pending.TenantID
		if t, err := h.Store.GetTenant(name); err == nil && t != nil {
			name = t.Name
		}
		return fmt.Errorf("已有待审工单 %s，申请租户为 %s", pending.TicketNo, name)
	}
	if err = h.Store.CheckTicketSubmitAllowed(o.Username); err != nil {
		return err
	}
	tpl, err := h.Store.ClientApplyTemplate(ctx, tid)
	if err != nil {
		return o.reviewError(tid, err, logOnly)
	}
	if err := o.resolveReviewers(u, tpl, h.Store.GetUserByUsername); err != nil {
		return o.reviewError(tid, err, logOnly)
	}
	o.Destinations, o.recipients, err = notify.ClientPATDestinations(h.Store, h.Secret, u, nil)
	if err != nil {
		return err
	}
	o.Preview = store.ClientPreviewVersion(uid, tid, tpl, o.Defaults, o.Stages, o.ids, o.recipients, o.existing)
	if tpl.ClientBindingID != "" {
		o.Preview = store.ClientPreviewVersion(o.Preview, tpl.ClientBindingID)
	}
	return nil
}

var clientTemplateError = errors.New("审核配置不完整，请联系平台管理员")

// 按模版保存顺序过滤候选。预览与提单都使用首位有效人选，申请人不能改派。
func (o *clientApplyOptions) resolveReviewers(applicant *store.User, tpl *store.ApproverTemplate, lookup func(string) (*store.User, error)) error {
	if tpl == nil || len(tpl.Stages) == 0 {
		return clientTemplateError
	}
	ids := make(map[string]string)
	// 同一账号可连续承担多个级别，单次预览内复用同一份账号状态。
	users := make(map[string]*store.User)
	stages := make([]store.ApproverStage, 0, len(tpl.Stages))
	for i, s := range tpl.Stages {
		stage := store.ApproverStage{Title: s.Title}
		candidates := store.ExpandApproverNames(s.Approvers)
		failure := reviewerFailure{templateID: tpl.ID, source: tpl.Scope, stage: i + 1, total: len(candidates)}
		if tpl.IsGlobal() && tpl.ClientBindingID != "" {
			failure.source = "legacy_global"
		}
		for _, candidate := range candidates {
			reviewer, ok := users[candidate]
			if !ok {
				var err error
				reviewer, err = lookup(candidate)
				if err != nil {
					failure.readFailed = true
					return &failure
				}
				users[candidate] = reviewer
			}
			if !failure.eligible(applicant, reviewer) {
				continue
			}
			stage.Approvers = append(stage.Approvers, reviewer.Username)
			ids[reviewer.Username] = reviewer.ID
		}
		if len(stage.Approvers) == 0 {
			return &failure
		}
		stages = append(stages, stage)
	}
	o.template, o.TemplateName, o.ids, o.Stages = tpl, tpl.Name, ids, stages
	return nil
}

func (h *TicketHandler) ClientApplyOptions(c *gin.Context) {
	var o clientApplyOptions
	logOnly := c.Query("host_log") == "true"
	if err := h.prepareClientApply(c, &o, logOnly); err != nil {
		o.Blocked = err.Error()
	}
	// 兼容旧页面的固定人选校验。新申请页无需读取流程字段。
	for i := range o.Stages {
		o.Stages[i].Approvers = o.Stages[i].Approvers[:1]
	}
	// 仅供申请页提醒。吊销或新签发令牌不影响申请预览版本、提交或终审。
	// 读取失败时返回 null，避免把未知的令牌状态当成零或阻止申请。
	if o.ExistingGrantCount == 0 {
		o.ActivePATCount = new(int)
	} else if n, err := h.Store.ClientApplyCountFor(c.Request.Context(), middleware.UserID(c), logOnly); err == nil {
		o.ActivePATCount = &n
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(http.StatusOK, gin.H{"data": o})
}

func (o *clientApplyOptions) selection(req clientApplyRequest) (*store.ApprovalFlow, []string, error) {
	if req.Preview == "" || req.Preview != o.Preview {
		return nil, nil, errors.New("申请配置已变化，请刷新后重新确认")
	}
	if req.Days < 1 || req.Days > 90 || strings.TrimSpace(req.Reason) == "" || strings.ContainsRune(req.Reason, 0) || utf8.RuneCountInString(req.Reason) > 1000 {
		return nil, nil, errors.New("请填写申请原因（最多 1000 字）和 1 至 90 的整数天数")
	}
	if o.template == nil || len(o.Stages) == 0 {
		return nil, nil, clientTemplateError
	}
	if len(req.Assignees) != 0 && len(req.Assignees) != len(o.Stages) {
		return nil, nil, errors.New("申请配置已变化，请刷新后重新确认")
	}
	f := &store.ApprovalFlow{TemplateID: o.template.ID, TemplateName: o.TemplateName}
	var ids []string
	for i, s := range o.Stages {
		if len(s.Approvers) == 0 || o.ids[s.Approvers[0]] == "" {
			return nil, nil, clientTemplateError
		}
		name := s.Approvers[0]
		if len(req.Assignees) > 0 && req.Assignees[i] != "" && req.Assignees[i] != name {
			return nil, nil, errors.New("申请配置已变化，请刷新后重新确认")
		}
		f.Stages = append(f.Stages, store.ApprovalFlowStage{Title: s.Title, Approvers: s.Approvers, Assignee: name})
		ids = append(ids, o.ids[name])
	}
	return f, ids, nil
}

func decodeClientRequest(c *gin.Context, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 32768))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil || dec.Decode(new(any)) != io.EOF {
		return errors.New("申请参数无效，请刷新后重试")
	}
	return nil
}

func (h *TicketHandler) SubmitClientApply(c *gin.Context) {
	var req clientApplyRequest
	binding, err := decodeApplication(c, &req)
	if err != nil {
		c.JSON(400, gin.H{"message": err.Error()})
		return
	}
	if binding != nil {
		h.submitLogBinding(c, binding)
		return
	}
	if req.HostLog && !req.ConfirmDelivery {
		c.JSON(400, gin.H{"message": "日志令牌仅通过预览中已获授权的本人渠道交付，请先确认"})
		return
	}
	var o clientApplyOptions
	if err := h.prepareClientApply(c, &o, req.HostLog); err != nil {
		c.JSON(409, gin.H{"message": err.Error()})
		return
	}
	f, ids, err := o.selection(req)
	if err != nil {
		c.JSON(400, gin.H{"message": err.Error()})
		return
	}
	settings, custom, err := store.ClientApplySettings(req.CustomSources)
	if err != nil {
		c.JSON(400, gin.H{"message": store.ClientApplyMessage(err)})
		return
	}
	settings.Scopes = o.Defaults.Scopes
	it := &store.Issue{TenantID: middleware.TenantID(c), Submitter: o.Username, AssignedTo: f.Stages[0].Assignee}
	a := &store.ClientApplication{Version: 1, UserID: middleware.UserID(c), Days: req.Days, Reason: strings.TrimSpace(req.Reason), Defaults: settings, CustomSources: custom,
		ReviewerIDs: ids, ReviewedAt: make([]string, len(ids)), Recipients: o.recipients, ExistingGrants: o.existing}
	if err := h.Store.CreateClientApplication(c.Request.Context(), it, a, f, o.template); err != nil {
		var templateErr *store.ClientTemplateError
		message := store.ClientApplyMessage(err)
		if !req.HostLog && errors.As(err, &templateErr) {
			message = o.reviewError(it.TenantID, err, false).Error()
		}
		c.JSON(409, gin.H{"message": message})
		return
	}
	it.SQLContent = ""
	NotifyIssueCreatedAsync(h.Store, h.Secret, it)
	c.JSON(200, gin.H{"data": gin.H{"id": it.ID, "ticket_no": it.TicketNo}})
}

// 参与者按快照中的稳定账号 ID 核对。代审资格另按真实登录身份核验。
func clientActor(c *gin.Context, it *store.Issue) (owner, reviewer, participant bool) {
	if !clientBrowser(c) {
		return
	}
	return store.ClientIssueRoles(it, middleware.UserID(c), middleware.Username(c))
}

// 普通参与者在代入会话只能查看工作租户内的申请。
func clientVisibleDetail(c *gin.Context, it *store.Issue) *store.Issue {
	if !middleware.IsImpersonating(c) {
		return clientVisibleIssue(c, it)
	}
	tid := middleware.TenantID(c)
	if middleware.IsPATAuth(c) || tid == "" || it == nil || it.TenantID != tid {
		return nil
	}
	owner, _, participant := store.ClientIssueRoles(it, middleware.UserID(c), middleware.Username(c))
	if owner || participant {
		return it
	}
	return nil
}

func clientVisibleIssue(c *gin.Context, it *store.Issue) *store.Issue {
	owner, _, participant := clientActor(c, it)
	if owner || participant {
		return it
	}
	return nil
}

func (h *TicketHandler) canReviewClient(c *gin.Context, it *store.Issue, a *store.ClientApplication) bool {
	if a.Binding != nil && !bindingBrowser(c) {
		return false
	}
	_, assigned, _ := clientActor(c, it)
	return assigned || middleware.TicketReviewRole(c, h.Store).CanReviewClient(middleware.ReviewActor(c), a.UserID, it.Submitter)
}

func (h *TicketHandler) clientApplyDetail(c *gin.Context, it *store.Issue) {
	a, f, err := store.ParseClientApplication(it)
	if err != nil {
		c.JSON(409, gin.H{"message": err.Error()})
		return
	}
	owner, _, _ := clientActor(c, it)
	reviewer := h.canReviewClient(c, it, a)
	pending := it.Status == store.StatusPending
	view := gin.H{"days": a.Days, "reason": a.Reason, "defaults": a.Defaults, "reviewed_at": a.ReviewedAt, "flow": f, "can_cancel": pending && owner,
		"existing_grant_count": len(a.ExistingGrants)}
	if middleware.IsImpersonating(c) && !reviewer {
		view["read_only"] = true
	}
	if a.Binding != nil {
		c.Header("Cache-Control", "private, no-store")
		view["mode"], view["policy_ref"], view["token_id"] = a.Mode, a.Binding.Ref, a.Binding.Token
		if pending && bindingBrowser(c) && (owner || reviewer) {
			if resource, ok := h.bindingReviewScope(c, it, a); ok {
				view["resource"], view["resource_version"] = resource, a.Binding.ResourceVersion
			} else {
				view["resource_unavailable"] = true
			}
		}
	}
	if a.AdminSelfReview {
		self := make([]bool, len(a.ReviewerIDs))
		for i, id := range a.ReviewerIDs {
			self[i] = id == a.UserID
		}
		view["self_review_stages"] = self
	}
	if a.CustomSources != "" {
		view["custom_source_cidrs"] = a.CustomSources
	}
	it.SQLContent, it.ApprovalFlow, it.Exec = "", "", nil
	if it.Status == store.StatusExecuted {
		var r store.ClientApplyResult
		if json.Unmarshal([]byte(it.ExecuteResult), &r) == nil {
			gs, ps, err := h.Store.ClientApplyStatus(c.Request.Context(), a.UserID, r)
			if err != nil {
				gs, ps = "unknown", "unknown"
			}
			view["grant_status"], view["token_status"], view["result"] = gs, ps, r
		}
	}
	if a.Binding != nil {
		it.ExecuteResult = ""
	}
	it.Exec = view
	c.JSON(200, gin.H{"data": it, "can_approve": pending && reviewer, "can_transfer": false, "can_stop": false})
}

func (h *TicketHandler) reviewClientApply(c *gin.Context, it *store.Issue, reject bool) {
	var req struct {
		Stage   *int            `json:"expected_stage"`
		Version json.RawMessage `json:"expected_resource_version"`
		Reason  string          `json:"reason"`
	}
	if decodeClientRequest(c, &req) != nil || req.Stage == nil {
		c.JSON(400, gin.H{"message": "请刷新并确认当前审核级别"})
		return
	}
	a, f, err := store.ParseClientApplication(it)
	if err != nil || it.Status != store.StatusPending || f.Current != *req.Stage {
		c.JSON(409, gin.H{"message": store.ErrClientReviewChanged.Error()})
		return
	}
	if a.Binding == nil && req.Version != nil {
		c.JSON(400, gin.H{"message": "请刷新并确认当前审核级别"})
		return
	}
	if !h.canReviewClient(c, it, a) {
		c.JSON(403, gin.H{"message": store.ErrClientReviewForbidden.Error()})
		return
	}
	if a.Binding != nil && !reject {
		var version string
		if json.Unmarshal(req.Version, &version) != nil || version != a.Binding.ResourceVersion {
			c.JSON(409, gin.H{"message": "请在支持日志授权的客户端核对资源范围并确认资源版本，审批不会签发令牌"})
			return
		}
		if _, ok := h.bindingReviewScope(c, it, a); !ok {
			c.JSON(409, gin.H{"message": errBindingUnavailable.Error()})
			return
		}
	}
	actor := middleware.ReviewActor(c)
	var reason, passed, next string
	if reject {
		reason = strings.TrimSpace(req.Reason)
		if a.Binding != nil && strings.Contains(reason, store.PATPrefix) {
			c.JSON(400, gin.H{"message": "驳回原因不得包含凭证"})
			return
		}
		if reason == "" || utf8.RuneCountInString(reason) > 1000 {
			c.JSON(400, gin.H{"message": "请填写驳回原因（最多 1000 字）"})
			return
		}
		passed = markApprovalFlowRejected(f, actor.Username)
	} else {
		var advanced bool
		advanced, passed, next, _, err = advanceApprovalFlow(f, actor.Username)
		if err != nil {
			c.JSON(409, gin.H{"message": err.Error()})
			return
		}
		if !advanced && a.Binding == nil {
			u, err := h.clientApplicant(a.UserID, it.Submitter, it.TenantID)
			if err != nil {
				c.JSON(409, gin.H{"message": err.Error()})
				return
			}
			if len(a.Recipients) == 0 {
				c.JSON(409, gin.H{"message": "缺少原收件身份，请撤销后重新申请"})
				return
			}
			if _, _, err = notify.ClientPATDestinations(h.Store, h.Secret, u, a.Recipients); err != nil {
				c.JSON(409, gin.H{"message": err.Error()})
				return
			}
		}
	}
	result, raw, err := h.Store.SaveClientReview(c.Request.Context(), it, actor, f, reason, readLogPolicy)
	if errors.Is(err, store.ErrClientReviewForbidden) {
		c.JSON(403, gin.H{"message": err.Error()})
		return
	}
	if err != nil {
		c.JSON(409, gin.H{"message": store.ClientApplyMessage(err)})
		return
	}
	it.SQLContent = ""
	it.ApprovalFlow, _ = store.EncodeApprovalFlow(f)
	it.AssignedTo = f.Stages[f.Current].Assignee
	if result.LogGrantID != "" {
		c.Header("Cache-Control", "private, no-store")
		c.JSON(200, gin.H{"data": result, "approval": it.ID, "message": "日志授权已批准，待管理员关联已审核的策略"})
		return
	}
	if result.GrantID != "" {
		if raw != "" {
			go notify.DeliverClientPAT(h.Store, h.Secret, it.ID, it.TicketNo, a.UserID, it.Submitter, a.Recipients, result, raw)
		}
		c.JSON(200, gin.H{"data": result, "message": "已开通，令牌已签发"})
		return
	}
	if reject {
		NotifyIssueRejectedAsync(h.Store, h.Secret, it, passed, reason)
	} else {
		NotifyIssueStageAdvancedAsync(h.Store, h.Secret, it, passed, next)
	}
	c.JSON(200, gin.H{"ok": true})
}
