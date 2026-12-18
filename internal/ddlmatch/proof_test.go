package ddlmatch

import "testing"

func TestSafeDDLProof(t *testing.T) {
	sql := "ALTER TABLE tbl_sr_clusters ADD COLUMN IF NOT EXISTS sr_identity TEXT NOT NULL DEFAULT ''; COMMENT ON COLUMN tbl_sr_clusters.sr_identity IS 'sr_identity';"
	parts, e := Proof(sql)
	if e != nil {
		t.Fatal(e)
	}
	src := []Source{{"test", parts}}
	for _, q := range []string{sql, "alter table tbl_sr_clusters add column if not exists sr_identity text not null default ''", "/* ok */ " + sql} {
		if _, e := Cover(src, q); e != nil {
			t.Error(q, e)
		}
	}
	for _, q := range []string{parts[1].SQL, parts[0].SQL + parts[0].SQL, sql + "DROP TABLE t;", sql + "/*! DROP TABLE t */", parts[0].SQL + "COMMENT ON COLUMN tbl_sr_clusters.sr_identity IS 'SR_IDENTITY';", "ALTER TABLE tbl_sr_clusters ADD COLUMN IF NOT EXISTS sr_identity INT NOT NULL DEFAULT ''", "ALTER TABLE tbl_sr_clusters ADD COLUMN IF NOT EXISTS sr_identity TEXT NOT NULL DEFAULT ' '"} {
		if _, e := Cover(src, q); e == nil {
			t.Error("unexpected match", q)
		}
	}
}
