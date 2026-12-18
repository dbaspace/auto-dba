package store

import (
	"database/sql"
	"fmt"
	"time"
)

const (
	SrMaintenanceEnter = "maintenance_enter"
	SrMaintenanceEnd   = "maintenance_end"
	srMaintenanceDDL   = `CREATE TABLE IF NOT EXISTS tbl_sr_node_maintenances (
 id TEXT PRIMARY KEY, cluster_id TEXT NOT NULL, node_id TEXT NOT NULL, issue_id TEXT UNIQUE NOT NULL,
 host TEXT NOT NULL, operator TEXT NOT NULL, reason TEXT NOT NULL, status TEXT NOT NULL,
 started_at BIGINT NOT NULL, expected_end_at BIGINT NOT NULL, ended_at BIGINT NOT NULL DEFAULT 0,
 ended_by TEXT NOT NULL DEFAULT '', error_message TEXT NOT NULL DEFAULT '',
 next_notice BIGINT NOT NULL DEFAULT 0, extended_by TEXT NOT NULL DEFAULT ''
 )`
)

func (d *DB) ensureSrMaintenance() error {
	if _, err := d.Exec(srMaintenanceDDL); err != nil {
		return err
	}
	_, err := d.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_sr_maintenance_active ON tbl_sr_node_maintenances(cluster_id) WHERE ended_at=0`)
	return err
}

type SrMaintenance struct {
	ID            string `json:"id"`
	ClusterID     string `json:"cluster_id"`
	NodeID        string `json:"node_id"`
	IssueID       string `json:"issue_id"`
	Host          string `json:"host"`
	Operator      string `json:"operator"`
	Reason        string `json:"reason"`
	Status        string `json:"status"`
	StartedAt     int64  `json:"started_at"`
	ExpectedEndAt int64  `json:"expected_end_at"`
	Error         string `json:"error_message"`
}

const maintenanceSelect = `SELECT id,cluster_id,node_id,issue_id,host,operator,reason,status,started_at,expected_end_at,error_message FROM tbl_sr_node_maintenances WHERE ended_at=0`

func scanMaintenance(row interface{ Scan(...any) error }) (*SrMaintenance, error) {
	var m SrMaintenance
	err := row.Scan(&m.ID, &m.ClusterID, &m.NodeID, &m.IssueID, &m.Host, &m.Operator, &m.Reason, &m.Status, &m.StartedAt, &m.ExpectedEndAt, &m.Error)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &m, err
}

func (d *DB) ActiveSrMaintenance(cluster string) (*SrMaintenance, error) {
	return scanMaintenance(d.QueryRow(maintenanceSelect+" AND cluster_id=?", cluster))
}

func (d *DB) BeginSrMaintenance(m SrMaintenance) error {
	_, err := d.Exec(`INSERT INTO tbl_sr_node_maintenances(id,cluster_id,node_id,issue_id,host,operator,reason,status,started_at,expected_end_at,next_notice) VALUES(?,?,?,?,?,?,?,'entering',?,?,?)`, m.ID, m.ClusterID, m.NodeID, m.IssueID, m.Host, m.Operator, m.Reason, m.StartedAt, m.ExpectedEndAt, m.ExpectedEndAt-900)
	return err
}

func maintenanceUpdated(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	if count, err := r.RowsAffected(); err != nil || count != 1 {
		return fmt.Errorf("维护记录已变化，请刷新")
	}
	return nil
}

func (d *DB) SetSrMaintenance(id, status, msg, who string) error {
	var end int64
	if status == "ended" {
		end = time.Now().Unix()
	}
	return maintenanceUpdated(d.Exec(`UPDATE tbl_sr_node_maintenances SET status=?,error_message=?,ended_at=?,ended_by=? WHERE id=? AND ended_at=0`, status, msg, end, who, id))
}

func (d *DB) ExtendSrMaintenance(id, who string, minutes int) error {
	now := time.Now().Unix()
	return maintenanceUpdated(d.Exec(`UPDATE tbl_sr_node_maintenances SET expected_end_at=GREATEST(expected_end_at,?::bigint)+?,next_notice=GREATEST(expected_end_at,?::bigint)+?-900,extended_by=? WHERE id=? AND ended_at=0`, now, minutes*60, now, minutes*60, who, id))
}

func (d *DB) DueSrMaintenances(now int64) ([]SrMaintenance, error) {
	rows, err := d.Query(maintenanceSelect+" AND next_notice<=?", now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SrMaintenance
	for rows.Next() {
		m, err := scanMaintenance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

func (d *DB) ClaimSrNotice(m SrMaintenance, now int64) (bool, error) {
	next := m.ExpectedEndAt
	if now >= next {
		next = now + 1800
	}
	r, err := d.Exec("UPDATE tbl_sr_node_maintenances SET next_notice=? WHERE id=? AND ended_at=0 AND next_notice<=? AND expected_end_at=?", next, m.ID, now, m.ExpectedEndAt)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

// SetSrPowerStatus does not overwrite roles or addresses updated by live probes.
func (d *DB) SetSrPowerStatus(id, status string) error {
	return maintenanceUpdated(d.Exec("UPDATE tbl_sr_nodes SET status=?,updated_at=? WHERE id=? AND component='fe' AND status<>'archived'", status, nowSR(), id))
}
