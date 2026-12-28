package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// No DSN or sockets. Only the transaction's scripted reads and event insert
// are allowed, so any additional workflow write fails this test.
type forceRecorder struct {
	historyRecorder
	mode string
}

func (m *forceRecorder) Connect(context.Context) (driver.Conn, error) { return m, nil }
func (m *forceRecorder) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if !strings.Contains(q, "pg_advisory_xact_lock") && !strings.Contains(q, "INSERT INTO tbl_ddl_release_events") {
		return nil, errors.New("unexpected write")
	}
	return m.historyRecorder.ExecContext(ctx, q, args)
}
func (m *forceRecorder) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "SELECT DISTINCT test_id"):
		return &scopeRows{[]driver.Value{"test"}}, nil
	case strings.Contains(q, "current_version_no") && strings.Contains(q, "FOR UPDATE"):
		if args[0].Value != "test" || args[1].Value != "A" || len(m.tenants) == 0 || m.tenants[0] != "publish/A" {
			return nil, errors.New("wrong tenant or lock order")
		}
		if m.mode == "absent" {
			return &scopeRows{}, nil
		}
		if m.mode == "version" {
			return &scopeRows{[]driver.Value{int64(1)}}, nil
		}
		return &scopeRows{[]driver.Value{int64(0)}}, nil
	case strings.Contains(q, "->>'digest'"):
		if args[2].Value != "id" || args[3].Value != "request" {
			return nil, errors.New("wrong retry scope")
		}
		if m.event != "" && m.committed {
			return &scopeRows{[]driver.Value{"hash"}}, nil
		}
		return &scopeRows{}, nil
	case strings.Contains(q, "MAX(seq)"):
		var seq int64
		if m.mode == "correction" {
			seq++
		}
		return &scopeRows{[]driver.Value{seq, m.mode == "occupied"}}, nil
	}
	return m.historyRecorder.QueryContext(ctx, q, args)
}

func TestOfflineDDLForceTransaction(t *testing.T) {
	a := TicketReviewActor{Username: "admin", UserID: "id", TenantID: "A", Impersonating: true}
	for _, mode := range []string{"override", "reset", "denied", "absent", "version", "occupied", "correction", "changed", "invalid", "failure", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			m := &forceRecorder{mode: mode}
			m.denied, m.stale = mode == "denied", mode == "changed"
			if mode == "failure" {
				m.fail = "INSERT INTO tbl_ddl_release_events"
			}
			conn := sql.OpenDB(m)
			defer conn.Close()
			db := &DB{db: conn, driver: "postgres"}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			used, err := db.PublishedDDLTests(ctx, []string{"test", "other"})
			if err != nil || !used["test"] || used["other"] {
				t.Fatal(used, err)
			}
			e := DDLEvent{TenantID: "A", TestID: "test", Actor: a.Username, Kind: "status_override", Reason: "checked", Previous: "待核实", Value: "未上线", Basis: "evidence",
				ForceStatus: &ForcedStatus{ActorID: a.UserID, WorkingTenant: "A", OriginalTenant: "A", RequestID: "request", Digest: "hash", Auto: "待核实", Total: 5}}
			rev := "stamp"
			if mode == "invalid" {
				rev = ""
			}
			if mode == "reset" {
				e.Kind = "status_reset"
				e.Value = "待提交生产单"
			}
			if mode == "cancel" {
				cancel()
			}
			err = db.SaveForcedStatus(ctx, a, rev, 0, e)
			ok := mode == "override" || mode == "reset"
			if (err == nil) != ok || m.committed != ok || m.rolledBack == ok || m.wroteIssue || (!ok && mode != "failure" && m.writes != 0) {
				t.Fatal(mode, err, m)
			}
			if mode == "denied" && !errors.Is(err, ErrForceStatusDenied) {
				t.Fatal(err)
			}
			if !ok {
				return
			}
			var saved DDLEvent
			if json.Unmarshal([]byte(m.event), &saved) != nil || saved.Kind != e.Kind || saved.At == "" || saved.ForceStatus == nil || *saved.ForceStatus != *e.ForceStatus {
				t.Fatal(m.event)
			}
			if err = db.SaveForcedStatus(ctx, a, "", 0, e); err != nil || m.writes != 1 {
				t.Fatal("replay", err, m)
			}
			e.ForceStatus.Digest = "other"
			if err = db.SaveForcedStatus(ctx, a, "stamp", 0, e); !errors.Is(err, ErrReleaseChanged) || m.writes != 1 {
				t.Fatal("changed payload", err)
			}
			m.denied = true
			if err = db.SaveForcedStatus(ctx, a, "stamp", 0, e); !errors.Is(err, ErrForceStatusDenied) {
				t.Fatal("revoked actor", err)
			}
		})
	}
}
