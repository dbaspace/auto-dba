package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

// 仅用内存回调接收生成的查询和参数。不加载连接配置，不启动数据库。
type favoriteMock struct {
	driver.Conn
	t                         *testing.T
	run                       func(string, []driver.NamedValue) (driver.Rows, error)
	commits, rollbacks, locks int
	catalogErr                error
}
type favoriteRows [][]driver.Value

func (r *favoriteRows) Columns() []string {
	if len(*r) == 0 {
		return nil
	}
	return make([]string, len((*r)[0]))
}
func (r *favoriteRows) Close() error { return nil }
func (r *favoriteRows) Next(dest []driver.Value) error {
	if len(*r) == 0 {
		return io.EOF
	}
	copy(dest, (*r)[0])
	*r = (*r)[1:]
	return nil
}
func (m *favoriteMock) Connect(context.Context) (driver.Conn, error)                 { return m, nil }
func (m *favoriteMock) Driver() driver.Driver                                        { return nil }
func (m *favoriteMock) Close() error                                                 { return nil }
func (m *favoriteMock) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) { return m, nil }
func (m *favoriteMock) Commit() error                                                { m.commits++; return nil }
func (m *favoriteMock) Rollback() error                                              { m.rollbacks++; return nil }
func (m *favoriteMock) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if !strings.Contains(q, "pg_advisory_xact_lock") || len(args) != 2 {
		m.t.Fatal(q, args)
	}
	m.locks++
	return driver.RowsAffected(1), nil
}
func (m *favoriteMock) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Count(q, "$") != len(args) || strings.Contains(q, "?") {
		m.t.Fatal(q, args)
	}
	if strings.Contains(q, "FROM tbl_users u") {
		if args[0].Value != "T" || args[2].Value != "U" || args[3].Value != "alice" {
			m.t.Fatal(args)
		}
		return &favoriteRows{{"user", "viewer", "2025", "[\"r\"]", "user"}}, nil
	}
	if strings.Contains(q, "FROM tbl_tenant_grants") {
		if m.catalogErr != nil {
			return nil, m.catalogErr
		}
		if !strings.Contains(q, "NOT EXISTS") || !strings.Contains(q, "expires_at") {
			m.t.Fatal(q)
		}
		row := func(id, kind, roles, env string) []driver.Value {
			return []driver.Value{id, "T", "i", "db", "private", "[]", roles, `["idc=","idc=sea"]`, "[]", "i", "i", "postgres", "test", kind, env, ""}
		}
		return &favoriteRows{row("A", "", `["r"]`, ""), row("A", "database", "[]", ""), row("private", "", "[]", ""), row("mismatch", "instance", "[]", "test"), row("unbound", "domain", "[]", "sea")}, nil
	}
	if strings.Contains(q, "tbl_query_favorites") && !strings.HasPrefix(q, "INSERT") {
		checks := []string{"f.tenant_id=", "f.user_id=", "f.username=", "f.created_at>="}
		if strings.Contains(q, "JOIN tbl_users u ON u.id=f.user_id") {
			checks = []string{"f.tenant_id=", "f.user_id=", "f.user_id<>''", "u.username=", "f.updated_at=", favoriteRefSQL}
		}
		for _, check := range checks {
			if !strings.Contains(q, check) {
				m.t.Fatal(q)
			}
		}
	}
	return m.run(q, args)
}

var testFavoriteOwner = FavoriteOwner{TenantID: "T", UserID: "U", Username: "alice", Role: "user"}

func favoriteFixture(t *testing.T) (*DB, *favoriteMock) {
	t.Helper()
	m := &favoriteMock{t: t}
	conn := sql.OpenDB(m)
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	return &DB{db: conn, driver: "postgres"}, m
}

func TestOfflineFavoritePagination(t *testing.T) {
	for _, total := range []int{0, 1, 50, 100, 101, 120, 1000, 10000} {
		t.Run(fmt.Sprint(total), func(t *testing.T) {
			d, m := favoriteFixture(t)
			const scope = `[{"id":"A","db_name":"db","env":"sea"}]`
			next := total
			m.run = func(q string, args []driver.NamedValue) (driver.Rows, error) {
				if args[0].Value != scope || args[1].Value != "T" || args[2].Value != "U" || args[3].Value != "alice" || args[4].Value != "2025" {
					t.Fatal(args)
				}
				for _, check := range []string{"left(f.sql_text,160)", "ORDER BY f.updated_at DESC,f.id DESC LIMIT", "f.env=a.env", "f.db_name=a.db_name"} {
					if !strings.Contains(q, check) {
						t.Fatal(q)
					}
				}
				if args[len(args)-1].Value != int64(51) || strings.Contains(q, "OFFSET") {
					t.Fatal(q, args)
				}
				if next != total && (!strings.Contains(q, "(f.updated_at,f.id)<") || args[5].Value != "now" || args[6].Value != fmt.Sprintf("%06d", next+1)) {
					t.Fatal(q, args)
				}
				rows := favoriteRows{}
				for n := next; n > 0 && len(rows) < 51; n-- {
					rows = append(rows, []driver.Value{fmt.Sprintf("%06d", n), "查询", "A", "db", "sea", "now", "123", strings.Repeat("文", 160)})
				}
				return &rows, nil
			}
			req := FavoriteSearch{}
			for {
				res, err := d.SearchQueryFavorites(context.Background(), testFavoriteOwner, req)
				if err != nil {
					t.Fatal(err)
				}
				if len(res.Data) != min(50, next) {
					t.Fatal(len(res.Data), next)
				}
				raw, err := json.Marshal(res)
				if err != nil || len(raw) > 100*1024 || strings.Contains(string(raw), `"sql":`) {
					t.Fatal(err, len(raw))
				}
				for _, item := range res.Data {
					if item.ID != fmt.Sprintf("%06d", next) {
						t.Fatal(item)
					}
					next--
				}
				if res.NextCursor == "" {
					break
				}
				if next == 0 {
					t.Fatal("extra page")
				}
				req.Cursor = res.NextCursor
			}
			if next != 0 || m.commits != max(1, (total+49)/50) {
				t.Fatal(next, m.commits)
			}
		})
	}
}

func TestOfflineFavoriteSearchAndDetail(t *testing.T) {
	d, m := favoriteFixture(t)
	const keyword = "查询%_'"
	const body = "select ... very long"
	m.run = func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "count(*)"):
			if !strings.Contains(q, "LEFT JOIN") || !strings.Contains(q, "f.user_id<>''") {
				t.Fatal(q)
			}
			if len(args) == 6 {
				if args[0].Value != keyword || strings.Contains(q, keyword) || !strings.Contains(q, "strpos(") {
					t.Fatal(q, args)
				}
				return &favoriteRows{{int64(120), int64(30), int64(1)}}, nil
			}
			if strings.Contains(q, "sql_text") {
				t.Fatal(q)
			}
			return &favoriteRows{{int64(120), int64(30), int64(120)}}, nil
		case strings.Contains(q, "jsonb_array_elements_text"):
			if strings.Contains(q, "sql_text") || args[5].Value != `["last"]` {
				t.Fatal(q, args)
			}
			return &favoriteRows{{"last", "other", "A", "db", "sea", "now", "12", ""}}, nil
		case strings.HasPrefix(q, "SELECT f.database_id"):
			if args[0].Value == "missing" {
				return &favoriteRows{}, nil
			}
			return &favoriteRows{{"A"}}, nil
		case strings.Contains(q, "f.sql_text FROM"):
			if !strings.Contains(q, "AND f.id=") || args[5].Value != "last" {
				t.Fatal(q, args)
			}
			return &favoriteRows{{"last", "other", "A", "db", "sea", "now", "12", body}}, nil
		default:
			if args[5].Value != keyword || strings.Contains(q, keyword) || !strings.Contains(q, "strpos(") {
				t.Fatal(q, args)
			}
			return &favoriteRows{}, nil
		}
	}
	for _, kw := range []string{"", keyword} {
		res, err := d.SearchQueryFavorites(context.Background(), testFavoriteOwner, FavoriteSearch{Mode: "summary", Keyword: kw})
		n := 120
		if kw != "" {
			n = 1
		}
		if err != nil || !reflect.DeepEqual(res.Counts, &FavoriteCounts{150, 120, 30, n}) || len(res.Data) > 0 {
			t.Fatal(res, err)
		}
	}
	page, err := d.SearchQueryFavorites(context.Background(), testFavoriteOwner, FavoriteSearch{Keyword: keyword, BoundIDs: []string{"last"}})
	if err != nil || len(page.Bindings) != 1 || page.Bindings[0].SQL != "" {
		t.Fatal(page, err)
	}
	res, err := d.SearchQueryFavorites(context.Background(), testFavoriteOwner, FavoriteSearch{Mode: "detail", ID: "last"})
	if err != nil || len(res.Data) != 1 || res.Data[0].SQL != body || res.Data[0].Preview != "" {
		t.Fatal(res, err)
	}
	_, err = d.SearchQueryFavorites(context.Background(), testFavoriteOwner, FavoriteSearch{Mode: "detail", ID: "missing"})
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestOfflineFavoriteWrite(t *testing.T) {
	for _, tc := range []struct {
		op, version string
		names       int
		want        string
		fail        error
	}{
		{"save", "", 0, "INSERT", nil}, {"save", "", 1, "UPDATE", nil}, {"save", "", 2, "", ErrFavoriteAmbiguous},
		{"saveas", "", 1, "", ErrFavoriteName}, {"saveas", "", 0, "INSERT", nil}, {"rename", "42", 0, "UPDATE", nil},
		{"rename", "42", 1, "", ErrFavoriteName}, {"update", "42", 0, "UPDATE", nil},
		{"update", "41", 0, "", ErrFavoriteConflict}, {"rename", "41", 0, "", ErrFavoriteConflict},
		{"delete", "41", 0, "", ErrFavoriteConflict}, {"delete", "42", 0, "DELETE", nil},
		{"", "", 0, "INSERT", nil},
	} {
		t.Run(fmt.Sprintf("%s-%s-%d", tc.op, tc.version, tc.names), func(t *testing.T) {
			d, m := favoriteFixture(t)
			w := FavoriteWrite{DatabaseID: "A", Name: "report", DBName: "db", Env: "sea", Operation: tc.op, Version: tc.version, SQL: "sql"}
			if tc.version != "" {
				w.ID = "id"
			}
			writes := 0
			m.run = func(q string, args []driver.NamedValue) (driver.Rows, error) {
				if m.locks != 1 {
					t.Fatal("missing serialization")
				}
				switch {
				case strings.HasPrefix(q, "SELECT f.database_id"):
					return &favoriteRows{{"A"}}, nil
				case strings.Contains(q, "btrim(f.name"):
					if !strings.Contains(q, "LIMIT 2 FOR UPDATE") || args[4].Value != "A" || args[6].Value != "sea" {
						t.Fatal(q, args)
					}
					rows := favoriteRows{{"id"}, {"dup"}}[:tc.names]
					return &rows, nil
				case strings.HasPrefix(q, "SELECT f.xmin"):
					if !strings.Contains(q, "FOR UPDATE") || args[0].Value != "id" {
						t.Fatal(q, args)
					}
					return &favoriteRows{{"42"}}, nil
				}
				if tc.want == "" || !strings.HasPrefix(q, tc.want) {
					t.Fatal(q, args)
				}
				writes++
				switch tc.want {
				case "INSERT":
					return &favoriteRows{{"43"}}, nil
				case "DELETE":
					return &favoriteRows{{"id"}}, nil
				default:
					if strings.Contains(q, "sql_text=") == (tc.op == "rename") {
						t.Fatal(q)
					}
					if tc.op == "update" && strings.Contains(q, ", name=") {
						t.Fatal(q)
					}
					return &favoriteRows{{"43", "created", "report"}}, nil
				}
			}
			item, err := d.WriteQueryFavorite(context.Background(), testFavoriteOwner, w)
			if !errors.Is(err, tc.fail) {
				t.Fatal(err)
			}
			if tc.fail != nil {
				if m.rollbacks != 1 || writes != 0 {
					t.Fatal("unexpected write")
				}
			} else if m.commits != 1 || writes != 1 || item.ID == "" || (tc.want != "DELETE" && item.Version != "43") {
				t.Fatal(item)
			}
		})
	}
}

func TestOfflineFavoriteBoundaries(t *testing.T) {
	d, m := favoriteFixture(t)
	for _, r := range []FavoriteSearch{{Mode: "other"}, {Mode: "detail"}, {Cursor: "bad"}, {Limit: 101}, {BoundIDs: make([]string, 101)}} {
		if _, err := d.SearchQueryFavorites(context.Background(), testFavoriteOwner, r); !errors.Is(err, ErrFavoriteRequest) {
			t.Fatal(err)
		}
	}
	if _, err := d.SearchQueryFavorites(context.Background(), FavoriteOwner{}, FavoriteSearch{}); !errors.Is(err, ErrFavoriteTarget) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.SearchQueryFavorites(ctx, testFavoriteOwner, FavoriteSearch{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := d.WriteQueryFavorite(context.Background(), testFavoriteOwner, FavoriteWrite{DatabaseID: "A", Env: "other"}); !errors.Is(err, ErrFavoriteTarget) || m.commits > 0 {
		t.Fatal(err)
	}
}

func TestOfflineFavoriteLegacyList(t *testing.T) {
	d, m := favoriteFixture(t)
	m.run = func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if !strings.Contains(q, "f.user_id=u.id") || !strings.Contains(q, "f.username=u.username") || args[0].Value != "U" || args[1].Value != "alice" || args[2].Value != "T" || args[3].Value != int64(100) {
			t.Fatal(q, args)
		}
		return &favoriteRows{{"id", "T", "U", "alice", "legacy", "A", "db", "sea", "select 1", "created", "updated"}}, nil
	}
	items, err := d.ListQueryFavorites(context.Background(), testFavoriteOwner, 100)
	if err != nil || len(items) != 1 || items[0].SQL != "select 1" || items[0].Version != "" {
		t.Fatal(items, err)
	}
}

func TestOfflineFavoriteAuthority(t *testing.T) {
	for _, role := range []string{"user", "admin", "dba", "operator"} {
		t.Run(role, func(t *testing.T) {
			owner := testFavoriteOwner
			owner.Role = role
			d, m := favoriteFixture(t)
			m.run = func(q string, args []driver.NamedValue) (driver.Rows, error) {
				var targets []favoriteTarget
				if err := json.Unmarshal([]byte(args[0].Value.(string)), &targets); err != nil {
					t.Fatal(err)
				}
				if args[1].Value != "T" || args[2].Value != "U" || args[3].Value != "alice" {
					t.Fatal(args)
				}
				want := []favoriteTarget{{"A", "db", "sea"}}
				if role != "user" {
					want = append(want, favoriteTarget{"private", "db", "sea"})
				}
				if !reflect.DeepEqual(targets, want) {
					t.Fatal(targets, want)
				}
				return &favoriteRows{}, nil
			}
			if _, err := d.SearchQueryFavorites(context.Background(), owner, FavoriteSearch{}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
