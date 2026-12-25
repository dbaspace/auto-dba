package store

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

type DashboardFilter struct {
	Q              string
	IssueType      string
	Status         string
	DBType         string
	IDC            string
	IDCScope       string
	DateFrom       string
	DateTo         string
	Viewer         string
	ViewerID       string
	TenantID       string
	ClientTracking *ClientTodoScope
}

// ClientTodoScope 仅新工作台启用。工作租户由会话提供，与平台汇总过滤条件分开。
type ClientTodoScope struct {
	TenantID string
	ReadOnly bool
	Role     TicketReviewRole
}

type DashboardTodoPage struct {
	List    []DashboardTodo
	Total   int
	Pending int
}

type StatCount struct {
	Status    string `json:"status,omitempty"`
	IssueType string `json:"issue_type,omitempty"`
	IDC       string `json:"idc,omitempty"`
	IDCScope  string `json:"idc_scope,omitempty"`
	Date      string `json:"date,omitempty"`
	Count     int    `json:"count"`
}

type CreatorCount struct {
	Username    string      `json:"username"`
	UserID      string      `json:"user_id"`
	Count       int         `json:"count"`
	ByIssueType []StatCount `json:"by_issue_type,omitempty"`
}

type DashboardStats struct {
	Total           int            `json:"total"`
	MyTotal         int            `json:"my_total"`
	TodayCount      int            `json:"today_count"`
	Last7dCount     int            `json:"last_7d_count"`
	CDCTotal        int            `json:"cdc_total"`
	CDCWaitApproval int            `json:"cdc_wait_approval"`
	CDCPassed       int            `json:"cdc_passed"`
	ByStatus        []StatCount    `json:"by_status"`
	ByIssueType     []StatCount    `json:"by_issue_type"`
	ByIDC           []StatCount    `json:"by_idc"`
	ByIDCScope      []StatCount    `json:"by_idc_scope"`
	Trend           []StatCount    `json:"trend"`
	TopCreators     []CreatorCount `json:"top_creators"`
}

type DashboardTodo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	CreatedBy   string `json:"created_by"`
	CreatorName string `json:"creator_name"`
	Status      string `json:"status"`
	IssueType   string `json:"issue_type"`
	TenantID    string `json:"tenant_id,omitempty"`
	TenantName  string `json:"tenant_name,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at,omitempty"`
	Source      string `json:"source,omitempty"`
	CanApprove  *bool  `json:"can_approve,omitempty"`
	ClientView  string `json:"client_view,omitempty"`
}

type DashboardActivity struct {
	At        string `json:"at"`
	EventType string `json:"event_type"`
	IssueID   string `json:"issue_id"`
	IssueName string `json:"issue_name"`
	Status    string `json:"status"`
	ActorName string `json:"actor_name,omitempty"`
	Message   string `json:"message"`
	Source    string `json:"source,omitempty"`
	IssueType string `json:"issue_type,omitempty"`
}

type issueDashRow struct {
	Issue
	IDC    string
	DBType string
}

func idcScopeOf(idc string) string {
	s := strings.ToLower(strings.TrimSpace(idc))
	if s == "" || s == "default" || s == "unknown" {
		return "unknown"
	}
	if strings.Contains(s, "test") || strings.Contains(s, "dev") || s == "uat" {
		return "test"
	}
	return "prod"
}

func parseIssueTime(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339, time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func (d *DB) listIssueDashRows(f DashboardFilter) ([]issueDashRow, error) {
	return d.issueDashRows(context.Background(), f, "")
}

func (d *DB) issueDashRows(ctx context.Context, f DashboardFilter, assignee string) ([]issueDashRow, error) {
	q := `SELECT i.id, i.ticket_no, i.issue_type, i.instance_id, i.database_id, i.db_name, i.sql_content, i.description,
		i.status, i.submitter, i.assigned_to, i.reject_reason, i.need_rollback, i.scheduled_at, i.created_at, i.updated_at,
		COALESCE(inst.idc,''), COALESCE(inst.db_type,''), COALESCE(i.tenant_id,'')`
	if f.ClientTracking != nil {
		q += `, CASE WHEN i.issue_type='client_access_apply' THEN COALESCE(i.approval_flow,'') ELSE '' END`
	}
	q += ` FROM tbl_issues i LEFT JOIN tbl_instances inst ON inst.id = i.instance_id WHERE 1=1`
	var args []any
	if tid := strings.TrimSpace(f.TenantID); tid != "" {
		q += ` AND (COALESCE(i.tenant_id,'')=?`
		args = append(args, tid)
		// 跟踪模式下在同一查询内取回异租指派，确保流程、筛选和去重都基于同一份记录。
		if f.ClientTracking != nil && !f.ClientTracking.ReadOnly && assignee != "" {
			q += ` OR (i.issue_type=? AND i.status=? AND i.assigned_to=?)`
			args = append(args, IssueTypeClientAccessApply, StatusPending, assignee)
		}
		q += ")"
	}
	if f.IssueType != "" {
		q += ` AND i.issue_type=?`
		args = append(args, f.IssueType)
	}
	if f.Status != "" {
		q += ` AND i.status=?`
		args = append(args, f.Status)
	}
	if f.DBType != "" {
		q += ` AND inst.db_type=?`
		args = append(args, f.DBType)
	}
	if f.IDC != "" {
		q += ` AND inst.idc=?`
		args = append(args, f.IDC)
	}
	if f.Q != "" {
		like := "%" + f.Q + "%"
		q += ` AND (i.ticket_no LIKE ? OR i.db_name LIKE ? OR i.description LIKE ? OR i.submitter LIKE ?)`
		args = append(args, like, like, like, like)
	}
	q += ` ORDER BY i.created_at DESC`
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []issueDashRow
	for rows.Next() {
		var r issueDashRow
		var tid string
		dest := []any{
			&r.ID, &r.TicketNo, &r.IssueType, &r.InstanceID, &r.DatabaseID, &r.DBName, &r.SQLContent, &r.Description,
			&r.Status, &r.Submitter, &r.AssignedTo, &r.RejectReason, &r.NeedRollback, &r.ScheduledAt, &r.CreatedAt, &r.UpdatedAt,
			&r.IDC, &r.DBType, &tid,
		}
		if f.ClientTracking != nil {
			dest = append(dest, &r.ApprovalFlow)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		r.TenantID = strings.TrimSpace(tid)
		r.Type = r.IssueType
		if f.IDCScope != "" && idcScopeOf(r.IDC) != f.IDCScope {
			continue
		}
		if f.DateFrom != "" || f.DateTo != "" {
			ct := parseIssueTime(r.CreatedAt)
			if !ct.IsZero() {
				day := ct.UTC().Format("2006-01-02")
				if f.DateFrom != "" && day < f.DateFrom {
					continue
				}
				if f.DateTo != "" && day > f.DateTo {
					continue
				}
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *DB) DashboardStats(f DashboardFilter) (*DashboardStats, error) {
	rows, err := d.listIssueDashRows(f)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	today := now.Format("2006-01-02")
	weekAgo := now.AddDate(0, 0, -6).Format("2006-01-02")
	st := &DashboardStats{
		ByStatus:    []StatCount{},
		ByIssueType: []StatCount{},
		ByIDC:       []StatCount{},
		ByIDCScope:  []StatCount{},
		Trend:       []StatCount{},
		TopCreators: []CreatorCount{},
	}
	byStatus := map[string]int{}
	byType := map[string]int{}
	byIDC := map[string]int{}
	byScope := map[string]int{}
	byDay := map[string]int{}
	creatorN := map[string]int{}
	creatorType := map[string]map[string]int{}
	for _, r := range rows {
		st.Total++
		if f.Viewer != "" && (r.Submitter == f.Viewer || r.AssignedTo == f.Viewer || reviewedClientIssue(&r.Issue, f.ViewerID)) {
			st.MyTotal++
		}
		day := ""
		if t := parseIssueTime(r.CreatedAt); !t.IsZero() {
			day = t.UTC().Format("2006-01-02")
			if day == today {
				st.TodayCount++
			}
			if day >= weekAgo {
				st.Last7dCount++
			}
			byDay[day]++
		}
		byStatus[r.Status]++
		byType[r.IssueType]++
		idc := r.IDC
		if idc == "" {
			idc = "unknown"
		}
		byIDC[idc]++
		byScope[idcScopeOf(r.IDC)]++
		if r.IssueType == IssueTypeCDC {
			st.CDCTotal++
			if r.Status == StatusPending {
				st.CDCWaitApproval++
			}
			if r.Status == StatusApproved || r.Status == StatusExecuted {
				st.CDCPassed++
			}
		}
		who := r.Submitter
		if who == "" {
			who = "-"
		}
		creatorN[who]++
		if creatorType[who] == nil {
			creatorType[who] = map[string]int{}
		}
		creatorType[who][r.IssueType]++
	}
	for k, n := range byStatus {
		st.ByStatus = append(st.ByStatus, StatCount{Status: k, Count: n})
	}
	for k, n := range byType {
		st.ByIssueType = append(st.ByIssueType, StatCount{IssueType: k, Count: n})
	}
	for k, n := range byIDC {
		st.ByIDC = append(st.ByIDC, StatCount{IDC: k, Count: n})
	}
	for k, n := range byScope {
		st.ByIDCScope = append(st.ByIDCScope, StatCount{IDCScope: k, Count: n})
	}
	for i := 29; i >= 0; i-- {
		day := now.AddDate(0, 0, -i).Format("2006-01-02")
		st.Trend = append(st.Trend, StatCount{Date: day, Count: byDay[day]})
	}
	type pair struct {
		name string
		n    int
	}
	var ranked []pair
	for name, n := range creatorN {
		ranked = append(ranked, pair{name, n})
	}
	for i := 0; i < len(ranked); i++ {
		for j := i + 1; j < len(ranked); j++ {
			if ranked[j].n > ranked[i].n {
				ranked[i], ranked[j] = ranked[j], ranked[i]
			}
		}
	}
	if len(ranked) > 10 {
		ranked = ranked[:10]
	}
	for _, p := range ranked {
		c := CreatorCount{Username: p.name, UserID: p.name, Count: p.n}
		for t, n := range creatorType[p.name] {
			c.ByIssueType = append(c.ByIssueType, StatCount{IssueType: t, Count: n})
		}
		st.TopCreators = append(st.TopCreators, c)
	}
	return st, nil
}

func (d *DB) DashboardTodos(f DashboardFilter, viewer string, page, pageSize int, seeAllResourceApply bool, seeAllPending ...bool) ([]DashboardTodo, int, error) {
	result, err := d.DashboardTodosContext(context.Background(), f, viewer, page, pageSize, seeAllResourceApply, len(seeAllPending) > 0 && seeAllPending[0])
	return result.List, result.Total, err
}

func (d *DB) DashboardTodosContext(ctx context.Context, f DashboardFilter, viewer string, page, pageSize int, seeAllResourceApply, seeAllPending bool) (DashboardTodoPage, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 10
	}
	if f.ClientTracking != nil && f.Status == "" {
		f.Status = StatusPending
	}
	rows, err := d.issueDashRows(ctx, f, viewer)
	if err != nil {
		return DashboardTodoPage{}, err
	}
	seeAllPendingRows := viewer != "" && (seeAllPending || d.IsGlobalApprover(viewer))
	var todos []DashboardTodo
	seen := map[string]struct{}{}
	appendTodo := func(t DashboardTodo) {
		if t.ID == "" {
			return
		}
		if _, ok := seen[t.ID]; ok {
			return
		}
		seen[t.ID] = struct{}{}
		todos = append(todos, t)
	}
	appendIssue := func(r *Issue, extra bool) {
		if r.Status != StatusPending {
			return
		}
		if r.IssueType == IssueTypeClientAccessApply {
			// 跟踪模式下异租指派已由主查询返回，补查不再读取缺少审批流的摘要。
			if extra && f.ClientTracking != nil {
				return
			}
			if todo, ok := clientDashboardTodo(r, f, viewer); ok {
				appendTodo(todo)
			}
			return
		}
		if extra || viewer == "" || seeAllPendingRows || strings.EqualFold(r.AssignedTo, viewer) {
			appendTodo(issueTodo(r))
		}
	}
	for i := range rows {
		appendIssue(&rows[i].Issue, false)
	}
	if err := ctx.Err(); err != nil {
		return DashboardTodoPage{}, err
	}
	if f.IssueType == IssueTypeClientAccessApply && f.ClientTracking != nil {
		return paginateTodos(todos, page, pageSize), nil
	}
	appendIssueTodos := func(extra []Issue) {
		for i := range extra {
			appendIssue(&extra[i], true)
		}
	}
	if f.IssueType == "" || f.IssueType == IssueTypeResourceApply {
		var extra []Issue
		var e2 error
		if seeAllResourceApply {
			extra, e2 = d.ListResourceApplyAcrossTenants(StatusPending, f.Q)
		} else if viewer != "" {
			extra, e2 = d.ListResourceApplyAssignedToAcrossTenants(viewer, StatusPending, f.Q)
		}
		if e2 == nil {
			appendIssueTodos(extra)
		}
	}
	if viewer != "" && f.IssueType != IssueTypeResourceApply && !(f.ClientTracking != nil && f.IssueType == IssueTypeClientAccessApply) {
		if extra, e2 := d.ListIssuesAssignedToAcrossTenants(viewer, f.IssueType, StatusPending, f.Q); e2 == nil {
			appendIssueTodos(extra)
		}
	}
	if viewer != "" && (f.IssueType == "" || f.IssueType == IssueTypeDQL) && (f.Status == "" || f.Status == StatusPending) {
		if extra, e2 := d.ListIssueSummariesInTenant("", IssueTypeDQL, StatusPending, f.Q, "", true); e2 == nil {
			for i := range extra {
				if !d.UserCanReviewDQLPhase(&extra[i], viewer) {
					continue
				}
				appendTodo(issueTodo(&extra[i]))
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return DashboardTodoPage{}, err
	}
	migs, err := d.ListMigrations()
	if err != nil {
		return DashboardTodoPage{}, err
	}
	for _, m := range migs {
		if _, linked := seen[m.IssueID]; linked {
			continue
		}
		if m.ApprovalStatus != StatusPending || (m.Status != StatusPending && m.Status != StatusInit) {
			continue
		}
		if f.IssueType != "" && f.IssueType != "migration" {
			continue
		}
		appendTodo(DashboardTodo{
			ID: m.ID, Name: m.Name, CreatedBy: m.CreatedBy, CreatorName: m.CreatedBy,
			Status: StatusPending, IssueType: "migration", CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt, Source: "migration",
		})
	}
	return paginateTodos(todos, page, pageSize), nil
}

func issueTodo(r *Issue) DashboardTodo {
	return DashboardTodo{
		ID: r.ID, Name: todoListName(r.TicketNo, r.DBName, r.Description), CreatedBy: r.Submitter, CreatorName: r.Submitter,
		Status: r.Status, IssueType: r.IssueType, TenantID: r.TenantID,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Source: "issue",
	}
}

func clientDashboardTodo(r *Issue, f DashboardFilter, viewer string) (DashboardTodo, bool) {
	scope := f.ClientTracking
	if scope == nil {
		return issueTodo(r), clientTodoVisible(f.ViewerID, viewer, r.AssignedTo, r.Submitter, r.SQLContent)
	}
	if scope.TenantID == "" || (scope.ReadOnly && !scope.Role.CanViewClients() && r.TenantID != scope.TenantID) {
		return DashboardTodo{}, false
	}
	a, flow, err := ParseClientApplication(r)
	if err != nil || r.Status != StatusPending {
		return DashboardTodo{}, false
	}
	owner := a.UserID == f.ViewerID && r.Submitter == viewer
	assigned := a.ReviewerIDs[flow.Current] == f.ViewerID && r.AssignedTo == viewer
	actor := TicketReviewActor{UserID: f.ViewerID, Username: viewer, TenantID: scope.TenantID, Impersonating: scope.ReadOnly}
	canApprove := assigned && !scope.ReadOnly || scope.Role.CanReviewClient(actor, a.UserID, r.Submitter)
	if !canApprove && !owner && !assigned {
		return DashboardTodo{}, false
	}
	todo := issueTodo(r)
	todo.CanApprove = &canApprove
	switch {
	case canApprove:
		todo.ClientView = "review"
	case scope.ReadOnly:
		todo.ClientView = "read_only"
	default:
		todo.ClientView = "submitted"
	}
	return todo, true
}

func paginateTodos(todos []DashboardTodo, page, size int) DashboardTodoPage {
	result := DashboardTodoPage{Total: len(todos)}
	for _, t := range todos {
		if t.CanApprove == nil || *t.CanApprove {
			result.Pending++
		}
	}
	if page-1 <= len(todos)/size {
		start := (page - 1) * size
		result.List = todos[start : start+min(size, len(todos)-start)]
	}
	return result
}

// todoListName 是待办列表用的短标题。原因只留第一行开头，避免整段描述撑开工作台。
func todoListName(ticketNo, dbName, description string) string {
	var parts []string
	if no := strings.TrimSpace(ticketNo); no != "" {
		parts = append(parts, no)
	}
	if db := strings.TrimSpace(dbName); db != "" {
		parts = append(parts, db)
	}
	if excerpt := todoReasonExcerpt(description); excerpt != "" {
		parts = append(parts, excerpt)
	}
	return strings.Join(parts, " ")
}

func todoReasonExcerpt(description string) string {
	s := strings.ReplaceAll(description, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	line := ""
	for _, part := range strings.Split(s, "\n") {
		part = strings.TrimSpace(part)
		if part != "" {
			line = part
			break
		}
	}
	const maxRunes = 40
	runes := []rune(line)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes])
	}
	return line
}

func clientReviewHistory(r *Issue) []ClientReviewAudit {
	if r.IssueType != IssueTypeClientAccessApply || !strings.Contains(r.SQLContent, `"reviews"`) {
		return nil
	}
	var snapshot struct {
		Reviews []ClientReviewAudit `json:"reviews"`
	}
	if json.Unmarshal([]byte(r.SQLContent), &snapshot) != nil {
		return nil
	}
	return snapshot.Reviews
}

func reviewedClientIssue(r *Issue, userID string) bool {
	if userID == "" {
		return false
	}
	for _, review := range clientReviewHistory(r) {
		if review.ActorID == userID {
			return true
		}
	}
	return false
}

// 客户端工单推进后 assigned_to 指向下一级，动态应展示刚完成审批的人。
func lastReviewActor(r *Issue) string {
	if reviews := clientReviewHistory(r); len(reviews) > 0 && r.Status != StatusCanceled {
		return reviews[len(reviews)-1].Actor
	}
	return r.AssignedTo
}

func (d *DB) DashboardActivities(f DashboardFilter, limit int) ([]DashboardActivity, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := d.listIssueDashRows(f)
	if err != nil {
		return nil, err
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -3)
	var list []DashboardActivity
	for _, r := range rows {
		name := r.TicketNo
		if r.Description != "" {
			name = r.TicketNo + " " + r.Description
		}
		ct := parseIssueTime(r.CreatedAt)
		ut := parseIssueTime(r.UpdatedAt)
		if !ct.IsZero() && !ct.Before(cutoff) {
			list = append(list, DashboardActivity{
				At: r.CreatedAt, EventType: "created", IssueID: r.ID, IssueName: name,
				Status: r.Status, ActorName: r.Submitter, Source: "issue", IssueType: r.IssueType,
				Message: r.Submitter + " 提交了 " + issueTypeLabel(r.IssueType) + " 工单 " + r.TicketNo,
			})
		}
		if !ut.IsZero() && !ut.Before(cutoff) && r.UpdatedAt != r.CreatedAt {
			list = append(list, DashboardActivity{
				At: r.UpdatedAt, EventType: "status_changed", IssueID: r.ID, IssueName: name,
				Status: r.Status, ActorName: lastReviewActor(&r.Issue), Source: "issue", IssueType: r.IssueType,
				Message: r.TicketNo + " 状态变更为 " + statusLabel(r.Status),
			})
		}
	}
	var migs []MigrationTask
	if f.IssueType == "" || f.IssueType == IssueTypeMigration {
		migs, err = d.ListMigrations()
		if err != nil {
			return nil, err
		}
	}
	for _, m := range migs {
		ct := parseIssueTime(m.CreatedAt)
		ut := parseIssueTime(m.UpdatedAt)
		if !ct.IsZero() && !ct.Before(cutoff) {
			list = append(list, DashboardActivity{
				At: m.CreatedAt, EventType: "created", IssueID: m.ID, IssueName: m.Name,
				Status: m.Status, ActorName: m.CreatedBy, Source: "migration", IssueType: "migration",
				Message: m.CreatedBy + " 创建了数据迁移任务 " + m.Name,
			})
		}
		if !ut.IsZero() && !ut.Before(cutoff) && m.UpdatedAt != m.CreatedAt {
			list = append(list, DashboardActivity{
				At: m.UpdatedAt, EventType: "status_changed", IssueID: m.ID, IssueName: m.Name,
				Status: m.Status, Source: "migration", IssueType: "migration",
				Message: "数据迁移 " + m.Name + " 状态变更为 " + m.Status,
			})
		}
	}
	for i := 0; i < len(list); i++ {
		for j := i + 1; j < len(list); j++ {
			if list[j].At > list[i].At {
				list[i], list[j] = list[j], list[i]
			}
		}
	}
	if len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

func issueTypeLabel(t string) string {
	switch t {
	case IssueTypeDDL:
		return "DDL"
	case IssueTypeDML:
		return "DML"
	case IssueTypeDCL:
		return "权限申请"
	case IssueTypeDQL:
		return "数据导出"
	case IssueTypeKafka:
		return "Kafka"
	case IssueTypeCDC:
		return "CDC"
	case IssueTypeArchive:
		return "归档"
	case IssueTypeFlashback:
		return "闪回"
	case IssueTypeMigration:
		return "数据迁移"
	case IssueTypeMullang:
		return "多语模版"
	case IssueTypeCreateDB:
		return "新增数据库"
	case IssueTypeRedis:
		return "Redis"
	case IssueTypeHA:
		return "高可用变更"
	case IssueTypeSrCluster:
		return "StarRocks 集群变更"
	case IssueTypeDbDeploy:
		return "数据库集群部署"
	case IssueTypeClientAccessApply:
		return "客户端访问申请"
	case IssueTypeResourceApply:
		return "平台资源申请"
	case IssueTypeCloudPg:
		return "云 PostgreSQL 变更"
	case IssueTypeCloudMysql:
		return "云 MySQL 变更"
	case IssueTypeCloudRedis:
		return "云 Redis 变更"
	case IssueTypeCloudKafka:
		return "云 Kafka 变更"
	case IssueTypeCloudHost:
		return "云主机变更"
	default:
		return t
	}
}

func statusLabel(s string) string {
	switch s {
	case StatusPending:
		return "待审批"
	case StatusApproved:
		return "已通过"
	case StatusExecuted:
		return "已完成"
	case StatusRejected:
		return "已驳回"
	case StatusCanceled:
		return "已取消"
	case StatusFailed:
		return "失败"
	case StatusRunning:
		return "执行中"
	default:
		return s
	}
}

func ParsePage(current, pageSize string) (int, int) {
	p, _ := strconv.Atoi(current)
	s, _ := strconv.Atoi(pageSize)
	if p < 1 {
		p = 1
	}
	if s < 1 {
		s = 10
	}
	return p, s
}
