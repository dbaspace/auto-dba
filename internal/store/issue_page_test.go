package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

// 只把生成的 SQL 和参数交给测试回调，没有连接串或外部驱动。
type ticketQuery func(string, []driver.NamedValue) (driver.Rows, error)

type ticketConn struct {
	driver.Conn
	query ticketQuery
}

func (q ticketQuery) Connect(context.Context) (driver.Conn, error) { return ticketConn{query: q}, nil }
func (q ticketQuery) Driver() driver.Driver                        { return nil }
func (c ticketConn) Close() error                                  { return nil }
func (c ticketConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.query(q, args)
}

type ticketRows struct {
	width int
	data  [][]driver.Value
}

func (r *ticketRows) Columns() []string { return make([]string, r.width) }
func (r *ticketRows) Close() error      { return nil }
func (r *ticketRows) Next(dest []driver.Value) error {
	if len(r.data) == 0 {
		return io.EOF
	}
	copy(dest, r.data[0])
	r.data = r.data[1:]
	return nil
}

func mockTicketStore(t *testing.T, exclude bool, q ticketQuery) *DB {
	t.Helper()
	db := sql.OpenDB(q)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return &DB{db: db, driver: "postgres", argCache: map[string]argCacheEntry{
		"ticket_exclude_cdc_when_empty": {value: fmt.Sprint(exclude), at: time.Now()},
	}}
}

func TestOfflineTicketPlatformPagination(t *testing.T) {
	for _, tc := range []struct {
		main, assigned, limit, offset, wantRows, firstID, reads int
	}{
		{100000, 4, 20, 0, 20, 0, 1},
		{20, 0, 20, 0, 20, 0, 1},
		{19, 7, 20, 0, 20, 0, 2},
		{19, 7, 20, 20, 6, 20, 1},
		{0, 3, 20, 0, 3, 0, 1},
		{19, 7, 20, 40, 0, 0, 0},
		{0, 0, 20, 0, 0, 0, 0},
		{7, 2, 0, 0, 9, 0, 2},
	} {
		t.Run(fmt.Sprint(tc), func(t *testing.T) {
			reads, counts := 0, 0
			db := mockTicketStore(t, true, func(q string, args []driver.NamedValue) (driver.Rows, error) {
				n, base := tc.main, 0
				filter := []any{IssueTypeCDC}
				if strings.Contains(q, "LOWER(i.assigned_to)=LOWER($1)") {
					n, base = tc.assigned, tc.main
					filter = []any{"Viewer", IssueTypeCDC}
					if !strings.Contains(q, "i.issue_type=$2") {
						t.Fatal(q)
					}
				} else if !strings.Contains(q, "i.issue_type<>$1") {
					t.Fatal(q)
				}
				filter = append(filter, "approved", "%needle%", "%needle%", "%needle%", "%needle%")
				for i, v := range filter {
					if args[i].Value != v {
						t.Fatalf("args %v, want %v", args, filter)
					}
				}
				for _, field := range []string{"i.ticket_no LIKE", "i.db_name LIKE", "i.description LIKE", "i.sql_content ILIKE", "i.status="} {
					if !strings.Contains(q, field) {
						t.Fatal(q)
					}
				}
				if strings.Contains(q, "i.tenant_id=") || strings.Contains(q, "i.submitter=") {
					t.Fatalf("global query restricted: %s", q)
				}
				if strings.HasPrefix(q, "SELECT COUNT") {
					counts++
					if strings.Contains(q, "JOIN") || len(args) != len(filter) {
						t.Fatal(q)
					}
					return &ticketRows{1, [][]driver.Value{{int64(n)}}}, nil
				}
				reads++
				start, end := 0, n
				if tc.limit > 0 {
					if !strings.Contains(q, "ORDER BY i.created_at DESC, i.id DESC LIMIT $") || strings.Index(q, "LIMIT") > strings.Index(q, "LEFT JOIN") {
						t.Fatal(q)
					}
					limit := int(args[len(filter)].Value.(int64))
					start = int(args[len(filter)+1].Value.(int64))
					end = min(n, start+limit)
					if limit > tc.limit || limit <= 0 {
						t.Fatalf("unbounded: %v", args)
					}
				} else if strings.Contains(q, "LIMIT") {
					t.Fatal(q)
				}
				rows := &ticketRows{width: 20}
				for i := start; i < end; i++ {
					row := make([]driver.Value, 20)
					for j := range row {
						row[j] = ""
					}
					row[0], row[2], row[16] = fmt.Sprint(i+base), "dml", fmt.Sprintf("t%d", i%3)
					if base != 0 {
						row[2] = IssueTypeCDC
					}
					rows.data = append(rows.data, row)
				}
				return rows, nil
			})
			rows, total, err := db.ListPlatformIssueSummaries(t.Context(), " ", " approved ", " needle ", "Viewer", tc.limit, tc.offset)
			if err != nil || rows == nil || len(rows) != tc.wantRows || reads != tc.reads {
				t.Fatalf("rows=%d reads=%d err=%v", len(rows), reads, err)
			}
			if tc.limit > 0 && (counts != 2 || total != tc.main+tc.assigned) || tc.limit == 0 && counts != 0 {
				t.Fatalf("counts=%d total=%d", counts, total)
			}
			for i, r := range rows {
				if r.ID != fmt.Sprint(i+tc.firstID) || r.SQLContent != "" {
					t.Fatalf("unexpected row %+v", r)
				}
			}
		})
	}
}

func TestOfflineTicketDefaultFiltersAndErrors(t *testing.T) {
	for _, typ := range []string{"", IssueTypeCDC, IssueTypeDQL, IssueTypeDCL, IssueTypeResourceApply} {
		calls := 0
		db := mockTicketStore(t, typ != "", func(q string, args []driver.NamedValue) (driver.Rows, error) {
			calls++
			if strings.Contains(q, "assigned_to") || strings.Contains(q, "tenant_id") || strings.Contains(q, "<>") {
				t.Fatal(q)
			}
			if typ != "" && (len(args) != 1 || args[0].Value != typ) || typ == "" && len(args) != 0 {
				t.Fatal(args)
			}
			return &ticketRows{1, [][]driver.Value{{int64(0)}}}, nil
		})
		if _, _, err := db.ListPlatformIssueSummaries(t.Context(), typ, "", "", "viewer", 20, 0); err != nil || calls != 1 {
			t.Fatalf("%v %d", err, calls)
		}
	}
	failed := errors.New("mock failure")
	db := mockTicketStore(t, true, func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "i.issue_type<>") {
			return &ticketRows{1, [][]driver.Value{{int64(0)}}}, nil
		}
		return nil, failed
	})
	if _, _, err := db.ListPlatformIssueSummaries(t.Context(), "ddl", "", "", "viewer", 20, 0); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if items, total, err := db.ListPlatformIssueSummaries(t.Context(), "", "", "", "viewer", 20, 0); err != nil || total != 0 || items == nil {
		t.Fatalf("CDC fallback: %v %d %v", items, total, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := db.ListPlatformIssueSummaries(ctx, "", "", "", "viewer", 20, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestOfflineTicketMemberScope(t *testing.T) {
	for _, all := range []bool{true, false} {
		db := mockTicketStore(t, true, func(q string, args []driver.NamedValue) (driver.Rows, error) {
			want := []any{"t1", "user", IssueTypeCDC}
			predicate := "(i.tenant_id=$1 OR LOWER(i.assigned_to)=LOWER($2))"
			if !all {
				want = []any{"t1", "user", "user", "user", "t1", IssueTypeCDC}
				predicate = "((i.tenant_id=$1 AND (i.submitter=$2 OR i.assigned_to=$3)) OR (LOWER(i.assigned_to)=LOWER($4) AND i.tenant_id<>$5))"
			}
			var got []any
			for _, a := range args {
				got = append(got, a.Value)
			}
			if !strings.Contains(q, predicate) || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s %v", q, got)
			}
			return &ticketRows{1, [][]driver.Value{{int64(0)}}}, nil
		})
		if _, _, err := db.ListMemberIssueSummaries("t1", "", "", "", "user", all, 20, 0); err != nil {
			t.Fatal(err)
		}
		if _, _, err := db.ListMemberIssueSummaries("", "", "", "", "user", all, 20, 0); err == nil {
			t.Fatal("empty tenant")
		}
		if _, _, err := db.ListMemberIssueSummaries("t1", "", "", "", "", all, 20, 0); err == nil {
			t.Fatal("empty viewer")
		}
	}
}
