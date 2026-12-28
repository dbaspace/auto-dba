package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"
)

// issueKeywordSQL 工单关键词：单号、库名、申请原因保持原有大小写敏感匹配，SQL 正文不区分大小写。
func issueKeywordSQL(prefix string) string {
	p := prefix
	return `(` + p + `ticket_no LIKE ? OR ` + p + `db_name LIKE ? OR ` + p + `description LIKE ? OR (` + p + `issue_type <> 'client_access_apply' AND ` + p + `sql_content ILIKE ?))`
}

func ValidIssueType(t string) bool {
	switch t {
	case IssueTypeDDL, IssueTypeDML, IssueTypeDCL, IssueTypeDQL, IssueTypeKafka,
		IssueTypeCDC, IssueTypeArchive, IssueTypeFlashback, IssueTypeMigration, IssueTypeMullang, IssueTypeCreateDB,
		IssueTypeHA, IssueTypeRedis, IssueTypeBackupRestore, IssueTypeSrCluster, IssueTypeDbDeploy,
		IssueTypeResourceApply, IssueTypeClientAccessApply, IssueTypeK8sChange, IssueTypeDnsChange,
		IssueTypeCloudPg, IssueTypeCloudMysql, IssueTypeCloudRedis, IssueTypeCloudKafka, IssueTypeCloudHost:
		return true
	default:
		return false
	}
}

var ErrDDLPolicyChanged = errors.New("租户的测试工单关联要求已变更，请核对后重新提交")

// Keep the tenant row stable through commit, including for independent tickets
// that have no test statement locks. A read lock allows concurrent submissions.
func lockDDLPolicy(ctx context.Context, tx *sql.Tx, it *Issue) error {
	if it.DDLTestTicketRequired == nil && it.IndependentDDL == nil {
		return nil
	}
	if it.IssueType != IssueTypeDDL || it.DDLTestTicketRequired == nil || it.MatchStamp == "" {
		return ErrChangeConflict
	}
	var flag int
	if err := tx.QueryRowContext(ctx, "SELECT ddl_require_test_ticket FROM tbl_tenants WHERE id=$1 FOR SHARE", it.TenantID).Scan(&flag); err != nil {
		return err
	}
	if validateTestTicketFlag(flag) != nil || (flag == 1) != *it.DDLTestTicketRequired {
		return ErrDDLPolicyChanged
	}
	if snapshot := it.IndependentDDL; snapshot != nil {
		if flag != 0 || len(it.Publications) != 0 || it.MatchDecision != "" || it.ReleaseSource != "" || it.ChangeEdit != nil ||
			snapshot.Rule != IndependentDDLRule || snapshot.Version != 1 || snapshot.Basis == "" || len(snapshot.Targets) == 0 {
			return ErrChangeConflict
		}
	} else if len(it.Publications) == 0 {
		return ErrChangeConflict
	}
	return nil
}

func (d *DB) CreateIssue(it *Issue) error {
	return d.CreateIssueContext(context.Background(), it, nil)
}

// The optional check only reads the in-process configuration. Run it after
// taking both tenant locks so a queued request cannot outlive a grant.
func (d *DB) CreateIssueContext(ctx context.Context, it *Issue, referenceCurrent func() bool) error {
	if it == nil {
		return errors.New("issue 必填")
	}
	if err := d.CheckTicketSubmitAllowed(it.Submitter); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if it.ID == "" {
		it.ID = uuid.NewString()
	}
	if it.TicketNo == "" {
		it.TicketNo = fmt.Sprintf("T%s", strings.ReplaceAll(uuid.NewString(), "-", "")[:12])
	}
	if it.Status == "" {
		it.Status = StatusPending
	}
	it.CreatedAt, it.UpdatedAt = now, now
	if strings.TrimSpace(it.TenantID) == "" {
		it.TenantID = d.inheritTenantFromInstance(it.InstanceID)
	}
	if strings.TrimSpace(it.TenantID) == "" {
		return errors.New("tenant_id 必填")
	}
	return d.withTx(func(tx *sql.Tx) error {
		if len(it.Publications) > 0 {
			// Serialize validation + insert across workers, including concurrent partial releases.
			if err := d.lockPublication(ctx, tx, it); err != nil {
				return err
			}
			if it.MatchStamp == "" {
				return ErrChangeConflict
			}
		}
		if it.ReleaseSource != "" && it.IssueType == IssueTypeDDL {
			if len(it.Publications) == 0 {
				if err := d.lockPublicationTenants(ctx, tx, it.TenantID); err != nil {
					return err
				}
			}
			if err := guardRemoved(ctx, tx, it.TenantID, []string{it.ReleaseSource}); err != nil {
				return err
			}
		}
		if err := lockDDLPolicy(ctx, tx, it); err != nil {
			return err
		}
		if it.MatchStamp != "" {
			rev, err := d.boardRevision(ctx, tx, it.TenantID)
			if err != nil {
				return err
			}
			if rev != it.MatchStamp || referenceCurrent != nil && !referenceCurrent() {
				return ErrChangeConflict
			}
		}
		if _, err := d.txExec(tx,
			`INSERT INTO tbl_issues(id, ticket_no, issue_type, instance_id, domain, database_id, db_name, sql_content, description, status, submitter, assigned_to, reject_reason, need_rollback, scheduled_at, created_at, updated_at, approval_flow)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			it.ID, it.TicketNo, it.IssueType, it.InstanceID, it.Domain, it.DatabaseID, it.DBName, it.SQLContent, it.Description,
			it.Status, it.Submitter, it.AssignedTo, it.RejectReason, it.NeedRollback, it.ScheduledAt, it.CreatedAt, it.UpdatedAt, it.ApprovalFlow,
		); err != nil {
			return err
		}
		if _, err := d.txExec(tx, `UPDATE tbl_issues SET tenant_id=?, biz_service_id=? WHERE id=?`, it.TenantID, strings.TrimSpace(it.BizServiceID), it.ID); err != nil {
			return err
		}
		if it.IssueType == IssueTypeDDL && it.ReleaseSource != "" {
			if err := guardReleaseCreate(tx, it); err != nil {
				return err
			}
			if err := d.addDDLEvent(tx, DDLEvent{Kind: "create", TenantID: it.TenantID, TestID: it.ReleaseSource, ProdID: it.ID, Value: it.TicketNo, Actor: it.Submitter, Reason: "从测试变更创建生产工单"}); err != nil {
				return err
			}
		}
		if err := d.snapshotDDLService(tx, it); err != nil {
			return err
		}
		for _, link := range it.Publications {
			link.ProdID = it.ID
			if err := d.addDDLEvent(tx, link); err != nil {
				return err
			}
		}
		if it.IndependentDDL != nil {
			if err := d.addDDLEvent(tx, DDLEvent{
				TenantID: it.TenantID, TestID: it.ID, ProdID: it.ID, Kind: "match_decision", Actor: it.Submitter,
				Independent: it.IndependentDDL, Reason: "提交时租户已关闭生产 DDL 关联测试工单要求",
			}); err != nil {
				return err
			}
		}
		if it.MatchDecision != "" {
			if err := d.addDDLEvent(tx, DDLEvent{TenantID: it.TenantID, TestID: it.ID, ProdID: it.ID, Kind: "match_decision", Actor: it.Submitter, Reason: it.MatchDecision, Basis: ChangeFingerprint(it.SQLContent, it.InstanceID, it.DBName, it.NeedRollback, it.BizServiceID, 1)}); err != nil {
				return err
			}
		}
		if it.ChangeEdit != nil {
			if err := d.writeChange(tx, *it.ChangeEdit, it); err != nil {
				return err
			}
		}
		if it.DDLTestTicketRequired != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return d.insertInitialSQLVersionTx(tx, it)
	})
}

func (d *DB) GetIssue(id string) (*Issue, error) {
	it := &Issue{}
	var exec sql.NullString
	var hist sql.NullString
	var tid sql.NullString
	var prog sql.NullString
	err := d.QueryRow(
		`SELECT id, ticket_no, issue_type, instance_id, COALESCE(domain,''), database_id, db_name, sql_content, description, status, submitter, assigned_to, reject_reason, need_rollback, scheduled_at, execute_result, COALESCE(assignee_transfer_history,'[]'), created_at, updated_at, COALESCE(tenant_id,''), COALESCE(exec_progress,''), COALESCE(approval_flow,''), COALESCE(biz_service_id,'')
		 FROM tbl_issues WHERE id=?`, id,
	).Scan(
		&it.ID, &it.TicketNo, &it.IssueType, &it.InstanceID, &it.Domain, &it.DatabaseID, &it.DBName, &it.SQLContent, &it.Description,
		&it.Status, &it.Submitter, &it.AssignedTo, &it.RejectReason, &it.NeedRollback, &it.ScheduledAt, &exec, &hist, &it.CreatedAt, &it.UpdatedAt, &tid, &prog, &it.ApprovalFlow, &it.BizServiceID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	it.ExecuteResult = exec.String
	it.ExecProgressRaw = prog.String
	it.ExecProgress = ParseExecProgress(prog.String)
	it.AssigneeTransferHistory = hist.String
	if it.AssigneeTransferHistory == "" {
		it.AssigneeTransferHistory = "[]"
	}
	it.TenantID = strings.TrimSpace(tid.String)
	it.Type = it.IssueType
	attachIssueExec(it)
	d.attachCurrentVersion(it)
	d.attachBizService(it)
	return it, nil
}

// IssueExecuteResult 只取工单执行结果 JSON。历史对照用它列出成功目标，不读落地记录。
func (d *DB) IssueExecuteResult(id string) (string, error) {
	if d == nil {
		return "", errors.New("存储未就绪")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return "", nil
	}
	var exec sql.NullString
	err := d.QueryRow(`SELECT execute_result FROM tbl_issues WHERE id=?`, id).Scan(&exec)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return exec.String, nil
}

func (d *DB) GetIssueInTenant(id, tenantID string) (*Issue, error) {
	it, err := d.GetIssue(id)
	if err != nil || it == nil {
		return it, err
	}
	ok, err := d.rowVisibleInTenant("tbl_issues", id, tenantID)
	if err != nil || !ok {
		return nil, err
	}
	if strings.TrimSpace(it.TenantID) == "" {
		it.TenantID = strings.TrimSpace(tenantID)
	}
	return it, nil
}

func (d *DB) ListIssues(issueType, status, q, viewer string, viewAll bool) ([]Issue, error) {
	return d.ListIssuesInTenant("", issueType, status, q, viewer, viewAll)
}

func (d *DB) ListIssuesInTenant(tenantID, issueType, status, q, viewer string, viewAll bool) ([]Issue, error) {
	query := `SELECT id, ticket_no, issue_type, instance_id, COALESCE(domain,''), database_id, db_name, sql_content, description, status, submitter, assigned_to, reject_reason, need_rollback, scheduled_at, created_at, updated_at, COALESCE(tenant_id,''), COALESCE(exec_progress,'') FROM tbl_issues WHERE 1=1`
	var args []any
	if tid := strings.TrimSpace(tenantID); tid != "" {
		query += ` AND COALESCE(tenant_id,'')=?`
		args = append(args, tid)
	}
	if issueType != "" {
		query += ` AND issue_type=?`
		args = append(args, issueType)
	} else if d.BoolArg("ticket_exclude_cdc_when_empty", true) {
		query += ` AND issue_type<>?`
		args = append(args, IssueTypeCDC)
	}
	if status != "" {
		query += ` AND status=?`
		args = append(args, status)
	}
	if q != "" {
		like := "%" + q + "%"
		query += ` AND ` + issueKeywordSQL("")
		args = append(args, like, like, like, like)
	}
	if !viewAll && viewer != "" {
		query += ` AND (submitter=? OR assigned_to=?)`
		args = append(args, viewer, viewer)
	}
	query += ` ORDER BY created_at DESC`
	rows, err := d.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Issue
	for rows.Next() {
		var it Issue
		var tid string
		var prog sql.NullString
		if err := rows.Scan(
			&it.ID, &it.TicketNo, &it.IssueType, &it.InstanceID, &it.Domain, &it.DatabaseID, &it.DBName, &it.SQLContent, &it.Description,
			&it.Status, &it.Submitter, &it.AssignedTo, &it.RejectReason, &it.NeedRollback, &it.ScheduledAt, &it.CreatedAt, &it.UpdatedAt, &tid, &prog,
		); err != nil {
			return nil, err
		}
		it.TenantID = strings.TrimSpace(tid)
		it.Type = it.IssueType
		it.ExecProgressRaw = prog.String
		it.ExecProgress = ParseExecProgress(prog.String)
		out = append(out, it)
	}
	return out, rows.Err()
}

// issueSummaryFilter 工单列表摘要的筛选。不读取 sql_content。
type issueSummaryFilter struct {
	TenantID             string
	IssueType            string
	Status               string
	Q                    string
	Viewer               string
	ViewAll              bool
	Assignee             string
	ExcludeCDC           bool
	ExcludeResourceApply bool
	// CrossTenantAssignee 在已限定租户时，再并上指派给该用户的其它租户工单。
	CrossTenantAssignee string
	// RunningProgressOnly 非执行中的行不读取 exec_progress。
	RunningProgressOnly bool
	Limit               int
	Offset              int
}

func (d *DB) excludeCDCByDefault(issueType string) bool {
	return strings.TrimSpace(issueType) == "" && d.BoolArg("ticket_exclude_cdc_when_empty", true)
}

// ListIssueSummariesInTenant 工单列表用，不含 SQL 正文。环境、库类型来自关联实例。
func (d *DB) ListIssueSummariesInTenant(tenantID, issueType, status, q, viewer string, viewAll bool) ([]Issue, error) {
	return d.listIssueSummaries(issueSummaryFilter{
		TenantID: tenantID, IssueType: issueType, Status: status, Q: q, Viewer: viewer, ViewAll: viewAll,
		ExcludeCDC: d.excludeCDCByDefault(issueType),
	})
}

// ListResourceApplySummariesAcrossTenants 全平台平台资源申请摘要。
func (d *DB) ListResourceApplySummariesAcrossTenants(status, q string) ([]Issue, error) {
	return d.listIssueSummaries(issueSummaryFilter{
		IssueType: IssueTypeResourceApply, Status: status, Q: q, ViewAll: true,
	})
}

// ListIssueSummariesAssignedToAcrossTenants 全平台指派给指定用户的工单摘要。
func (d *DB) ListIssueSummariesAssignedToAcrossTenants(assignee, issueType, status, q string) ([]Issue, error) {
	if strings.TrimSpace(assignee) == "" {
		return []Issue{}, nil
	}
	return d.listIssueSummaries(issueSummaryFilter{
		Assignee: assignee, IssueType: issueType, Status: status, Q: q, ViewAll: true,
		ExcludeResourceApply: strings.TrimSpace(issueType) == "",
	})
}

// ListMemberIssueSummaries 当前成员租户的工单列表，按页返回。
// 同时带上指派给 viewer 的其它租户工单。不读非执行中的进度。
func (d *DB) ListMemberIssueSummaries(tenantID, issueType, status, q, viewer string, viewAll bool, limit, offset int) ([]Issue, int, error) {
	return d.ListMemberIssueSummariesContext(context.Background(), tenantID, issueType, status, q, viewer, viewAll, limit, offset)
}

func (d *DB) ListMemberIssueSummariesContext(ctx context.Context, tenantID, issueType, status, q, viewer string, viewAll bool, limit, offset int) ([]Issue, int, error) {
	if strings.TrimSpace(tenantID) == "" || strings.TrimSpace(viewer) == "" {
		return nil, 0, errors.New("工单列表缺少租户或用户")
	}
	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	return d.listIssueSummariesCounted(ctx, issueSummaryFilter{
		TenantID: tenantID, IssueType: issueType, Status: status, Q: q, Viewer: viewer, ViewAll: viewAll,
		ExcludeCDC:          d.excludeCDCByDefault(issueType),
		CrossTenantAssignee: viewer, RunningProgressOnly: true,
		Limit: limit, Offset: offset,
	}, true)
}

// ListAllIssueSummaries 内置管理员的全量列表，CDC 参与同一查询、排序与分页，不再补查。
func (d *DB) ListAllIssueSummaries(ctx context.Context, issueType, status, q string, limit, offset int) ([]Issue, int, error) {
	return d.listIssueSummariesCounted(ctx, issueSummaryFilter{IssueType: issueType, Status: status, Q: q, ViewAll: true, Limit: limit, Offset: offset}, limit > 0)
}

// ListPlatformIssueSummaries 按旧列表顺序返回全平台摘要。limit=0 仅用于兼容未请求分页的审计客户端。
func (d *DB) ListPlatformIssueSummaries(ctx context.Context, issueType, status, q, viewer string, limit, offset int) ([]Issue, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	paged := limit > 0
	excludeCDC := d.excludeCDCByDefault(issueType)
	main := issueSummaryFilter{
		IssueType: issueType, Status: status, Q: q, ViewAll: true, ExcludeCDC: excludeCDC,
		Limit: limit, Offset: offset,
	}
	items, total, err := d.listIssueSummariesCounted(ctx, main, paged)
	if err != nil || !excludeCDC || strings.TrimSpace(viewer) == "" {
		return items, total, err
	}

	// 普通工单已覆盖所有审批补查，只有本人被指派的 CDC 可能不在主集内。
	extra := issueSummaryFilter{
		IssueType: IssueTypeCDC, Assignee: viewer, Status: status, Q: q, ViewAll: true,
		Limit: max(0, limit-len(items)), Offset: max(0, offset-total),
	}
	more, count, err := d.listIssueSummariesCounted(ctx, extra, paged)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		// 与旧版指派补查一致，失败时仍展示已取得的主集。
		log.Printf("ticket list assigned CDC: %v", err)
		return items, total, nil
	}
	return append(items, more...), total + count, nil
}

func (d *DB) listIssueSummaries(f issueSummaryFilter) ([]Issue, error) {
	items, _, err := d.listIssueSummariesCounted(context.Background(), f, false)
	return items, err
}

func (d *DB) listIssueSummariesCounted(ctx context.Context, f issueSummaryFilter, withTotal bool) ([]Issue, int, error) {
	from, args := d.issueSummaryFrom(f)
	total := 0
	if withTotal {
		if err := d.QueryRowContext(ctx, `SELECT COUNT(1) `+from, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
		// 主集已填满本页时，只计入补集总数。
		if f.Limit == 0 || f.Offset >= total {
			return []Issue{}, total, nil
		}
	}
	progressExpr := `COALESCE(i.exec_progress,'')`
	if f.RunningProgressOnly {
		progressExpr = `CASE WHEN i.status='running' THEN COALESCE(i.exec_progress,'') ELSE '' END`
	}
	// 先截取当前页，再关联实例。计数无需关联，子查询不返回 SQL 正文。
	page := `SELECT i.id, i.ticket_no, i.issue_type, i.instance_id, COALESCE(i.domain,'') AS domain,
		i.database_id, i.db_name, i.description, i.status, i.submitter, i.assigned_to, i.reject_reason,
		i.need_rollback, i.scheduled_at, i.created_at, i.updated_at, COALESCE(i.tenant_id,'') AS tenant_id,
		` + progressExpr + ` AS exec_progress ` + from
	if f.Limit > 0 {
		page += ` ORDER BY i.created_at DESC, i.id DESC LIMIT ? OFFSET ?`
		args = append(args, f.Limit, f.Offset)
	}
	query := `SELECT p.*, COALESCE(inst.idc,''), COALESCE(inst.db_type,'')
		FROM (` + page + `) p LEFT JOIN tbl_instances inst ON inst.id = p.instance_id
		ORDER BY p.created_at DESC, p.id DESC`
	rows, err := d.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []Issue
	for rows.Next() {
		var it Issue
		var tid string
		var prog sql.NullString
		if err := rows.Scan(
			&it.ID, &it.TicketNo, &it.IssueType, &it.InstanceID, &it.Domain, &it.DatabaseID, &it.DBName, &it.Description,
			&it.Status, &it.Submitter, &it.AssignedTo, &it.RejectReason, &it.NeedRollback, &it.ScheduledAt, &it.CreatedAt, &it.UpdatedAt, &tid, &prog,
			&it.Env, &it.DBType,
		); err != nil {
			return nil, 0, err
		}
		it.TenantID = strings.TrimSpace(tid)
		it.Env = strings.TrimSpace(it.Env)
		it.DBType = strings.TrimSpace(it.DBType)
		it.Type = it.IssueType
		it.ExecProgressRaw = prog.String
		it.ExecProgress = ParseExecProgress(prog.String)
		out = append(out, it)
	}
	if out == nil {
		out = []Issue{}
	}
	return out, total, rows.Err()
}

func (d *DB) issueSummaryFrom(f issueSummaryFilter) (string, []any) {
	query := `FROM tbl_issues i WHERE 1=1`
	var args []any
	if assignee := strings.TrimSpace(f.Assignee); assignee != "" {
		query += ` AND LOWER(i.assigned_to)=LOWER(?)`
		args = append(args, assignee)
	}
	tid := strings.TrimSpace(f.TenantID)
	cross := strings.TrimSpace(f.CrossTenantAssignee)
	if tid != "" && cross != "" {
		viewer := strings.TrimSpace(f.Viewer)
		if !f.ViewAll && viewer != "" && strings.TrimSpace(f.Assignee) == "" {
			query += ` AND ((i.tenant_id=? AND (i.submitter=? OR i.assigned_to=?)) OR (LOWER(i.assigned_to)=LOWER(?) AND i.tenant_id<>?))`
			args = append(args, tid, viewer, viewer, cross, tid)
		} else {
			query += ` AND (i.tenant_id=? OR LOWER(i.assigned_to)=LOWER(?))`
			args = append(args, tid, cross)
		}
	} else if tid != "" {
		query += ` AND i.tenant_id=?`
		args = append(args, tid)
	}
	if issueType := strings.TrimSpace(f.IssueType); issueType != "" {
		query += ` AND i.issue_type=?`
		args = append(args, issueType)
	} else if f.ExcludeResourceApply {
		query += ` AND i.issue_type<>?`
		args = append(args, IssueTypeResourceApply)
	} else if f.ExcludeCDC {
		query += ` AND i.issue_type<>?`
		args = append(args, IssueTypeCDC)
	}
	if status := strings.TrimSpace(f.Status); status != "" {
		query += ` AND i.status=?`
		args = append(args, status)
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		like := "%" + q + "%"
		query += ` AND ` + issueKeywordSQL("i.")
		args = append(args, like, like, like, like)
	}
	if cross == "" && !f.ViewAll && strings.TrimSpace(f.Viewer) != "" && strings.TrimSpace(f.Assignee) == "" {
		query += ` AND (i.submitter=? OR i.assigned_to=?)`
		args = append(args, f.Viewer, f.Viewer)
	}
	return query, args
}

// ListIssueSQLPrefixes 只取仍缺展示字段的工单正文前 4096 个字符。
func (d *DB) ListIssueSQLPrefixes(ids []string) (map[string]string, error) {
	return d.ListIssueSQLPrefixesContext(context.Background(), ids)
}

func (d *DB) ListIssueSQLPrefixesContext(ctx context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if d == nil || len(ids) == 0 {
		return out, nil
	}
	const chunk = 400
	for start := 0; start < len(ids); start += chunk {
		end := start + chunk
		if end > len(ids) {
			end = len(ids)
		}
		part := ids[start:end]
		ph := make([]string, len(part))
		args := make([]any, len(part))
		for i, id := range part {
			ph[i] = "?"
			args[i] = id
		}
		q := `SELECT id, LEFT(COALESCE(sql_content,''), 4096) FROM tbl_issues WHERE id IN (` + strings.Join(ph, ",") + `) AND LEFT(COALESCE(sql_content,''), 1)='{'`
		rows, err := d.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, raw string
			if err := rows.Scan(&id, &raw); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = raw
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// ListResourceApplyAcrossTenants 全平台平台资源申请（不按 tenant_id 过滤），供平台管理员/白名单审核。
func (d *DB) ListResourceApplyAcrossTenants(status, q string) ([]Issue, error) {
	return d.ListIssuesInTenant("", IssueTypeResourceApply, status, q, "", true)
}

// ListResourceApplyAssignedToAcrossTenants 全平台「指派给指定用户」的平台资源申请（仅 resource_apply，不按 tenant_id）。
// 供 dba 等跨租审批人在本租上下文下列表/待办发现指派给自己的单；不影响其它工单类型。
func (d *DB) ListResourceApplyAssignedToAcrossTenants(assignee, status, q string) ([]Issue, error) {
	return d.listIssuesAssignedToAcrossTenants(assignee, IssueTypeResourceApply, status, q, true)
}

// ListIssuesAssignedToAcrossTenants 全平台指派给指定用户的工单（可按类型过滤；默认排除 resource_apply，避免与专用合并重复）。
func (d *DB) ListIssuesAssignedToAcrossTenants(assignee, issueType, status, q string) ([]Issue, error) {
	return d.listIssuesAssignedToAcrossTenants(assignee, issueType, status, q, false)
}

func (d *DB) listIssuesAssignedToAcrossTenants(assignee, issueType, status, q string, onlyResourceApply bool) ([]Issue, error) {
	assignee = strings.TrimSpace(assignee)
	if assignee == "" {
		return []Issue{}, nil
	}
	query := `SELECT id, ticket_no, issue_type, instance_id, COALESCE(domain,''), database_id, db_name, sql_content, description, status, submitter, assigned_to, reject_reason, need_rollback, scheduled_at, created_at, updated_at, COALESCE(tenant_id,''), COALESCE(exec_progress,'')
		 FROM tbl_issues WHERE LOWER(assigned_to)=LOWER(?)`
	args := []any{assignee}
	if onlyResourceApply {
		query += ` AND issue_type=?`
		args = append(args, IssueTypeResourceApply)
	} else if t := strings.TrimSpace(issueType); t != "" {
		query += ` AND issue_type=?`
		args = append(args, t)
	} else {
		query += ` AND issue_type<>?`
		args = append(args, IssueTypeResourceApply)
	}
	if status != "" {
		query += ` AND status=?`
		args = append(args, status)
	}
	if q != "" {
		like := "%" + q + "%"
		query += ` AND ` + issueKeywordSQL("")
		args = append(args, like, like, like, like)
	}
	query += ` ORDER BY created_at DESC`
	rows, err := d.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Issue
	for rows.Next() {
		var it Issue
		var tid string
		var prog sql.NullString
		if err := rows.Scan(
			&it.ID, &it.TicketNo, &it.IssueType, &it.InstanceID, &it.Domain, &it.DatabaseID, &it.DBName, &it.SQLContent, &it.Description,
			&it.Status, &it.Submitter, &it.AssignedTo, &it.RejectReason, &it.NeedRollback, &it.ScheduledAt, &it.CreatedAt, &it.UpdatedAt, &tid, &prog,
		); err != nil {
			return nil, err
		}
		it.TenantID = strings.TrimSpace(tid)
		it.Type = it.IssueType
		it.ExecProgressRaw = prog.String
		it.ExecProgress = ParseExecProgress(prog.String)
		out = append(out, it)
	}
	if out == nil {
		out = []Issue{}
	}
	return out, rows.Err()
}

func (d *DB) UpdateIssueStatus(id, status, reason string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.Exec(`UPDATE tbl_issues SET status=?, reject_reason=?, updated_at=? WHERE id=?`, status, reason, now, id)
	return err
}

// SetIssueStatus 只改状态，保留驳回原因和执行结果。
func (d *DB) SetIssueStatus(id, status string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.Exec(`UPDATE tbl_issues SET status=?, updated_at=? WHERE id=?`, status, now, id)
	return err
}

// ListRunningAutoExecIssueIDs 返回仍在后台执行的 DDL/DML/建库工单。
func (d *DB) ListRunningAutoExecIssueIDs() ([]string, error) {
	rows, err := d.Query(
		`SELECT id FROM tbl_issues WHERE status=? AND issue_type IN (?,?,?) ORDER BY updated_at ASC`,
		StatusRunning, IssueTypeDDL, IssueTypeDML, IssueTypeCreateDB,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if strings.TrimSpace(id) != "" {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// ListStalePendingIssues 返回仍待审批且创建时间早于 before 的工单。
func (d *DB) ListStalePendingIssues(before time.Time) ([]Issue, error) {
	cutoff := before.UTC().Format(time.RFC3339)
	rows, err := d.Query(
		`SELECT id, ticket_no, issue_type, instance_id, COALESCE(domain,''), database_id, db_name, sql_content, description, status, submitter, assigned_to, reject_reason, need_rollback, scheduled_at, created_at, updated_at
		 FROM tbl_issues WHERE status=? AND created_at<? ORDER BY created_at ASC`,
		StatusPending, cutoff,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Issue
	for rows.Next() {
		var it Issue
		if err := rows.Scan(
			&it.ID, &it.TicketNo, &it.IssueType, &it.InstanceID, &it.Domain, &it.DatabaseID, &it.DBName, &it.SQLContent, &it.Description,
			&it.Status, &it.Submitter, &it.AssignedTo, &it.RejectReason, &it.NeedRollback, &it.ScheduledAt, &it.CreatedAt, &it.UpdatedAt,
		); err != nil {
			return nil, err
		}
		it.Type = it.IssueType
		out = append(out, it)
	}
	return out, rows.Err()
}

func (d *DB) UpdateIssueExec(id, status, resultJSON string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.Exec(`UPDATE tbl_issues SET status=?, execute_result=?, updated_at=? WHERE id=?`, status, resultJSON, now, id)
	return err
}

// UpdateIssueExecRunning 只在仍为执行中时写入本轮结果，避免终止后被进度检查点改回 running。
func (d *DB) UpdateIssueExecRunning(id, resultJSON string) (bool, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := d.Exec(
		`UPDATE tbl_issues SET execute_result=?, updated_at=? WHERE id=? AND status=?`,
		resultJSON, now, id, StatusRunning,
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (d *DB) SaveIssueProgress(id string, p *ExecProgress) error {
	if d == nil {
		return nil
	}
	raw := ""
	if p != nil {
		b, err := json.Marshal(p)
		if err != nil {
			return err
		}
		raw = string(b)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.Exec(`UPDATE tbl_issues SET exec_progress=?, updated_at=? WHERE id=?`, raw, now, id)
	return err
}

func (d *DB) ClearIssueProgress(id string) error {
	if d == nil {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.Exec(`UPDATE tbl_issues SET exec_progress='', updated_at=? WHERE id=?`, now, id)
	return err
}

func attachIssueExec(it *Issue) {
	if it == nil {
		return
	}
	raw := strings.TrimSpace(it.ExecuteResult)
	if raw == "" {
		return
	}
	var obj any
	if json.Unmarshal([]byte(raw), &obj) == nil {
		it.Exec = obj
	}
}

func (d *DB) IssueStats() (map[string]int, error) {
	rows, err := d.Query(`SELECT status, COUNT(1) FROM tbl_issues GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}
