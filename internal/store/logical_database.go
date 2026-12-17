package store

import (
	"database/sql"
	"encoding/json"
	"github.com/google/uuid"
)

type LogicalDatabase struct {
	ID       string   `json:"id"`
	Tenant   string   `json:"tenant"`
	Engine   string   `json:"engine"`
	Name     string   `json:"name"`
	Revision int      `json:"revision"`
	Members  []string `json:"members"`
	Services []string `json:"services"`
}

func (d *DB) LogicalDatabases(tenant string) ([]LogicalDatabase, error) {
	rows, err := d.Query(`SELECT l.id,l.tenant_id,l.engine,l.name,l.revision,
 array_to_json(ARRAY(SELECT database_id FROM tbl_logical_database_members m WHERE m.logical_id=l.id ORDER BY database_id))::text,
 array_to_json(ARRAY(SELECT service_id FROM tbl_biz_service_databases s WHERE s.logical_id=l.id ORDER BY service_id))::text
 FROM tbl_logical_databases l WHERE ?='' OR l.tenant_id=? ORDER BY l.name`, tenant, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LogicalDatabase
	for rows.Next() {
		var m, s string
		var l LogicalDatabase
		if err = rows.Scan(&l.ID, &l.Tenant, &l.Engine, &l.Name, &l.Revision, &m, &s); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(m), &l.Members); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(s), &l.Services); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
func (d *DB) StrictDDLBindings(tenant string) (bool, error) {
	var strict bool
	err := d.QueryRow("SELECT EXISTS(SELECT 1 FROM tbl_ddl_binding_policy WHERE tenant_id=? AND strict_mode)", tenant).Scan(&strict)
	return strict, err
}
func (d *DB) SaveLogicalDatabase(l LogicalDatabase, action, actor string, strict bool) error {
	return d.withTx(func(tx *sql.Tx) error {
		if action == "policy" {
			if _, err := d.txExec(tx, "INSERT INTO tbl_ddl_binding_policy VALUES(?,?) ON CONFLICT(tenant_id) DO UPDATE SET strict_mode=excluded.strict_mode", l.Tenant, strict); err != nil {
				return err
			}
		} else {
			if l.ID == "" {
				l.ID = uuid.NewString()
				if _, err := d.txExec(tx, "INSERT INTO tbl_logical_databases(id,tenant_id,engine,name,revision) VALUES(?,?,?,?,1)", l.ID, l.Tenant, l.Engine, l.Name); err != nil {
					return err
				}
			} else {
				q := "UPDATE tbl_logical_databases SET revision=revision+1,name=? WHERE id=? AND tenant_id=? AND engine=? AND revision=?"
				res, err := d.txExec(tx, q, l.Name, l.ID, l.Tenant, l.Engine, l.Revision)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n != 1 {
					return ErrChangeConflict
				}
				for _, table := range []string{"tbl_logical_database_members", "tbl_biz_service_databases"} {
					if _, err = d.txExec(tx, "DELETE FROM "+table+" WHERE logical_id=?", l.ID); err != nil {
						return err
					}
				}
			}
			if action == "delete" {
				if _, err := d.txExec(tx, "DELETE FROM tbl_logical_databases WHERE id=? AND tenant_id=?", l.ID, l.Tenant); err != nil {
					return err
				}
			} else {
				for _, id := range l.Members {
					if _, err := d.txExec(tx, "INSERT INTO tbl_logical_database_members(logical_id,database_id) VALUES(?,?)", l.ID, id); err != nil {
						return err
					}
				}
				for _, id := range l.Services {
					if _, err := d.txExec(tx, "INSERT INTO tbl_biz_service_databases(logical_id,service_id) VALUES(?,?)", l.ID, id); err != nil {
						return err
					}
				}
			}
		}
		data, _ := json.Marshal([]any{l, strict})
		return d.addDDLEvent(tx, DDLEvent{TenantID: l.Tenant, Kind: "logical_" + action, Actor: actor, TestID: l.ID, Reason: "维护逻辑库及服务关联", Source: string(data)})
	})
}
