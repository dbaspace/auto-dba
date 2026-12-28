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

// This connector accepts only in-memory callbacks. It never opens a DSN.
type historyRecorder struct {
	scopeRecorder
	tickets, tenants          []string
	writes                    int
	denied, stale, failSecond bool
}

func (m *historyRecorder) Connect(context.Context) (driver.Conn, error) { return m, nil }
func (m *historyRecorder) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "latest WHERE action='remove'"), strings.Contains(q, "SELECT EXISTS(SELECT 1 FROM tbl_ddl_release_events WHERE test_id="):
		return &scopeRows{[]driver.Value{false}}, nil
	case strings.Contains(q, "FROM tbl_users u JOIN tbl_tenants") && strings.Contains(q, "FOR SHARE"):
		return &scopeRows{[]driver.Value{"member", !m.denied}}, nil
	case strings.Contains(q, "failed_login_count"):
		return &scopeRows{[]driver.Value{int64(0), int64(0), "", "", "", false}}, nil
	case strings.Contains(q, "FROM tbl_issues WHERE id=$1"):
		m.tickets = append(m.tickets, args[0].Value.(string))
		return &scopeRows{[]driver.Value{args[0].Value}}, nil
	case strings.Contains(q, "SELECT concat_ws") && m.stale:
		return &scopeRows{[]driver.Value{"changed"}}, nil
	case strings.Contains(q, "SELECT count(*) FROM tbl_ddl_release_events"):
		return &scopeRows{[]driver.Value{int64(0)}}, nil
	}
	return m.scopeRecorder.QueryContext(ctx, q, args)
}
func (m *historyRecorder) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(q, "pg_advisory_xact_lock") {
		m.tenants = append(m.tenants, args[0].Value.(string))
	}
	if strings.Contains(q, "INSERT INTO tbl_ddl_release_events") {
		m.writes++
		if m.writes == 2 && m.failSecond {
			return nil, errors.New("simulated second write failure")
		}
	}
	return m.scopeRecorder.ExecContext(ctx, q, args)
}

func TestOfflineDDLHistoryTransaction(t *testing.T) {
	actor := TicketReviewActor{Username: "admin", UserID: "admin-id", TenantID: "A", Impersonating: true}
	for _, mode := range []string{"ok", "denied", "changed", "failed", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			m := &historyRecorder{denied: mode == "denied", stale: mode == "changed", failSecond: mode == "failed"}
			conn := sql.OpenDB(m)
			defer conn.Close()
			db := &DB{db: conn, driver: "postgres"}
			e := DDLEvent{TenantID: "A", TestID: "test", ProdID: "prod2", Actor: "admin", HistoryActorID: "admin-id", Kind: "link", Reason: "verified", Basis: "basis"}
			second := e
			second.ProdID = "prod1"
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "cancel" {
				cancel()
			}
			err := db.SaveHistoryLinks(ctx, actor, "stamp", []DDLEvent{e, second})
			if (err == nil) != (mode == "ok") || m.committed != (mode == "ok") || m.rolledBack == (mode == "ok") || m.wroteIssue {
				t.Fatalf("transaction %+v %v", m, err)
			}
			if mode == "ok" && (m.writes != 2 || !slices.Equal(m.tickets, []string{"prod1", "prod2", "test"}) || !strings.Contains(m.event, "history_actor_id")) {
				t.Fatal("audit or lock order", m)
			}
			if (m.stale || m.denied) && m.writes != 0 {
				t.Fatal("unauthorized write")
			}
		})
	}
}

func TestOfflineDDLReferenceRevocation(t *testing.T) {
	m := &historyRecorder{}
	conn := sql.OpenDB(m)
	defer conn.Close()
	db := &DB{db: conn, driver: "postgres"}
	p := &Publication{SourceTenantID: "A", SourceDatabaseID: "X", SourceStamp: "stamp/stamp", ReferencePolicy: "policy", ReferenceUser: "user", ReleaseScope: &PublicationScope{}, Confirmation: "confirmed"}
	it := &Issue{ID: "prod", IssueType: IssueTypeDDL, TenantID: "B", Submitter: "dev", MatchStamp: "stamp", Publications: []DDLEvent{{TestID: "test", TenantID: "B", Kind: PublicationKind, Actor: "dev", Publication: p}}}
	err := db.CreateIssueContext(context.Background(), it, func() bool { return false })
	if !errors.Is(err, ErrChangeConflict) || m.wroteIssue || !m.rolledBack {
		t.Fatal("late revocation was ignored")
	}
}

func TestOfflineDDLReferenceTransaction(t *testing.T) {
	for _, stale := range []bool{false, true} {
		m := &historyRecorder{stale: stale}
		conn := sql.OpenDB(m)
		db := &DB{db: conn, driver: "postgres"}
		p := &Publication{SourceTenantID: "A", SourceDatabaseID: "X", SourceStamp: "stamp/stamp", ReferencePolicy: "policy", ReferenceUser: "user", ReleaseScope: &PublicationScope{}, Confirmation: "confirmed"}
		it := &Issue{ID: "prod", IssueType: IssueTypeDDL, TenantID: "B", Submitter: "dev", MatchStamp: "stamp", Publications: []DDLEvent{{TestID: "test", TenantID: "B", Kind: PublicationKind, Actor: "dev", Publication: p}}}
		err := db.CreateIssue(it)
		conn.Close()
		if (err != nil) != stale || m.wroteIssue == stale || m.committed == stale || !slices.Equal(m.tenants, []string{"publish/A", "publish/B"}) || strings.Contains(m.event, "stamp/stamp") {
			t.Fatal(err, m)
		}
	}
}
