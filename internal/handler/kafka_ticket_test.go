package handler

import (
	"testing"

	"auto-dba/internal/store"
)

func TestParseKafkaTicketParamsJSON(t *testing.T) {
	it := &store.Issue{
		IssueType:    store.IssueTypeKafka,
		SQLContent:   "create_topic kafka01:9092/ignored",
		NeedRollback: `{"action":"create_topic","topic":"t1","partition":6,"replication":3,"cleanup_policy":"compact","retention_ms":3600000}`,
	}
	p := parseKafkaTicketParams(it, nil)
	if p.Action != "create_topic" || p.Topic != "t1" || p.Partitions != 6 || p.Replication != 3 ||
		p.CleanupPolicy != "compact" || p.RetentionMS != 3600000 {
		t.Fatalf("unexpected params: %+v", p)
	}
	if err := validateKafkaTicketParams(p); err != nil {
		t.Fatal(err)
	}
}

func TestParseKafkaTicketParamsLegacyDescription(t *testing.T) {
	it := &store.Issue{
		IssueType:   store.IssueTypeKafka,
		SQLContent:  "create_topic kafka01.infra.bj.example.cn/rt_bj.public.tbl_order",
		Description: "业务需要\npartition=12 rf=2 cleanup=delete retention=86400000 scheduled=2026-11-23 10:00",
	}
	p := parseKafkaTicketParams(it, nil)
	if p.Action != "create_topic" || p.Topic != "rt_bj.public.tbl_order" {
		t.Fatalf("action/topic: %+v", p)
	}
	if p.Partitions != 12 || p.Replication != 2 || p.CleanupPolicy != "delete" || p.RetentionMS != 86400000 {
		t.Fatalf("spec: %+v", p)
	}
	if p.ScheduledAt != "2026-11-23 10:00" {
		t.Fatalf("scheduled: %q", p.ScheduledAt)
	}
}

func TestParseKafkaTicketParamsPrefersOrder(t *testing.T) {
	it := &store.Issue{IssueType: store.IssueTypeKafka, SQLContent: "delete_topic c/wrong", Description: "1"}
	order := &store.KafkaOrder{Action: "delete_topic", Topic: "right"}
	p := parseKafkaTicketParams(it, order)
	if p.Action != "delete_topic" || p.Topic != "right" {
		t.Fatalf("unexpected params: %+v", p)
	}
	if p.Partitions != 0 || p.ScheduledAt != "" {
		t.Fatalf("single-line description should not yield spec: %+v", p)
	}
}

func TestValidateKafkaTicketParams(t *testing.T) {
	if err := validateKafkaTicketParams(kafkaTicketParams{Action: "alter_topic", Topic: "t"}); err == nil {
		t.Fatal("unknown action should fail")
	}
	if err := validateKafkaTicketParams(kafkaTicketParams{Action: "delete_topic"}); err == nil {
		t.Fatal("empty topic should fail")
	}
}

func TestKafkaDialAddr(t *testing.T) {
	if got := kafkaDialAddr("kafka01.example.cn", 0); got != "kafka01.example.cn:9092" {
		t.Fatalf("default port: %s", got)
	}
	if got := kafkaDialAddr("kafka01.example.cn:19092", 9092); got != "kafka01.example.cn:19092" {
		t.Fatalf("keep port: %s", got)
	}
}
