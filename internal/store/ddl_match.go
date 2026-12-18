package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

// MatchExecutionTimes requires evidence for the exact version and target.
// Legacy orders without a version snapshot stay available for manual review.
func (d *DB) MatchExecutionTimes(ctx context.Context, tid string) (map[string]string, error) {
	rows, err := d.QueryContext(ctx, `SELECT t.id, r.created_at
 FROM tbl_issues t JOIN tbl_issue_sql_versions v ON v.issue_id=t.id AND v.version_no=t.current_version_no
 JOIN tbl_db_revisions r ON r.issue_id=t.id AND r.version_no=v.version_no AND r.tenant_id=t.tenant_id
 AND r.instance_id=t.instance_id AND r.db_name=t.db_name AND r.database_id=t.database_id
 AND r.logical_sha=v.logical_sha
 WHERE t.tenant_id=? AND t.issue_type='ddl' AND t.status='executed'
 AND v.sql_content=t.sql_content AND v.land_status='done' AND v.logical_sha<>''`, tid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, at string
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = at
	}
	return out, rows.Err()
}

// Count exact duplicates outside of the rendered groups as well. An older
// grouped or hidden ticket must not make another occurrence look unique.
func (d *DB) UniqueDDLExecution(ctx context.Context, tenant, engine, text string) (bool, error) {
	var count int
	err := d.QueryRowContext(ctx, `SELECT count(*) FROM (
 SELECT 1 FROM tbl_issues t JOIN tbl_instances i ON i.id=t.instance_id
 WHERE t.tenant_id=? AND t.issue_type='ddl' AND t.status='executed'
 AND lower(i.db_type)=lower(?) AND btrim(replace(t.sql_content,chr(13)||chr(10),chr(10)),E' \t\n\r')=?
 LIMIT 2) matches`, tenant, engine, text).Scan(&count)
	return count == 1, err
}

// Approval pages show only metadata for the already authorized order.
func (d *DB) ChangeForIssue(ctx context.Context, tenant, id string) (*DDLChange, error) {
	var raw string
	err := d.QueryRowContext(ctx, `SELECT g.payload FROM tbl_ddl_change_tickets m
 JOIN tbl_ddl_change_groups g ON g.id=m.group_id WHERE g.tenant_id=? AND m.issue_id=?`, tenant, id).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var g DDLChange
	if err = json.Unmarshal([]byte(raw), &g); err != nil {
		return nil, err
	}
	return &g, nil
}
