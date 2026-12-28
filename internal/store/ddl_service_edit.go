package store

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

const ServiceEditKind = "service_edit"
const ServiceBasisRule = "ddl-service-v1"

// Publication keeps the original test fingerprint and the service decision
// used for this release separately. Nil means the original, pre-edit service.
type ServiceBasis struct {
	Rule string `json:"rule"`
	IDs  string `json:"ids"`
	Seq  int64  `json:"seq"`
}
type ServiceEdit struct {
	Transferred bool              `json:"transferred,omitempty"`
	Targets     []editTarget      `json:"targets"`
	ActorID     string            `json:"actor_id"`
	WorkTenant  string            `json:"work_tenant"`
	Authority   string            `json:"authority"`
	Version     int               `json:"version"`
	Prior       int64             `json:"prior"`
	RequestID   string            `json:"request_id"`
	Original    string            `json:"original"`
	Before      map[string]string `json:"before"`
}

func (r ReleaseDDL) EffectiveServices() string {
	if r.Correction != nil {
		return r.Correction.IDs
	}
	return r.BizServiceID
}
func ServiceCorrections(events []DDLEvent) map[string]DDLEvent {
	out := map[string]DDLEvent{}
	for _, e := range events {
		if e.Kind == ServiceEditKind && e.Edit != nil && e.Seq > out[e.TestID].Seq {
			out[e.TestID] = e
		}
	}
	return out
}
func (r *ReleaseDDL) ApplyCorrection(e DDLEvent) {
	if e.Edit != nil && e.TestID == r.ID && e.TenantID == r.TenantID && r.CurrentVersionNo == e.Edit.Version && e.Edit.Original == r.BizServiceID && e.Value != "" {
		r.Correction = &ServiceBasis{ServiceBasisRule, e.Value, e.Seq}
	}
}

type ServiceOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Code string `json:"code"`
}
type ServiceMaintenance struct {
	Owner        string            `json:"owner,omitempty"`
	OwnerHint    string            `json:"owner_hint,omitempty"`
	EmptyReason  string            `json:"empty_reason,omitempty"`
	CurrentNames map[string]string `json:"current_names"`
	Ticket       string            `json:"ticket_no"`
	Tenant       string            `json:"tenant"`
	Working      string            `json:"working"`
	Environment  string            `json:"environment"`
	Original     []string          `json:"original"`
	Current      []string          `json:"current"`
	Selected     []string          `json:"selected"`
	Services     []ServiceOption   `json:"services"`
	Preview      string            `json:"preview,omitempty"`
	Saved        bool              `json:"saved,omitempty"`
}
type ServiceRequest struct {
	Ticket    string   `json:"ticket_no"`
	IDs       []string `json:"service_ids"`
	Reason    string   `json:"reason"`
	RequestID string   `json:"request_id"`
	Preview   string   `json:"preview"`
}

var ErrServiceInvisible = errors.New("未找到可维护的工单")
var ErrServiceTarget = errors.New("无法核实原工单全部执行目标，请核对库归属、登记信息及逐库执行记录")
var ErrServiceSelection = errors.New("请至少选择一项有变更且所有目标均已授权的在用服务")

type serviceActor struct {
	actor   TicketReviewActor
	role    TicketReviewRole
	member  bool
	created string
	working string
}

func serviceActorTx(ctx context.Context, tx *sql.Tx, a TicketReviewActor) (serviceActor, error) {
	var v serviceActor
	v.actor = a
	var disabled, failed int
	var locked, cooldown, whitelist string
	var dba bool
	err := tx.QueryRowContext(ctx, `SELECT u.created_at,COALESCE(u.login_disabled,0),COALESCE(u.failed_login_count,0),
 COALESCE(u.locked_at,''),COALESCE(l.cooldown_until,''),w.name,
 EXISTS(SELECT 1 FROM tbl_tenant_members m WHERE m.tenant_id=w.id AND m.user_id=u.id AND m.status=$5),
 COALESCE((SELECT value FROM tbl_global_args WHERE key=$6),''),
 EXISTS(SELECT 1 FROM tbl_tenant_members m JOIN tbl_tenants t ON t.id=m.tenant_id WHERE m.user_id=u.id AND t.status=$4 AND m.status=$5 AND t.code=$7)
 FROM tbl_users u JOIN tbl_tenants w ON w.id=$3 AND w.status=$4 LEFT JOIN tbl_login_attempt l ON l.username=lower(u.username)
 WHERE u.id=$1 AND u.username=$2 FOR SHARE OF u,w`, a.UserID, a.Username, a.TenantID, TenantStatusActive, MemberStatusActive, ArgIssueGlobalApproverWhitelist, DBATenantCode).Scan(&v.created, &disabled, &failed, &locked, &cooldown, &v.working, &v.member, &whitelist, &dba)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return v, err
	}
	if err != nil || previewLoginBlocked(disabled, failed, locked, cooldown, time.Now().UTC()) {
		return v, ErrServiceInvisible
	}
	v.role = reviewRole(a.Username, whitelist, dba)
	if v.role == ReviewBuiltinAdmin && !historyAdminTx(ctx, tx, a) {
		v.role = reviewRole("", whitelist, dba)
		for _, name := range ParseApproverWhitelist(whitelist) {
			if strings.EqualFold(name, a.Username) {
				v.role = ReviewWhitelist
			}
		}
	}
	return v, nil
}

func (v serviceActor) authority(t ReleaseDDL) string {
	if t.TenantID == "" || t.Status != StatusExecuted || v.actor.Username == "" {
		return ""
	}
	if v.role.CanViewClients() {
		return string(v.role)
	}
	if v.actor.Impersonating {
		return ""
	}
	if v.member && v.actor.TenantID == t.TenantID {
		return "member"
	}
	if t.Submitter == v.actor.Username {
		created, e1 := time.Parse(time.RFC3339, v.created)
		issued, e2 := time.Parse(time.RFC3339, t.CreatedAt)
		if e1 == nil && e2 == nil && !created.After(issued) {
			return "submitter"
		}
	}
	return ""
}

// Only non-cached, per-viewer projections receive the ability to edit.
func (d *DB) ServiceEditors(ctx context.Context, a TicketReviewActor, tickets []ReleaseDDL) (map[string]bool, error) {
	result := map[string]bool{}
	if len(tickets) == 0 {
		return result, nil
	}
	err := d.withTx(func(tx *sql.Tx) error {
		viewer, err := serviceActorTx(ctx, tx, a)
		if err != nil {
			return err
		}
		for _, t := range tickets {
			if viewer.authority(t) != "" {
				result[t.ID] = true
			}
		}
		return nil
	})
	return result, err
}

func normalizedIDs(ids []string) string {
	out := uniqueTrimmed(ids)
	slices.Sort(out)
	return strings.Join(out, ",")
}
func servicePreview(secret string, values ...any) string {
	data, err := json.Marshal(values)
	if err != nil || secret == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

type serviceLookup int

const (
	allowedServices serviceLookup = iota
	beforeBinding
	beforeStatus
)

func serviceOptions(ctx context.Context, tx *sql.Tx, tenant string, targets []editTarget, transferred bool, lookup serviceLookup) ([]ServiceOption, error) {
	raw, err := json.Marshal(targets)
	if err != nil {
		return nil, err
	}
	// A verified transfer permits own services on that side only. Every
	// other tenant in the intersection still needs a live incoming grant.
	rows, err := tx.QueryContext(ctx, `WITH targets AS (SELECT * FROM jsonb_to_recordset($1::jsonb) AS x(id text,owner text)),
 owners AS (SELECT $2::text AS id UNION SELECT owner FROM targets)
 SELECT s.id,s.name,COALESCE(s.code,'') FROM tbl_biz_services s
 WHERE (s.status=$3 OR $8::boolean) AND s.tenant_id<>'' AND NOT EXISTS(
 SELECT 1 FROM owners o WHERE (NOT $6::boolean OR o.id<>s.tenant_id) AND NOT EXISTS(SELECT 1 FROM tbl_tenant_grants g WHERE g.resource_type=$4 AND g.resource_id=s.id
 AND g.from_tenant_id=s.tenant_id AND g.to_tenant_id=o.id AND COALESCE(g.to_user_id,'')=''
 AND (g.expires_at IS NULL OR g.expires_at='' OR g.expires_at>$5)))
 AND NOT EXISTS(SELECT 1 FROM targets x JOIN tbl_ddl_binding_policy p ON p.tenant_id=x.owner AND p.strict_mode AND $7::boolean
 WHERE NOT EXISTS(SELECT 1 FROM tbl_logical_database_members m JOIN tbl_logical_databases l ON l.id=m.logical_id AND l.tenant_id=x.owner
 JOIN tbl_biz_service_databases b ON b.logical_id=l.id
 JOIN tbl_databases d ON d.id=x.id JOIN tbl_instances i ON i.id=d.instance_id AND i.db_type=l.engine
 WHERE m.database_id=x.id AND b.service_id=s.id))
 ORDER BY s.name,s.id FOR SHARE OF s`, string(raw), tenant, BizServiceActive, ResourceTypeBizService, time.Now().UTC().Format(time.RFC3339), transferred, lookup == allowedServices, lookup == beforeStatus)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ServiceOption{}
	for rows.Next() {
		var s ServiceOption
		if err := rows.Scan(&s.ID, &s.Name, &s.Code); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func serviceChanges(ids []string, current string, options []ServiceOption) (map[string]string, error) {
	names := map[string]string{}
	for _, s := range options {
		names[s.ID] = s.Name
	}
	if len(ids) == 0 || len(ids) != len(uniqueTrimmed(ids)) || normalizedIDs(ids) == normalizedIDs(splitBizServiceIDs(current)) {
		return nil, ErrServiceSelection
	}
	set := map[string]string{}
	for _, id := range ids {
		if names[id] == "" || strings.Contains(id, ",") {
			return nil, ErrServiceSelection
		}
		set[id] = names[id]
	}
	return set, nil
}
