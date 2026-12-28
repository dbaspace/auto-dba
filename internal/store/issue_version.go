package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	VersionReviewNone     = "unreviewed"
	VersionReviewApproved = "approved"
	VersionLandNone       = "none"
	VersionLandDone       = "done"
)

func IssueHasSQLVersion(issueType string) bool {
	switch strings.TrimSpace(issueType) {
	case IssueTypeDDL, IssueTypeDML, IssueTypeDQL:
		return true
	default:
		return false
	}
}

func (d *DB) ensureIssueVersionSchema() error {
	if err := d.ensureDDLChanges(); err != nil {
		return err
	}
	if err := d.ensureDDLReleaseEvents(); err != nil {
		return err
	}
	if err := d.ensureColumnIfMissing("tbl_issues", "current_version_no", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if _, err := d.db.Exec(`CREATE TABLE IF NOT EXISTS tbl_issue_sql_versions (
		id TEXT PRIMARY KEY,
		issue_id TEXT NOT NULL,
		version_no INTEGER NOT NULL,
		sql_content TEXT NOT NULL,
		raw_sha TEXT NOT NULL DEFAULT '',
		logical_sha TEXT NOT NULL DEFAULT '',
		target_snapshot TEXT NOT NULL DEFAULT '',
		submitter TEXT NOT NULL DEFAULT '',
		review_status TEXT NOT NULL DEFAULT 'unreviewed',
		land_status TEXT NOT NULL DEFAULT 'none',
		created_at TEXT NOT NULL,
		UNIQUE (issue_id, version_no)
	)`); err != nil {
		return err
	}
	_, err := d.db.Exec(`CREATE TABLE IF NOT EXISTS tbl_db_revisions (
		id TEXT PRIMARY KEY,
		tenant_id TEXT NOT NULL DEFAULT '',
		instance_id TEXT NOT NULL DEFAULT '',
		database_id TEXT NOT NULL DEFAULT '',
		db_name TEXT NOT NULL DEFAULT '',
		logical_sha TEXT NOT NULL,
		issue_id TEXT NOT NULL DEFAULT '',
		ticket_no TEXT NOT NULL DEFAULT '',
		version_no INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		UNIQUE (instance_id, db_name, logical_sha)
	)`)
	if err != nil {
		return err
	}
	return d.ensureIndexIfMissing("idx_db_revisions_issue", `CREATE INDEX IF NOT EXISTS idx_db_revisions_issue ON tbl_db_revisions(issue_id,tenant_id)`)
}

func (d *DB) attachCurrentVersion(it *Issue) {
	if d == nil || it == nil || it.ID == "" {
		return
	}
	var n int
	err := d.QueryRow(`SELECT COALESCE(current_version_no,0) FROM tbl_issues WHERE id=?`, it.ID).Scan(&n)
	if err == nil {
		it.CurrentVersionNo = n
	}
}

func (d *DB) insertInitialSQLVersionTx(tx *sql.Tx, it *Issue) error {
	if it == nil || !IssueHasSQLVersion(it.IssueType) {
		return nil
	}
	now := it.CreatedAt
	if now == "" {
		now = time.Now().UTC().Format(time.RFC3339)
	}
	sum := sha256.Sum256([]byte(it.SQLContent))
	ver := &IssueSQLVersion{
		ID:             uuid.NewString(),
		IssueID:        it.ID,
		VersionNo:      1,
		SQLContent:     it.SQLContent,
		RawSHA:         hex.EncodeToString(sum[:]),
		LogicalSHA:     it.VersionLogicalSHA,
		TargetSnapshot: it.VersionTargetSnap,
		Submitter:      it.Submitter,
		ReviewStatus:   VersionReviewNone,
		LandStatus:     VersionLandNone,
		CreatedAt:      now,
	}
	if _, err := d.txExec(tx, `INSERT INTO tbl_issue_sql_versions(
		id, issue_id, version_no, sql_content, raw_sha, logical_sha, target_snapshot, submitter, review_status, land_status, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		ver.ID, ver.IssueID, ver.VersionNo, ver.SQLContent, ver.RawSHA, ver.LogicalSHA, ver.TargetSnapshot,
		ver.Submitter, ver.ReviewStatus, ver.LandStatus, ver.CreatedAt); err != nil {
		return err
	}
	if _, err := d.txExec(tx, `UPDATE tbl_issues SET current_version_no=1, updated_at=? WHERE id=?`, now, it.ID); err != nil {
		return err
	}
	it.CurrentVersionNo = 1
	return nil
}

func (d *DB) ListIssueSQLVersions(issueID string) ([]IssueSQLVersion, error) {
	rows, err := d.Query(`SELECT id, issue_id, version_no, sql_content, raw_sha, logical_sha, target_snapshot, submitter, review_status, land_status, created_at
		FROM tbl_issue_sql_versions WHERE issue_id=? ORDER BY version_no`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IssueSQLVersion
	for rows.Next() {
		var it IssueSQLVersion
		if err := rows.Scan(&it.ID, &it.IssueID, &it.VersionNo, &it.SQLContent, &it.RawSHA, &it.LogicalSHA, &it.TargetSnapshot, &it.Submitter, &it.ReviewStatus, &it.LandStatus, &it.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (d *DB) ExecutableSQL(it *Issue) (string, error) {
	if it == nil {
		return "", errors.New("工单不存在")
	}
	if it.CurrentVersionNo <= 0 || !IssueHasSQLVersion(it.IssueType) {
		return it.SQLContent, nil
	}
	var text string
	var review string
	err := d.QueryRow(`SELECT sql_content, review_status FROM tbl_issue_sql_versions WHERE issue_id=? AND version_no=?`,
		it.ID, it.CurrentVersionNo).Scan(&text, &review)
	if errors.Is(err, sql.ErrNoRows) {
		return it.SQLContent, nil
	}
	if err != nil {
		return "", err
	}
	return text, nil
}

func (d *DB) MarkVersionReview(issueID string, versionNo int) error {
	if versionNo <= 0 {
		return nil
	}
	_, err := d.Exec(`UPDATE tbl_issue_sql_versions SET review_status=? WHERE issue_id=? AND version_no=?`,
		VersionReviewApproved, issueID, versionNo)
	return err
}

func (d *DB) MarkVersionLand(issueID string, versionNo int) error {
	if versionNo <= 0 {
		return nil
	}
	_, err := d.Exec(`UPDATE tbl_issue_sql_versions SET land_status=? WHERE issue_id=? AND version_no=?`,
		VersionLandDone, issueID, versionNo)
	return err
}

func (d *DB) VersionLanded(issueID string, versionNo int) bool {
	if versionNo <= 0 {
		return false
	}
	var st string
	err := d.QueryRow(`SELECT land_status FROM tbl_issue_sql_versions WHERE issue_id=? AND version_no=?`, issueID, versionNo).Scan(&st)
	return err == nil && st == VersionLandDone
}

// ReviseIssueSQL 在驳回后写入下一版。versionNo 为 0 时先落下旧正文 v1，再写 v2。
func (d *DB) SetVersionHashes(issueID string, versionNo int, logicalSHA, snapshot string) error {
	if versionNo <= 0 {
		return nil
	}
	_, err := d.Exec(`UPDATE tbl_issue_sql_versions SET logical_sha=?, target_snapshot=? WHERE issue_id=? AND version_no=?`,
		logicalSHA, snapshot, issueID, versionNo)
	return err
}

func (d *DB) ReviseIssueSQL(it *Issue, sqlText, needRollback, description, instanceID, domain, databaseID, dbName, assignedTo, approvalFlow, rawSHA, logicalSHA, snapshot, prevLogical, prevSnapshot string) error {
	if it == nil {
		return errors.New("工单不存在")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	next := it.CurrentVersionNo + 1
	err := d.withTx(func(tx *sql.Tx) error {
		if it.CurrentVersionNo <= 0 {
			oldSum := sha256.Sum256([]byte(it.SQLContent))
			old := &IssueSQLVersion{
				ID: uuid.NewString(), IssueID: it.ID, VersionNo: 1,
				SQLContent: it.SQLContent, RawSHA: hex.EncodeToString(oldSum[:]),
				LogicalSHA: prevLogical, TargetSnapshot: prevSnapshot,
				Submitter: it.Submitter, ReviewStatus: VersionReviewNone, LandStatus: VersionLandNone, CreatedAt: now,
			}
			if _, err := d.txExec(tx, `INSERT INTO tbl_issue_sql_versions(
				id, issue_id, version_no, sql_content, raw_sha, logical_sha, target_snapshot, submitter, review_status, land_status, created_at)
				VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
				old.ID, old.IssueID, old.VersionNo, old.SQLContent, old.RawSHA, old.LogicalSHA, old.TargetSnapshot,
				old.Submitter, old.ReviewStatus, old.LandStatus, old.CreatedAt); err != nil {
				return err
			}
			next = 2
		}
		ver := &IssueSQLVersion{
			ID: uuid.NewString(), IssueID: it.ID, VersionNo: next,
			SQLContent: sqlText, RawSHA: rawSHA,
			LogicalSHA: logicalSHA, TargetSnapshot: snapshot, Submitter: it.Submitter,
			ReviewStatus: VersionReviewNone, LandStatus: VersionLandNone, CreatedAt: now,
		}
		if _, err := d.txExec(tx, `INSERT INTO tbl_issue_sql_versions(
			id, issue_id, version_no, sql_content, raw_sha, logical_sha, target_snapshot, submitter, review_status, land_status, created_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			ver.ID, ver.IssueID, ver.VersionNo, ver.SQLContent, ver.RawSHA, ver.LogicalSHA, ver.TargetSnapshot,
			ver.Submitter, ver.ReviewStatus, ver.LandStatus, ver.CreatedAt); err != nil {
			return err
		}
		_, err := d.txExec(tx, `UPDATE tbl_issues SET sql_content=?, description=?, need_rollback=?, instance_id=?, domain=?, database_id=?, db_name=?,
			status=?, assigned_to=?, approval_flow=?, reject_reason='', execute_result='', exec_progress='', current_version_no=?, biz_service_id=?, updated_at=?
			WHERE id=?`,
			sqlText, description, needRollback, instanceID, domain, databaseID, dbName,
			StatusPending, assignedTo, approvalFlow, next, strings.TrimSpace(it.BizServiceID), now, it.ID)
		if err != nil {
			return err
		}
		return d.snapshotDDLService(tx, it)
	})
	if err != nil {
		return err
	}
	it.CurrentVersionNo = next
	it.SQLContent = sqlText
	it.Status = StatusPending
	it.NeedRollback = needRollback
	it.Description = description
	it.InstanceID = instanceID
	it.Domain = domain
	it.DatabaseID = databaseID
	it.DBName = dbName
	it.AssignedTo = assignedTo
	it.ApprovalFlow = approvalFlow
	it.RejectReason = ""
	it.ExecuteResult = ""
	return nil
}

func (d *DB) UpdateIssueDescription(id, description string) error {
	_, err := d.Exec(`UPDATE tbl_issues SET description=?, updated_at=? WHERE id=?`, description, time.Now().UTC().Format(time.RFC3339), id)
	return err
}

func (d *DB) HasDBRevision(instanceID, dbName, logicalSHA string) bool {
	if strings.TrimSpace(logicalSHA) == "" {
		return false
	}
	var n int
	err := d.QueryRow(`SELECT COUNT(1) FROM tbl_db_revisions WHERE instance_id=? AND lower(db_name)=lower(?) AND logical_sha=?`,
		strings.TrimSpace(instanceID), strings.TrimSpace(dbName), logicalSHA).Scan(&n)
	return err == nil && n > 0
}

func (d *DB) InsertDBRevision(it *Issue, instanceID, databaseID, dbName, sha string) error {
	if it == nil || it.IssueType != IssueTypeDDL {
		return nil
	}
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return nil
	}
	instanceID = strings.TrimSpace(instanceID)
	dbName = strings.TrimSpace(dbName)
	if instanceID == "" || dbName == "" {
		return nil
	}
	if d.HasDBRevision(instanceID, dbName, sha) {
		return nil
	}
	_, err := d.Exec(`INSERT INTO tbl_db_revisions(
		id, tenant_id, instance_id, database_id, db_name, logical_sha, issue_id, ticket_no, version_no, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (instance_id, db_name, logical_sha) DO NOTHING`,
		uuid.NewString(), it.TenantID, instanceID, databaseID, dbName, sha, it.ID, it.TicketNo, it.CurrentVersionNo,
		time.Now().UTC().Format(time.RFC3339))
	return err
}

// ReleaseDDL 是上线对照要用的 DDL 工单摘要。
type ReleaseDDL struct {
	Correction       *ServiceBasis `json:"-"`
	AssignedTo       string
	DatabaseID       string
	TenantID         string
	ID               string
	TicketNo         string
	Status           string
	InstanceID       string
	DBName           string
	SQLContent       string
	NeedRollback     string
	CurrentVersionNo int
	CreatedAt        string
	Submitter        string
	BizServiceID     string
}

func (d *DB) ListDDLForRelease(tenantID string) ([]ReleaseDDL, error) {
	q := `SELECT id, ticket_no, status, COALESCE(instance_id,''), COALESCE(db_name,''), COALESCE(sql_content,''), COALESCE(need_rollback,''), COALESCE(current_version_no,0), created_at, COALESCE(submitter,''), COALESCE(biz_service_id,''), COALESCE(tenant_id,'')
		FROM tbl_issues WHERE issue_type=? AND status IN ('executed','pending','approved','running','failed','rejected','stopped')`
	args := []any{IssueTypeDDL}
	if strings.TrimSpace(tenantID) != "" {
		q += ` AND tenant_id=?`
		args = append(args, strings.TrimSpace(tenantID))
	}
	q += ` ORDER BY created_at DESC LIMIT 1000`
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReleaseDDL
	for rows.Next() {
		var it ReleaseDDL
		if err := rows.Scan(&it.ID, &it.TicketNo, &it.Status, &it.InstanceID, &it.DBName, &it.SQLContent, &it.NeedRollback, &it.CurrentVersionNo, &it.CreatedAt, &it.Submitter, &it.BizServiceID, &it.TenantID); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// VisitBoardDDL streams SQL for comparison without retaining every script in memory.
func (d *DB) VisitBoardDDL(ctx context.Context, tenantID string, visit func(ReleaseDDL, Instance)) error {
	q := `SELECT COALESCE(i.env_id,''),COALESCE(i.idc,''),COALESCE(t.assigned_to,''),COALESCE(t.database_id,''),t.id,t.ticket_no,t.status,
 COALESCE(t.instance_id,''),COALESCE(t.db_name,''),COALESCE(t.sql_content,''),COALESCE(t.need_rollback,''),COALESCE(t.current_version_no,0),
 t.created_at,COALESCE(t.submitter,''),COALESCE(t.biz_service_id,''),COALESCE(t.tenant_id,'')
 FROM tbl_issues t LEFT JOIN tbl_instances i ON i.id=t.instance_id WHERE t.issue_type=? AND t.status NOT IN ('deleted','superseded')`
	args := []any{IssueTypeDDL}
	if tenantID != "" {
		q += " AND t.tenant_id=?"
		args = append(args, tenantID)
	}
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var it ReleaseDDL
		var inst Instance
		if err := rows.Scan(&inst.EnvID, &inst.IDC, &it.AssignedTo, &it.DatabaseID, &it.ID, &it.TicketNo, &it.Status, &it.InstanceID, &it.DBName, &it.SQLContent, &it.NeedRollback, &it.CurrentVersionNo, &it.CreatedAt, &it.Submitter, &it.BizServiceID, &it.TenantID); err != nil {
			return err
		}
		visit(it, inst)
	}
	return rows.Err()
}

func (d *DB) ensureGateAuditSchema() error {
	_, err := d.db.Exec(`CREATE TABLE IF NOT EXISTS tbl_gate_call_audits (
		id TEXT PRIMARY KEY,
		checked_at TEXT NOT NULL,
		release_version TEXT NOT NULL DEFAULT '',
		expect TEXT NOT NULL DEFAULT '',
		blocking INTEGER NOT NULL DEFAULT 0,
		message TEXT NOT NULL DEFAULT '',
		path TEXT NOT NULL DEFAULT ''
	)`)
	return err
}

// InsertGateCallAudit 记下一次门禁调用的结论。不保存令牌。
func (d *DB) InsertGateCallAudit(releaseVersion, expect string, blocking bool, message, path string) (string, error) {
	if d == nil {
		return "", errors.New("存储未就绪")
	}
	checkedAt := time.Now().UTC().Format(time.RFC3339)
	flag := 0
	if blocking {
		flag = 1
	}
	message = strings.TrimSpace(message)
	if len(message) > 500 {
		message = message[:500]
	}
	_, err := d.Exec(`INSERT INTO tbl_gate_call_audits(id, checked_at, release_version, expect, blocking, message, path)
		VALUES (?,?,?,?,?,?,?)`,
		uuid.NewString(), checkedAt, strings.TrimSpace(releaseVersion), strings.TrimSpace(expect), flag, message, strings.TrimSpace(path))
	if err != nil {
		return "", err
	}
	return checkedAt, nil
}

// GetIssueByTicketNo 按工单号取工单。不存在时返回 nil。
func (d *DB) GetIssueByTicketNo(ticketNo string) (*Issue, error) {
	ticketNo = strings.TrimSpace(ticketNo)
	if ticketNo == "" {
		return nil, nil
	}
	var id string
	err := d.QueryRow(`SELECT id FROM tbl_issues WHERE ticket_no=?`, ticketNo).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return d.GetIssue(id)
}

// IssueVersionState 读取某一版的审定、落地和逻辑 SHA。没有这一版时三个字符串都为空。
func (d *DB) IssueVersionState(issueID string, versionNo int) (review, land, logical string, err error) {
	if d == nil || strings.TrimSpace(issueID) == "" || versionNo <= 0 {
		return "", "", "", nil
	}
	err = d.QueryRow(`SELECT review_status, land_status, COALESCE(logical_sha,'') FROM tbl_issue_sql_versions WHERE issue_id=? AND version_no=?`,
		issueID, versionNo).Scan(&review, &land, &logical)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", nil
	}
	return review, land, logical, err
}

func (d *DB) CountDBRevisions(logicalSHA string, instanceIDs []string) int {
	if logicalSHA == "" || len(instanceIDs) == 0 {
		return 0
	}
	ph := make([]string, len(instanceIDs))
	args := make([]any, 0, len(instanceIDs)+1)
	args = append(args, logicalSHA)
	for i, id := range instanceIDs {
		ph[i] = "?"
		args = append(args, id)
	}
	var n int
	q := `SELECT COUNT(1) FROM tbl_db_revisions WHERE logical_sha=? AND instance_id IN (` + strings.Join(ph, ",") + `)`
	_ = d.QueryRow(q, args...).Scan(&n)
	return n
}
