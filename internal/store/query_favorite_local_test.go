package store

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestOfflineFavoriteLocalCheck(t *testing.T) {
	d, m := favoriteFixture(t)
	ctx := context.Background()
	for _, ids := range [][]string{nil, {" "}, {strings.Repeat("x", 129)}, {"a\x00"}, make([]string, 201)} {
		if _, err := d.CheckLocalFavorites(ctx, testFavoriteOwner, ids); !errors.Is(err, ErrFavoriteRequest) {
			t.Fatal(ids, err)
		}
	}
	copyID := localFavoriteID(testFavoriteOwner, "other")
	for _, owner := range []FavoriteOwner{{UserID: "U2", TenantID: "T"}, {UserID: "U", TenantID: "T2"}} {
		if localFavoriteID(owner, "other") == copyID {
			t.Fatal("copy IDs not scoped")
		}
	}
	m.catalogErr = errors.New("check must not load the catalog")
	m.run = func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if !strings.HasPrefix(q, "SELECT f.id FROM tbl_query_favorites") || strings.Contains(q, "LIMIT") ||
			strings.Contains(q, "sql_text") || len(args) != 5 || args[0].Value != "T" || args[1].Value != "U" ||
			args[2].Value != "alice" || args[3].Value != "2025" {
			t.Fatal(q, args)
		}
		var keys []string
		if err := json.Unmarshal([]byte(args[4].Value.(string)), &keys); err != nil || len(keys) != 6 || keys[3] != copyID {
			t.Fatal(err, keys)
		}
		return &favoriteRows{{"saved"}, {copyID}}, nil
	}
	found, err := d.CheckLocalFavorites(ctx, testFavoriteOwner, []string{"saved", "other", "lost"})
	if err != nil || !reflect.DeepEqual(found, []string{"saved", "other"}) || m.locks != 0 || m.commits != 1 {
		t.Fatal(found, err)
	}
}

func TestOfflineFavoriteLocalSave(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"create", nil}, {"same name", ErrFavoriteName}, {"original", ErrFavoriteConflict}, {"retry", ErrFavoriteConflict},
		{"permissions", ErrFavoriteTarget}, {"environment", ErrFavoriteTarget}, {"database", ErrFavoriteTarget},
		{"missing env", ErrFavoriteRequest}, {"override", ErrFavoriteRequest}, {"failed check", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, m := favoriteFixture(t)
			w := FavoriteWrite{Name: "mine", DatabaseID: "A", DBName: "db", Env: "sea", SQL: "  mock text\n"}
			switch tc.name {
			case "permissions":
				w.DatabaseID = "private"
			case "environment":
				w.Env = "other"
			case "database":
				w.DBName = "other"
			case "missing env":
				w.Env = ""
			case "override":
				w.Operation = "save"
			}
			id := localFavoriteID(testFavoriteOwner, "source")
			inserted := false
			m.run = func(q string, args []driver.NamedValue) (driver.Rows, error) {
				if m.locks != 1 {
					t.Fatal("missing user lock")
				}
				switch {
				case strings.Contains(q, "jsonb_array_elements_text"):
					switch tc.name {
					case "original":
						return &favoriteRows{{"source"}}, nil
					case "retry":
						return &favoriteRows{{id}}, nil
					case "failed check":
						return nil, context.Canceled
					}
				case strings.Contains(q, "btrim(f.name"):
					if tc.name == "same name" {
						return &favoriteRows{{"different"}}, nil
					}
				case strings.HasPrefix(q, "INSERT"):
					if args[0].Value != id || args[1].Value != "T" || args[2].Value != "U" ||
						args[8].Value != w.SQL || strings.Contains(q, "UPDATE") {
						t.Fatal(q, args)
					}
					inserted = true
					return &favoriteRows{{"42"}}, nil
				default:
					t.Fatal(q)
				}
				return &favoriteRows{}, nil
			}
			item, err := d.SaveLocalFavorite(context.Background(), testFavoriteOwner, "source", w)
			if !errors.Is(err, tc.want) || inserted != (tc.want == nil) ||
				err == nil && (item.ID != id || item.Version != "42" || item.SQL != w.SQL || m.commits != 1) ||
				err != nil && m.commits != 0 {
				t.Fatal(err, item, inserted)
			}
		})
	}
}
