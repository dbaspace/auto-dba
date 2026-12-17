package cdc

import (
	kafka "github.com/segmentio/kafka-go"
	"testing"
)

func TestVerifyRetained(t *testing.T) {
	for _, tt := range []struct {
		offset int64
		safe   bool
	}{{98, false}, {99, true}, {111, true}, {119, true}, {120, false}} {
		err := verifyRetained(map[string]int64{"0": tt.offset}, []kafka.PartitionOffsets{{Partition: 0, FirstOffset: 100, LastOffset: 120}})
		if (err == nil) != tt.safe {
			t.Fatal(tt, err)
		}
	}
	if verifyRetained(map[string]int64{"0": 99}, nil) == nil {
		t.Fatal("missing partition")
	}
}
