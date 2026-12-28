package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// Keep the full evidence server-side. A user who may maintain a service is
// not necessarily allowed to read other tenants' names or target details.
type DDLRegistration struct {
	ID, Instance, Name, Engine, Env, Owner, OwnerName, InstanceOwner, InstanceTenant string
	AuditID, InstanceName                                                            string
	Production                                                                       bool
}
type DDLOwnership struct {
	// Set only for unversioned tickets with complete per-target execution evidence.
	LegacyProof string `json:"legacy_proof,omitempty"`
	Targets     []DDLRegistration
	Executed    string
	Recipient   string
	Problem     string
}

func (o DDLOwnership) Summary(tenant, working string, admin bool) string {
	var names []string
	for _, d := range o.Targets {
		label := "其他租户"
		if admin || d.Owner == tenant || d.Owner == working {
			label = d.OwnerName
		}
		if admin && d.InstanceOwner != d.Owner {
			label += "（实例属" + d.InstanceTenant + "）"
		}
		if !slices.Contains(names, label) {
			names = append(names, label)
		}
	}
	return strings.Join(names, "、")
}

type assignment struct{ ID, To, Detail, At string }

func verifyAssignment(t ReleaseDDL, d DDLRegistration, events []assignment) string {
	created, err := time.Parse(time.RFC3339, t.CreatedAt)
	if err != nil || d.ID == "" || d.Owner == "" || d.Owner == t.TenantID {
		return ""
	}
	var id string
	for _, e := range events {
		if e.Detail != "database:"+d.ID && !(e.Detail == "instance:"+d.Instance && d.InstanceOwner == d.Owner) {
			continue
		}
		at, err := time.Parse(time.RFC3339, e.At)
		if err != nil {
			return ""
		}
		if !at.After(created) {
			// Access to a database that was already assigned elsewhere at
			// execution time is not evidence of a later transfer from A.
			if e.To != t.TenantID {
				return ""
			}
			continue
		}
		// The audit trail has no reliable "from" on older installations. Do not
		// infer the chain for multiple recipients or an unrelated reassignment.
		if e.To != d.Owner || id != "" {
			return ""
		}
		id = e.ID
	}
	return id
}

func classifyOwnership(t ReleaseDDL, targets []DDLRegistration, events []assignment, stable bool) DDLOwnership {
	o := DDLOwnership{Targets: targets}
	if !stable {
		o.Problem = "无法核对执行时的登记库 ID，请核对同名库重建及版本记录"
	}
	owners := map[string]bool{}
	for i, d := range targets {
		owners[d.Owner] = true
		if d.Owner == t.TenantID {
			continue
		}
		audit := verifyAssignment(t, d, events)
		if !stable || audit == "" {
			o.Problem = "库归属不一致，缺少可核对的原登记库或划拨记录"
			continue
		}
		if d.InstanceOwner != d.Owner && d.InstanceOwner != t.TenantID || d.Env == "" || d.Engine == "" {
			o.Problem = "共享实例或执行环境缺少明确的划转凭证"
			continue
		}
		o.Targets[i].AuditID = audit
		o.Recipient = d.Owner
	}
	if len(owners) > 1 {
		o.Problem = "实际执行库分属多个租户，需逐库核实"
	}
	if len(targets) == 0 {
		o.Problem = "未找到原登记库，请核对执行记录"
	}
	if o.Problem != "" {
		o.Recipient = ""
	}
	return o
}

// Resolve only the exact historical registrations. Batch the catalog and
// assignment reads even for a ticket spanning many instances or shards.
func readDDLOwnership(ctx context.Context, tx *sql.Tx, t ReleaseDDL, targets []editTarget, stable bool) (DDLOwnership, error) {
	raw, err := json.Marshal(targets)
	if err != nil {
		return DDLOwnership{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT d.id,d.instance_id,d.db_name,i.db_type,COALESCE(NULLIF(i.env_id,''),i.idc,''),o.id,o.name,h.id,h.name,i.name
 FROM jsonb_to_recordset($1::jsonb) x(id text,instance text,name text)
 JOIN tbl_databases d ON d.id=x.id AND (x.instance='' OR d.instance_id=x.instance AND d.db_name=x.name)
 JOIN tbl_instances i ON i.id=d.instance_id
 JOIN tbl_tenants o ON o.id=COALESCE(NULLIF(TRIM(d.tenant_id),''),i.tenant_id) AND o.status=$2
 JOIN tbl_tenants h ON h.id=i.tenant_id AND h.status=$2
 ORDER BY d.id FOR SHARE OF d,i,o,h`, string(raw), TenantStatusActive)
	if err != nil {
		return DDLOwnership{}, err
	}
	defer rows.Close()
	var current []DDLRegistration
	var keys []string
	for rows.Next() {
		var d DDLRegistration
		if err := rows.Scan(&d.ID, &d.Instance, &d.Name, &d.Engine, &d.Env, &d.Owner, &d.OwnerName, &d.InstanceOwner, &d.InstanceTenant, &d.InstanceName); err != nil {
			return DDLOwnership{}, err
		}
		current = append(current, d)
		if d.Owner != t.TenantID {
			keys = append(keys, "database:"+d.ID, "instance:"+d.Instance)
		}
	}
	if err := rows.Err(); err != nil {
		return DDLOwnership{}, err
	}
	if len(current) != len(targets) {
		return DDLOwnership{}, ErrServiceTarget
	}
	var events []assignment
	if len(keys) > 0 {
		names, err := json.Marshal(keys)
		if err != nil {
			return DDLOwnership{}, err
		}
		logRows, err := tx.QueryContext(ctx, `SELECT id,tenant_id,detail,created_at FROM tbl_tenant_audit_logs
 WHERE action='resource.assign' AND detail IN (SELECT jsonb_array_elements_text($1::jsonb)) ORDER BY created_at,id`, string(names))
		if err != nil {
			return DDLOwnership{}, err
		}
		defer logRows.Close()
		for logRows.Next() {
			var e assignment
			if err := logRows.Scan(&e.ID, &e.To, &e.Detail, &e.At); err != nil {
				return DDLOwnership{}, err
			}
			events = append(events, e)
		}
		if err := logRows.Err(); err != nil {
			return DDLOwnership{}, err
		}
	}
	return classifyOwnership(t, current, events, stable), nil
}

// A label-only rename must not strand an isolated issue. Registration IDs,
// actual execution targets, engine, environment and ownership must still match.
func (o DDLOwnership) SameRegistrations(prior DDLOwnership) bool {
	return o.Problem == "" && prior.Problem == "" && o.Recipient == prior.Recipient && o.Executed == prior.Executed && o.LegacyProof == prior.LegacyProof &&
		slices.EqualFunc(o.Targets, prior.Targets, func(a, b DDLRegistration) bool {
			a.OwnerName, a.InstanceTenant, a.InstanceName = "", "", ""
			b.OwnerName, b.InstanceTenant, b.InstanceName = "", "", ""
			return a == b
		})
}
