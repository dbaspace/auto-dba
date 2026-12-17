package alert

import (
	"auto-dba/internal/store"
	"testing"
)

func TestMaintenanceMuteOnlyScrapeDown(t *testing.T) {
	endpoints := map[maintenanceEndpoint]bool{{"t", "sr", "a:8030"}: true}
	labels := map[string]string{"job": "sr", "instance": "a:8030", "app": "fe-StarRocks"}
	r := store.AlertRule{TenantID: "t", Expr: `up{job="sr"} == 0`}
	if !muteMaintainedFE(endpoints, r, labels) {
		t.Fatal("expected silence")
	}
	for _, expr := range []string{"sum(up) < 2", "starrocks_fe_alive == 0", "up == 0 or quorum == 0"} {
		r.Expr = expr
		if muteMaintainedFE(endpoints, r, labels) {
			t.Fatal(expr)
		}
	}
	r.Expr = "up == 0"
	for k, v := range labels {
		labels[k] = "other"
		if muteMaintainedFE(endpoints, r, labels) {
			t.Fatal(k)
		}
		labels[k] = v
	}
	r.TenantID = "other"
	if muteMaintainedFE(endpoints, r, labels) {
		t.Fatal("tenant")
	}
}
