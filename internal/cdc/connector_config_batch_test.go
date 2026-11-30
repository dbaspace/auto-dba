package cdc

import "testing"

func TestPatchConnectorConfigSetKeepsOtherKeys(t *testing.T) {
	cfg := map[string]string{"database.hostname": "pg.a", "heartbeat.interval.ms": "1000"}
	next, changed := PatchConnectorConfig(cfg, "set", []BatchConfigItem{{Key: "heartbeat.interval.ms", Value: "5000"}})
	if !changed {
		t.Fatal("value differs, should change")
	}
	if next["database.hostname"] != "pg.a" || next["heartbeat.interval.ms"] != "5000" {
		t.Fatalf("patched=%v", next)
	}
	if cfg["heartbeat.interval.ms"] != "1000" {
		t.Fatal("input map should stay unchanged")
	}
}

func TestPatchConnectorConfigSetSkipsSameValue(t *testing.T) {
	a := map[string]string{"snapshot.mode": "never"}
	b := map[string]string{"snapshot.mode": "initial"}
	items := []BatchConfigItem{{Key: "snapshot.mode", Value: "never"}}
	if _, changed := PatchConnectorConfig(a, "set", items); changed {
		t.Fatal("same value should not change")
	}
	if _, changed := PatchConnectorConfig(b, "set", items); !changed {
		t.Fatal("different value should change")
	}
	if BatchConfigAlreadyDone([]map[string]string{a}, "set", items) != true {
		t.Fatal("task already at target should skip the ticket")
	}
	if BatchConfigAlreadyDone([]map[string]string{a, b}, "set", items) {
		t.Fatal("one connector still differs, task should be submitted")
	}
}

func TestPatchConnectorConfigDeleteAllowsDifferentValues(t *testing.T) {
	a := map[string]string{"transforms": "route", "database.dbname": "db_1"}
	b := map[string]string{"transforms": "unwrap", "database.dbname": "db_2"}
	items := []BatchConfigItem{{Key: "transforms"}}
	na, ca := PatchConnectorConfig(a, "delete", items)
	nb, cb := PatchConnectorConfig(b, "delete", items)
	if !ca || !cb {
		t.Fatal("different values of the same key should both be deleted")
	}
	if _, ok := na["transforms"]; ok || na["database.dbname"] != "db_1" {
		t.Fatalf("a=%v", na)
	}
	if _, ok := nb["transforms"]; ok || nb["database.dbname"] != "db_2" {
		t.Fatalf("b=%v", nb)
	}
	missing := map[string]string{"database.dbname": "db_3"}
	if !BatchConfigAlreadyDone([]map[string]string{missing}, "delete", items) {
		t.Fatal("task without the key should be skipped")
	}
	if BatchConfigAlreadyDone([]map[string]string{a, missing}, "delete", items) {
		t.Fatal("task that still has the key should be submitted")
	}
}

func TestValidateBatchConfigItemsRejectsPrivateKey(t *testing.T) {
	err := ValidateBatchConfigItems("set", []BatchConfigItem{{Key: "database.hostname", Value: "pg.x"}})
	if err == nil {
		t.Fatal("private key should be rejected")
	}
	err = ValidateBatchConfigItems("delete", []BatchConfigItem{{Key: "table.include.list"}})
	if err == nil {
		t.Fatal("private key delete should be rejected")
	}
	if err := ValidateBatchConfigItems("set", []BatchConfigItem{{Key: "heartbeat.interval.ms", Value: "1000"}}); err != nil {
		t.Fatal(err)
	}
}

func TestParseBatchConfigPatchRoundTrip(t *testing.T) {
	desc := `-- auto-dba-cdc:{"config_patch_op":"delete","config_patch_items":[{"key":"transforms","value":""}]}`
	op, items, err := ParseBatchConfigPatch(desc)
	if err != nil {
		t.Fatal(err)
	}
	if op != "delete" || len(items) != 1 || items[0].Key != "transforms" {
		t.Fatalf("op=%s items=%v", op, items)
	}
}
