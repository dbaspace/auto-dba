package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestOfflineDDLOwnership(t *testing.T) {
	issue := ReleaseDDL{TenantID: "A", ID: "old", CreatedAt: "2026-10-26T00:00:00Z"}
	moved := DDLRegistration{ID: "db", Name: "db_report", Instance: "inst", Owner: "B", OwnerName: "大数据", InstanceOwner: "A", Engine: "postgres", Env: "test"}
	same := moved
	same.Owner = "A"
	same.OwnerName = "默认租户"
	whole := moved
	whole.InstanceOwner = "B"
	shared := moved
	shared.InstanceOwner = "infra"
	db := assignment{"audit", "B", "database:db", "2026-11-03T00:00:00Z"}
	host := assignment{"audit2", "B", "instance:inst", db.At}
	other := db
	other.To = "C"
	early := db
	early.At = "2026-10-01T00:00:00Z"
	for _, tc := range []struct {
		name     string
		targets  []DDLRegistration
		events   []assignment
		want     string
		unstable bool
	}{
		{"session change", []DDLRegistration{same}, nil, "", false},
		{"database", []DDLRegistration{moved}, []assignment{db}, "B", false},
		{"instance", []DDLRegistration{whole}, []assignment{host}, "B", false},
		{"unverified host", []DDLRegistration{shared}, []assignment{db}, "", false},
		{"missing", []DDLRegistration{moved}, nil, "", false},
		{"unverified id", []DDLRegistration{moved}, []assignment{db}, "", true},
		{"prior grant", []DDLRegistration{moved}, []assignment{early}, "", false},
		{"prior grant renewed", []DDLRegistration{moved}, []assignment{early, db}, "", false},
		{"repeated", []DDLRegistration{moved}, []assignment{other, db}, "", false},
		{"partial", []DDLRegistration{moved, same}, []assignment{db}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := classifyOwnership(issue, tc.targets, tc.events, !tc.unstable)
			if o.Recipient != tc.want || tc.want != "" && o.Problem != "" {
				t.Fatal(o)
			}
			if strings.Contains(o.Summary("A", "C", false), "大数据") {
				t.Fatal("tenant name disclosed")
			}
		})
	}
}

// The connector rejects all statements except explicit fixture reads,
// advisory locks and the audited event append.
type handlingRecorder struct {
	forceRecorder
	production bool
	legacy     bool
}

func (m *handlingRecorder) Connect(context.Context) (driver.Conn, error) { return m, nil }
func (m *handlingRecorder) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	row := func(values ...driver.Value) (driver.Rows, error) { return &scopeRows{values}, nil }
	switch {
	case strings.Contains(q, "latest WHERE action='remove'"):
		return row(m.mode == "removed")
	case strings.Contains(q, "->>'Digest'"):
		if m.mode == "replay" {
			return row("digest")
		}
		return &scopeRows{}, nil
	case strings.Contains(q, "FOR SHARE OF t,i"):
		if args[0].Value != "test" || args[1].Value != "A" {
			return nil, errors.New("unexpected issue")
		}
		if m.mode == "moved" {
			return row("B")
		}
		return row("A")
	case strings.Contains(q, "t.execute_result"):
		if m.mode == "version" {
			return &scopeRows{}, nil
		}
		if m.legacy {
			trace := intentTrace
			if m.mode == "trace" {
				trace = strings.Replace(trace, "06:11", "07:11", 1)
			}
			return row(trace, "2026-10-26T01:00:00Z", "inst", "db_report", "db", "", intentSQL)
		}
		return row(`{"ended_at":"2026-10-27T06:11:12Z"}`, "2026-10-26T01:00:00Z", "inst", "db_report", "db", "", "")
	case strings.Contains(q, "FROM tbl_db_revisions") && !strings.Contains(q, "concat_ws"):
		return &ticketRows{width: 3}, nil
	case strings.Contains(q, "SELECT d.id,d.instance_id,d.db_name,i.db_type"):
		if m.mode == "rebuilt" {
			return &ticketRows{width: 10}, nil
		}
		if m.mode == "original" {
			return row("db", "inst", "db_report", "postgres", "test", "A", "Tenant A", "A", "Tenant A", "test1")
		}
		owner := "B"
		if m.mode == "moved" {
			owner = "C"
		}
		if m.production {
			return &ticketRows{width: 10, data: [][]driver.Value{
				{"db", "inst", "db_report", "postgres", "test", "A", "Tenant A", "A", "Tenant A", "test1"},
				{"prod", "pi", "db_report", "postgres", "prod", "B", "Tenant B", "B", "Tenant B", "p1"},
			}}, nil
		}
		return row("db", "inst", "db_report", "postgres", "test", owner, "Tenant B", "A", "Tenant A", "test1")
	case strings.Contains(q, "SELECT id,tenant_id,detail,created_at"):
		target := "db"
		if m.production {
			target = "prod"
		}
		return row("audit", "B", "database:"+target, "2026-11-02T00:00:00Z")
	case strings.Contains(q, "SELECT x.issue FROM x"):
		return row("test")
	}
	return m.forceRecorder.QueryContext(ctx, q, args)
}

func TestOfflineDDLHandlingTransaction(t *testing.T) {
	actor := TicketReviewActor{Username: "admin", UserID: "id", Impersonating: true, TenantID: "B"}
	src := ReleaseDDL{TenantID: "A", ID: "test", CurrentVersionNo: 1}
	for _, mode := range []string{"ok", "production", "denied", "moved", "occupied", "correction", "replay", "version", "rebuilt", "revision", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			m := &handlingRecorder{production: mode == "production"}
			conn := sql.OpenDB(m)
			defer conn.Close()
			db := &DB{db: conn, driver: "postgres"}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var prod []string
			if m.production {
				prod = []string{"prod"}
			}
			o, err := db.DDLCaseOwnership(ctx, src, prod)
			if err != nil || o.Recipient != "B" || o.Problem != "" || o.Executed == "" {
				t.Fatal(err, o)
			}
			v := &DDLHandling{Action: "verify", ActorID: "id", Working: "B", Original: "A", Version: 1, Ownership: o, RequestID: "request", Digest: "digest"}
			e := DDLEvent{Kind: "transfer_review", TestID: "test", TenantID: "A", Handling: v, Actor: "admin", Value: "已核实库划转", Reason: "核对", Basis: "basis"}
			live, err := db.LiveDDLHandling(ctx, map[string]*DDLHandling{"test": v})
			if err != nil || !live["test"] {
				t.Fatal(err, live)
			}
			m.mode = mode
			m.denied = mode == "denied"
			m.stale = mode == "revision"
			m.committed = false
			if mode == "cancel" {
				cancel()
			}
			err = db.SaveDDLHandling(ctx, actor, src, prod, "stamp", 0, e)
			success := mode == "ok" || mode == "production" || mode == "replay"
			if (err == nil) != success || m.committed != success || m.wroteIssue || (m.writes == 1) != (success && mode != "replay") {
				t.Fatal(err, m)
			}
			if success && !slices.Equal(m.tenants, []string{"publish/A", "publish/B"}) {
				t.Fatal(m.tenants)
			}
		})
	}
}
func TestOfflineDDLRemovedOldWriters(t *testing.T) {
	for _, kind := range []string{"intent", "link", "unlink", "version", "map", "create", "publication", "reference", "group"} {
		m := &handlingRecorder{}
		m.mode = "removed"
		conn := sql.OpenDB(m)
		d := &DB{db: conn, driver: "postgres"}
		var err error
		if kind == "publication" || kind == "reference" {
			e := DDLEvent{TestID: "test", TenantID: "A", Kind: PublicationKind, Publication: &Publication{}}
			if kind == "reference" {
				e.Publication = &Publication{SourceTenantID: "B", SourceStamp: "stamp", ReferencePolicy: "policy", ReleaseScope: &PublicationScope{}, Confirmation: "confirmed"}
			}
			err = d.CreateIssue(&Issue{ID: "p", IssueType: IssueTypeDDL, TenantID: "A", MatchStamp: "stamp", Publications: []DDLEvent{e}})
		} else if kind == "group" {
			err = d.withTx(func(tx *sql.Tx) error { return d.guardHistoryOwnership(tx, "A", "", "", []string{"test"}) })
		} else if kind == "create" {
			err = d.CreateIssue(&Issue{ID: "p", IssueType: IssueTypeDDL, TenantID: "A", ReleaseSource: "test"})
		} else {
			err = d.SaveDDLEvent(DDLEvent{Kind: kind, TenantID: "A", TestID: "test", ProdID: "prod"})
		}
		conn.Close()
		if !errors.Is(err, ErrReleaseChanged) || m.writes != 0 || m.wroteIssue {
			t.Fatal(kind, err)
		}
	}
}

func TestOfflineDDLIsolationTransaction(t *testing.T) {
	for _, action := range []string{"remove", "restore"} {
		t.Run(action, func(t *testing.T) {
			m := &handlingRecorder{}
			m.mode = "original"
			conn := sql.OpenDB(m)
			defer conn.Close()
			db := &DB{db: conn, driver: "postgres"}
			src := ReleaseDDL{TenantID: "A", ID: "test", CurrentVersionNo: 1}
			actor := TicketReviewActor{Username: "admin", UserID: "id", TenantID: "A", Impersonating: true}
			o, err := db.DDLCaseOwnership(t.Context(), src, nil)
			if err != nil || o.Problem != "" || o.Recipient != "" {
				t.Fatal(o, err)
			}
			value := "已废弃"
			if action == "restore" {
				value = ""
			}
			v := &DDLHandling{Action: action, ActorID: actor.UserID, Working: "A", Original: "A", Version: 1, Ownership: o, RequestID: "request", Digest: "digest"}
			e := DDLEvent{TenantID: "A", TestID: "test", Kind: "intent", Actor: actor.Username, Reason: "确认全部目标", Value: value, Handling: v, Basis: "basis"}
			m.committed = false
			err = db.SaveDDLHandling(t.Context(), actor, src, nil, "stamp", 0, e)
			if err != nil || !m.committed || m.writes != 1 || m.wroteIssue || !slices.Equal(m.tenants, []string{"publish/A"}) || !strings.Contains(m.event, `"Action":"`+action+`"`) {
				t.Fatal(err, m)
			}
		})
	}
}
