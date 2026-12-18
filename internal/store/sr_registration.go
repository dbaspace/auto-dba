package store

import (
	"database/sql"
	"fmt"
	"strings"
)

func (d *DB) SrIdentity(id string) (string, error) {
	var key string
	err := d.QueryRow("SELECT sr_identity FROM tbl_sr_clusters WHERE id=? AND status<>'archived'", id).Scan(&key)
	return key, err
}

const srRegistrationBusySQL = `SELECT EXISTS(SELECT 1 FROM tbl_sr_changes WHERE cluster_id=? AND status IN ('running','pending'))
 OR EXISTS(SELECT 1 FROM tbl_issues WHERE issue_type=? AND db_name=? AND status IN ('pending','approved','running','scheduled'))`

func (d *DB) SrRegistrationBusy(id string) error {
	return checkRegistrationBusy(d.QueryRow(srRegistrationBusySQL, id, IssueTypeSrCluster, id))
}
func checkRegistrationBusy(row *sql.Row) error {
	var busy bool
	if err := row.Scan(&busy); err != nil {
		return err
	}
	if busy {
		return fmt.Errorf("集群有待审批或执行中的工单、变更，请先处理")
	}
	return nil
}
func (d *DB) ArchiveSrRegistration(cl *SrCluster, identity, who string) error {

	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var lock string
	if err = tx.QueryRow(d.rewrite("SELECT id FROM tbl_sr_clusters WHERE id=? AND tenant_id=? FOR UPDATE"), cl.ID, cl.TenantID).Scan(&lock); err != nil {
		return err
	}
	if err = checkRegistrationBusy(tx.QueryRow(d.rewrite(srRegistrationBusySQL), cl.ID, IssueTypeSrCluster, cl.ID)); err != nil {
		return err
	}
	r, err := d.txExec(tx, `UPDATE tbl_sr_clusters SET status='archived',sr_identity=COALESCE(NULLIF(?,''),sr_identity),updated_by=?,updated_at=? WHERE id=? AND tenant_id=? AND status<>'archived' AND (sr_identity='' OR ?='' OR sr_identity=?)`, identity, who, nowSR(), cl.ID, cl.TenantID, identity, identity)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return fmt.Errorf("集群身份已变化")
	}
	if _, err = d.txExec(tx, "UPDATE tbl_sr_nodes SET status='archived' WHERE cluster_id=?", cl.ID); err != nil {
		return err
	}
	return tx.Commit()
}
func (d *DB) SrArchiveMatch(cl *SrCluster, key string) (string, error) {
	if key == "" {
		return "", nil
	}
	var id string
	err := d.QueryRow("SELECT id FROM tbl_sr_clusters WHERE status='archived' AND tenant_id=? AND environment=? AND sr_identity=? ORDER BY updated_at DESC LIMIT 1", cl.TenantID, cl.Environment, key).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return id, err
}

// Save the observed topology as one transaction. Leave unmatched archived nodes
// out of service and retain their config/history for audit.
func (d *DB) SaveSrRegistration(cl *SrCluster, nodes []SrNode, key, restore string) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	exec := func(q string, a ...any) (sql.Result, error) { return d.txExec(tx, q, a...) }
	if key != "" {
		if _, err = exec("SELECT pg_advisory_xact_lock(hashtext(?))", cl.TenantID+"|"+cl.Environment+"|"+key); err != nil {
			return err
		}
		var exists bool
		if err = tx.QueryRow(d.rewrite("SELECT EXISTS(SELECT 1 FROM tbl_sr_clusters WHERE tenant_id=? AND environment=? AND sr_identity=? AND status<>'archived')"), cl.TenantID, cl.Environment, key).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("该环境已登记此 StarRocks ClusterId，请同步成员")
		}
	}
	if restore == "" {
		cl.ID = ""
		if err = d.insertSrCluster(tx, cl, cl.TenantID); err != nil {
			return err
		}
		if _, err = exec("UPDATE tbl_sr_clusters SET sr_identity=? WHERE id=?", key, cl.ID); err != nil {
			return err
		}
	} else {
		if key == "" || cl.Source != SrSourceRegister {
			return fmt.Errorf("无法核实恢复身份")
		}
		if err = tx.QueryRow(d.rewrite("SELECT id,created_at,created_by FROM tbl_sr_clusters WHERE id=? AND status='archived' AND tenant_id=? AND environment=? AND sr_identity=? FOR UPDATE"), restore, cl.TenantID, cl.Environment, key).Scan(&cl.ID, &cl.CreatedAt, &cl.CreatedBy); err != nil {
			return fmt.Errorf("归档记录已变化，请刷新")
		}
		if err = updateSrCluster(cl, exec); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for i := range nodes {
		n := &nodes[i]
		n.ClusterID = cl.ID
		n.ID = ""
		k := n.Component + "@" + strings.ToLower(strings.TrimSpace(n.Host))
		if seen[k] {
			return fmt.Errorf("重复节点 %s", k)
		}
		seen[k] = true
		if restore != "" {
			err = tx.QueryRow(d.rewrite("SELECT id FROM tbl_sr_nodes WHERE cluster_id=? AND status='archived' AND component=? AND lower(host)=lower(?) ORDER BY updated_at DESC LIMIT 1 FOR UPDATE"), cl.ID, n.Component, n.Host).Scan(&n.ID)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
		}
		if n.ID != "" {
			err = updateSrNode(n, exec)
		} else {
			err = d.insertSrNode(tx, n, cl.TenantID)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (d *DB) SaveSrPaths(clusterID string, nodes []SrNode) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, n := range nodes {
		r, x := d.txExec(tx, "UPDATE tbl_sr_nodes SET software_path=?,data_root=?,updated_at=? WHERE cluster_id=? AND id=? AND updated_at=? AND status<>'archived'", n.SoftwarePath, n.DataRoot, nowSR(), clusterID, n.ID, n.UpdatedAt)
		if x != nil {
			return x
		}
		if count, _ := r.RowsAffected(); count != 1 {
			return fmt.Errorf("节点已变化，请重新探测")
		}
	}
	return tx.Commit()
}
