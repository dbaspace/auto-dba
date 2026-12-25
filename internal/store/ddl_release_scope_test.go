package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

// In-memory SQL callbacks only. No DSN, database process or network.
type scopeRecorder struct {
	driver.Conn
	fail                              string
	wroteIssue, committed, rolledBack bool
	event                             string
}

type scopeRows struct{ values []driver.Value }

func (r *scopeRows) Columns() []string { return make([]string, len(r.values)) }
func (r *scopeRows) Close() error      { return nil }
func (r *scopeRows) Next(dst []driver.Value) error {
	if len(r.values) == 0 {
		return io.EOF
	}
	copy(dst, r.values)
	r.values = nil
	return nil
}

func (m *scopeRecorder) Connect(context.Context) (driver.Conn, error)                 { return m, nil }
func (m *scopeRecorder) Driver() driver.Driver                                        { return nil }
func (m *scopeRecorder) Close() error                                                 { return nil }
func (m *scopeRecorder) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) { return m, nil }
func (m *scopeRecorder) Commit() error                                                { m.committed = true; return nil }
func (m *scopeRecorder) Rollback() error                                              { m.rolledBack = true; return nil }
func (m *scopeRecorder) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "tbl_system_notices"):
		return &scopeRows{}, nil
	case strings.Contains(q, "SELECT concat_ws"):
		return &scopeRows{[]driver.Value{"stamp"}}, nil
	case strings.Contains(q, "SELECT seq,tenant_id,payload") && m.committed:
		return &scopeRows{[]driver.Value{int64(1), "tenant", m.event}}, nil
	}
	return nil, errors.New("unexpected query: " + q)
}
func (m *scopeRecorder) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(q, "INSERT INTO tbl_issues(") {
		m.wroteIssue = true
	}
	if strings.Contains(q, "INSERT INTO tbl_ddl_release_events") {
		m.event = args[2].Value.(string)
	}
	if m.fail != "" && strings.Contains(q, m.fail) {
		return nil, errors.New("simulated write failure")
	}
	return driver.RowsAffected(1), nil
}

func TestOfflineDDLScopeTransaction(t *testing.T) {
	for _, fail := range []string{"", "INSERT INTO tbl_ddl_release_events", "INSERT INTO tbl_issue_sql_versions"} {
		t.Run("fail="+fail, func(t *testing.T) {
			m := &scopeRecorder{fail: fail}
			conn := sql.OpenDB(m)
			defer conn.Close()
			db := &DB{db: conn, driver: "postgres"}
			scope := &PublicationScope{Decision: "confirmed_subset", Planned: []string{"a"}, Excluded: []string{"b", "c", "d", "e"}}
			it := &Issue{ID: "prod", IssueType: IssueTypeDDL, TenantID: "tenant", Submitter: "dev", MatchStamp: "stamp",
				Publications: []DDLEvent{{TenantID: "tenant", Actor: "dev", Kind: PublicationKind, TestID: "test", Targets: []string{"a"}, Publication: &Publication{ReleaseScope: scope}}}}
			err := db.CreateIssue(it)
			if !m.wroteIssue || !json.Valid([]byte(m.event)) || (err != nil) != (fail != "") || m.rolledBack != (fail != "") || m.committed != (fail == "") {
				t.Fatalf("unexpected transaction: %+v %v", m, err)
			}
			if err != nil {
				return
			}
			events, err := db.DDLEvents("tenant")
			if err != nil || len(events) != 1 {
				t.Fatal(events, err)
			}
			e := events[0]
			if e.ProdID != "prod" || e.TestID != "test" || e.Actor != "dev" || e.At == "" || len(e.Targets) != 1 || e.Targets[0] != "a" ||
				e.Publication.ReleaseScope.Decision != "confirmed_subset" || len(e.Publication.ReleaseScope.Excluded) != 4 {
				t.Fatalf("lost scope: %s", m.event)
			}
		})
	}
}
