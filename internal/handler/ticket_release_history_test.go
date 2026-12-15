package handler

import (
	"testing"

	"auto-dba/internal/store"
)

func TestHistoricalExecTargetsUsesEnvThenIDC(t *testing.T) {
	raw := `{
		"records": [
			{"instance_id":"sg","instance_name":"sg-prod-common","host":"sg.db","db":"db_booking","status":"success"},
			{"instance_id":"eu","instance_name":"eu-pg-common","host":"eu.db","db":"db_booking","status":"success"},
			{"instance_id":"bad","db":"db_booking","status":"failed"}
		]
	}`
	insts := map[string]*store.Instance{
		"sg": {ID: "sg", Name: "sg-prod-common", IDC: "siliconvalley"},
		"eu": {ID: "eu", Name: "eu-pg-common", IDC: "frankfurt"},
	}
	got := historicalExecTargets(raw, insts, func(instanceID, host string) string {
		if instanceID == "sg" && host == "sg.db" {
			return "singapore"
		}
		return ""
	})
	if len(got) != 2 {
		t.Fatalf("targets=%d, want 2 success groups", len(got))
	}
	if got[0].InstName != "singapore" || got[0].DBName != "db_booking" {
		t.Fatalf("first=%+v", got[0])
	}
	if got[1].InstName != "frankfurt" || got[1].DBName != "db_booking" {
		t.Fatalf("second=%+v", got[1])
	}
	rows := historicalReleaseDBs(got)
	for _, row := range rows {
		if row.Landed || !row.Historical {
			t.Fatalf("landed flag=%+v", row)
		}
	}
}

func TestHistoricalExecTargetsEmpty(t *testing.T) {
	if historicalExecTargets("", nil, nil) != nil {
		t.Fatal("empty result should be nil")
	}
	raw := `{"records":[{"instance_id":"a","db":"db","status":"failed"}]}`
	if len(historicalExecTargets(raw, nil, nil)) != 0 {
		t.Fatal("failed-only result should be empty")
	}
}
