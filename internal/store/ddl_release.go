package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// 追加写入，保留解除关联、重新映射和恢复前的完整审计记录。
type DDLEvent struct {
	Source   string            `json:"source,omitempty"`
	Services map[string]string `json:"services,omitempty"`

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
	return d.withTx(func(tx *sql.Tx) error { return d.addDDLEvent(tx, e) })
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
	q := `SELECT tenant_id,payload FROM tbl_ddl_release_events`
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
		if err := rows.Scan(&tid, &raw); err != nil {
			return nil, err
		}
		var e DDLEvent
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			return nil, err
		}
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
