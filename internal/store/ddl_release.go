package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// 追加写入，保留解除关联、重新映射和恢复前的完整审计记录。
const PublicationKind = "publish_statements"

// PublicationScope is the submission-time decision. DDLEvent.Targets remains
// the exact set this production ticket is allowed to execute against.
type PublicationScope struct {
	Rule     string              `json:"rule"`
	Decision string              `json:"decision"`
	Basis    string              `json:"basis"`
	TestNo   string              `json:"test_no"`
	ProdHash string              `json:"prod_hash"`
	Matched  []PublicationTarget `json:"matched"`
	Planned  []string            `json:"planned"`
	Excluded []string            `json:"excluded"`
}

type PublicationTarget struct {
	ID       string `json:"id"`
	Env      string `json:"env"`
	Instance string `json:"instance"`
	Name     string `json:"name"`
	DB       string `json:"db"`
}

type Publication struct {
	TableRule        string            `json:"table_rule,omitempty"`
	MixedBasis       string            `json:"mixed_basis,omitempty"`
	ServiceBasis     *ServiceBasis     `json:"service_basis,omitempty"`
	SourceTenantID   string            `json:"source_tenant_id,omitempty"`
	SourceDatabaseID string            `json:"source_database_id,omitempty"`
	ReferencePolicy  string            `json:"reference_policy,omitempty"`
	ReferenceContent string            `json:"reference_content,omitempty"`
	ReferenceUser    string            `json:"reference_user,omitempty"`
	SourceStamp      string            `json:"-"`
	ReleaseScope     *PublicationScope `json:"release_scope,omitempty"`
	Used             []int             `json:"used,omitempty"`
	Analysis         json.RawMessage   `json:"analysis,omitempty"`
	Confirmation     string            `json:"confirmation,omitempty"`
	Rule             string            `json:"rule,omitempty"`
	// Reproduce the submitted report when rechecking the frozen publication.
	SummaryOnly          bool `json:"summary_only,omitempty"`
	TestVersion, Total   int
	Ordinals, Production []int
	TestHash             string
}

// IndependentDDL is submitted without publishing any test statement. Older
// match_decision events only describe grouping and have no execution authority.
type IndependentDDL struct {
	Rule    string              `json:"rule"`
	Version int                 `json:"version"`
	Basis   string              `json:"basis"`
	Targets []IndependentTarget `json:"targets"`
}

type IndependentTarget struct {
	Instance string `json:"instance"`
	Database string `json:"database"`
	Name     string `json:"name"`
	Domain   string `json:"domain"`
	Engine   string `json:"engine"`
	EnvID    string `json:"env_id"`
	IDC      string `json:"idc"`
}

const IndependentDDLRule = "tenant-test-ticket-disabled-v1"

type DDLEvent struct {
	Independent     *IndependentDDL   `json:"independent,omitempty"`
	Handling        *DDLHandling      `json:"handling,omitempty"`
	ForceStatus     *ForcedStatus     `json:"force_status,omitempty"`
	Edit            *ServiceEdit      `json:"service_edit,omitempty"`
	HistoryVersions []int             `json:"history_versions,omitempty"`
	HistoryActorID  string            `json:"history_actor_id,omitempty"`
	Publication     *Publication      `json:"publication,omitempty"`
	Seq             int64             `json:"-"`
	Done            int               `json:"done,omitempty"`
	ScopeKeys       []string          `json:"scope_keys,omitempty"`
	Previous        string            `json:"previous,omitempty"`
	Basis           string            `json:"basis,omitempty"`
	Tickets         []string          `json:"tickets,omitempty"`
	Scope           []string          `json:"scope,omitempty"`
	Source          string            `json:"source,omitempty"`
	Services        map[string]string `json:"services,omitempty"`

	TenantID string   `json:"-"`
	TestID   string   `json:"test_id"`
	Kind     string   `json:"kind"`
	ProdID   string   `json:"prod_id,omitempty"`
	Targets  []string `json:"targets,omitempty"`
	Value    string   `json:"value,omitempty"`
	Reason   string   `json:"reason"`
	Actor    string   `json:"actor"`
	At       string   `json:"at"`
}

func (d *DB) ensureDDLReleaseEvents() error {
	_, err := d.db.Exec(`CREATE TABLE IF NOT EXISTS tbl_ddl_release_events (
 seq BIGSERIAL PRIMARY KEY, tenant_id TEXT NOT NULL, test_id TEXT NOT NULL, payload TEXT NOT NULL)`)
	if err != nil {
		return err
	}
	_, err = d.db.Exec(`CREATE INDEX IF NOT EXISTS idx_ddl_release_events_scope ON tbl_ddl_release_events(tenant_id,test_id,seq)`)
	return err
}

func (d *DB) SaveDDLEvent(e DDLEvent) error {
	return d.withTx(func(tx *sql.Tx) error {
		if e.Handling != nil {
			return ErrReleaseChanged
		}
		if e.Kind == "intent" || e.Kind == "map" || e.Kind == "version" {
			if err := d.lockPublicationTenants(context.Background(), tx, e.TenantID); err != nil {
				return err
			}
			if err := guardRemoved(context.Background(), tx, e.TenantID, []string{e.TestID}); err != nil {
				return err
			}
		}
		if e.Kind == "intent" {
			if err := guardOrdinaryIntent(tx, e); err != nil {
				return err
			}
		}
		if e.Kind == "link" || e.Kind == "unlink" {
			if err := d.guardHistoryOwnership(tx, e.TenantID, e.TestID, e.ProdID, nil); err != nil {
				return err
			}
		}
		return d.addDDLEvent(tx, e)
	})
}

func (d *DB) addDDLEvent(tx *sql.Tx, e DDLEvent) error {
	// PostgreSQL JSON 字段访问不接受零字节。
	if strings.ContainsRune(e.Reason+e.Value, 0) {
		return errors.New("操作信息包含非法字符")
	}
	e.At = time.Now().UTC().Format(time.RFC3339)
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = d.txExec(tx, `INSERT INTO tbl_ddl_release_events(tenant_id,test_id,payload) VALUES(?,?,?)`, e.TenantID, e.TestID, string(data))
	return err
}

func (d *DB) DDLEvents(tenant string) ([]DDLEvent, error) {
	q := `SELECT seq,tenant_id,payload FROM tbl_ddl_release_events`
	var args []any
	if tenant != "" {
		q += " WHERE tenant_id=?"
		args = append(args, tenant)
	}
	rows, err := d.Query(q+" ORDER BY seq", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DDLEvent
	for rows.Next() {
		var tid, raw string
		var seq int64
		if err := rows.Scan(&seq, &tid, &raw); err != nil {
			return nil, err
		}
		var e DDLEvent
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			return nil, err
		}
		e.Seq = seq
		e.TenantID = tid
		out = append(out, e)
	}
	return out, rows.Err()
}

// 同一条 SQL 在同库多次提交时，不能将旧工单的逐库记录算作本次成功。
func (d *DB) HasReleaseRevision(tenant, issue, instance, name, sha string) bool {
	var ok bool
	err := d.QueryRow(`SELECT EXISTS(SELECT 1 FROM tbl_db_revisions WHERE tenant_id=? AND issue_id=? AND instance_id=? AND db_name=? AND logical_sha=?)`, tenant, issue, instance, name, sha).Scan(&ok)
	return err == nil && ok
}

// 保留提交时的服务名。服务撤权、停用或删除后仍可追溯，快照不用于授权。
func (d *DB) snapshotDDLService(tx *sql.Tx, it *Issue) error {
	if it.IssueType != IssueTypeDDL || it.BizServiceID == "" {
		return nil
	}
	e := DDLEvent{Kind: "services", TenantID: it.TenantID, TestID: it.ID, Actor: it.Submitter, Services: map[string]string{}}
	for _, id := range splitBizServiceIDs(it.BizServiceID) {
		var name string
		err := tx.QueryRow(`SELECT name FROM tbl_biz_services WHERE id=$1`, id).Scan(&name)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		e.Services[id] = name
	}
	return d.addDDLEvent(tx, e)
}

// 在建单事务内锁定同一测试来源，防止两个浏览器同时通过页面校验并重复提单。
func guardReleaseCreate(tx *sql.Tx, it *Issue) error {
	var source string
	err := tx.QueryRow(`SELECT id FROM tbl_issues WHERE tenant_id=$1 AND id=$2 AND issue_type=$3 AND status=$4 FOR UPDATE`, it.TenantID, it.ReleaseSource, IssueTypeDDL, StatusExecuted).Scan(&source)
	if err != nil {
		return err
	}
	var exists bool
	err = tx.QueryRow(`SELECT EXISTS (
 SELECT 1 FROM tbl_ddl_release_events e JOIN tbl_issues p ON p.tenant_id=e.tenant_id AND p.id=(e.payload::json->>'prod_id')
 WHERE e.tenant_id=$1 AND e.test_id=$2 AND e.payload::json->>'kind'='create'
 AND p.instance_id=$3 AND p.db_name=$4 AND p.status IN ('pending','approved','running','executed','scheduled')
 )`, it.TenantID, source, it.InstanceID, it.DBName).Scan(&exists)
	if err != nil {
		return err
	}
	if exists {
		return ErrDuplicateRelease
	}
	return nil
}

var ErrDuplicateRelease = errors.New("该目标已有在途或已执行的生产工单，请刷新版本管理")

// ReleaseDatabases uses the registered database owner even on shared instances.
// Only unassigned databases inherit the instance tenant.
func (d *DB) ReleaseDatabases(tenant string) ([]Database, error) {
	return d.ReleaseDatabasesContext(context.Background(), tenant)
}

func (d *DB) ReleaseDatabasesContext(ctx context.Context, tenant string) ([]Database, error) {
	q := `SELECT d.id,d.instance_id,d.db_name,COALESCE(NULLIF(TRIM(d.tenant_id),''),i.tenant_id,'')
 FROM tbl_databases d JOIN tbl_instances i ON i.id=d.instance_id`
	var args []any
	if tenant != "" {
		q += " WHERE COALESCE(NULLIF(TRIM(d.tenant_id),''),i.tenant_id,'')=?"
		args = append(args, tenant)
	}
	rows, err := d.QueryContext(ctx, q+" ORDER BY d.instance_id,d.db_name,d.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Database
	for rows.Next() {
		var db Database
		if err := rows.Scan(&db.ID, &db.InstanceID, &db.DBName, &db.TenantID); err != nil {
			return nil, err
		}
		out = append(out, db)
	}
	return out, rows.Err()
}

const URNReleaseCorrect = "um.action.tickets.ddl-release-correct"

func (d *DB) ensureReleaseCorrectionMenu(now string) error {
	return d.EnsureMenu(&Menu{ID: "m-act-ddl-release-correct", ParentID: "m-tickets", Title: "修正 DDL 上线状态", URN: URNReleaseCorrect, PermissionDesc: "人工核实或恢复 DDL 版本看板状态", Icon: "edit", SortOrder: 91, Enabled: true, CreatedAt: now, UpdatedAt: now})
}

var ErrReleaseChanged = errors.New("核实记录已更新，请刷新后重试")

// Serialize corrections with other corrections and creation from this test issue.
func (d *DB) SaveReleaseCorrection(e DDLEvent, expected int64) error {
	return d.withTx(func(tx *sql.Tx) error {
		var id string
		if err := tx.QueryRow(`SELECT id FROM tbl_issues WHERE tenant_id=$1 AND id=$2 AND issue_type=$3 AND status=$4 FOR UPDATE`, e.TenantID, e.TestID, IssueTypeDDL, StatusExecuted).Scan(&id); err != nil {
			return err
		}
		var seq int64
		if err := tx.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM tbl_ddl_release_events WHERE tenant_id=$1 AND test_id=$2`, e.TenantID, e.TestID).Scan(&seq); err != nil {
			return err
		}
		if err := guardRemoved(context.Background(), tx, e.TenantID, []string{e.TestID}); err != nil {
			return err
		}
		if seq != expected {
			return ErrReleaseChanged
		}
		return d.addDDLEvent(tx, e)
	})
}

// visitReleaseDetails bounds each lookup by issue IDs, also checking the recorded tenant.
func (d *DB) visitReleaseDetails(ctx context.Context, ids []string, query string, visit func(tenant, id, first, second, third string)) error {
	for _, part := range chunkStrings(uniqueTrimmed(ids), idQueryChunk) {
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		rows, err := d.QueryContext(ctx, query+" IN (?"+strings.Repeat(",?", len(part)-1)+")", args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var tenant, id, a, b, c string
			if err := rows.Scan(&tenant, &id, &a, &b, &c); err != nil {
				rows.Close()
				return err
			}
			visit(tenant, id, a, b, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) BoardSQL(ctx context.Context, ids []string, visit func(tenant, id, sql string)) error {
	return d.visitReleaseDetails(ctx, ids, `SELECT COALESCE(tenant_id,''),id,COALESCE(sql_content,''),'','' FROM tbl_issues WHERE id`, func(t, id, s, _, _ string) { visit(t, id, s) })
}
func (d *DB) BoardExecution(ctx context.Context, ids []string, visit func(tenant, id, raw string)) error {
	return d.visitReleaseDetails(ctx, ids, `SELECT COALESCE(tenant_id,''),id,COALESCE(execute_result,''),'','' FROM tbl_issues WHERE status='executed' AND id`, func(t, id, s, _, _ string) { visit(t, id, s) })
}
func (d *DB) BoardRevisions(ctx context.Context, ids []string, visit func(tenant, id, instance, db, sha string)) error {
	return d.visitReleaseDetails(ctx, ids, `SELECT tenant_id,issue_id,instance_id,db_name,logical_sha FROM tbl_db_revisions WHERE issue_id`, visit)
}

// A retry may have older revisions on the same issue. Only use evidence
// from the production version that is currently under review.
func (d *DB) PublicationRevisions(ctx context.Context, ids []string, visit func(tenant, id, instance, db, sha string)) error {
	return d.visitReleaseDetails(ctx, ids, `SELECT r.tenant_id,r.issue_id,r.instance_id,r.db_name,r.logical_sha FROM tbl_db_revisions r
 JOIN tbl_issues t ON t.id=r.issue_id AND t.tenant_id=r.tenant_id AND COALESCE(t.current_version_no,0)=r.version_no
 WHERE t.issue_type='ddl' AND r.issue_id`, visit)
}

// BoardRevision checks the visible PostgreSQL row versions in one statement.
// Unlike max(updated_at), this detects deletes, same-second edits and commits
// by other processes. Avoid reading SQL and execution payloads on cache hits.
func (d *DB) BoardRevision(ctx context.Context, tenant string) (string, error) {
	return d.boardRevision(ctx, nil, tenant)
}
func (d *DB) boardRevision(ctx context.Context, tx *sql.Tx, tenant string) (string, error) {
	const stamp = "COALESCE(md5(string_agg(ctid::text || ':' || xmin::text, ',' ORDER BY ctid)), '-')"
	const query = "SELECT concat_ws('/'," +
		"(SELECT " + stamp + " FROM tbl_issues WHERE issue_type='ddl' AND status NOT IN ('deleted','superseded') AND (?='' OR tenant_id=?))," +
		"(SELECT " + stamp + " FROM tbl_ddl_release_events WHERE (?='' OR tenant_id=?))," +
		"(SELECT " + stamp + " FROM tbl_db_revisions WHERE (?='' OR tenant_id=?))," +
		"(SELECT " + stamp + " FROM tbl_ddl_change_groups)," +
		"(SELECT " + stamp + " FROM tbl_logical_databases)," +
		"(SELECT " + stamp + " FROM tbl_instances)," +
		"(SELECT " + stamp + " FROM tbl_databases)," +
		"(SELECT " + stamp + " FROM tbl_environments)," +
		"(SELECT " + stamp + " FROM tbl_access_domains WHERE COALESCE(tenant_id,'')=?)," +
		"(SELECT " + stamp + " FROM tbl_tenants))"
	var revision string
	args := []any{tenant, tenant, tenant, tenant, tenant, tenant, tenant}
	if tx != nil {
		err := tx.QueryRowContext(ctx, d.rewrite(query), args...).Scan(&revision)
		return revision, err
	}
	err := d.QueryRowContext(ctx, query, args...).Scan(&revision)
	return revision, err
}
