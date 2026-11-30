package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"auto-dba/internal/cdc"
	"auto-dba/internal/store"
)

func TestBatchConfigIssueSummaryListsEachTask(t *testing.T) {
	summary := batchConfigIssueSummary("set", []cdc.BatchConfigItem{{
		Key: "heartbeat.interval.ms", Value: "1000",
	}}, []batchConfigTaskView{{Name: "rt_a"}, {Name: "rt_b"}})
	if !strings.Contains(summary, "heartbeat.interval.ms = 1000") ||
		!strings.Contains(summary, "- rt_a") ||
		!strings.Contains(summary, "- rt_b") ||
		!strings.Contains(summary, "按单个任务执行") {
		t.Fatalf("summary=%s", summary)
	}
}

func TestBatchConfigPreviewSubmitViewsAreExported(t *testing.T) {
	views := batchConfigSubmitViews([]classifiedParent{{
		view: batchConfigTaskView{
			ID:   "1",
			Name: "rt_test_db_order_master_000",
			Current: []batchConfigCur{{
				Connector: "c1",
				Key:       "column.exclude.list",
				Value:     "（无此 key）",
			}},
		},
	}})
	raw, err := json.Marshal(map[string]any{"submit": views})
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "{}") || !strings.Contains(text, "rt_test_db_order_master_000") || !strings.Contains(text, "column.exclude.list") {
		t.Fatalf("submit json=%s", text)
	}
}

func TestBatchConfigEditableKeysSkipsPrivateAndListsValues(t *testing.T) {
	a := &store.CDCTask{
		ID:          "a",
		Name:        "任务A",
		Description: `-- auto-dba-cdc:{"debezium_config":"{\"heartbeat.interval.ms\":\"1000\",\"snapshot.mode\":\"never\",\"database.hostname\":\"pg.a\",\"database.password\":\"secret\"}"}`,
	}
	b := &store.CDCTask{
		ID:          "b",
		Name:        "任务B",
		Description: `-- auto-dba-cdc:{"debezium_config":"{\"heartbeat.interval.ms\":\"5000\",\"snapshot.mode\":\"never\",\"api.password\":\"hide-me\"}"}`,
	}
	keys := batchConfigEditableKeys([]*store.CDCTask{a, b})
	if len(keys) != 3 {
		t.Fatalf("keys=%+v", keys)
	}
	if keys[0].Key != "api.password" || keys[1].Key != "heartbeat.interval.ms" || keys[2].Key != "snapshot.mode" {
		t.Fatalf("order=%s %s %s", keys[0].Key, keys[1].Key, keys[2].Key)
	}
	if keys[0].Tasks[0].Value != "（无此 key）" || keys[0].Tasks[1].Value != "********" {
		t.Fatalf("password values=%+v", keys[0].Tasks)
	}
	if keys[1].Tasks[0].Value != "1000" || keys[1].Tasks[1].Value != "5000" || keys[1].Tasks[0].Name != "任务A" {
		t.Fatalf("heartbeat=%+v", keys[1].Tasks)
	}
	if keys[2].Tasks[0].Value != "never" || keys[2].Tasks[1].Value != "never" {
		t.Fatalf("snapshot=%+v", keys[2].Tasks)
	}
	for _, row := range keys {
		if row.Key == "database.hostname" || row.Key == "database.password" {
			t.Fatalf("private key listed: %s", row.Key)
		}
	}
}
