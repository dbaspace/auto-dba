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
		"SELECT t.* FROM t LIMIT 10",
		"SELECT * FROM (SELECT id FROM t) a JOIN other LIMIT 10",
		"SELECT * FROM (SELECT * FROM t) x LIMIT 10",
		"SELECT * FROM (SELECT phone FROM t) x LIMIT 10",
	} {
		if _, _, blocked := PATSensitiveBlocked([]string{sql}, cols); !blocked {
			t.Fatalf("expected block: %s", sql)
		}
	}
	for _, sql := range []string{
		`SELECT current_database() AS db_name, version() AS version, d.datcollate AS collate, d.datacl::text AS acl FROM pg_database d WHERE d.datname = current_database() LIMIT 1`,
		`SELECT m.corporation_id, coalesce(r.refund_raw,0) detail_refund_raw, m.total_refund_amount-coalesce(r.refund_raw,0) refund_difference_raw, CASE WHEN m.total_refund_amount<>coalesce(r.refund_raw,0) THEN 1 ELSE 0 END refund_mismatch FROM orders m JOIN shop s ON lower(coalesce(s.name,'')) REGEXP 'test' LIMIT 10000`,
		`select * from (SELECT 'db_ods.ods_pos_order_business_date_index' AS target_table, 30 AS expected_rows, COUNT(*) AS checked_rows, SUM(CASE WHEN repair_state = 'pending' THEN 1 ELSE 0 END) AS pending_rows, CASE WHEN (SELECT COUNT(*) FROM information_schema.tables_config WHERE TABLE_NAME = 'ods_pos_order_business_date_index') = 1 THEN 1 ELSE 0 END AS schema_ok FROM (SELECT 'pending' AS repair_state) AS checked) oncall_cli_q limit 20`,
	} {
		if _, _, blocked := PATSensitiveBlocked([]string{sql}, []string{"phone", "name"}); blocked {
			t.Fatalf("expected allow: %s", sql)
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
