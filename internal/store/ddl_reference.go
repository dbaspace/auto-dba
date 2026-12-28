package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"
)

// ReferenceDatabase contains only the metadata needed to verify a source.
// No credentials, addresses or cross-tenant query capability are exposed to clients.
type ReferenceDatabase struct {
	Tenant, ID, Instance, Name, EnvID, Code, Logical string
	Known                                            bool
	Services                                         []string
}

type ReferenceFilter struct {
	Tenant, Engine, Prefix, Source, Database string
	Names, Services                          []string
}

// Filter registrations before loading any SQL. Each service must have a live
// tenant-wide grant on BOTH sides, just as in ListCommonGrantedBizServices.
func (d *DB) ReferenceDatabases(ctx context.Context, f ReferenceFilter) ([]ReferenceDatabase, error) {
	if f.Tenant == "" || f.Engine == "" || len(f.Names) == 0 || (f.Source == "") != (f.Database == "") {
		return nil, ErrChangeConflict
	}
	names, err := json.Marshal(f.Names)
	if err != nil {
		return nil, err
	}
	services, err := json.Marshal(append([]string{}, f.Services...))
	if err != nil {
		return nil, err
	}
	const query = `WITH required AS (SELECT jsonb_array_elements_text(?::jsonb) AS id),
 permitted AS (
 SELECT DISTINCT g.to_tenant_id AS tenant,s.id FROM tbl_tenant_grants g
 JOIN tbl_biz_services s ON s.id=g.resource_id AND s.tenant_id=g.from_tenant_id
 JOIN required r ON r.id=s.id
 WHERE s.status=? AND s.tenant_id<>'' AND g.resource_type=? AND COALESCE(g.to_user_id,'')=''
 AND (g.expires_at IS NULL OR g.expires_at='' OR g.expires_at>?))
 SELECT d.tenant_id,d.id,i.id,d.db_name,COALESCE(i.env_id,''),
 COALESCE(NULLIF(trim(env.code),''),trim(i.idc),''),
 (NULLIF(trim(env.code),'') IS NOT NULL OR EXISTS(SELECT 1 FROM tbl_environments e WHERE lower(e.code)=lower(trim(i.idc)))
 OR EXISTS(SELECT 1 FROM tbl_access_domains a WHERE a.tenant_id=d.tenant_id AND lower(a.env_code)=lower(trim(i.idc)))),
 COALESCE(l.id,''),array_to_json(ARRAY(SELECT service_id FROM tbl_biz_service_databases b WHERE b.logical_id=l.id ORDER BY service_id))::text
 FROM tbl_databases d JOIN tbl_instances i ON i.id=d.instance_id AND i.tenant_id=d.tenant_id
 JOIN tbl_tenants t ON t.id=d.tenant_id AND t.status=?
 JOIN tbl_tenants dest ON dest.id=? AND dest.status=?
 LEFT JOIN tbl_environments env ON env.id=i.env_id
 LEFT JOIN tbl_logical_database_members m ON m.database_id=d.id
 LEFT JOIN tbl_logical_databases l ON l.id=m.logical_id AND l.tenant_id=d.tenant_id AND l.engine=i.db_type
 WHERE d.tenant_id<>dest.id AND d.tenant_id<>'' AND i.db_type=? AND (m.logical_id IS NULL OR l.id IS NOT NULL)
 AND (d.db_name IN (SELECT jsonb_array_elements_text(?::jsonb)) OR (?<>'' AND starts_with(d.db_name,?)))
 AND (?='' OR (d.tenant_id=? AND d.id=?))
 AND (EXISTS(SELECT 1 FROM required) OR (COALESCE(t.ddl_require_service,0)=0 AND COALESCE(dest.ddl_require_service,0)=0
 AND NOT EXISTS(SELECT 1 FROM tbl_ddl_binding_policy b WHERE b.tenant_id IN (t.id,dest.id) AND b.strict_mode)))
 AND NOT EXISTS(SELECT 1 FROM required r WHERE
 NOT EXISTS(SELECT 1 FROM permitted p WHERE p.tenant=t.id AND p.id=r.id) OR
 NOT EXISTS(SELECT 1 FROM permitted p WHERE p.tenant=dest.id AND p.id=r.id))`
	rows, err := d.QueryContext(ctx, query, string(services), BizServiceActive, ResourceTypeBizService, time.Now().UTC().Format(time.RFC3339),
		TenantStatusActive, f.Tenant, TenantStatusActive, f.Engine, string(names), f.Prefix, f.Prefix, f.Source, f.Source, f.Database)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReferenceDatabase
	for rows.Next() {
		var r ReferenceDatabase
		var bound string
		if err := rows.Scan(&r.Tenant, &r.ID, &r.Instance, &r.Name, &r.EnvID, &r.Code, &r.Known, &r.Logical, &bound); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(bound), &r.Services); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type ReferenceKey struct {
	Tenant   string `json:"tenant"`
	Database string `json:"db"`
}

func (d *DB) VisitReferenceTests(ctx context.Context, source, database, id string, visit func(ReleaseDDL, string, string)) error {
	return d.VisitReferenceBatch(ctx, []ReferenceKey{{source, database}}, id, visit)
}

// Stream successful tickets for exact tenant/database pairs. Filtering by
// ticket number happens only AFTER ambiguity and execution evidence checks.
func (d *DB) VisitReferenceBatch(ctx context.Context, keys []ReferenceKey, id string, visit func(ReleaseDDL, string, string)) error {
	if len(keys) == 0 {
		return nil
	}
	for _, key := range keys {
		if key.Tenant == "" || key.Database == "" {
			return ErrChangeConflict
		}
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	rows, err := d.QueryContext(ctx, `SELECT t.tenant_id,t.database_id,t.id,t.ticket_no,t.instance_id,t.db_name,t.sql_content,COALESCE(t.need_rollback,''),COALESCE(t.current_version_no,0),COALESCE(t.submitter,''),COALESCE(t.biz_service_id,''),
 COALESCE((SELECT MAX(r.created_at) FROM tbl_db_revisions r WHERE r.issue_id=t.id AND r.version_no=v.version_no AND r.tenant_id=t.tenant_id
 AND r.instance_id=t.instance_id AND r.db_name=t.db_name AND r.database_id=t.database_id AND r.logical_sha=v.logical_sha
 AND v.sql_content=t.sql_content AND v.land_status='done' AND v.logical_sha<>''),''),
 CASE WHEN COALESCE(t.current_version_no,0)=0 OR ((v.issue_id IS NULL OR (v.sql_content=t.sql_content AND v.land_status='done' AND v.logical_sha<>'')) AND NOT EXISTS (
 SELECT 1 FROM tbl_db_revisions r WHERE r.issue_id=t.id AND r.version_no=t.current_version_no AND r.instance_id=t.instance_id AND r.db_name=t.db_name))
 THEN COALESCE(t.execute_result,'') ELSE '' END,COALESCE(edit.seq,0),COALESCE(edit.ids,'')
 FROM jsonb_to_recordset(?::jsonb) AS k(tenant text,db text) JOIN tbl_issues t ON t.tenant_id=k.tenant AND t.database_id=k.db
 LEFT JOIN tbl_issue_sql_versions v ON v.issue_id=t.id AND v.version_no=t.current_version_no
 `+serviceCorrectionSQL+` WHERE t.issue_type='ddl' AND t.status='executed' AND t.instance_id IS NOT NULL AND t.db_name IS NOT NULL AND t.sql_content IS NOT NULL AND (?='' OR t.id=?)
 AND NOT EXISTS (SELECT 1 FROM tbl_ddl_change_tickets m WHERE m.issue_id=t.id)
 AND COALESCE((SELECT e.payload::jsonb->>'value' FROM tbl_ddl_release_events e WHERE e.tenant_id=t.tenant_id AND e.test_id=t.id AND e.payload::jsonb->>'kind'='intent' ORDER BY e.seq DESC LIMIT 1),'')=''`, string(raw), id, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		t := ReleaseDDL{Status: StatusExecuted}
		var at, trace string
		var edit ServiceBasis
		if err := rows.Scan(&t.TenantID, &t.DatabaseID, &t.ID, &t.TicketNo, &t.InstanceID, &t.DBName, &t.SQLContent, &t.NeedRollback, &t.CurrentVersionNo, &t.Submitter, &t.BizServiceID, &at, &trace, &edit.Seq, &edit.IDs); err != nil {
			return err
		}
		if edit.Seq > 0 {
			edit.Rule = ServiceBasisRule
			t.Correction = &edit
		}
		visit(t, at, trace)
	}
	return rows.Err()
}

func (d *DB) ReferenceProductionStates(ctx context.Context, ids []string, visit func(tenant, id, status, trace string)) error {
	return d.visitReleaseDetails(ctx, ids, `SELECT COALESCE(tenant_id,''),id,status,CASE WHEN status IN ('failed','canceled','stopped','rejected') THEN COALESCE(execute_result,'') ELSE '' END,'' FROM tbl_issues WHERE issue_type='ddl' AND id`, func(tenant, id, status, trace, _ string) { visit(tenant, id, status, trace) })
}

func (d *DB) lockPublicationTenants(ctx context.Context, tx *sql.Tx, tenants ...string) error {
	slices.Sort(tenants)
	for _, tid := range slices.Compact(tenants) {
		if tid == "" {
			return ErrChangeConflict
		}
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", "publish/"+tid); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) lockPublication(ctx context.Context, tx *sql.Tx, it *Issue) error {
	for _, e := range it.Publications {
		p := e.Publication
		if p == nil || p.SourceTenantID == "" {
			continue
		}
		if len(it.Publications) != 1 || it.IssueType != IssueTypeDDL || it.TenantID != e.TenantID || it.TenantID == p.SourceTenantID || p.ReferencePolicy == "" || p.SourceStamp == "" || p.ReleaseScope == nil || p.Confirmation == "" {
			return ErrChangeConflict
		}
		if err := d.lockPublicationTenants(ctx, tx, it.TenantID, p.SourceTenantID); err != nil {
			return err
		}
		if err := guardRemoved(ctx, tx, p.SourceTenantID, []string{e.TestID}); err != nil {
			return err
		}
		var id string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM tbl_issues WHERE id=$1 AND tenant_id=$2 AND database_id=$3 AND issue_type='ddl' AND status='executed' AND COALESCE(current_version_no,0)=$4 FOR UPDATE`, e.TestID, p.SourceTenantID, p.SourceDatabaseID, p.TestVersion).Scan(&id); err != nil {
			return ErrChangeConflict
		}
		stamp, err := d.referenceRevision(ctx, tx, p.SourceTenantID, it.TenantID, p.ReferenceUser)
		if err != nil {
			return err
		}
		if stamp != p.SourceStamp {
			return ErrChangeConflict
		}
		return nil
	}
	if err := d.lockPublicationTenants(ctx, tx, it.TenantID); err != nil {
		return err
	}
	ids := make([]string, 0, len(it.Publications))
	for _, e := range it.Publications {
		ids = append(ids, e.TestID)
	}
	return guardRemoved(ctx, tx, it.TenantID, ids)
}

func (d *DB) ReferenceRevision(ctx context.Context, source, tenant, user string) (string, error) {
	return d.referenceRevision(ctx, nil, source, tenant, user)
}

// Include authorization inputs and source evidence not covered by BoardRevision.
// Only the production applicant's membership matters, never the test submitter's.
func (d *DB) referenceRevision(ctx context.Context, tx *sql.Tx, source, tenant, user string) (string, error) {
	stamp, err := d.boardRevision(ctx, tx, source)
	if err != nil {
		return "", err
	}
	const digest = "COALESCE(md5(string_agg(ctid::text || ':' || xmin::text, ',' ORDER BY ctid)), '-')"
	const query = "SELECT concat_ws('/'," +
		"(SELECT " + digest + " FROM tbl_issue_sql_versions WHERE issue_id IN (SELECT id FROM tbl_issues WHERE tenant_id=$1 AND issue_type='ddl'))," +
		"(SELECT " + digest + " FROM tbl_tenant_grants WHERE to_tenant_id IN ($1,$2))," +
		"(SELECT " + digest + " FROM tbl_biz_services)," +
		"(SELECT " + digest + " FROM tbl_ddl_binding_policy WHERE tenant_id IN ($1,$2))," +
		"(SELECT " + digest + " FROM tbl_roles)," +
		"(SELECT " + digest + " FROM tbl_users WHERE id=$3)," +
		"(SELECT " + digest + " FROM tbl_user_roles WHERE user_id=$3)," +
		"(SELECT " + digest + " FROM tbl_tenant_members WHERE user_id=$3 AND tenant_id=$2))"
	var rev string
	var q clientTemplateQuery = d
	if tx != nil {
		q = tx
	}
	err = q.QueryRowContext(ctx, query, source, tenant, user).Scan(&rev)
	return stamp + "/" + rev, err
}
