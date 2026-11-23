package cdc

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSplitAddTableMapsForProvisionReusesParentTarget(t *testing.T) {
	parent := []TableMapping{
		{SourceTables: []string{"t_0", "t_1"}, TargetTable: "t", IsShardGroup: true},
	}
	add := []TableMapping{
		{SourceTables: []string{"t_2"}, TargetTable: "t", IsShardGroup: true},
		{SourceTables: []string{"orders"}, TargetTable: "orders"},
	}
	need, reused := splitAddTableMapsForProvision(add, parent, nil)
	if len(reused) != 1 || reused[0] != "t" {
		t.Fatalf("reused=%v", reused)
	}
	if len(need) != 1 || need[0].TargetTable != "orders" {
		t.Fatalf("need=%v", need)
	}
}

func TestSplitAddTableMapsForProvisionPlainTables(t *testing.T) {
	need, reused := splitAddTableMapsForProvision(nil, nil, []string{"a", "b"})
	if len(reused) != 0 || len(need) != 2 {
		t.Fatalf("need=%d reused=%d", len(need), len(reused))
	}
}

func TestReusedTargetNeedsProvisionWhenMissing(t *testing.T) {
	if !reusedTargetNeedsProvision(false, PipelineRoutineLoad{State: "RUNNING", Source: RLSourceDiscovered}) {
		t.Fatal("missing table should provision")
	}
	if !reusedTargetNeedsProvision(true, PipelineRoutineLoad{State: "NOT_FOUND", Source: RLSourceMissing}) {
		t.Fatal("missing routine load should provision")
	}
	if reusedTargetNeedsProvision(true, PipelineRoutineLoad{State: "RUNNING", Source: RLSourceDiscovered}) {
		t.Fatal("existing table and routine load should reuse")
	}
}

func TestDropMergedSingleTableOverrides(t *testing.T) {
	extra := map[string]string{
		"sql_overrides": `{"tbl_doc_material_pricing_0":{"create_table_sql":"CREATE TABLE stale UNIQUE KEY(` + "`id`" + `)"},"tbl_doc_material_pricing":{"create_table_sql":"KEEP"}}`,
	}
	n := dropMergedSingleTableOverrides(extra, []string{"tbl_doc_material_pricing_0 -> tbl_doc_material_pricing"})
	if n != 1 {
		t.Fatalf("dropped=%d", n)
	}
	if strings.Contains(extra["sql_overrides"], "tbl_doc_material_pricing_0") {
		t.Fatalf("stale override kept: %s", extra["sql_overrides"])
	}
	if !strings.Contains(extra["sql_overrides"], "KEEP") {
		t.Fatalf("group override dropped: %s", extra["sql_overrides"])
	}
}

func TestLockConnectBaseSerializes(t *testing.T) {
	var mu sync.Mutex
	cur, max := 0, 0
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := lockConnectBase("http://127.0.0.1:18083")
			defer unlock()
			mu.Lock()
			cur++
			if cur > max {
				max = cur
			}
			mu.Unlock()
			time.Sleep(15 * time.Millisecond)
			mu.Lock()
			cur--
			mu.Unlock()
		}()
	}
	wg.Wait()
	if max != 1 {
		t.Fatalf("max concurrent=%d", max)
	}
}
