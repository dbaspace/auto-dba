package config

import (
	"gopkg.in/yaml.v3"
	"slices"
	"testing"
)

func TestOfflineDDLReferenceReload(t *testing.T) {
	var old, next Config
	if err := yaml.Unmarshal([]byte(`ticket:
  ddl_test_references:
    - test_tenant_id: B
      test_database_id: X
      production_tenant_id: A
      production_database_ids: [Y01, Z01]`), &next); err != nil {
		t.Fatal(err)
	}
	diff := DiffConfig(&old, &next)
	if !diff.Any() || !slices.Equal(diff.Sections(), []string{"ticket"}) || len(next.Ticket.DDLTestReferences) != 1 || !slices.Equal(next.Ticket.DDLTestReferences[0].ProductionDatabaseIDs, []string{"Y01", "Z01"}) {
		t.Fatal(diff)
	}
	ApplyInPlace(&old, &next)
	if !DiffConfig(&old, &Config{}).Any() {
		t.Fatal("removing last grant did not trigger reload")
	}
}
