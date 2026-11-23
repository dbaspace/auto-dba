package cdc

import (
	"strings"
	"testing"
)

func TestParseRLProgress(t *testing.T) {
	parts, offs, err := ParseRLProgress(`{"2":"OFFSET_BEGINNING","0":"99","10":"OFFSET_ZERO","1":"OFFSET_END"}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(parts, ",") != "0,1,2,10" || strings.Join(offs, ",") != "100,OFFSET_END,OFFSET_BEGINNING,0" {
		t.Fatalf("parts=%v offs=%v", parts, offs)
	}
	for _, bad := range []string{"", "{}", "x", `{"a":"1"}`, `{"0":"abc"}`} {
		if _, _, err := ParseRLProgress(bad); err == nil {
			t.Fatalf("want error for %q", bad)
		}
	}
}

func TestBuildRenamedRoutineLoadSQL(t *testing.T) {
	show := "CREATE ROUTINE LOAD db_supply.rl_old ON tbl_x\nCOLUMNS(id, name)\nPROPERTIES\n(\n\"format\" = \"json\",\n\"jsonpaths\" = \"[\\\"$.id\\\"]\"\n)\nFROM KAFKA\n(\n\"kafka_broker_list\" = \"k:9092\",\n\"kafka_topic\" = \"p.public.tbl_x\",\n\"kafka_partitions\" = \"0\",\n\"kafka_offsets\" = \"OFFSET_BEGINNING\",\n\"property.group.id\" = \"rl_old\",\n\"property.kafka_default_offsets\" = \"OFFSET_BEGINNING\"\n);"
	got, err := BuildRenamedRoutineLoadSQL(show, "db_supply", "rl_new", []string{"0", "1"}, []string{"100", "OFFSET_BEGINNING"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"CREATE ROUTINE LOAD `db_supply`.`rl_new` ON tbl_x",
		`"jsonpaths" = "[\"$.id\"]"`,
		`"kafka_topic" = "p.public.tbl_x",`,
		`"kafka_partitions" = "0,1"`,
		`"kafka_offsets" = "100,OFFSET_BEGINNING"`,
		`"property.group.id" = "rl_old"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "kafka_default_offsets") || strings.Count(got, "kafka_partitions") != 1 || strings.Contains(got, "rl_old ON") {
		t.Fatalf("unexpected:\n%s", got)
	}
	sr32 := "CREATE ROUTINE LOAD odd_job_x ON t1,\nCOLUMNS (id, name)\nPROPERTIES\n(\n\"format\"=\"json\"\n)\nFROM KAFKA\n(\n\"kafka_broker_list\"=\"k:9092\",\n\"kafka_topic\"=\"tp\",\n\"kafka_partitions\"=\"0,1\",\n\"property.kafka_default_offsets\"=\"OFFSET_BEGINNING\"\n);"
	got, err = BuildRenamedRoutineLoadSQL(sr32, "d", "rl_n", []string{"0", "1"}, []string{"3", "3"})
	if err != nil || !strings.Contains(got, "ON t1\nCOLUMNS (id, name)") || strings.Contains(got, "t1,") {
		t.Fatalf("on clause comma: %v\n%s", err, got)
	}
	if _, err := BuildRenamedRoutineLoadSQL("SELECT 1", "d", "n", []string{"0"}, []string{"1"}); err == nil {
		t.Fatal("want error")
	}
}

func TestValidRoutineLoadName(t *testing.T) {
	for _, ok := range []string{"rl_a", "A1", "_x"} {
		if !ValidRoutineLoadName(ok) {
			t.Fatalf("%s should be valid", ok)
		}
	}
	for _, bad := range []string{"", "1a", "a-b", "a b", "a`b"} {
		if ValidRoutineLoadName(bad) {
			t.Fatalf("%s should be invalid", bad)
		}
	}
}
