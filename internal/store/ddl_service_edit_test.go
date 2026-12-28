package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestOfflineDDLServiceAuthorities(t *testing.T) {
	ticket := ReleaseDDL{ID: "issue", TenantID: "A", Status: StatusExecuted, Submitter: "a", CreatedAt: "2026-11-01T10:00:00Z"}
	user := serviceActor{actor: TicketReviewActor{UserID: "uid", Username: "a", TenantID: "B"}, member: true, created: "2026-01-01T00:00:00Z"}
	if user.authority(ticket) != "submitter" {
		t.Fatal("transferred submitter")
	}
	user.created = "2026-12-01T00:00:00Z"
	if user.authority(ticket) != "" {
		t.Fatal("recycled username")
	}
	user.actor.Username = "coworker"
	if user.authority(ticket) != "" {
		t.Fatal("wrong tenant")
	}
	user.actor.TenantID = "A"
	if user.authority(ticket) != "member" {
		t.Fatal("current member")
	}
	user.member = false
	if user.authority(ticket) != "" {
		t.Fatal("revoked membership")
	}
	for _, role := range []TicketReviewRole{ReviewBuiltinAdmin, ReviewWhitelist, ReviewDBA} {
		user.role = role
		if user.authority(ticket) != string(role) {
			t.Fatal(role)
		}
		for _, status := range []string{StatusPending, StatusFailed, StatusApproved, StatusRunning, StatusCanceled, StatusStopped, StatusRejected, StatusScheduled, StatusPaused} {
			other := ticket
			other.Status = status
			if user.authority(other) != "" {
				t.Fatal(role, status)
			}
		}
	}
}

func TestOfflineDDLServiceTargets(t *testing.T) {
	tc := ReleaseDDL{InstanceID: "i1", DatabaseID: "x", DBName: "shop"}
	got, err := historicalServiceTargets(tc, "", nil)
	if err != nil || len(got) != 1 || got[0].ID != "x" {
		t.Fatal(got, err)
	}
	tc.NeedRollback = `{"data_source_ids":["i1","i2"]}`
	first := editTarget{ID: "x", Instance: "i1", Name: "shop"}
	if _, err = historicalServiceTargets(tc, "", []editTarget{first}); err == nil {
		t.Fatal("missing second instance")
	}
	full := `{"success":true,"success_count":2,"records":[{"instance_id":"i1","db":"shop","status":"success"},{"instance_id":"i2","db":"shop","status":"success"}]}`
	if got, err = historicalServiceTargets(tc, full, nil); err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	for _, trace := range []string{"", "{}", strings.Replace(full, "true", "false", 1), strings.Replace(full, "i2", "i3", 1), strings.Replace(full, `"success":true`, `"success":true,"rolled_back":true`, 1)} {
		if _, err = historicalServiceTargets(tc, trace, nil); !errors.Is(err, ErrServiceTarget) {
			t.Fatal(trace, err)
		}
	}
	if _, err = historicalServiceTargets(tc, full, []editTarget{{ID: "wrong", Instance: "i1", Name: "shop"}}); err == nil {
		t.Fatal("changed registration")
	}
	tc.NeedRollback = `{"shard_db":true}`
	if _, err = historicalServiceTargets(tc, "", nil); err == nil {
		t.Fatal("unverifiable shard")
	}
}

// An in-process connector captures the transaction and only accepts an
// advisory lock and an event append. It has no backend or connection string.
type serviceRecorder struct {
	scopeRecorder
	member, disabled, revoked              bool
	moved, unbound, missingAudit, inactive bool
	locked                                 bool
	written                                []string
}

func (m *serviceRecorder) Connect(context.Context) (driver.Conn, error) { return m, nil }
func (m *serviceRecorder) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	row := func(v ...driver.Value) (driver.Rows, error) { return &scopeRows{v}, nil }
	switch {
	case strings.Contains(q, "SELECT tenant_id,id FROM tbl_issues") && strings.Contains(q, "issue_type='ddl' AND status='executed'"):
		return row("A", "issue")
	case strings.Contains(q, "SELECT u.created_at"):
		disabled := int64(0)
		if m.disabled {
			disabled = 1
		}
		return row("2025-01-01T00:00:00Z", disabled, int64(0), "", "", "Tenant A", m.member, "", false)
	case strings.Contains(q, "SELECT t.id,t.tenant_id,t.ticket_no") && strings.Contains(q, "t.issue_type='ddl' AND t.status='executed'"):
		if strings.Contains(q, "FOR UPDATE OF t") && !m.locked {
			return nil, errors.New("incorrect lock order")
		}
		return row("issue", "A", "T46ce81ccbe98", StatusExecuted, "admin", "2026-11-01T00:00:00Z", "inst", "db_autosql", "db", "", int64(0), "", "", "private SQL", "Tenant A", "test")
	case strings.Contains(q, "SELECT e.payload FROM tbl_ddl_release_events"):
		return row(m.written[args[2].Value.(int64)-1])
	case strings.Contains(q, "SELECT seq,payload FROM tbl_ddl_release_events"):
		rows := &ticketRows{width: 2}
		for i, v := range m.written {
			rows.data = append(rows.data, []driver.Value{int64(i + 1), v})
		}
		return rows, nil
	case strings.Contains(q, "FROM tbl_db_revisions"):
		return &ticketRows{width: 3}, nil
	case strings.Contains(q, "SELECT d.id,owner.id,d.instance_id,d.db_name"):
		if m.moved {
			return row("db", "B", "inst", "db_autosql")
		}
		return row("db", "A", "inst", "db_autosql")
	case strings.Contains(q, "SELECT d.id,d.instance_id,d.db_name,i.db_type"):
		return row("db", "inst", "db_autosql", "postgres", "test", "B", "Tenant B", "A", "Tenant A", "test1")
	case strings.Contains(q, "FROM tbl_tenant_audit_logs"):
		if m.missingAudit {
			return &ticketRows{width: 4}, nil
		}
		return row("id", "B", "database:db", "2026-11-02T00:00:00Z")
	case strings.Contains(q, "WITH targets AS") && strings.Contains(q, "g.to_tenant_id=o.id") && strings.Contains(q, "p.strict_mode") && strings.Contains(q, "b.service_id=s.id") && args[1].Value == "A":
		if len(args) != 8 || args[5].Value != (m.moved && !m.missingAudit) || !strings.Contains(q, "o.id<>s.tenant_id") || !strings.Contains(q, "g.expires_at>$5") {
			return nil, errors.New("wrong grant predicate")
		}
		if m.inactive && args[7].Value != true || m.revoked || m.unbound && args[6].Value == true || m.missingAudit {
			return &ticketRows{width: 3}, nil
		}
		return &ticketRows{3, [][]driver.Value{{"s", "服务一", "one"}, {"b", "服务二", "two"}}}, nil
	case strings.Contains(q, "SELECT id,name,COALESCE(code"):
		return row("s", "服务已改名", "one")
	case strings.Contains(q, "SELECT id,name FROM tbl_biz_services"):
		return row("s", "服务已改名")
	}
	return nil, errors.New("unexpected lookup: " + q)
}
func (m *serviceRecorder) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	switch {
	case strings.Contains(q, "pg_advisory_xact_lock") && args[0].Value == "publish/A":
		m.locked = true
	case strings.HasPrefix(q, "INSERT INTO tbl_ddl_release_events") && m.locked && args[0].Value == "A" && args[1].Value == "issue":
		if m.fail != "" {
			return nil, errors.New("simulated append failure")
		}
		m.written = append(m.written, args[2].Value.(string))
	default:
		return nil, errors.New("unexpected mutation: " + q)
	}
	return driver.RowsAffected(1), nil
}

func TestOfflineDDLServiceTransaction(t *testing.T) {
	m := &serviceRecorder{member: true}
	conn := sql.OpenDB(m)
	defer conn.Close()
	d := &DB{db: conn, driver: "postgres"}
	actor := TicketReviewActor{UserID: "uid", Username: "keeplus", TenantID: "A"}
	req := ServiceRequest{Ticket: "T46ce81ccbe98"}
	run := func() (ServiceMaintenance, error) { return d.MaintainService(t.Context(), actor, req, "test secret") }
	out, err := run()
	if err != nil || len(out.Services) != 2 || len(out.Current) != 0 {
		t.Fatal(out, err)
	}
	raw, _ := json.Marshal(out)
	for _, hidden := range []string{"admin", "private", "db_autosql", "inst"} {
		if strings.Contains(string(raw), hidden) {
			t.Fatal("disclosed", hidden)
		}
	}
	req.RequestID = "first-request"
	req.IDs = []string{"s"}
	preview, err := run()
	if err != nil || preview.Preview == "" || len(m.written) != 0 {
		t.Fatal(preview, err)
	}
	req.Preview = preview.Preview
	if _, err = run(); err == nil {
		t.Fatal("missing reason")
	}
	req.Reason = "归属确认"
	m.member = false
	if _, err = run(); !errors.Is(err, ErrServiceInvisible) {
		t.Fatal("membership revoked", err)
	}
	m.member = true
	m.disabled = true
	if _, err = run(); !errors.Is(err, ErrServiceInvisible) {
		t.Fatal("disabled", err)
	}
	m.disabled = false
	m.revoked = true
	if _, err = run(); err == nil {
		t.Fatal("grant revoked")
	}
	m.revoked = false
	req.IDs = []string{"b"}
	if _, err = run(); !errors.Is(err, ErrChangeConflict) {
		t.Fatal("selection tampered", err)
	}
	req.IDs = []string{"s"}
	for range 2 {
		out, err = run()
		if err != nil || !out.Saved || len(m.written) != 1 {
			t.Fatal("save/retry", out, err)
		}
	}
	var event DDLEvent
	if json.Unmarshal([]byte(m.written[0]), &event) != nil || event.Edit == nil || event.Edit.ActorID != "uid" || event.Edit.Authority != "member" || event.Value != "s" || event.Services["s"] != "服务一" || event.Actor != "keeplus" || event.Reason != req.Reason {
		t.Fatal(event)
	}
	req.Reason = "changed"
	if _, err = run(); !errors.Is(err, ErrChangeConflict) {
		t.Fatal("reused request id", err)
	}
	it := Issue{ID: "issue", TenantID: "A"}
	original, err := d.PresentDDLServices(t.Context(), &it)
	if err != nil || original == nil || len(original) != 0 || it.BizServiceName != "服务已改名" || it.BizServiceID != "s" {
		t.Fatal(original, it, err)
	}
	req = ServiceRequest{Ticket: req.Ticket, RequestID: "second-request", IDs: []string{"s", "b"}}
	preview, err = run()
	if err != nil || !slices.Equal(preview.Current, []string{"s"}) || preview.Preview == "" {
		t.Fatal(preview, err)
	}
	req.Preview = preview.Preview
	req.Reason = "多服务"
	out, err = run()
	if err != nil || !out.Saved || len(m.written) != 2 {
		t.Fatal(out, err)
	}
	event = DDLEvent{}
	if json.Unmarshal([]byte(m.written[1]), &event) != nil || event.Edit == nil || event.Edit.Prior != 1 || event.Previous != "s" || event.Value != "b,s" {
		t.Fatal(event)
	}
	frozen := &ServiceBasis{Rule: ServiceBasisRule, IDs: "s", Seq: 1}
	if !d.ValidServiceBasis(t.Context(), "A", "issue", 0, frozen) {
		t.Fatal("later edit invalidated earlier release")
	}
	m.revoked = true
	if d.ValidServiceBasis(t.Context(), "A", "issue", 0, frozen) {
		t.Fatal("revoked service")
	}
	m.revoked = false
	frozen.Rule = "unrecognized"
	if d.ValidServiceBasis(t.Context(), "A", "issue", 0, frozen) {
		t.Fatal("unknown rule")
	}
	for _, bad := range [][]string{nil, {}, {"s", "b"}, {"s", "s"}, {"missing"}, {"s,b"}} {
		if _, err = serviceChanges(bad, "b,s", out.Services); err == nil {
			t.Fatal("invalid selection", bad)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = d.MaintainService(ctx, actor, req, "secret"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestOfflineDDLServiceConflict(t *testing.T) {
	m := &serviceRecorder{member: true}
	conn := sql.OpenDB(m)
	defer conn.Close()
	d := &DB{db: conn, driver: "postgres"}
	user := TicketReviewActor{UserID: "u", Username: "keeplus", TenantID: "A"}
	makeRequest := func(id, svc string) ServiceRequest {
		req := ServiceRequest{Ticket: "T46ce81ccbe98", IDs: []string{svc}, RequestID: id}
		out, err := d.MaintainService(t.Context(), user, req, "secret")
		if err != nil || out.Preview == "" {
			t.Fatal(err)
		}
		req.Preview = out.Preview
		req.Reason = "核对历史服务"
		return req
	}
	one := makeRequest("request-A", "s")
	two := makeRequest("request-B", "b")
	m.fail = "append"
	if _, err := d.MaintainService(t.Context(), user, one, "secret"); err == nil || len(m.written) != 0 || !m.rolledBack {
		t.Fatal("write failure", err)
	}
	m.fail = ""
	if _, err := d.MaintainService(t.Context(), user, one, "secret"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.MaintainService(t.Context(), user, two, "secret"); !errors.Is(err, ErrChangeConflict) || len(m.written) != 1 {
		t.Fatal("stale preview", err)
	}
}

func TestOfflineDDLServiceLabels(t *testing.T) {
	db := mockTicketStore(t, true, func(query string, args []driver.NamedValue) (driver.Rows, error) {
		if len(args) != 2 {
			t.Fatal("ids not deduplicated")
		}
		if strings.Contains(query, "COALESCE(code") {
			return &ticketRows{3, [][]driver.Value{{"a", "订单", "A"}, {"b", "订单", "B"}}}, nil
		}
		return &ticketRows{2, [][]driver.Value{{"a", "订单"}, {"b", "订单"}}}, nil
	})
	ids := []string{"a", "b", "a"}
	current, err := db.DDLServiceLabels(ids)
	if err != nil || current["a"] != "订单（A）" || current["b"] != "订单（B）" {
		t.Fatal(current, err)
	}
	old, err := db.BizServiceNames(ids)
	if err != nil || old["a"] != "订单" || old["b"] != "订单" {
		t.Fatal(old, err)
	}
}

func TestOfflineDDLTransferredService(t *testing.T) {
	m := &serviceRecorder{member: true, moved: true}
	conn := sql.OpenDB(m)
	defer conn.Close()
	db := &DB{db: conn, driver: "postgres"}
	a := TicketReviewActor{UserID: "uid", Username: "member", TenantID: "A"}
	q := ServiceRequest{Ticket: "T46ce81ccbe98"}
	run := func() (ServiceMaintenance, error) { return db.MaintainService(t.Context(), a, q, "secret") }
	for _, mode := range []string{"binding", "revoked", "inactive", "missing", "ok"} {
		m.inactive = mode == "inactive"
		m.unbound = mode == "binding"
		m.revoked = mode == "revoked"
		m.missingAudit = mode == "missing"
		out, err := run()
		if err != nil || strings.Contains(out.Owner, "Tenant B") || (len(out.Services) > 0) != (mode == "ok") || (mode == "inactive") != strings.Contains(out.EmptyReason, "未在用") || (mode == "binding") != strings.Contains(out.EmptyReason, "绑定") || mode == "missing" && !strings.Contains(out.OwnerHint, "缺少") {
			t.Fatal(mode, out, err)
		}
	}
	q.IDs = []string{"s"}
	q.RequestID = "request-id"
	preview, err := run()
	if err != nil || preview.Preview == "" {
		t.Fatal(err)
	}
	q.Preview = preview.Preview
	q.Reason = "确认"
	m.revoked = true
	if _, err := run(); err == nil {
		t.Fatal("revoked")
	}
	m.revoked = false
	a.TenantID = "B"
	if _, err := run(); err == nil {
		t.Fatal("workspace switched")
	}
	a.TenantID = "A"
	saved, err := run()
	if err != nil || !saved.Saved || len(m.written) != 1 || !strings.Contains(m.written[0], "transferred") {
		t.Fatal(err, m.written)
	}
	if !db.ValidServiceBasis(t.Context(), "A", "issue", 0, &ServiceBasis{ServiceBasisRule, "s", 1}) {
		t.Fatal("frozen basis")
	}
	m.moved = false
	if db.ValidServiceBasis(t.Context(), "A", "issue", 0, &ServiceBasis{ServiceBasisRule, "s", 1}) {
		t.Fatal("changed owner")
	}
}
