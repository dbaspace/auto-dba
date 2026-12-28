package store

import (
	"context"
	"crypto/hmac"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

func serviceEvents(ctx context.Context, q clientTemplateQuery, tenant, issue string) ([]DDLEvent, error) {
	rows, err := q.QueryContext(ctx, `SELECT seq,payload FROM tbl_ddl_release_events WHERE tenant_id=$1 AND test_id=$2 AND payload::jsonb->>'kind' IN ('services','service_edit') ORDER BY seq`, tenant, issue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []DDLEvent
	for rows.Next() {
		var seq int64
		var data string
		if err := rows.Scan(&seq, &data); err != nil {
			return nil, err
		}
		var e DDLEvent
		if err := json.Unmarshal([]byte(data), &e); err != nil {
			return nil, err
		}
		e.TenantID = tenant
		e.Seq = seq
		result = append(result, e)
	}
	return result, rows.Err()
}

func snapshotLabels(ids string, names map[string]string) []string {
	out := []string{}
	for _, id := range splitBizServiceIDs(ids) {
		name := names[id]
		if name == "" {
			name = "缺少提交时名称快照"
		}
		out = append(out, name)
	}
	return out
}

// Apply only to the presentation copy, never to the stored issue or a
// publication hash. Service revocation must not erase the historical label.
func (d *DB) PresentDDLServices(ctx context.Context, it *Issue) ([]string, error) {
	events, err := serviceEvents(ctx, d, it.TenantID, it.ID)
	if err != nil {
		return nil, err
	}
	var original map[string]string
	for _, e := range events {
		if e.Kind == "services" {
			original = e.Services
		}
	}
	latest := ServiceCorrections(events)[it.ID]
	if latest.Edit == nil || latest.Edit.Version != it.CurrentVersionNo || latest.Edit.Original != it.BizServiceID {
		return nil, nil
	}
	names, err := d.DDLServiceLabels(splitBizServiceIDs(latest.Value))
	if err != nil {
		return nil, err
	}
	for id, label := range latest.Services {
		if names[id] == "" {
			names[id] = label + "（历史）"
		}
	}
	old := snapshotLabels(it.BizServiceID, original)
	it.BizServiceID = latest.Value
	it.BizServiceName = strings.Join(snapshotLabels(latest.Value, names), "、")
	it.BizServiceGone = false
	return old, nil
}

func (d *DB) MaintainService(ctx context.Context, actor TicketReviewActor, req ServiceRequest, secret string) (ServiceMaintenance, error) {
	var out ServiceMaintenance
	var tenant, id string
	if req.Ticket == "" || actor.UserID == "" || actor.Username == "" || actor.TenantID == "" {
		return out, ErrServiceInvisible
	}
	err := d.QueryRowContext(ctx, `SELECT tenant_id,id FROM tbl_issues WHERE ticket_no=$1 AND issue_type='ddl' AND status='executed'`, req.Ticket).Scan(&tenant, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrServiceInvisible
	}
	if err != nil {
		return out, err
	}
	save := req.Preview != ""
	err = d.withTx(func(tx *sql.Tx) error {
		if save {
			if err := d.lockPublicationTenants(ctx, tx, tenant); err != nil {
				return err
			}
		}
		viewer, err := serviceActorTx(ctx, tx, actor)
		if err != nil {
			return err
		}
		var t ReleaseDDL
		var trace string
		query := `SELECT t.id,t.tenant_id,t.ticket_no,t.status,t.submitter,t.created_at,COALESCE(t.instance_id,''),COALESCE(t.db_name,''),COALESCE(t.database_id,''),
 COALESCE(t.need_rollback,''),COALESCE(t.current_version_no,0),COALESCE(t.biz_service_id,''),COALESCE(t.execute_result,''),COALESCE(t.sql_content,''),o.name,COALESCE(NULLIF(env.code,''),i.idc,'')
 FROM tbl_issues t JOIN tbl_tenants o ON t.tenant_id=o.id AND o.status=$3
 LEFT JOIN tbl_instances i ON i.id=t.instance_id LEFT JOIN tbl_environments env ON env.id=i.env_id
 WHERE t.id=$1 AND t.tenant_id=$2 AND t.issue_type='ddl' AND t.status='executed' AND t.ticket_no=$4`
		if save {
			query += " FOR UPDATE OF t"
		}
		err = tx.QueryRowContext(ctx, query, id, tenant, TenantStatusActive, req.Ticket).Scan(&t.ID, &t.TenantID, &t.TicketNo, &t.Status, &t.Submitter, &t.CreatedAt, &t.InstanceID, &t.DBName, &t.DatabaseID, &t.NeedRollback, &t.CurrentVersionNo, &t.BizServiceID, &trace, &t.SQLContent, &out.Tenant, &out.Environment)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrServiceInvisible
		}
		if err != nil {
			return err
		}
		authority := viewer.authority(t)
		if authority == "" {
			return ErrServiceInvisible
		}
		out.Ticket = t.TicketNo
		out.Working = viewer.working
		events, err := serviceEvents(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		var original map[string]string
		for _, e := range events {
			if e.Kind == "services" {
				original = e.Services
			}
			if save && e.Edit != nil && req.RequestID != "" && e.Edit.RequestID == req.RequestID && e.Edit.ActorID == actor.UserID {
				if e.Basis != req.Preview || e.Reason != strings.TrimSpace(req.Reason) || e.Value != normalizedIDs(req.IDs) || e.Edit.WorkTenant != actor.TenantID {
					return ErrChangeConflict
				}
				out.Saved = true
				return nil
			}
		}
		latest := ServiceCorrections(events)[id]
		t.ApplyCorrection(latest)
		if latest.Edit != nil && t.Correction == nil {
			return ErrChangeConflict
		}
		out.Original = snapshotLabels(t.BizServiceID, original)
		current := t.EffectiveServices()
		out.Current = splitBizServiceIDs(current)
		originalTargets, err := loadOriginalTargets(ctx, tx, t, trace)
		if err != nil {
			return err
		}
		targets, err := resolveServiceTargets(ctx, tx, originalTargets)
		if err != nil {
			return err
		}
		var ownership DDLOwnership
		out.Owner = out.Tenant
		if slices.ContainsFunc(targets, func(d editTarget) bool { return d.Owner != tenant }) {
			stable := !slices.ContainsFunc(originalTargets, func(d editTarget) bool { return d.ID == "" })
			originalTicket := t
			if end := executionEnd(trace); end != "" {
				originalTicket.CreatedAt = end
			}
			ownership, err = readDDLOwnership(ctx, tx, originalTicket, targets, stable)
			if err != nil {
				return err
			}
			out.Owner = ownership.Summary(tenant, actor.TenantID, viewer.role == ReviewBuiltinAdmin)
			out.OwnerHint = ownership.Problem
			if ownership.Recipient != "" {
				out.OwnerHint = "已核对登记库划转记录，按原工单租户和现库主共同可用的服务筛选"
			}
		}
		transferred := ownership.Recipient != ""
		out.Services, err = serviceOptions(ctx, tx, tenant, targets, transferred, allowedServices)
		if err != nil {
			return err
		}
		if len(out.Services) == 0 && len(ownership.Targets) > 0 {
			out.EmptyReason = "原租户与执行库现属租户没有共同可用的在用服务，请核对服务状态及有效授权"
			unbound, err := serviceOptions(ctx, tx, tenant, targets, transferred, beforeBinding)
			if err != nil {
				return err
			}
			if len(unbound) > 0 {
				out.EmptyReason = "有共同可用服务，但未满足全部执行库的逻辑库绑定要求"
			} else {
				inactive, err := serviceOptions(ctx, tx, tenant, targets, transferred, beforeStatus)
				if err != nil {
					return err
				}
				if len(inactive) > 0 {
					out.EmptyReason = "共同授权的服务均未在用，请核对服务状态"
				} else {
					out.EmptyReason = "没有共同的有效授权，请核对原租户、现库主及授权有效期"
				}
			}
		}
		before := map[string]string{}
		for _, id := range out.Current {
			name := latest.Services[id]
			if name == "" {
				name = original[id]
			}
			if name == "" {
				name = "原服务"
			}
			before[id] = name + "（已停用、删除或未授权）"
			for _, s := range out.Services {
				if s.ID == id {
					before[id] = s.Name
				}
			}
		}
		out.CurrentNames = before
		if !save && req.IDs == nil {
			return nil
		}
		after, err := serviceChanges(req.IDs, current, out.Services)
		if err != nil {
			return err
		}
		if len(req.RequestID) < 8 || len(req.RequestID) > 128 || strings.ContainsRune(req.RequestID, 0) {
			return ErrChangeConflict
		}
		out.Selected = req.IDs
		basis := servicePreview(secret, ServiceBasisRule, actor, authority, t, targets, latest.Seq, before, after, req.RequestID, ownership)
		if basis == "" {
			return ErrChangeConflict
		}
		if !save {
			out.Preview = basis
			return nil
		}
		reason := strings.TrimSpace(req.Reason)
		if !hmac.Equal([]byte(req.Preview), []byte(basis)) || reason == "" || len([]rune(reason)) > 500 || strings.ContainsRune(reason, 0) {
			return ErrChangeConflict
		}
		edit := &ServiceEdit{Transferred: transferred, Targets: targets, ActorID: actor.UserID, WorkTenant: actor.TenantID, Authority: authority, Version: t.CurrentVersionNo, Prior: latest.Seq, Original: t.BizServiceID, RequestID: req.RequestID, Before: before}
		e := DDLEvent{TenantID: tenant, Kind: ServiceEditKind, TestID: t.ID, Previous: current, Value: normalizedIDs(req.IDs), Actor: actor.Username, Reason: reason, Edit: edit, Services: after, Basis: basis, At: time.Now().UTC().Format(time.RFC3339)}
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO tbl_ddl_release_events(tenant_id,test_id,payload) VALUES($1,$2,$3)`, tenant, id, string(data)); err != nil {
			return err
		}
		out.Saved = true
		return ctx.Err()
	})
	return out, err
}

// A later edit cannot replace this publication's evidence. Verify the signed-off
// sequence and grants, not the last service edit for this ticket.
func (d *DB) ValidServiceBasis(ctx context.Context, tenant, id string, version int, b *ServiceBasis) bool {
	if b == nil || b.Rule != ServiceBasisRule || b.Seq <= 0 || b.IDs == "" {
		return false
	}
	err := d.withTx(func(tx *sql.Tx) error {
		var raw string
		err := tx.QueryRowContext(ctx, `SELECT e.payload FROM tbl_ddl_release_events e
 JOIN tbl_tenants o ON o.id=e.tenant_id AND o.status=$4
 WHERE e.tenant_id=$1 AND e.test_id=$2 AND e.seq=$3`, tenant, id, b.Seq, TenantStatusActive).Scan(&raw)
		if err != nil {
			return err
		}
		var e DDLEvent
		if json.Unmarshal([]byte(raw), &e) != nil || e.Kind != ServiceEditKind || e.TestID != id || e.Edit == nil || e.Edit.Version != version || e.Value != b.IDs || len(e.Edit.Targets) == 0 {
			return ErrChangeConflict
		}
		current, err := resolveServiceTargets(ctx, tx, e.Edit.Targets)
		if err != nil {
			return err
		}
		if !slices.Equal(current, e.Edit.Targets) {
			return ErrChangeConflict
		}
		options, err := serviceOptions(ctx, tx, tenant, current, e.Edit.Transferred, allowedServices)
		if err != nil {
			return err
		}
		_, err = serviceChanges(splitBizServiceIDs(b.IDs), "", options)
		return err
	})
	return err == nil
}
