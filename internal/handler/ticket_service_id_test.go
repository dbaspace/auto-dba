package handler

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBizServiceIDAcceptsStringAndArray(t *testing.T) {
	var one ticketSubmitReq
	if err := json.Unmarshal([]byte(`{"biz_service_id":"b,a,a"}`), &one); err != nil {
		t.Fatal(err)
	}
	if got := string(one.BizServiceID); got != "a,b" {
		t.Fatalf("string set %q", got)
	}

	var many ticketSubmitReq
	if err := json.Unmarshal([]byte(`{"biz_service_id":["b","a","a",""]}`), &many); err != nil {
		t.Fatal(err)
	}
	if got := string(many.BizServiceID); got != "a,b" {
		t.Fatalf("array set %q", got)
	}

	var empty ticketSubmitReq
	if err := json.Unmarshal([]byte(`{"type":"ddl"}`), &empty); err != nil {
		t.Fatal(err)
	}
	if empty.BizServiceID != "" {
		t.Fatalf("missing field %q", empty.BizServiceID)
	}
}

func TestBizServiceIDRejectsOtherJSON(t *testing.T) {
	for _, raw := range []string{
		`{"biz_service_id":1}`,
		`{"biz_service_id":{"id":"a"}}`,
		`{"biz_service_id":[1]}`,
	} {
		var req ticketSubmitReq
		err := json.Unmarshal([]byte(raw), &req)
		if err == nil || !strings.Contains(err.Error(), "服务号须是字符串或字符串数组") {
			t.Fatalf("%s -> %v", raw, err)
		}
		if strings.Contains(err.Error(), "cannot unmarshal") {
			t.Fatalf("raw go error leaked: %v", err)
		}
	}
}
