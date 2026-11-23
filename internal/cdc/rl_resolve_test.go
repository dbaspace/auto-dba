package cdc

import (
	"strings"
	"testing"

	"auto-dba/internal/store"
)

func TestResolveRoutineLoadFromJobsOrder(t *testing.T) {
	spec := RoutineLoadSpec{TaskType: "init", Env: "prod", SourceDB: "db_a", TopicPrefix: "prod_db_a"}
	derived := spec.DerivedName("tbl_x")
	jobs := []TargetRoutineLoad{
		{Name: derived, Table: "tbl_x", State: "RUNNING"},
		{Name: "rl_custom_x", Table: "tbl_x", State: "PAUSED"},
		{Name: "hub_rl_y", Table: "tbl_y", State: "RUNNING"},
		{Name: "old_z", Table: "tbl_z", State: "CANCELLED", Reason: "too many errors"},
	}

	if got := ResolveRoutineLoadFromJobs(jobs, spec, "tbl_x"); got.Name != derived || got.Source != RLSourceDerived || got.State != "RUNNING" {
		t.Fatalf("derived: %+v", got)
	}
	spec.Bindings = map[string]string{"tbl_x": "rl_custom_x"}
	if got := ResolveRoutineLoadFromJobs(jobs, spec, "tbl_x"); got.Name != "rl_custom_x" || got.Source != RLSourceBound || got.State != "PAUSED" {
		t.Fatalf("bound: %+v", got)
	}
	if got := ResolveRoutineLoadFromJobs(jobs, spec, "tbl_y"); got.Name != "hub_rl_y" || got.Source != RLSourceDiscovered {
		t.Fatalf("discovered: %+v", got)
	}
	got := ResolveRoutineLoadFromJobs(jobs, spec, "tbl_z")
	if got.State != "NOT_FOUND" || got.Source != RLSourceMissing || !strings.Contains(got.Reason, "old_z") {
		t.Fatalf("stopped only: %+v", got)
	}
	spec.Bindings = map[string]string{"tbl_y": "gone"}
	if got := ResolveRoutineLoadFromJobs(jobs, spec, "tbl_y"); got.Name != "hub_rl_y" || got.Source != RLSourceDiscovered || got.Bound != "gone" || !strings.Contains(got.Reason, "gone") {
		t.Fatalf("bound missing falls through: %+v", got)
	}
}

func TestResolveRoutineLoadAmbiguous(t *testing.T) {
	spec := RoutineLoadSpec{TaskType: "init", Env: "prod", SourceDB: "db_a"}
	jobs := []TargetRoutineLoad{
		{Name: "a1", Table: "tbl_x", State: "RUNNING", Topics: []string{"p1.public.tbl_x"}},
		{Name: "a2", Table: "tbl_x", State: "RUNNING", Topics: []string{"p2.public.tbl_x"}},
	}
	got := ResolveRoutineLoadFromJobs(jobs, spec, "tbl_x")
	if got.Source != RLSourceAmbiguous || len(got.Candidates) != 2 {
		t.Fatalf("ambiguous: %+v", got)
	}
	spec.Topics = map[string][]string{"tbl_x": {"p2.public.tbl_x"}}
	if got := ResolveRoutineLoadFromJobs(jobs, spec, "tbl_x"); got.Name != "a2" || got.Source != RLSourceDiscovered {
		t.Fatalf("topic pick: %+v", got)
	}
	jobs[1].Topics = nil
	jobs[1].State = "PAUSED"
	spec.Topics = nil
	if got := ResolveRoutineLoadFromJobs(jobs, spec, "tbl_x"); got.Name != "a1" {
		t.Fatalf("running preferred: %+v", got)
	}
}

func TestResolveRoutineLoadLegacyName(t *testing.T) {
	spec := RoutineLoadSpec{TaskType: "init", Env: "prod", SourceDB: "db_a"}
	jobs := []TargetRoutineLoad{
		{Name: "rl_tbl_x", Table: "other", State: "RUNNING"},
	}
	if got := ResolveRoutineLoadFromJobs(jobs, spec, "tbl_x"); got.Name != "rl_tbl_x" || got.Source != RLSourceDerived {
		t.Fatalf("legacy probe name: %+v", got)
	}
}

func TestNewRoutineLoadSpecBindings(t *testing.T) {
	extra := map[string]string{
		"env": "prod", "topic_prefix": "prod_db_a",
		"mappings":           `[{"source_tables":["tbl_x"],"target_table":"tbl_x","routine_load_name":"rl_m"}]`,
		"routine_load_names": `{"tbl_y":"rl_y"}`,
	}
	root := map[string]string{"routine_load_names": `{"tbl_x":"rl_root","tbl_z":"rl_z"}`}
	spec := NewRoutineLoadSpec(&store.CDCTask{TaskType: "add_table", SourceDB: "db_a"}, extra, root)
	if spec.Bindings["tbl_x"] != "rl_m" || spec.Bindings["tbl_y"] != "rl_y" || spec.Bindings["tbl_z"] != "rl_z" {
		t.Fatalf("bindings: %+v", spec.Bindings)
	}
	if len(spec.Topics["tbl_x"]) != 1 || spec.Topics["tbl_x"][0] != "prod_db_a.public.tbl_x" {
		t.Fatalf("topics: %+v", spec.Topics)
	}
	if spec.DerivedName("tbl_x") != "rl_tbl_x" {
		t.Fatalf("derived: %s", spec.DerivedName("tbl_x"))
	}
}

func TestSetRoutineLoadBinding(t *testing.T) {
	extra := map[string]string{
		"mappings": `[{"source_tables":["tbl_x"],"target_table":"tbl_x","extra_key":1}]`,
	}
	fields, err := SetRoutineLoadBinding(extra, "tbl_x", "rl_new")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fields["mappings"], `"routine_load_name":"rl_new"`) || !strings.Contains(fields["mappings"], `"extra_key":1`) {
		t.Fatalf("mapping binding: %+v", fields)
	}
	if _, ok := fields["routine_load_names"]; ok {
		t.Fatalf("should not write routine_load_names: %+v", fields)
	}
	extra["mappings"] = fields["mappings"]
	fields, _ = SetRoutineLoadBinding(extra, "tbl_x", "")
	if strings.Contains(fields["mappings"], "routine_load_name") {
		t.Fatalf("unbind: %+v", fields)
	}

	fields, _ = SetRoutineLoadBinding(map[string]string{}, "tbl_y", "rl_y")
	if fields["routine_load_names"] != `{"tbl_y":"rl_y"}` {
		t.Fatalf("extra binding: %+v", fields)
	}
	fields, _ = SetRoutineLoadBinding(map[string]string{"routine_load_names": `{"tbl_y":"rl_y"}`}, "TBL_Y", "")
	if v, ok := fields["routine_load_names"]; !ok || v != "" {
		t.Fatalf("extra unbind: %+v", fields)
	}
}

func TestTaskTargetInstance(t *testing.T) {
	inst := &store.Instance{ID: "i1", Host: "dorisdb.report.x", Port: 9030, Domains: []string{"dorisdb.supply.x"}}
	if got := TaskTargetInstance(inst, map[string]string{"target_host": "dorisdb.supply.x", "target_port": "9030"}); got != inst {
		t.Fatalf("unbound must keep instance")
	}
	got := TaskTargetInstance(inst, map[string]string{"target_host": "dorisdb.supply.x", "target_port": "19030", "target_host_bound": "1"})
	if got == inst || got.Host != "dorisdb.supply.x" || got.Port != 19030 || inst.Host != "dorisdb.report.x" {
		t.Fatalf("bound override: %+v", got)
	}
	if got := TaskTargetInstance(inst, map[string]string{"target_host": "other.host", "target_host_bound": "1"}); got != inst {
		t.Fatalf("foreign host must be ignored")
	}
	if eps := InstanceEndpoints(&store.Instance{Host: "a", DomainName: "b", Domains: []string{"b, c", "A"}}); strings.Join(eps, ",") != "a,b,c" {
		t.Fatalf("endpoints: %v", eps)
	}
}
