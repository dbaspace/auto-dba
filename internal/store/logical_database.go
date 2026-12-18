package store

import (
	"database/sql"
	"encoding/json"
	"github.com/google/uuid"
	"time"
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

// ActiveServiceTenantIDs mirrors the tenant grants used by the DDL service picker.
func (d *DB) ActiveServiceTenantIDs(service string) (map[string]bool, error) {
	rows, err := d.Query(`SELECT DISTINCT g.to_tenant_id FROM tbl_tenant_grants g
 JOIN tbl_biz_services s ON s.id=g.resource_id AND s.tenant_id=g.from_tenant_id
 WHERE s.id=? AND s.status=? AND s.tenant_id<>'' AND g.resource_type=?
 AND COALESCE(g.to_user_id,'')='' AND COALESCE(g.to_tenant_id,'')<>''
 AND (g.expires_at IS NULL OR g.expires_at='' OR g.expires_at>?)`, service, BizServiceActive, ResourceTypeBizService, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// Update only the selected service. Concurrent edits to any selected group
// roll back the full request, including its audit events.
type LogicalServiceEdit struct {
	ID       string `json:"id"`
	Revision int    `json:"revision"`
	Linked   bool   `json:"linked"`
}

func (d *DB) EditLogicalService(tenant, service, actor string, edits []LogicalServiceEdit) error {
	return d.withTx(func(tx *sql.Tx) error {
		for _, edit := range edits {
			res, err := d.txExec(tx, "UPDATE tbl_logical_databases SET revision=revision+1 WHERE id=? AND tenant_id=? AND revision=?", edit.ID, tenant, edit.Revision)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return ErrChangeConflict
			}
			q := "DELETE FROM tbl_biz_service_databases WHERE logical_id=? AND service_id=?"
			if edit.Linked {
				q = "INSERT INTO tbl_biz_service_databases(logical_id,service_id) VALUES(?,?)"
			}
			res, err = d.txExec(tx, q, edit.ID, service)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return ErrChangeConflict
			}
			data, _ := json.Marshal(edit)
			if err = d.addDDLEvent(tx, DDLEvent{TenantID: tenant, Kind: "logical_service", Actor: actor, TestID: edit.ID, Value: service, Reason: "维护服务关联库", Source: string(data)}); err != nil {
				return err
			}
		}
		return nil
	})
}
