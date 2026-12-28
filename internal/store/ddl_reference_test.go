package store

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestOfflineDDLReferenceBatch(t *testing.T) {
	for _, service := range []bool{false, true} {
		f := ReferenceFilter{Tenant: "A", Engine: "postgres", Names: []string{"name'quoted"}, Source: "B", Database: "X"}
		services := "[]"
		if service {
			f.Services = []string{"s", "s2"}
			services = `["s","s2"]`
		}
		queries := 0
		db := mockTicketStore(t, true, func(query string, args []driver.NamedValue) (driver.Rows, error) {
			queries++
			if strings.Contains(query, f.Names[0]) || strings.Contains(query, "LIMIT 1000") {
				t.Fatal("interpolated names or age cutoff")
			}
			switch queries {
			case 1:
				if len(args) != 14 || args[0].Value != services || args[1].Value != BizServiceActive || args[2].Value != ResourceTypeBizService || args[4].Value != TenantStatusActive || args[5].Value != "A" || args[6].Value != TenantStatusActive || args[7].Value != "postgres" || args[8].Value != `["name'quoted"]` || args[11].Value != "B" || args[12].Value != "B" || args[13].Value != "X" {
					t.Fatalf("registration parameters: %v", args)
				}
				for _, required := range []string{"i.tenant_id=d.tenant_id", "d.tenant_id<>dest.id", "s.tenant_id=g.from_tenant_id", "p.tenant=t.id", "p.tenant=dest.id", "g.expires_at>", "ddl_require_service", "strict_mode", "a.tenant_id=d.tenant_id", "d.id=$14"} {
					if !strings.Contains(query, required) {
						t.Fatal("missing scope guard", required)
					}
				}
				return &ticketRows{9, [][]driver.Value{{"B", "X", "i", f.Names[0], "env", "test", true, "L", services}}}, nil
			case 2:
				if len(args) != 3 || args[1].Value != "ticket" || args[2].Value != "ticket" || !strings.Contains(query, "t.tenant_id=k.tenant AND t.database_id=k.db") || !strings.Contains(query, "t.status='executed'") || !strings.Contains(query, "v.sql_content=t.sql_content") || !strings.Contains(query, "r.tenant_id=t.tenant_id") {
					t.Fatal(query, args)
				}
				var keys []ReferenceKey
				if json.Unmarshal([]byte(args[0].Value.(string)), &keys) != nil || !slices.Equal(keys, []ReferenceKey{{"B", "X"}, {"C", "Y"}}) {
					t.Fatal("source pairs", args)
				}
				return &ticketRows{15, [][]driver.Value{{"B", "X", "ticket", "T123", "i", f.Names[0], "sql", "", int64(2), "b", "s", "date", "", int64(4), "new"}}}, nil
			default:
				t.Fatal("unexpected per-registration query")
				return nil, nil
			}
		})
		got, err := db.ReferenceDatabases(t.Context(), f)
		if err != nil || len(got) != 1 || got[0].ID != "X" || got[0].Tenant != "B" || !got[0].Known || !slices.Equal(got[0].Services, f.Services) {
			t.Fatal(got, err)
		}
		visited := 0
		err = db.VisitReferenceBatch(t.Context(), []ReferenceKey{{"B", "X"}, {"C", "Y"}}, "ticket", func(r ReleaseDDL, at, trace string) {
			visited++
			if r.EffectiveServices() != "new" || r.BizServiceID != "s" || r.Correction.Seq != 4 || r.Status != StatusExecuted || r.TenantID != "B" || r.DatabaseID != "X" || r.CurrentVersionNo != 2 || r.Submitter != "b" || at != "date" || trace != "" {
				t.Fatal(r, at, trace)
			}
		})
		if err != nil || visited != 1 {
			t.Fatal(err, visited)
		}
		if err := db.VisitReferenceTests(t.Context(), "", "X", "", nil); !errors.Is(err, ErrChangeConflict) {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := db.ReferenceDatabases(ctx, f); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err := db.VisitReferenceTests(ctx, "B", "X", "", nil); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if queries != 2 {
			t.Fatal("unexpected reads", queries)
		}
	}
}
