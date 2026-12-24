package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestOfflineFavoriteUnavailablePages(t *testing.T) {
	for _, n := range []int{0, 1, 3, 20, 21, 1000} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			db, mock := favoriteFixture(t)
			seen, counts, pages := 0, 0, 0
			ref := func(i int) string { return fmt.Sprintf("%064x", i) }
			mock.run = func(q string, args []driver.NamedValue) (driver.Rows, error) {
				for _, want := range []string{"LEFT JOIN", favoriteUnavailable, "f.db_name=a.db_name", "f.env=a.env"} {
					if !strings.Contains(q, want) {
						t.Fatal(q)
					}
				}
				if strings.Contains(q, "count(*)") {
					counts++
					if args[0].Value != "needle" || !strings.Contains(q, "a.id IS NOT NULL AND strpos") {
						t.Fatal(q, args)
					}
					return &favoriteRows{{int64(2), int64(n), int64(1)}}, nil
				}
				pages++
				if strings.Contains(q, "sql_text") || strings.Contains(q, "OFFSET") ||
					!strings.Contains(q, "ORDER BY f.updated_at DESC,f.id DESC LIMIT") ||
					args[0].Value != `[{"id":"A","db_name":"db","env":"sea"}]` ||
					args[1].Value != "T" || args[2].Value != "U" || args[len(args)-1].Value != int64(21) {
					t.Fatal(q, args)
				}
				if seen > 0 && (!strings.Contains(q, "(f.updated_at,f.id)<") || args[5].Value != "T" ||
					args[6].Value != "U" || args[7].Value != "same-time" || args[8].Value != ref(seen)) {
					t.Fatal(q, args)
				}
				rows := favoriteRows{}
				for i := seen + 1; i <= n && len(rows) < 21; i++ {
					dbID := []string{"", "hidden-id", "A"}[i%3]
					rows = append(rows, []driver.Value{ref(i), "月末核对", "same-time", dbID, "hidden-db"})
				}
				return &rows, nil
			}
			req := FavoriteSearch{Mode: "summary", IncludeUnavailable: true, Keyword: "needle"}
			for {
				result, err := db.SearchQueryFavorites(context.Background(), testFavoriteOwner, req)
				if err != nil || len(result.Data) > 0 || len(result.Bindings) > 0 || result.NextCursor != "" ||
					len(result.UnavailableItems) != min(n-seen, 20) {
					t.Fatal(err, result)
				}
				if req.Mode == "summary" {
					if result.Counts == nil || result.Counts.Unavailable != n || result.Counts.Saved != n+2 {
						t.Fatal(result)
					}
				} else if result.Counts != nil {
					t.Fatal("continued page recounted")
				}
				for _, item := range result.UnavailableItems {
					seen++
					if item.DisplayName != "月末核对" || item.UpdatedAt != "same-time" || item.Ref != ref(seen) ||
						item.Reason != []string{"unbound", "inaccessible", "registration_changed"}[seen%3] {
						t.Fatal(item)
					}
					raw, err := json.Marshal(item)
					if err != nil || string(raw) != fmt.Sprintf(`{"display_name":"月末核对","updated_at":"same-time","ref":"%s","reason":"%s"}`, ref(seen), item.Reason) {
						t.Fatal(string(raw), err)
					}
				}
				if result.UnavailableNextCursor == "" {
					break
				}
				raw, err := base64.RawURLEncoding.DecodeString(result.UnavailableNextCursor)
				if err != nil || string(raw) != fmt.Sprintf(`{"UpdatedAt":"same-time","Ref":"%s"}`, ref(seen)) || seen >= n {
					t.Fatal(string(raw), err)
				}
				req = FavoriteSearch{Mode: "unavailable", Cursor: result.UnavailableNextCursor}
			}
			if seen != n || counts != 1 || pages != (n+19)/20 || mock.commits != max(1, pages) {
				t.Fatal(seen, counts, pages, mock.commits)
			}
		})
	}
}

func TestOfflineFavoriteUnavailableNames(t *testing.T) {
	ref := strings.Repeat("01234567", 8)
	for _, name := range []string{"", " 未命名 ", " DB_PRIVATE ", "SELECT 1", "工单 select* from orders", "with x as (", "update t set a=1",
		"postgres://user:password@db", "password =secret", "host=db", "db.example.com", "10.0.0.1:5432", "user:pass@tcp(db)"} {
		if got := favoriteDisplayName(name, "db_private", ref); got != "收藏 #01234567" {
			t.Fatalf("unmasked %q", name)
		}
	}
	for _, name := range []string{"sea", "2", "月末核对", "selected", "SQL 统计", strings.Repeat("按月", 300)} {
		if favoriteDisplayName(name, "db_private", ref) != name {
			t.Fatal(name)
		}
	}
}

func TestOfflineFavoriteReadOnlyContent(t *testing.T) {
	const updated = "2026-11-23T14:52:15Z"
	ref := strings.Repeat("b", 64)
	for _, tc := range []struct {
		dbID, name, env, reason string
	}{
		{"revoked", "secret-db", "private-env", "inaccessible"},
		{"", "secret-db", "private-env", "unbound"},
		{"A", "renamed", "sea", "registration_changed"},
		{"A", "db", "other", "registration_changed"},
		{"A", "db", "sea", "restored"},
		{"A", "db", "sea", "catalog_error"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			db, mock := favoriteFixture(t)
			body := "-- <script>\n" + strings.Repeat("x", 100*1024)
			if tc.reason == "unbound" {
				body = ""
			}
			if tc.reason == "catalog_error" {
				mock.catalogErr = errors.New("catalog unavailable")
			}
			reads := 0
			mock.run = func(q string, args []driver.NamedValue) (driver.Rows, error) {
				reads++
				if strings.Contains(q, "f.username") || strings.Contains(q, " OR ") || !strings.Contains(q, "LIMIT 2") ||
					!strings.Contains(q, "f.sql_text") || !strings.Contains(q, "login_disabled") ||
					len(args) != 6 || args[0].Value != "T" || args[1].Value != "U" || args[2].Value != updated ||
					args[3].Value != ref || args[4].Value != "alice" || args[5].Value != int64(MaxFailedLogins) {
					t.Fatal(q, args)
				}
				return &favoriteRows{{tc.name, tc.dbID, tc.name, tc.env, body}}, nil
			}
			item, err := db.ReadUnavailableFavorite(context.Background(), testFavoriteOwner, ref, updated)
			if err != nil || item.SQL != body || item.DisplayName != "收藏 #bbbbbbbb" || item.Ref != ref || item.UpdatedAt != updated ||
				item.Reason != tc.reason || reads != 1 || mock.locks != 0 {
				t.Fatal(err, item.Reason, reads)
			}
			raw, err := json.Marshal(item)
			var fields map[string]string
			if err != nil || json.Unmarshal(raw, &fields) != nil || len(fields) != 5 || fields["sql"] != body ||
				fields["display_name"] != item.DisplayName || fields["ref"] != ref || fields["updated_at"] != updated || fields["reason"] != tc.reason {
				t.Fatal("unexpected detail fields")
			}
		})
	}
}

func TestOfflineFavoriteContentIsolation(t *testing.T) {
	ref := strings.Repeat("a", 64)
	db, mock := favoriteFixture(t)
	for _, bad := range []string{"", ref[:8], strings.Repeat("z", 64), ref + "0"} {
		if _, err := db.ReadUnavailableFavorite(context.Background(), testFavoriteOwner, bad, "t"); !errors.Is(err, ErrFavoriteRequest) {
			t.Fatal(err)
		}
	}
	for _, role := range []string{"user", "admin", "operator", "dba"} {
		owner := testFavoriteOwner
		owner.Role = role
		for _, n := range []int{0, 2} {
			mock.run = func(q string, args []driver.NamedValue) (driver.Rows, error) {
				if args[0].Value != "T" || args[1].Value != "U" || strings.Contains(q, "f.username") || strings.Contains(q, " OR ") {
					t.Fatal(q, args)
				}
				row := []driver.Value{"other", "db", "private", "secret", "other SQL"}
				rows := favoriteRows{row, row}[:n]
				return &rows, nil
			}
			item, err := db.ReadUnavailableFavorite(context.Background(), owner, ref, "t")
			if !errors.Is(err, sql.ErrNoRows) || item != (UnavailableFavoriteDetail{}) {
				t.Fatal(err)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := db.ReadUnavailableFavorite(ctx, testFavoriteOwner, ref, "t"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := db.ReadUnavailableFavorite(context.Background(), FavoriteOwner{}, ref, "t"); !errors.Is(err, ErrFavoriteTarget) {
		t.Fatal(err)
	}
	if mock.commits != 0 || mock.locks != 0 {
		t.Fatal("unexpected commit or write lock")
	}
}

func TestOfflineFavoriteUnavailableOwner(t *testing.T) {
	for _, role := range []string{"user", "admin", "operator", "dba"} {
		t.Run(role, func(t *testing.T) {
			db, mock := favoriteFixture(t)
			owner := testFavoriteOwner
			owner.Role = role
			calls := 0
			mock.run = func(q string, args []driver.NamedValue) (driver.Rows, error) {
				calls++
				if !strings.Contains(q, db.rewrite("LEFT"+favoriteJoin)) || !strings.Contains(q, favoriteUnavailable) ||
					args[1].Value != "T" || args[2].Value != "U" || args[3].Value != "alice" {
					t.Fatal(q, args)
				}
				if strings.Contains(q, "count(*)") {
					return &favoriteRows{{int64(0), int64(1), int64(0)}}, nil
				}
				return &favoriteRows{{strings.Repeat("a", 64), "private-db", "updated", "revoked", "private-db"}}, nil
			}
			for _, include := range []bool{false, true} {
				calls = 0
				got, err := db.SearchQueryFavorites(context.Background(), owner, FavoriteSearch{Mode: "summary", IncludeUnavailable: include})
				if err != nil || got.Counts.Unavailable != 1 {
					t.Fatal(got, err)
				}
				if !include {
					if calls != 1 || len(got.UnavailableItems) != 0 {
						t.Fatal("old client fetched names")
					}
				} else if calls != 2 || len(got.UnavailableItems) != 1 || got.UnavailableItems[0].DisplayName != "收藏 #aaaaaaaa" {
					t.Fatal("unmasked or missing summary")
				}
			}
		})
	}
}

func TestOfflineFavoriteUnavailableIsolation(t *testing.T) {
	db, mock := favoriteFixture(t)
	cursor := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for _, req := range []FavoriteSearch{
		{Mode: "unavailable"}, {Mode: "unavailable", Cursor: cursor(`{"ID":"secret"}`)},
		{Mode: "unavailable", Cursor: cursor(`{"Ref":"invalid"}`)},
		{Mode: "page", Cursor: cursor(`{"Ref":"invalid"}`)},
	} {
		if _, err := db.SearchQueryFavorites(context.Background(), testFavoriteOwner, req); !errors.Is(err, ErrFavoriteRequest) {
			t.Fatal(err)
		}
	}
	mock.run = func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.HasPrefix(q, "SELECT f.database_id") {
			return &favoriteRows{{"revoked"}}, nil
		}
		if !strings.Contains(q, "AND f.id=") || strings.Contains(q, "LEFT JOIN") {
			t.Fatal(q)
		}
		return &favoriteRows{}, nil
	}
	if _, err := db.SearchQueryFavorites(context.Background(), testFavoriteOwner, FavoriteSearch{Mode: "detail", ID: "restricted"}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	for _, op := range []string{"delete", "rename", "update"} {
		if _, err := db.WriteQueryFavorite(context.Background(), testFavoriteOwner, FavoriteWrite{Operation: op, ID: "restricted"}); !errors.Is(err, ErrFavoriteTarget) {
			t.Fatal(err)
		}
	}
	if mock.commits != 0 {
		t.Fatal("unexpected commit")
	}
}
