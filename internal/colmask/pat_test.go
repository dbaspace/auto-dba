package colmask

import (
	"strings"
	"testing"
)

func TestPATSensitiveBlocked(t *testing.T) {
	cols := []string{"phone"}
	if _, _, blocked := PATSensitiveBlocked([]string{"SELECT id FROM t LIMIT 10"}, cols); blocked {
		t.Fatal("plain column should pass")
	}
	for _, sql := range []string{
		"SELECT phone FROM t LIMIT 10",
		"SELECT phone AS p FROM t LIMIT 10",
		"SELECT concat(phone, '') FROM t LIMIT 10",
		"SELECT * FROM (SELECT phone FROM t) x LIMIT 10",
	} {
		_, msg, blocked := PATSensitiveBlocked([]string{sql}, cols)
		if !blocked || !strings.Contains(msg, "phone") || !strings.Contains(msg, "触发敏感数据脱敏") {
			t.Fatalf("expected named block: %s msg=%s blocked=%v", sql, msg, blocked)
		}
	}
	for _, sql := range []string{
		"SELECT * FROM t LIMIT 10",
		"SELECT t.* FROM t LIMIT 10",
		"SELECT * FROM (SELECT id FROM t) a JOIN other LIMIT 10",
		"SELECT * FROM (SELECT * FROM t) x LIMIT 10",
	} {
		if _, _, blocked := PATSensitiveBlocked([]string{sql}, cols); blocked {
			t.Fatalf("star should wait for probe: %s", sql)
		}
		if _, need := PATNeedsColumnProbe([]string{sql}); !need {
			t.Fatalf("expected probe: %s", sql)
		}
	}
	if _, need := PATNeedsColumnProbe([]string{"SELECT id FROM t LIMIT 10"}); need {
		t.Fatal("explicit column should not probe")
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

func TestDiscountStarMatchesConfiguredColumns(t *testing.T) {
	cols := []string{"username", "realname", "mobile"}
	sql := `select * from (WITH discount_rows AS (
    SELECT corporation_id, shop_id, business_date
    FROM db_ods_expiry.dwd_order_discount_shop_view
    WHERE corporation_id = 1
)
SELECT discount_rows.*,
       COUNT(*) OVER () AS report_row_count,
       SUM(report_discount_cents) OVER () AS report_total_cents
FROM discount_rows
ORDER BY corporation_id) oncall_cli_q limit 100`
	if _, _, blocked := PATSensitiveBlocked([]string{sql}, cols); blocked {
		t.Fatal("discount columns are not configured mask columns")
	}
	if _, need := PATNeedsColumnProbe([]string{sql}); !need {
		t.Fatal("discount_rows.* should probe")
	}
	if hits := HitMaskColumns([]string{"corporation_id", "shop_id", "report_row_count", "report_total_cents"}, cols); len(hits) != 0 {
		t.Fatalf("unexpected hits %v", hits)
	}
	msg := SensitiveColumnMessage(HitMaskColumns([]string{"corporation_id", "mobile"}, cols))
	if msg != "触发敏感数据脱敏：mobile" {
		t.Fatalf("msg %s", msg)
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
