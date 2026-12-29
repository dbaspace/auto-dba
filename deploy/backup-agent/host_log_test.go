package main

import (
	"auto-dba/internal/hostlog"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestHostLogLegacyAgent(t *testing.T) {
	mux := legacyMux()
	for _, path := range []string{hostlog.AgentRoute, "/v1/backup/logical", "/v1/backup/redis-rdb", "/v1/ha/env-check"} {
		_, pattern := mux.Handler(httptest.NewRequest("POST", path, nil))
		if (pattern == "") != (path == hostlog.AgentRoute) {
			t.Fatal(path)
		}
	}
	enabled := normalizeGroups([]string{"backup", "rdb", "ha", "host_log"})
	if !slices.Equal(enabled, []string{"backup", "rdb", "ha"}) {
		t.Fatal(enabled)
	}
	p := map[string]bool{"logical_pg": true, "logical_mysql": true, "redis_rdb": true, "ha_mha": true, "ha_pg_autofailover": true, "ha_repmgr": true}
	if buildCapReport(enabled, p)["ok"] != true {
		t.Fatal("legacy agent")
	}
	for key := range p {
		p[key] = false
		if buildCapReport(enabled, p)["ok"] != false {
			t.Fatal("missing", key)
		}
		p[key] = true
	}
}
