package colmask

import "testing"

func TestPATSensitiveBlocked(t *testing.T) {
	cols := []string{"phone"}
	if _, _, blocked := PATSensitiveBlocked([]string{"SELECT id FROM t LIMIT 10"}, cols); blocked {
		t.Fatal("plain column should pass")
	}
	for _, sql := range []string{
		"SELECT phone FROM t LIMIT 10",
		"SELECT phone AS p FROM t LIMIT 10",
		"SELECT concat(phone, '') FROM t LIMIT 10",
		"SELECT * FROM t LIMIT 10",
	} {
		if _, _, blocked := PATSensitiveBlocked([]string{sql}, cols); !blocked {
			t.Fatalf("expected block: %s", sql)
		}
	}
	if _, _, blocked := PATSensitiveBlocked([]string{"SELECT phone FROM t LIMIT 10"}, nil); blocked {
		t.Fatal("no mask columns should pass")
	}
}

func TestTopicAndJSONMask(t *testing.T) {
	cols := []string{"phone"}
	if !TopicCarriesSensitiveName("ods.phone.events", cols) {
		t.Fatal("topic segment should match")
	}
	if TopicCarriesSensitiveName("ods.orders", cols) {
		t.Fatal("unrelated topic")
	}
	got := MaskJSONText(`{"phone":"138","id":1}`, cols)
	if got == `{"phone":"138","id":1}` || got == "" {
		t.Fatalf("json not masked: %s", got)
	}
}
