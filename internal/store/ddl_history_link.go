package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
)

// Revalidate the platform role in addition to the reserved account and
// working tenant. The original ticket submitters are deliberately not joined.
func historyAdminTx(ctx context.Context, tx *sql.Tx, a TicketReviewActor) bool {
	var role string
	var admin bool
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(u.role,''), EXISTS(
 SELECT 1 FROM tbl_roles r WHERE lower(trim(r.code)) IN ('admin','platform_admin','super_admin','平台管理员')
 AND (r.id IN (SELECT role_id FROM tbl_user_roles WHERE user_id=u.id)
 OR (r.id=u.role_id AND NOT EXISTS (SELECT 1 FROM tbl_user_roles WHERE user_id=u.id))))
 FROM tbl_users u JOIN tbl_tenants t ON t.id=$2 AND t.status=$3 WHERE u.id=$1 FOR SHARE`, a.UserID, a.TenantID, TenantStatusActive).Scan(&role, &admin)
	return err == nil && (admin || isAdminRoleCode(role)) && lookupReviewRole(ctx, tx, a) == ReviewBuiltinAdmin
}

func (d *DB) SaveHistoryLinks(ctx context.Context, a TicketReviewActor, revision string, events []DDLEvent) error {
	if len(events) == 0 || revision == "" || a.UserID == "" || a.TenantID == "" {
		return ErrChangeConflict
	}
	first := events[0]
	if first.Kind != "link" && first.Kind != "unlink" || first.TestID == "" || first.Basis == "" || strings.TrimSpace(first.Reason) == "" {
		return ErrChangeConflict
	}
	ids := []string{first.TestID}
	for _, e := range events {
		if e.Actor != a.Username || e.HistoryActorID != a.UserID || e.TenantID != a.TenantID || e.Kind != first.Kind || e.TestID != first.TestID || e.Basis != first.Basis || e.Reason != first.Reason || e.ProdID == "" || slices.Contains(ids, e.ProdID) {
			return ErrChangeConflict
		}
		ids = append(ids, e.ProdID)
	}
	slices.Sort(ids)
	return d.withTx(func(tx *sql.Tx) error {
		if err := d.lockPublicationTenants(ctx, tx, a.TenantID); err != nil {
			return err
		}
		if !historyAdminTx(ctx, tx, a) {
			return ErrChangeConflict
		}
		if first.Kind == "link" {
			var published bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tbl_ddl_release_events WHERE test_id=$1 AND payload::jsonb->>'kind'='publish_statements')`, first.TestID).Scan(&published); err != nil {
				return err
			}
			if published {
				return ErrChangeConflict
			}
		}
		if err := guardRemoved(ctx, tx, a.TenantID, ids); err != nil {
			return err
		}
		for _, id := range ids {
			var original string
			if err := tx.QueryRowContext(ctx, `SELECT id FROM tbl_issues WHERE id=$1 AND tenant_id=$2 AND issue_type='ddl' AND status NOT IN ('deleted','superseded')
   AND NOT EXISTS (SELECT 1 FROM tbl_ddl_change_tickets m WHERE m.issue_id=tbl_issues.id) FOR UPDATE`, id, a.TenantID).Scan(&original); err != nil {
				return ErrChangeConflict
			}
		}
		current, err := d.boardRevision(ctx, tx, a.TenantID)
		if err != nil {
			return err
		}
		if current != revision {
			// A committed retry has exactly the same server-generated basis.
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tbl_ddl_release_events WHERE tenant_id=$1 AND test_id=$2 AND payload::jsonb->>'basis'=$3 AND payload::jsonb->>'history_actor_id'=$4 AND payload::jsonb->>'reason'=$5`, a.TenantID, first.TestID, first.Basis, a.UserID, first.Reason).Scan(&count); err != nil {
				return err
			}
			if count == len(events) {
				return nil
			}
			return ErrChangeConflict
		}
		for _, e := range events {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := d.addDDLEvent(tx, e); err != nil {
				return err
			}
		}
		return ctx.Err()
	})
}

// Older manual link and grouping writers use the same tenant lock. Don't
// allow a stale form to take over a repaired pair or a frozen reference.
func (d *DB) guardHistoryOwnership(tx *sql.Tx, tid, test, prod string, group []string) error {
	if err := d.lockPublicationTenants(context.Background(), tx, tid); err != nil {
		return err
	}
	if err := guardRemoved(context.Background(), tx, tid, append(slices.Clone(group), test, prod)); err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT DISTINCT ON (test_id,payload::jsonb->>'prod_id') test_id,COALESCE(payload::jsonb->>'prod_id',''),payload::jsonb->>'kind',COALESCE(payload::jsonb->>'history_actor_id',''),COALESCE(payload::jsonb->'publication'->>'source_tenant_id','')
 FROM tbl_ddl_release_events WHERE tenant_id=$1 AND payload::jsonb->>'kind' IN ('link','unlink','create','publish_statements')
 ORDER BY test_id,payload::jsonb->>'prod_id',seq DESC`, tid)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var t, p, kind, actor, source string
		if err := rows.Scan(&t, &p, &kind, &actor, &source); err != nil {
			return err
		}
		if kind == PublicationKind && (p == prod || t == test || source != "" && slices.Contains(group, p)) {
			return ErrChangeConflict
		}
		if kind == "link" && actor != "" && (p == prod && t != test || slices.Contains(group, p) || slices.Contains(group, t)) {
			return ErrChangeConflict
		}
	}
	return rows.Err()
}
