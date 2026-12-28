package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// DDLHandling is append-only. The intent on remove keeps pre-existing
// publication validators compatible. Ordinary discard events have no marker.
type DDLHandling struct {
	Action, ActorID, Working, Original, RequestID, Digest string
	PreviousIntent, Evidence, Handoff, Difference         string
	Version                                               int
	Ownership                                             DDLOwnership
}

func (d *DB) DDLCaseOwnership(ctx context.Context, t ReleaseDDL, production []string) (DDLOwnership, error) {
	var o DDLOwnership
	err := d.withTx(func(tx *sql.Tx) error {
		var err error
		o, err = caseOwnership(ctx, tx, t, production)
		return err
	})
	return o, err
}

// A historical, ticket-specific explicit mapping can identify production
// registrations. An estimate based on today's names cannot prove a transfer.
func caseOwnership(ctx context.Context, tx *sql.Tx, t ReleaseDDL, production []string) (DDLOwnership, error) {
	var trace string
	var actual ReleaseDDL
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(t.execute_result,''),t.created_at,COALESCE(t.instance_id,''),COALESCE(t.db_name,''),COALESCE(t.database_id,''),COALESCE(t.need_rollback,''),CASE WHEN COALESCE(t.current_version_no,0)=0 THEN COALESCE(t.sql_content,'') ELSE '' END
 FROM tbl_issues t JOIN tbl_tenants o ON o.id=t.tenant_id AND o.status=$4
 WHERE t.tenant_id=$1 AND t.id=$2 AND t.issue_type='ddl' AND t.status='executed' AND COALESCE(t.current_version_no,0)=$3 FOR SHARE OF t,o`,
		t.TenantID, t.ID, t.CurrentVersionNo, TenantStatusActive).Scan(&trace, &actual.CreatedAt, &actual.InstanceID, &actual.DBName, &actual.DatabaseID, &actual.NeedRollback, &actual.SQLContent)
	if err != nil {
		return DDLOwnership{}, err
	}
	actual.ID, actual.TenantID, actual.CurrentVersionNo = t.ID, t.TenantID, t.CurrentVersionNo
	submitted := actual.CreatedAt
	original, err := loadOriginalTargets(ctx, tx, actual, trace)
	if errors.Is(err, ErrServiceTarget) {
		return DDLOwnership{Problem: "实际测试目标缺失、执行未全部成功或原目标与执行明细不符"}, nil
	}
	if err != nil {
		return DDLOwnership{}, err
	}
	stable := !slices.ContainsFunc(original, func(d editTarget) bool { return d.ID == "" })
	if !stable {
		return DDLOwnership{Problem: "缺少执行时的登记库 ID，无法排除同名库重建"}, nil
	}
	parsed := executionEnd(trace)
	if parsed != "" {
		actual.CreatedAt = parsed
	}
	for _, id := range production {
		if id == "" || slices.ContainsFunc(original, func(d editTarget) bool { return d.ID == id }) {
			return DDLOwnership{}, ErrServiceTarget
		}
		original = append(original, editTarget{ID: id})
	}
	o, err := readDDLOwnership(ctx, tx, actual, original, true)
	if errors.Is(err, ErrServiceTarget) {
		return DDLOwnership{Problem: "原登记库不存在、已重建或实例与库名已变化，请核实登记库 ID"}, nil
	}
	if err != nil {
		return o, err
	}
	o.Executed = parsed
	var tests, prods []DDLRegistration
	for i, d := range o.Targets {
		if slices.Contains(production, d.ID) {
			o.Targets[i].Production = true
			prods = append(prods, o.Targets[i])
		} else {
			tests = append(tests, d)
		}
	}
	if len(tests) > 0 && len(prods) > 0 && o.Problem != "" {
		// A full transfer on just one side is allowed. A partial transfer
		// within either side (including shards) is never silently accepted.
		testOwner, prodOwner := tests[0].Owner, prods[0].Owner
		uniform := func(ds []DDLRegistration, owner string) bool {
			return !slices.ContainsFunc(ds, func(d DDLRegistration) bool { return d.Owner != owner || owner != t.TenantID && d.AuditID == "" })
		}
		if uniform(tests, testOwner) && uniform(prods, prodOwner) && (testOwner == t.TenantID || prodOwner == t.TenantID) {
			o.Problem = ""
			o.Recipient = testOwner
			if testOwner == t.TenantID {
				o.Recipient = prodOwner
			}
		}
	}
	switch {
	case len(tests) == 0:
		o.Problem = "未找到可核实的实际测试目标"
	case t.CurrentVersionNo < 0:
		o.Problem = "原执行版本号无效"
	case t.CurrentVersionNo == 0 && o.Problem == "":
		o.LegacyProof, o.Problem = legacyIntentProof(actual.SQLContent, submitted, trace, tests)
	}
	for _, d := range o.Targets {
		if d.InstanceOwner != d.Owner && d.InstanceOwner != t.TenantID || d.Engine == "" || d.Env == "" {
			o.Problem = "共享实例或登记环境尚未核实"
		}
	}
	if o.Problem != "" {
		o.Recipient = ""
	}
	return o, nil
}

func executionEnd(raw string) string {
	var trace struct {
		Ended string `json:"ended_at"`
	}
	if json.Unmarshal([]byte(raw), &trace) != nil {
		return ""
	}
	if _, err := time.Parse(time.RFC3339, trace.Ended); err != nil {
		return ""
	}
	return trace.Ended
}

func guardRemoved(ctx context.Context, tx *sql.Tx, tenant string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	var removed bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM (
 SELECT DISTINCT ON (test_id) payload::jsonb->'handling'->>'Action' action FROM tbl_ddl_release_events
 WHERE tenant_id=$1 AND test_id IN (SELECT jsonb_array_elements_text($2::jsonb))
 AND payload::jsonb->'handling'->>'Action' IN ('remove','restore') ORDER BY test_id,seq DESC
 ) latest WHERE action='remove')`, tenant, string(raw)).Scan(&removed)
	if err != nil {
		return err
	}
	if removed {
		return ErrReleaseChanged
	}
	return nil
}

// SaveDDLHandling serializes changes with publication, linking, correction and
// service maintenance. A committed retry is safe even with an expired preview.
func (d *DB) SaveDDLHandling(ctx context.Context, a TicketReviewActor, t ReleaseDDL, production []string, revision string, seq int64, e DDLEvent) error {
	v := e.Handling
	if v == nil || e.TestID == "" || t.ID != e.TestID || t.TenantID != e.TenantID || v.Original != e.TenantID || a.TenantID != v.Working || a.UserID != v.ActorID || a.Username != e.Actor || v.RequestID == "" || v.Digest == "" || e.Basis == "" || strings.TrimSpace(e.Reason) == "" {
		return ErrForceStatusDenied
	}
	if t.CurrentVersionNo < 1 && v.Action != HistoricalIntent {
		return ErrForceStatusDenied
	}
	switch v.Action {
	case HistoricalIntent:
		if e.Kind != "intent" || a.TenantID != t.TenantID || a.Impersonating || v.Evidence == "" ||
			!v.Ownership.TransferredTest(t.TenantID, t.CurrentVersionNo) || e.Previous != v.PreviousIntent ||
			!slices.Contains(HistoricalIntentValues(v.PreviousIntent), e.Value) {
			return ErrForceStatusDenied
		}
	case "remove", "restore":
		if e.Kind != "intent" || a.TenantID != t.TenantID || v.Ownership.Recipient != "" || v.Action == "remove" && e.Value != "已废弃" || v.Action == "restore" && e.Value != v.PreviousIntent {
			return ErrForceStatusDenied
		}
	case "verify", "close", "undo":
		if e.Kind != "transfer_review" || a.TenantID == t.TenantID || a.TenantID != v.Ownership.Recipient || v.Action == "close" && (v.Handoff == "" || v.Difference == "") {
			return ErrForceStatusDenied
		}
	default:
		return ErrForceStatusDenied
	}
	return d.withTx(func(tx *sql.Tx) error {
		tenants := []string{t.TenantID, a.TenantID}
		if v.Action == HistoricalIntent {
			tenants = append(tenants, v.Ownership.Recipient)
		}
		if err := d.lockPublicationTenants(ctx, tx, tenants...); err != nil {
			return err
		}
		if !historyAdminTx(ctx, tx, a) {
			return ErrForceStatusDenied
		}
		var digest string
		err := tx.QueryRowContext(ctx, `SELECT payload::jsonb->'handling'->>'Digest' FROM tbl_ddl_release_events
 WHERE tenant_id=$1 AND test_id=$2 AND payload::jsonb->'handling'->>'ActorID'=$3
 AND payload::jsonb->'handling'->>'RequestID'=$4 LIMIT 1`, t.TenantID, t.ID, a.UserID, v.RequestID).Scan(&digest)
		if err == nil {
			if digest == v.Digest {
				return ctx.Err()
			}
			return ErrReleaseChanged
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if revision == "" || t.CurrentVersionNo != v.Version || v.Ownership.Problem != "" {
			return ErrReleaseChanged
		}
		var id string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM tbl_issues WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, t.ID, t.TenantID).Scan(&id); err != nil {
			return err
		}
		current, err := caseOwnership(ctx, tx, t, production)
		if err != nil {
			return err
		}
		if !current.SameRegistrations(v.Ownership) || len(current.Targets) == 0 {
			return ErrReleaseChanged
		}
		if v.Action == HistoricalIntent {
			if err := guardRemoved(ctx, tx, t.TenantID, []string{t.ID}); err != nil {
				return err
			}
		}
		var latest int64
		var used bool
		err = tx.QueryRowContext(ctx, `SELECT
 (SELECT COALESCE(MAX(seq),0) FROM tbl_ddl_release_events WHERE tenant_id=$1 AND test_id=$2),
 EXISTS(SELECT 1 FROM tbl_ddl_release_events WHERE test_id=$2 AND payload::jsonb->>'kind'='publish_statements')
 OR EXISTS(SELECT 1 FROM tbl_ddl_change_tickets WHERE issue_id=$2)`, t.TenantID, t.ID).Scan(&latest, &used)
		if err != nil {
			return err
		}
		if latest != seq || used {
			return ErrReleaseChanged
		}
		stamp, err := d.boardRevision(ctx, tx, t.TenantID)
		if err != nil {
			return err
		}
		if stamp != revision {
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

// Check only registrations recorded by active decisions. This also works on
// an A-only board where a database now owned by B is absent from inventory.
func (d *DB) LiveDDLHandling(ctx context.Context, active map[string]*DDLHandling) (map[string]bool, error) {
	out := map[string]bool{}
	var records []map[string]string
	for id, v := range active {
		if v == nil || (v.Action != "verify" && v.Action != "close" && v.Action != HistoricalIntent) {
			continue
		}
		for _, target := range v.Ownership.Targets {
			records = append(records, map[string]string{"issue": id, "db": target.ID, "inst": target.Instance, "name": target.Name, "engine": target.Engine, "env": target.Env, "owner": target.Owner, "host": target.InstanceOwner, "audit": target.AuditID})
		}
	}
	if len(records) == 0 {
		return out, nil
	}
	raw, err := json.Marshal(records)
	if err != nil {
		return nil, err
	}
	rows, err := d.QueryContext(ctx, `WITH x AS (SELECT * FROM jsonb_to_recordset($1::jsonb)
 AS x(issue text,db text,inst text,name text,engine text,env text,owner text,host text,audit text))
 SELECT x.issue FROM x
 LEFT JOIN tbl_databases d ON d.id=x.db AND d.instance_id=x.inst AND d.db_name=x.name
 LEFT JOIN tbl_instances i ON i.id=d.instance_id AND i.tenant_id=x.host AND i.db_type=x.engine AND COALESCE(NULLIF(i.env_id,''),i.idc,'')=x.env
 LEFT JOIN tbl_tenants o ON o.id=COALESCE(NULLIF(TRIM(d.tenant_id),''),i.tenant_id) AND o.id=x.owner AND o.status=$2
 GROUP BY x.issue HAVING bool_and(i.id IS NOT NULL AND o.id IS NOT NULL AND
 (x.audit='' OR x.audit=COALESCE((SELECT a.id FROM tbl_tenant_audit_logs a WHERE a.action='resource.assign'
 AND (a.detail='database:'||x.db OR (x.host=x.owner AND a.detail='instance:'||x.inst))
 ORDER BY a.created_at DESC,a.id DESC LIMIT 1),'')))
 AND NOT EXISTS(SELECT 1 FROM tbl_ddl_release_events e WHERE e.test_id=x.issue AND e.payload::jsonb->>'kind'='publish_statements')`, string(raw), TenantStatusActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
