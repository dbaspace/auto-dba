package handler

import (
	"testing"
	"time"

	"auto-dba/internal/store"
)

func TestBrowserQueryDeadlineUsesDatabase(t *testing.T) {
	stmt, wait, ok := browserQueryDeadline(&store.Database{}, "mysql")
	if !ok || stmt != 5*time.Second || wait != 10*time.Second {
		t.Fatalf("default mysql stmt=%s wait=%s ok=%v", stmt, wait, ok)
	}
	stmt, wait, ok = browserQueryDeadline(&store.Database{QueryTimeoutSec: 45}, "postgres")
	if !ok || stmt != 45*time.Second || wait != 50*time.Second {
		t.Fatalf("45s stmt=%s wait=%s ok=%v", stmt, wait, ok)
	}
	stmt, _, ok = browserQueryDeadline(&store.Database{QueryTimeoutSec: 300}, "clickhouse")
	if !ok || stmt != 120*time.Second {
		t.Fatalf("cap stmt=%s ok=%v", stmt, ok)
	}
	for _, engine := range []string{"starrocks", "oceanbase", "tidb", "cockroachdb"} {
		if _, _, ok := browserQueryDeadline(&store.Database{QueryTimeoutSec: 8}, engine); !ok {
			t.Fatalf("%s should use database timeout", engine)
		}
	}
	_, wait, ok = browserQueryDeadline(&store.Database{QueryTimeoutSec: 8}, "mongodb")
	if ok || wait != 25*time.Second {
		t.Fatalf("mongodb wait=%s ok=%v", wait, ok)
	}
	_, wait, ok = browserQueryDeadline(&store.Database{QueryTimeoutSec: 8}, "elasticsearch")
	if ok || wait != 25*time.Second {
		t.Fatalf("es wait=%s ok=%v", wait, ok)
	}
}

func TestPATTimeoutIgnoresDatabaseDefault(t *testing.T) {
	if got := (&store.ClientAccessGrant{}).EffectiveQueryTimeout(); got != 18*time.Second {
		t.Fatalf("pat default %s", got)
	}
	if got := (&store.Database{}).EffectiveQueryTimeout(); got != 5*time.Second {
		t.Fatalf("database default %s", got)
	}
}
