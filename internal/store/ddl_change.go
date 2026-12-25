package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Each batch has an immutable identity. SQL lives in the issue version history.
// Revision protects the entire membership and planned target snapshot.
type DDLChange struct {
	MatchRule    string            `json:"match_rule,omitempty"`
	MatchReason  string            `json:"match_reason,omitempty"`
	Covered      map[string][]int  `json:"covered,omitempty"`
	Counts       map[string]int    `json:"counts,omitempty"`
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Tenant       string            `json:"tenant"`
	Revision     int               `json:"revision"`
	Previous     string            `json:"previous,omitempty"`
	Tests        []string          `json:"tests"`
	Prods        []string          `json:"prods,omitempty"`
	Frozen       map[string]string `json:"frozen,omitempty"`
	Targets      []string          `json:"targets,omitempty"`
	Dispositions map[string]string `json:"dispositions,omitempty"`
	Remaining    string            `json:"remaining,omitempty"`
	Ready        bool              `json:"ready"`
}

func ChangeFingerprint(sql, instance, db, extra, service string, version int) string {
	b, _ := json.Marshal([]any{sql, instance, db, extra, service, version})
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

type DDLChangeEdit struct {
	Change             DDLChange
	Actor, Reason      string
	Remove, Production bool
}

func (d *DB) ensureDDLChanges() error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS tbl_ddl_change_groups(id TEXT PRIMARY KEY,tenant_id TEXT NOT NULL,revision INTEGER NOT NULL,payload TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS tbl_ddl_change_tickets(issue_id TEXT PRIMARY KEY,group_id TEXT NOT NULL REFERENCES tbl_ddl_change_groups(id) ON DELETE CASCADE)`,
		`CREATE INDEX IF NOT EXISTS idx_change_group ON tbl_ddl_change_tickets(group_id)`,
		`CREATE TABLE IF NOT EXISTS tbl_logical_databases(id TEXT PRIMARY KEY,tenant_id TEXT NOT NULL,name TEXT NOT NULL,engine TEXT NOT NULL,revision INTEGER NOT NULL,UNIQUE(tenant_id,engine,name))`,
		`CREATE TABLE IF NOT EXISTS tbl_logical_database_members(database_id TEXT PRIMARY KEY,logical_id TEXT NOT NULL REFERENCES tbl_logical_databases(id) ON DELETE CASCADE)`,
		`CREATE TABLE IF NOT EXISTS tbl_biz_service_databases(logical_id TEXT NOT NULL REFERENCES tbl_logical_databases(id) ON DELETE CASCADE,service_id TEXT NOT NULL,PRIMARY KEY(logical_id,service_id))`,
		`CREATE TABLE IF NOT EXISTS tbl_ddl_binding_policy(tenant_id TEXT PRIMARY KEY,strict_mode BOOLEAN NOT NULL)`,
	} {
		if _, err := d.db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}
func (d *DB) DDLChanges(tenant string) ([]DDLChange, error) {
	rows, err := d.Query("SELECT payload FROM tbl_ddl_change_groups WHERE ?='' OR tenant_id=?", tenant, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []DDLChange
	for rows.Next() {
		var raw string
		var g DDLChange
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &g); err != nil {
			return nil, err
		}
		result = append(result, g)
	}
	return result, rows.Err()
}

var ErrChangeConflict = errors.New("变更组或工单归属已更新，请刷新重试")

func (d *DB) SaveDDLChange(e DDLChangeEdit) error {
	return d.withTx(func(tx *sql.Tx) error { return d.writeChange(tx, e, nil) })
}
func (d *DB) writeChange(tx *sql.Tx, e DDLChangeEdit, it *Issue) error {
	g := e.Change
	if it != nil {
		if it.TenantID != g.Tenant || it.IssueType != IssueTypeDDL {
			return ErrChangeConflict
		}
		if e.Production {
			g.Prods = append(g.Prods, it.ID)
			g.Frozen[it.ID] = ChangeFingerprint(it.SQLContent, it.InstanceID, it.DBName, it.NeedRollback, it.BizServiceID, 1)
		} else {
			g.Tests = append(g.Tests, it.ID)
			g.Ready = false
		}
	}
	if len(g.Tests) == 0 || g.Tenant == "" || strings.TrimSpace(e.Reason) == "" {
		return ErrChangeConflict
	}
	if !e.Remove {
		if err := d.guardHistoryOwnership(tx, g.Tenant, "", "", append(slices.Clone(g.Tests), g.Prods...)); err != nil {
			return err
		}
	}
	g.Revision++
	data, err := json.Marshal(g)
	if err != nil {
		return err
	}
	if g.Revision == 1 {
		if _, err = d.txExec(tx, "INSERT INTO tbl_ddl_change_groups(id,tenant_id,revision,payload) VALUES(?,?,?,?)", g.ID, g.Tenant, 1, string(data)); err != nil {
			return err
		}
	} else {
		res, err := d.txExec(tx, "UPDATE tbl_ddl_change_groups SET revision=?,payload=? WHERE id=? AND tenant_id=? AND revision=?", g.Revision, string(data), g.ID, g.Tenant, g.Revision-1)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrChangeConflict
		}
		if _, err = d.txExec(tx, "DELETE FROM tbl_ddl_change_tickets WHERE group_id=?", g.ID); err != nil {
			return err
		}
	}
	kind := "change"
	ids := append(append([]string{}, g.Tests...), g.Prods...)
	if e.Remove {
		kind = "change_remove"
		if _, err = d.txExec(tx, "DELETE FROM tbl_ddl_change_groups WHERE id=?", g.ID); err != nil {
			return err
		}
	} else {
		for _, id := range ids {
			res, err := d.txExec(tx, `INSERT INTO tbl_ddl_change_tickets(issue_id,group_id) SELECT id,? FROM tbl_issues WHERE id=? AND tenant_id=? AND issue_type='ddl' ON CONFLICT DO NOTHING`, g.ID, id, g.Tenant)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return ErrChangeConflict
			}
		}
	}
	return d.addDDLEvent(tx, DDLEvent{TenantID: g.Tenant, TestID: g.Tests[0], Kind: kind, Value: g.ID + " " + g.Name, Actor: e.Actor, Reason: e.Reason, Tickets: ids, Targets: g.Targets, Source: string(data)})
}
