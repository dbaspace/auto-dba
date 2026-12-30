package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"auto-dba/internal/clientaccess"
	"github.com/google/uuid"
)

const clientGrantPrefix = "client-apply-"

// 只把业务校验信息返回给申请人或审核人，驱动错误可能包含工单快照或令牌元数据。
type ClientApplyError string

func (e ClientApplyError) Error() string { return string(e) }
func ClientApplyMessage(err error) string {
	var validation ClientApplyError
	if errors.As(err, &validation) {
		return validation.Error()
	}
	return "客户端访问申请处理失败，请刷新查看工单状态或联系管理员"
}

func (g *ClientAccessGrant) FromClientApplication() bool {
	return g != nil && strings.HasPrefix(g.ID, clientGrantPrefix)
}

// ClientApplyDefaults 是申请页和审批快照展示的生效值，入库时配额留零以跟随平台默认值。
type ClientApplyDefaults struct {
	Sources     string `json:"source_cidrs"`
	Scopes      string `json:"scopes"`
	Concurrency int    `json:"query_concurrency"`
	Timeout     int    `json:"query_timeout_sec"`
}

func ClientDefaults() (ClientApplyDefaults, error) {
	s, err := clientaccess.NormalizeSourceCIDRs("61.49.49.50,10.110.0.0/16")
	if err != nil || s != "61.49.49.50\n10.110.0.0/16" {
		return ClientApplyDefaults{}, ClientApplyError("客户端默认来源配置异常")
	}
	return ClientApplyDefaults{s, ClientScopeQuery, DefaultPATQueryConcurrency, DefaultPATQueryTimeoutSec}, nil
}

// ClientApplySettings 在服务端合并自定义来源与必保留的默认来源。只在申请工单中限制任意来源。
func ClientApplySettings(raw string) (ClientApplyDefaults, string, error) {
	d, err := ClientDefaults()
	if err != nil || strings.TrimSpace(raw) == "" {
		return d, "", err
	}
	normalized, err := clientaccess.NormalizeSourceCIDRs(raw)
	if err != nil {
		return ClientApplyDefaults{}, "", ClientApplyError("自定义来源地址无效，请填写 IP 或 CIDR 网段，多个地址用逗号或换行分隔")
	}
	base := strings.Split(d.Sources, "\n")
	var extra []string
	for _, source := range strings.Split(normalized, "\n") {
		if source == "0.0.0.0" || strings.HasSuffix(source, "/0") {
			return ClientApplyDefaults{}, "", ClientApplyError("自定义来源地址不能放行任意来源，请填写具体 IP 或网段")
		}
		if !slices.Contains(base, source) {
			extra = append(extra, source)
		}
	}
	custom := strings.Join(extra, "\n")
	if custom != "" {
		d.Sources = custom + "\n" + d.Sources
	}
	return d, custom, nil
}

// ValidClientReviewer 仅限客户端访问工单。申请人与审核人身份重叠时，只有内置 admin
// 在用户名、稳定 ID 均相符且本单允许自审的情况下才可被指派。
func ValidClientReviewer(uid, username, reviewerID, reviewer string, allowSelf bool) bool {
	if uid == "" || username == "" || reviewerID == "" || reviewer == "" {
		return false
	}
	if uid != reviewerID {
		return !strings.EqualFold(username, reviewer)
	}
	return allowSelf && username == reviewer && IsBuiltinAdminUser(&User{Username: username})
}

type ClientApplication struct {
	Mode            string              `json:"mode,omitempty"`
	Binding         *LogBindingSnapshot `json:"binding,omitempty"`
	Version         int                 `json:"version"`
	UserID          string              `json:"user_id"`
	Days            int                 `json:"days"`
	Reason          string              `json:"reason"`
	Defaults        ClientApplyDefaults `json:"defaults"`
	ReviewerIDs     []string            `json:"reviewer_ids"`
	ReviewedAt      []string            `json:"reviewed_at"`
	Reviews         []ClientReviewAudit `json:"reviews,omitempty"`
	CustomSources   string              `json:"custom_source_cidrs,omitempty"`
	AdminSelfReview bool                `json:"admin_self_review,omitempty"`
	// 只保存提单时已核实的个人渠道指纹。
	Recipients     map[string]string          `json:"recipients"`
	ExistingGrants []ClientApplyGrantSnapshot `json:"existing_grants,omitempty"`
}

func ParseClientApplication(it *Issue) (*ClientApplication, *ApprovalFlow, error) {
	var a ClientApplication
	if it == nil {
		return nil, nil, ClientApplyError("客户端访问申请不存在")
	}
	f := ParseApprovalFlow(it.ApprovalFlow)
	if it.IssueType != IssueTypeClientAccessApply || json.Unmarshal([]byte(it.SQLContent), &a) != nil ||
		!a.validBinding(it) || a.UserID == "" || a.Days < 1 || a.Days > 90 ||
		f == nil || f.Current < 0 || f.Current >= len(f.Stages) ||
		len(f.Stages) != len(a.ReviewerIDs) || len(a.ReviewedAt) != len(f.Stages) ||
		f.Stages[f.Current].Assignee != it.AssignedTo {
		return nil, nil, ClientApplyError("客户端访问申请快照无效")
	}
	for i, stage := range f.Stages {
		if !ValidClientReviewer(a.UserID, it.Submitter, a.ReviewerIDs[i], stage.Assignee, a.AdminSelfReview) {
			return nil, nil, ClientApplyError("审核人信息无效")
		}
		if a.ReviewerIDs[i] == a.UserID && (f.TemplateID == "" || len(stage.Approvers) == 0 || stage.Approvers[0] != stage.Assignee) {
			return nil, nil, ClientApplyError("审核人信息无效")
		}
	}
	return &a, f, nil
}

func lockClientTemplate(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('global/client_access_apply'))`)
	return err
}

func lockClientUser(ctx context.Context, tx *sql.Tx, uid string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "client-access/"+uid)
	return err
}

type clientQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// ClientTemplateError 保留失败位置。客户端只接收经过映射的提示，原业务错误仍供旧调用方识别。
type ClientTemplateError struct {
	Source, TemplateID, Reason string
	cause                      error
}

func (e *ClientTemplateError) Error() string { return ClientApplyMessage(e.cause) }
func (e *ClientTemplateError) Unwrap() error { return e.cause }

const ClientGlobalMissing = ClientApplyError("尚未配置「客户端访问申请」全局审核人模版，请联系平台管理员")

func globalClientTemplate(ctx context.Context, q clientQuery, bound string, lock bool) (*ApproverTemplate, error) {
	source := "global"
	if bound != "" {
		source = "legacy_global"
	}
	failure := func(reason string, err error) error {
		return &ClientTemplateError{source, bound, reason, err}
	}
	stmt := approverTemplateSelect + ` WHERE t.scope='global' AND t.tenant_id='' AND t.issue_type=$1 LIMIT 2`
	if lock {
		stmt += " FOR SHARE"
	}
	rows, err := q.QueryContext(ctx, stmt, IssueTypeClientAccessApply)
	if err != nil {
		return nil, failure("global_read", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if rows.Err() != nil {
			return nil, failure("global_read", rows.Err())
		}
		return nil, failure("global_missing", ClientGlobalMissing)
	}
	t, err := scanApproverTemplate(rows)
	if err != nil {
		return nil, failure("global_read", err)
	}
	if rows.Next() {
		return nil, failure("global_duplicate", ClientApplyError("存在多份「客户端访问申请」全局模版，请联系平台管理员"))
	}
	if err := rows.Err(); err != nil {
		return nil, failure("global_read", err)
	}
	if len(t.Stages) == 0 {
		return nil, &ClientTemplateError{source, t.ID, "empty_stages", ClientApplyError("客户端访问申请全局模版没有审核级别")}
	}
	return t, nil
}

// 普通工单的宽松解析会把损坏的绑定视作未配置。客户端申请只能在明确未绑定时使用默认流程。
func clientBindingID(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	var slots map[string]*string
	if err := json.Unmarshal([]byte(raw), &slots); err != nil || slots == nil {
		return "", errors.New("租户审核人模版绑定数据无效")
	}
	id, ok := slots[IssueTypeClientAccessApply]
	if !ok {
		return "", nil
	}
	if id == nil {
		return "", errors.New("客户端访问申请绑定数据无效")
	}
	return strings.TrimSpace(*id), nil
}

type clientTemplateQuery interface {
	clientQuery
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readClientBinding(ctx context.Context, q clientTemplateQuery, tenantID string, lock bool) (string, error) {
	if tenantID == "" {
		return "", errors.New("无法确认申请租户")
	}
	stmt := `SELECT COALESCE(approver_template_by_type,'') FROM tbl_tenants WHERE id=$1`
	if lock {
		stmt += " FOR SHARE"
	}
	var raw string
	if err := q.QueryRowContext(ctx, stmt, tenantID).Scan(&raw); err != nil {
		return "", &ClientTemplateError{Source: "binding", Reason: "binding_read", cause: err}
	}
	id, err := clientBindingID(raw)
	if err != nil {
		return "", &ClientTemplateError{Source: "binding", Reason: "binding_decode", cause: err}
	}
	return id, nil
}

func resolveClientTemplate(ctx context.Context, q clientTemplateQuery, tenantID, bound string, lock bool) (*ApproverTemplate, error) {
	if bound == "" {
		return globalClientTemplate(ctx, q, bound, lock)
	}
	stmt := approverTemplateSelect + " WHERE t.id=$1"
	if lock {
		stmt += " FOR SHARE"
	}
	t, err := scanApproverTemplate(q.QueryRowContext(ctx, stmt, bound))
	// 找不到模版时，损坏的绑定字段可能是任意文本，只允许合法模版 ID 进入诊断记录。
	logID := bound
	if t == nil && uuid.Validate(bound) != nil {
		logID = ""
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, &ClientTemplateError{"binding", logID, "template_read", err}
	}
	invalid := func(reason string) error {
		return &ClientTemplateError{"binding", logID, reason, ClientApplyError("审核配置不完整，请联系管理员")}
	}
	switch {
	case t == nil || t.ID != bound:
		return nil, invalid("template_missing")
	case t.IssueType != IssueTypeClientAccessApply:
		return nil, invalid("wrong_type")
	case len(t.Stages) == 0:
		return nil, invalid("empty_stages")
	}
	if t.IsGlobal() {
		// 旧数据可能直接引用全局模版。仅兼容仍指向唯一默认模版的引用。
		t, err = globalClientTemplate(ctx, q, bound, lock)
		if err != nil {
			return nil, err
		}
		if t.ID != bound {
			return nil, invalid("stale_global")
		}
	} else if t.Scope != ApproverScopeTenant || t.TenantID != tenantID {
		return nil, invalid("wrong_scope")
	}
	t.ClientBindingID = bound
	return t, nil
}

func (d *DB) ClientApplyTemplate(ctx context.Context, tenantID string) (*ApproverTemplate, error) {
	id, err := readClientBinding(ctx, d, tenantID, false)
	if err != nil {
		return nil, err
	}
	return resolveClientTemplate(ctx, d, tenantID, id, false)
}

// ClientPreviewVersion 同时覆盖租户、候选人的稳定身份、模版内容和收件人指纹。
func ClientPreviewVersion(parts ...any) string {
	data, _ := json.Marshal(parts)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func pendingClientApply(ctx context.Context, q clientQuery, uid, except string, logOnly bool) (*Issue, error) {
	rows, err := q.QueryContext(ctx, `SELECT ticket_no,tenant_id FROM tbl_issues
 WHERE issue_type=$1 AND status='pending' AND id<>$2
 AND CASE WHEN issue_type=$1 THEN sql_content::jsonb->>'user_id' END=$3
 AND COALESCE(CASE WHEN issue_type=$1 THEN sql_content::jsonb->>'mode' END,'')<>'bind_host_log'
 AND (COALESCE(CASE WHEN issue_type=$1 THEN sql_content::jsonb->'defaults'->>'scopes' END,'')='host_log.read')=$4 LIMIT 1`, IssueTypeClientAccessApply, except, uid, logOnly)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var it Issue
	if err := rows.Scan(&it.TicketNo, &it.TenantID); err != nil {
		return nil, err
	}
	return &it, nil
}

func (d *DB) PendingClientApply(ctx context.Context, uid string) (*Issue, error) {
	return pendingClientApply(ctx, d, uid, "", false)
}

func lockClientAccount(ctx context.Context, tx *sql.Tx, uid, username string) error {
	var disabled, failed int
	var locked, cooldown string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(u.login_disabled,0),COALESCE(u.failed_login_count,0),COALESCE(u.locked_at,''),COALESCE(a.cooldown_until,'')
 FROM tbl_users u LEFT JOIN tbl_login_attempt a ON a.username=LOWER(u.username) WHERE u.id=$1 AND u.username=$2 FOR SHARE OF u`, uid, username).Scan(&disabled, &failed, &locked, &cooldown)
	if err != nil || previewLoginBlocked(disabled, failed, locked, cooldown, time.Now()) {
		return ClientApplyError("账号已变更或不可用")
	}
	return nil
}

// ClientApplyGrantSnapshot 仅用于识别审批期间的授权变动，不复制原授权的权限或令牌。
type ClientApplyGrantSnapshot struct {
	Fingerprint string `json:"fingerprint"`
	ExpiresAt   string `json:"expires_at"`
}

func (d *DB) ClientApplyGrants(ctx context.Context, uid string) ([]ClientApplyGrantSnapshot, error) {
	return clientApplyGrants(ctx, d, uid, false, false)
}

func (d *DB) ClientApplyGrantsFor(ctx context.Context, uid string, logOnly bool) ([]ClientApplyGrantSnapshot, error) {
	return clientApplyGrants(ctx, d, uid, false, logOnly)
}
func (d *DB) PendingClientApplyFor(ctx context.Context, uid string, logOnly bool) (*Issue, error) {
	return pendingClientApply(ctx, d, uid, "", logOnly)
}

func clientApplyGrants(ctx context.Context, q clientQuery, uid string, lock, logOnly bool) ([]ClientApplyGrantSnapshot, error) {
	stmt := `SELECT id,expires_at,updated_at,source_cidrs,query_concurrency,query_timeout_sec,COALESCE(allowed_tenant_ids,''),scopes,tenant_id
 FROM tbl_client_access_grants WHERE user_id=$1 AND status='active' ORDER BY created_at DESC,id`
	if lock {
		stmt += " FOR SHARE"
	}
	rows, err := q.QueryContext(ctx, stmt, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var grants []ClientApplyGrantSnapshot
	for rows.Next() {
		var g ClientAccessGrant
		if err := rows.Scan(&g.ID, &g.ExpiresAt, &g.UpdatedAt, &g.SourceCIDRs, &g.QueryConcurrency, &g.QueryTimeoutSec, &g.AllowedTenants, &g.Scopes, &g.TenantID); err != nil {
			return nil, err
		}
		if !bindingGrant(g.ID) && (g.Scopes == ClientScopeHostLog) == logOnly && !grantExpired(g.ExpiresAt) {
			grants = append(grants, ClientApplyGrantSnapshot{
				Fingerprint: ClientPreviewVersion(g.ID, g.UpdatedAt, g.SourceCIDRs, g.QueryConcurrency, g.QueryTimeoutSec, g.AllowedTenants, g.Scopes, g.TenantID),
				ExpiresAt:   g.ExpiresAt,
			})
		}
	}
	return grants, rows.Err()
}

// ClientApplyActivePATCount 只统计本人的令牌，不沿用管理员可查看所有令牌的列表范围。
// 与令牌校验一致，令牌和绑定授权必须同时有效。
func (d *DB) ClientApplyActivePATCount(ctx context.Context, uid string) (int, error) {
	return d.ClientApplyCountFor(ctx, uid, false)
}
func (d *DB) ClientApplyCountFor(ctx context.Context, uid string, logOnly bool) (int, error) {
	scopeFilter := " AND g.scopes <> 'host_log.read'"
	if logOnly {
		scopeFilter = " AND g.scopes = 'host_log.read'"
	}
	rows, err := d.QueryContext(ctx, `SELECT COALESCE(p.revoked_at,''),p.expires_at,g.expires_at
 FROM tbl_client_pats p JOIN tbl_client_access_grants g ON g.id=p.grant_id AND g.user_id=p.user_id
 WHERE p.user_id=? AND g.status=?`+scopeFilter, uid, ClientAccessStatusActive)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	now := time.Now()
	count := 0
	for rows.Next() {
		var revoked, expires, grantExpires string
		if err := rows.Scan(&revoked, &expires, &grantExpires); err != nil {
			return 0, err
		}
		if PATDisplayStatus(revoked, expires, now) == ClientAccessStatusActive && !patExpired(grantExpires, now) {
			count++
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return count, nil
}

// 在用户锁内复核开关、成员、角色权限和跨租户冲突，手工开通也持有同一把锁。
func checkClientEligibility(ctx context.Context, tx *sql.Tx, it *Issue, a *ClientApplication, policy []LogPolicyReader) error {
	uid := a.UserID
	if err := lockClientUser(ctx, tx, uid); err != nil {
		return err
	}
	if err := lockClientAccount(ctx, tx, uid, it.Submitter); err != nil {
		return err
	}
	var enabled string
	err := tx.QueryRowContext(ctx, `SELECT value FROM tbl_global_args WHERE key=$1 FOR SHARE`, ArgClientAccessEnabled).Scan(&enabled)
	if (err != nil && !errors.Is(err, sql.ErrNoRows)) || !clientAccessEnabledValue(enabled) {
		return ClientApplyError("客户端访问未开启或配置不可用")
	}
	var roles string
	err = tx.QueryRowContext(ctx, `SELECT m.role_ids FROM tbl_tenant_members m JOIN tbl_tenants t ON t.id=m.tenant_id
 WHERE m.user_id=$1 AND m.tenant_id=$2 AND m.status=$3 AND t.status=$4 FOR SHARE`, uid, it.TenantID, MemberStatusActive, TenantStatusActive).Scan(&roles)
	if err != nil {
		return ClientApplyError("申请人已不是有效租户成员")
	}
	allowed := false
	for _, id := range decodeRoleIDs(roles) {
		var code string
		err := tx.QueryRowContext(ctx, `SELECT code FROM tbl_roles WHERE id=$1 FOR SHARE`, id).Scan(&code)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if isAdminRoleCode(code) {
			allowed = true
			break
		}
		var one int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM tbl_role_menus rm JOIN tbl_menus m ON m.id=rm.menu_id WHERE rm.role_id=$1 AND m.urn=$2 AND m.enabled=1 LIMIT 1 FOR SHARE`, id, URNClientApply).Scan(&one)
		if err == nil {
			allowed = true
			break
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if !allowed {
		return ClientApplyError("申请人已无客户端访问申请权限")
	}
	if a.Binding != nil {
		return checkLogApplication(ctx, tx, it, a, policy)
	}
	pending, err := pendingClientApply(ctx, tx, uid, it.ID, a.Defaults.Scopes == ClientScopeHostLog)
	if err != nil {
		return err
	}
	if pending != nil {
		return ClientApplyError("已有待审申请 " + pending.TicketNo)
	}
	current, err := clientApplyGrants(ctx, tx, uid, true, a.Defaults.Scopes == ClientScopeHostLog)
	if err != nil {
		return err
	}
	// 允许已有授权自然到期。未在提单时确认的新增、修改或吊销仍须重新申请。
	var expected []ClientApplyGrantSnapshot
	for _, g := range a.ExistingGrants {
		if !grantExpired(g.ExpiresAt) {
			expected = append(expected, g)
		}
	}
	if !slices.Equal(current, expected) {
		return ClientApplyError("申请人的客户端授权已变更，请刷新并重新申请")
	}
	return nil
}

func (d *DB) CreateClientApplication(ctx context.Context, it *Issue, a *ClientApplication, f *ApprovalFlow, tpl *ApproverTemplate, policy ...LogPolicyReader) error {
	if err := d.CheckTicketSubmitAllowed(it.Submitter); err != nil {
		return err
	}
	// 自审资格只从服务端解析的本单指派中产生。旧快照没有标记，继续禁止自审。
	a.AdminSelfReview = slices.Contains(a.ReviewerIDs, a.UserID) && IsBuiltinAdminUser(&User{Username: it.Submitter})
	it.ID = uuid.NewString()
	it.TicketNo = "T" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	it.IssueType, it.Status, it.Description = IssueTypeClientAccessApply, StatusPending, "客户端访问申请"
	if a.Binding != nil {
		it.Description = "已有令牌附加主机日志只读授权"
	} else if a.Defaults.Scopes == ClientScopeHostLog {
		it.Description = "客户端访问申请（仅主机日志只读）"
	}
	it.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	it.UpdatedAt = it.CreatedAt
	flow, err := EncodeApprovalFlow(f)
	if err != nil {
		return err
	}
	it.ApprovalFlow = flow
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	it.SQLContent = string(data)
	if _, _, err := ParseClientApplication(it); err != nil {
		return err
	}
	return d.withApproverTx(ctx, func(tx *sql.Tx) error {
		// 与改绑、改类型和删除保持相同的锁顺序。资格检查也会锁租户行。
		if tpl == nil {
			return ClientApplyError("审核配置不完整，请联系管理员")
		}
		if tpl.IsGlobal() {
			if err := lockClientTemplate(ctx, tx); err != nil {
				return err
			}
		}
		cur, err := resolveClientTemplate(ctx, tx, it.TenantID, tpl.ClientBindingID, true)
		if err != nil {
			return err
		}
		bound, err := readClientBinding(ctx, tx, it.TenantID, true)
		if err != nil {
			return err
		}
		if bound != tpl.ClientBindingID || !reflect.DeepEqual(cur, tpl) || cur.ID != f.TemplateID || len(cur.Stages) != len(f.Stages) {
			return ClientApplyError("审核人模版已变更，请刷新后重新确认")
		}
		if err := checkClientEligibility(ctx, tx, it, a, policy); err != nil {
			return err
		}
		for i, s := range f.Stages {
			if !slices.Contains(ExpandApproverNames(cur.Stages[i].Approvers), s.Assignee) {
				return ClientApplyError("审核人已变更，请刷新后重试")
			}
			if err := lockClientAccount(ctx, tx, a.ReviewerIDs[i], s.Assignee); err != nil {
				return ClientApplyError("审核人已变更，请刷新后重试")
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO tbl_issues(id,ticket_no,tenant_id,issue_type,description,submitter,assigned_to,sql_content,approval_flow,created_at,updated_at,status,instance_id,domain,database_id,db_name,reject_reason,need_rollback,scheduled_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$10,'pending','','','','','','','')`, it.ID, it.TicketNo, it.TenantID, it.IssueType, it.Description, it.Submitter, it.AssignedTo, it.SQLContent, flow, it.CreatedAt)
		return err
	})
}

// 每次推进都会更新快照。用户撤销和超时任务均需匹配读取时的版本。
func (d *DB) CancelClientApplication(ctx context.Context, it *Issue, reason string) error {
	return d.withApproverTx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE tbl_issues SET status='canceled', reject_reason=$1,updated_at=$2 WHERE id=$3 AND issue_type=$4 AND status='pending' AND sql_content=$5`, reason, time.Now().UTC().Format(time.RFC3339), it.ID, IssueTypeClientAccessApply, it.SQLContent)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return ClientApplyError("工单状态已变化，请刷新")
		}
		return nil
	})
}

// ClientIssueRoles 按工单快照识别账号与流程的关系。会话能否执行操作仍由接口单独判断。
func ClientIssueRoles(it *Issue, uid, name string) (owner, reviewer, participant bool) {
	if uid == "" || name == "" {
		return
	}
	a, f, err := ParseClientApplication(it)
	if err != nil {
		return
	}
	owner = uid == a.UserID && name == it.Submitter
	for i := 0; i <= f.Current; i++ {
		if uid == a.ReviewerIDs[i] && name == f.Stages[i].Assignee {
			participant = participant || a.ReviewedAt[i] != "" || it.Status == StatusPending && i == f.Current
			reviewer = reviewer || i == f.Current
		}
	}
	return
}

// 兼容未请求跟踪行的旧工作台，摘要没有 approval_flow，首个未处理记录对应当前级。
func clientTodoVisible(uid, name, assigned, submitter, snapshot string) bool {
	var a ClientApplication
	if name == "" || uid == "" || name != assigned || json.Unmarshal([]byte(snapshot), &a) != nil || len(a.ReviewedAt) != len(a.ReviewerIDs) {
		return false
	}
	for i, at := range a.ReviewedAt {
		if at == "" {
			return a.ReviewerIDs[i] == uid && ValidClientReviewer(a.UserID, submitter, uid, name, a.AdminSelfReview)
		}
	}
	return false
}
