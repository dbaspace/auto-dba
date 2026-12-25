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
	Days          int      `json:"days"`
	Reason        string   `json:"reason"`
	Preview       string   `json:"preview_version"`
	Assignees     []string `json:"approval_assignees"`
	CustomSources string   `json:"custom_source_cidrs"`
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

func (h *TicketHandler) prepareClientApply(c *gin.Context, o *clientApplyOptions) error {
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
	o.existing, err = h.Store.ClientApplyGrants(ctx, uid)
	if err != nil {
		return errors.New("授权状态读取失败，请稍后重试")
	}
	o.ExistingGrantCount = len(o.existing)
	if len(o.existing) == 1 {
		o.CurrentExpiresAt = o.existing[0].ExpiresAt
	}
	pending, err := h.Store.PendingClientApply(ctx, uid)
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
		var validation store.ClientApplyError
		if errors.As(err, &validation) {
			return clientTemplateError
		}
		return errors.New("审核配置读取失败，请稍后重试")
	}
	if err := o.resolveReviewers(u, tpl, h.Store.GetUserByUsername); err != nil {
		return err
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
	for _, s := range tpl.Stages {
		stage := store.ApproverStage{Title: s.Title}
		for _, candidate := range store.ExpandApproverNames(s.Approvers) {
			reviewer, ok := users[candidate]
			if !ok {
				var err error
				reviewer, err = lookup(candidate)
				if err != nil {
					return errors.New("审核配置读取失败，请稍后重试")
				}
				users[candidate] = reviewer
			}
			if reviewer == nil || reviewer.IsLoginBlocked() ||
				!store.ValidClientReviewer(applicant.ID, applicant.Username, reviewer.ID, reviewer.Username, true) {
				continue
			}
			stage.Approvers = append(stage.Approvers, reviewer.Username)
			ids[reviewer.Username] = reviewer.ID
		}
		if len(stage.Approvers) == 0 {
			return clientTemplateError
		}
		stages = append(stages, stage)
	}
	o.template, o.TemplateName, o.ids, o.Stages = tpl, tpl.Name, ids, stages
	return nil
}

func (h *TicketHandler) ClientApplyOptions(c *gin.Context) {
	var o clientApplyOptions
	if err := h.prepareClientApply(c, &o); err != nil {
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
	} else if n, err := h.Store.ClientApplyActivePATCount(c.Request.Context(), middleware.UserID(c)); err == nil {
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
	if err := decodeClientRequest(c, &req); err != nil {
		c.JSON(400, gin.H{"message": err.Error()})
		return
	}
	var o clientApplyOptions
	if err := h.prepareClientApply(c, &o); err != nil {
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
	it := &store.Issue{TenantID: middleware.TenantID(c), Submitter: o.Username, AssignedTo: f.Stages[0].Assignee}
	a := &store.ClientApplication{Version: 1, UserID: middleware.UserID(c), Days: req.Days, Reason: strings.TrimSpace(req.Reason), Defaults: settings, CustomSources: custom,
		ReviewerIDs: ids, ReviewedAt: make([]string, len(ids)), Recipients: o.recipients, ExistingGrants: o.existing}
	if err := h.Store.CreateClientApplication(c.Request.Context(), it, a, f, o.template); err != nil {
		c.JSON(409, gin.H{"message": store.ClientApplyMessage(err)})
		return
	}
	it.SQLContent = ""
	NotifyIssueCreatedAsync(h.Store, h.Secret, it)
	c.JSON(200, gin.H{"data": gin.H{"id": it.ID, "ticket_no": it.TicketNo}})
}

// 参与者按快照中的稳定账号 ID 核对。未来级别候选人、管理员和白名单没有代审权。
func clientActor(c *gin.Context, it *store.Issue) (owner, reviewer, participant bool) {
	if !clientBrowser(c) {
		return
	}
	return store.ClientIssueRoles(it, middleware.UserID(c), middleware.Username(c))
}

// 只供工单详情 GET 使用。代入会话必须匹配实际工作租户，不能用平台汇总范围判断。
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

func (h *TicketHandler) clientApplyDetail(c *gin.Context, it *store.Issue) {
	a, f, err := store.ParseClientApplication(it)
	if err != nil {
		c.JSON(409, gin.H{"message": err.Error()})
		return
	}
	owner, reviewer, _ := clientActor(c, it)
	pending := it.Status == store.StatusPending
	view := gin.H{"days": a.Days, "reason": a.Reason, "defaults": a.Defaults, "reviewed_at": a.ReviewedAt, "flow": f, "can_cancel": pending && owner,
		"existing_grant_count": len(a.ExistingGrants)}
	if middleware.IsImpersonating(c) {
		view["read_only"] = true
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
	it.Exec = view
	c.JSON(200, gin.H{"data": it, "can_approve": pending && reviewer, "can_transfer": false, "can_stop": false})
}

func (h *TicketHandler) reviewClientApply(c *gin.Context, it *store.Issue, reject bool) {
	var req struct {
		Stage  *int   `json:"expected_stage"`
		Reason string `json:"reason"`
	}
	if decodeClientRequest(c, &req) != nil || req.Stage == nil {
		c.JSON(400, gin.H{"message": "请刷新并确认当前审核级别"})
		return
	}
	_, reviewer, _ := clientActor(c, it)
	if !reviewer {
		c.JSON(403, gin.H{"message": "仅当前指定审核人可处理"})
		return
	}
	actor, err := h.Store.GetUserByID(middleware.UserID(c))
	if err != nil || actor == nil || actor.Username != it.AssignedTo || actor.IsLoginBlocked() {
		c.JSON(403, gin.H{"message": "审核账号不可用"})
		return
	}
	a, f, err := store.ParseClientApplication(it)
	if err != nil || f.Current != *req.Stage {
		c.JSON(409, gin.H{"message": store.ErrClientReviewChanged.Error()})
		return
	}
	if it.Status == store.StatusExecuted && !reject {
		var result store.ClientApplyResult
		if json.Unmarshal([]byte(it.ExecuteResult), &result) != nil {
			c.JSON(409, gin.H{"message": "请刷新查看工单状态"})
			return
		}
		c.JSON(200, gin.H{"data": result, "message": "已开通，令牌已签发"})
		return
	}
	if it.Status != store.StatusPending {
		c.JSON(409, gin.H{"message": store.ErrClientReviewChanged.Error()})
		return
	}
	var reason, passed, next string
	if reject {
		reason = strings.TrimSpace(req.Reason)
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
		if !advanced {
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
	result, raw, err := h.Store.SaveClientReview(c.Request.Context(), it, actor.ID, f, reason)
	if err != nil {
		c.JSON(409, gin.H{"message": store.ClientApplyMessage(err)})
		return
	}
	it.SQLContent = ""
	it.ApprovalFlow, _ = store.EncodeApprovalFlow(f)
	it.AssignedTo = f.Stages[f.Current].Assignee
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
