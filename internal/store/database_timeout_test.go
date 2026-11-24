package store

import (
	"strings"
	"testing"
	"time"
)

func TestDatabaseQueryTimeoutEffective(t *testing.T) {
	if got := (*Database)(nil).EffectiveQueryTimeout(); got != 5*time.Second {
		t.Fatalf("nil %s", got)
	}
	if got := (&Database{}).EffectiveQueryTimeout(); got != 5*time.Second {
		t.Fatalf("zero %s", got)
	}
	if got := (&Database{QueryTimeoutSec: 30}).EffectiveQueryTimeout(); got != 30*time.Second {
		t.Fatalf("30s -> %s", got)
	}
	if got := (&Database{QueryTimeoutSec: 300}).EffectiveQueryTimeout(); got != 120*time.Second {
		t.Fatalf("300s -> %s", got)
	}
	if err := validateDatabaseQueryTimeout(-1); err == nil {
		t.Fatal("negative should fail")
	}
	if err := validateDatabaseQueryTimeout(0); err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseQueryTimeoutSurvivesFieldEdit(t *testing.T) {
	db := &Database{QueryTimeoutSec: 30, Tags: []string{"alias=pay"}, Approvers: []string{"admin"}, AccessUsers: []string{"alice"}}
	db.Tags = append([]string{}, db.Tags...)
	db.Tags = append(db.Tags, "idc=prod")
	db.Approvers = append(db.Approvers, "dba")
	db.AccessUsers = append(db.AccessUsers, "bob")
	if db.QueryTimeoutSec != 30 {
		t.Fatalf("timeout dropped: %d", db.QueryTimeoutSec)
	}
	if got := db.EffectiveQueryTimeout(); got != 30*time.Second {
		t.Fatalf("effective %s", got)
	}
}

func TestDatabaseTimeoutColumnInWrites(t *testing.T) {
	if !strings.Contains(databaseCols, "query_timeout_sec") || !strings.Contains(databaseInsertCols, "query_timeout_sec") {
		t.Fatal("query_timeout_sec missing from database columns")
	}
}
