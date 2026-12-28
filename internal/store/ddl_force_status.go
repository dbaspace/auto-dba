package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// ForcedStatus is attached to an ordinary status event. Old readers can still
// replay the status, and no issue, approval or execution record is manufactured.
type ForcedStatus struct {
	ActorID        string `json:"actor_id,omitempty"`
	RequestID      string `json:"request_id,omitempty"`
	Digest         string `json:"digest,omitempty"`
	WorkingTenant  string `json:"working_tenant"`
	OriginalTenant string `json:"original_tenant"`
	StableBasis    string `json:"stable_basis,omitempty"`
	Version        int    `json:"version"`
	Auto           string `json:"auto"`
	Total          int    `json:"total"`
	Evidence       string `json:"evidence,omitempty"`
	Completed      string `json:"completed,omitempty"`
	Batch          bool   `json:"batch,omitempty"`
}

var ErrForceStatusDenied = errors.New("强制修正权限已失效")

// Only return occupied IDs from the caller's own candidate set. A publication
// referencing this tenant belongs to the destination and is absent locally.
func (d *DB) PublishedDDLTests(ctx context.Context, ids []string) (map[string]bool, error) {
	used := make(map[string]bool)
	if len(ids) == 0 {
		return used, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := d.QueryContext(ctx, `SELECT DISTINCT test_id FROM tbl_ddl_release_events
        WHERE payload::jsonb->>'kind'='publish_statements' AND test_id IN (?`+strings.Repeat(",?", len(ids)-1)+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		used[id] = true
	}
	return used, rows.Err()
}

// SaveForcedStatus also handles retries after the client basis has expired.
// An empty revision means replay-only, never permission to append an event.
func (d *DB) SaveForcedStatus(ctx context.Context, a TicketReviewActor, revision string, expected int64, e DDLEvent) error {
	f := e.ForceStatus
	if f == nil || a.UserID == "" || a.TenantID == "" || a.TenantID != e.TenantID || a.Username != e.Actor ||
		a.UserID != f.ActorID || f.RequestID == "" || f.Digest == "" || e.TestID == "" {
		return ErrForceStatusDenied
	}
	return d.withTx(func(tx *sql.Tx) error {
		if err := d.lockPublicationTenants(ctx, tx, a.TenantID); err != nil {
			return err
		}
		if !historyAdminTx(ctx, tx, a) {
			return ErrForceStatusDenied
		}
		var version int
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(current_version_no,0) FROM tbl_issues
            WHERE id=$1 AND tenant_id=$2 AND issue_type='ddl' AND status='executed' FOR UPDATE`, e.TestID, a.TenantID).Scan(&version)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrReleaseChanged
		}
		if err != nil {
			return err
		}
		var digest string
		err = tx.QueryRowContext(ctx, `SELECT payload::jsonb->'force_status'->>'digest' FROM tbl_ddl_release_events
            WHERE tenant_id=$1 AND test_id=$2 AND payload::jsonb->'force_status'->>'actor_id'=$3
              AND payload::jsonb->'force_status'->>'request_id'=$4 LIMIT 1`, a.TenantID, e.TestID, a.UserID, f.RequestID).Scan(&digest)
		if err == nil {
			if digest == f.Digest {
				return ctx.Err()
			}
			return ErrReleaseChanged
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if revision == "" || f.Version != version || f.OriginalTenant != a.TenantID || f.WorkingTenant != a.TenantID ||
			e.Basis == "" || strings.TrimSpace(e.Reason) == "" || e.Value == "" || (e.Kind != "status_override" && e.Kind != "status_reset") {
			return ErrReleaseChanged
		}
		var seq int64
		var occupied bool
		err = tx.QueryRowContext(ctx, `SELECT
            (SELECT COALESCE(MAX(seq),0) FROM tbl_ddl_release_events WHERE tenant_id=$1 AND test_id=$2),
            EXISTS(SELECT 1 FROM tbl_ddl_release_events WHERE test_id=$2 AND payload::jsonb->>'kind'='publish_statements')
            OR EXISTS(SELECT 1 FROM tbl_ddl_change_tickets WHERE issue_id=$2)`, a.TenantID, e.TestID).Scan(&seq, &occupied)
		if err != nil {
			return err
		}
		if seq != expected || (occupied && e.Kind == "status_override") {
			return ErrReleaseChanged
		}
		current, err := d.boardRevision(ctx, tx, a.TenantID)
		if err != nil {
			return err
		}
		if current != revision {
			return ErrReleaseChanged
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := d.addDDLEvent(tx, e); err != nil {
			return err
		}
		return ctx.Err()
	})
}
