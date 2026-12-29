package config

import (
	"slices"
	"testing"
)

func TestHostLogConfiguration(t *testing.T) {
	var old Config
	next := old
	next.HostLogs.PolicyFile = "/approved/policy.json"
	for _, diff := range []ReloadDiff{DiffConfig(&old, &next), DiffConfig(&next, &old)} {
		if !diff.Any() || !diff.HostLogs || !slices.Equal(diff.Sections(), []string{"host_logs"}) {
			t.Fatal(diff)
		}
	}
	if DiffConfig(&old, &Config{}).Any() {
		t.Fatal("old config")
	}
}
