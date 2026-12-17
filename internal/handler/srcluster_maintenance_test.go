package handler

import (
	"auto-dba/internal/store"
	"testing"
)

func TestSrMaintenanceApproval(t *testing.T) {
	if !validSrClusterTicketAction(store.SrMaintenanceEnter) || validSrClusterTicketAction(store.SrMaintenanceEnd) {
		t.Fatal("维护审批入口错误")
	}
	for _, tc := range []struct {
		minutes   float64
		confirmed bool
		reason    string
		ok        bool
	}{
		{120, true, "更换磁盘", true}, {0, true, "a", false}, {1.5, true, "a", false}, {1441, true, "a", false}, {60, false, "a", false}, {30, true, "  ", false},
	} {
		_, err := maintenanceInput(map[string]any{"minutes": tc.minutes, "confirmed": tc.confirmed}, tc.reason)
		if (err == nil) != tc.ok {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}
