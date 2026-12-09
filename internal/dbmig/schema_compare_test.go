package dbmig

import (
	"strings"
	"testing"
)

func TestNormalizePGConstraintDef_arrayCastVariants(t *testing.T) {
	a := `CHECK (topic_kind::text = ANY (ARRAY['BASE'::character varying, 'MESSAGE'::character varying]::text[]))`
	b := `CHECK (topic_kind::text = ANY (ARRAY['BASE'::character varying::text, 'MESSAGE'::character varying::text]))`
	na, nb := normalizePGConstraintDef(a), normalizePGConstraintDef(b)
	if na != nb {
		t.Fatalf("expected equivalent CHECK defs to normalize equal:\n  a=%q\n  b=%q", na, nb)
	}
}

func TestComparePGTableSchemaInfo_checkDefCastVariantsEqual(t *testing.T) {
	cols := []pgColInfo{
		{Name: "topic", DataType: "character varying(255)", NotNull: true},
		{Name: "topic_kind", DataType: "character varying(20)", NotNull: true},
	}
	src := &pgTableSchemaInfo{
		Columns: cols,
		Constraints: []pgConstraintInfo{
			{Name: "tbl_sync_topic_config_pkey", Type: "p", Def: "PRIMARY KEY (topic)"},
			{Name: "chk_sync_topic_config_kind", Type: "c", Def: `CHECK (topic_kind::text = ANY (ARRAY['BASE'::character varying, 'MESSAGE'::character varying]::text[]))`},
			{Name: "chk_sync_topic_config_message_retention", Type: "c", Def: "CHECK (message_retention_hours > 0)"},
		},
	}
	tgt := &pgTableSchemaInfo{
		Columns: cols,
		Constraints: []pgConstraintInfo{
			{Name: "tbl_sync_topic_config_pkey", Type: "p", Def: "PRIMARY KEY (topic)"},
			{Name: "chk_sync_topic_config_kind", Type: "c", Def: `CHECK (topic_kind::text = ANY (ARRAY['BASE'::character varying::text, 'MESSAGE'::character varying::text]))`},
			{Name: "chk_sync_topic_config_message_retention", Type: "c", Def: "CHECK (message_retention_hours > 0)"},
		},
	}
	if err := comparePGTableSchemaInfo(src, tgt, "tbl_sync_topic_config"); err != nil {
		t.Fatalf("semantically equal CHECK cast variants should pass: %v", err)
	}
}

func TestDiffPGTableSchema_checkDefCastVariantsNoDiff(t *testing.T) {
	cols := []pgColInfo{
		{Name: "topic", DataType: "character varying(255)", NotNull: true},
		{Name: "topic_kind", DataType: "character varying(20)", NotNull: true},
	}
	left := &pgTableSchemaInfo{
		Columns: cols,
		Constraints: []pgConstraintInfo{
			{Name: "chk_sync_topic_config_kind", Type: "c", Def: `CHECK (topic_kind::text = ANY (ARRAY['BASE'::character varying, 'MESSAGE'::character varying]::text[]))`},
		},
	}
	right := &pgTableSchemaInfo{
		Columns: cols,
		Constraints: []pgConstraintInfo{
			{Name: "chk_sync_topic_config_kind", Type: "c", Def: `CHECK (topic_kind::text = ANY (ARRAY['BASE'::character varying::text, 'MESSAGE'::character varying::text]))`},
		},
	}
	diffs := diffPGTableSchema(left, right)
	if len(diffs) != 0 {
		t.Fatalf("expected no diffs for equivalent CHECK casts, got %#v", diffs)
	}
}

func TestDiffPGIndexesIgnoresName(t *testing.T) {
	left := []pgIndexInfo{{Name: "idx_tbl_order_save_fail_0_id", Def: `CREATE INDEX idx_tbl_order_save_fail_0_id ON public.tbl_order_save_fail_0 USING btree (id)`}}
	right := []pgIndexInfo{{Name: "idx_tbl_order_save_fail_15_id", Def: `CREATE INDEX idx_tbl_order_save_fail_15_id ON public.tbl_order_save_fail_15 USING btree (id)`}}
	if diffs := diffIndexSide(left, right); len(diffs) != 0 {
		t.Fatalf("同列不同索引名不应算差异: %+v", diffs)
	}
	missing := diffIndexSide(nil, []pgIndexInfo{{Name: "idx_name", Def: `CREATE INDEX idx_name ON public.t USING btree (name)`}})
	if len(missing) != 1 || !strings.Contains(missing[0].Name, "(name)") {
		t.Fatalf("缺索引应写出列清单: %+v", missing)
	}
}

func TestDiffPGTableSchema_realConstraintDiff(t *testing.T) {
	cols := []pgColInfo{{Name: "id", DataType: "integer", NotNull: true}}
	left := &pgTableSchemaInfo{
		Columns:     cols,
		Constraints: []pgConstraintInfo{{Name: "chk_x", Type: "c", Def: "CHECK (id > 0)"}},
	}
	right := &pgTableSchemaInfo{
		Columns:     cols,
		Constraints: []pgConstraintInfo{{Name: "chk_x", Type: "c", Def: "CHECK (id > 1)"}},
	}
	diffs := diffPGTableSchema(left, right)
	if len(diffs) != 1 || diffs[0].Kind != "constraint" {
		t.Fatalf("expected one constraint diff, got %#v", diffs)
	}
}

func TestSameEngineFamily(t *testing.T) {
	if _, ok := SameEngineFamily("postgres", "postgresql"); !ok {
		t.Fatal("postgres family")
	}
	if _, ok := SameEngineFamily("mysql", "tidb"); !ok {
		t.Fatal("mysql family")
	}
	if _, ok := SameEngineFamily("postgres", "mysql"); ok {
		t.Fatal("hetero should fail")
	}
}

func TestNormalizePGConstraintDef_notValidSuffix(t *testing.T) {
	a := `CHECK (jsonb_typeof(current_bundle_revisions) = 'object'::text) NOT VALID`
	b := `CHECK (jsonb_typeof(current_bundle_revisions) = 'object'::text)`
	if normalizePGConstraintDef(a) != normalizePGConstraintDef(b) {
		t.Fatalf("NOT VALID should not change the expression:\n  a=%q\n  b=%q", normalizePGConstraintDef(a), normalizePGConstraintDef(b))
	}
	if strings.HasSuffix(strings.ToLower(stripPGNotValidSuffix(a)), "not valid") {
		t.Fatalf("CREATE TABLE def still has NOT VALID: %q", stripPGNotValidSuffix(a))
	}
	if stripPGNotValidSuffix(b) != b {
		t.Fatalf("validated def changed: %q", stripPGNotValidSuffix(b))
	}
}

func TestComparePGTableSchemaInfo_notValidEqual(t *testing.T) {
	cols := []pgColInfo{{Name: "current_bundle_revisions", DataType: "jsonb", NotNull: true}}
	src := &pgTableSchemaInfo{
		Columns: cols,
		Constraints: []pgConstraintInfo{{
			Name: "ck_acp_seed_current_bundle_refs", Type: "c",
			Def: `CHECK (jsonb_typeof(current_bundle_revisions) = 'object'::text) NOT VALID`,
		}},
	}
	tgt := &pgTableSchemaInfo{
		Columns: cols,
		Constraints: []pgConstraintInfo{{
			Name: "ck_acp_seed_current_bundle_refs", Type: "c",
			Def: `CHECK (jsonb_typeof(current_bundle_revisions) = 'object'::text)`,
		}},
	}
	if err := comparePGTableSchemaInfo(src, tgt, "tbl_acp_draft_seed"); err != nil {
		t.Fatalf("NOT VALID vs validated CHECK should pass: %v", err)
	}
	src.Constraints[0].Def = "CHECK (id > 0) NOT VALID"
	tgt.Constraints[0].Def = "CHECK (id > 1)"
	if err := comparePGTableSchemaInfo(src, tgt, "t"); err == nil {
		t.Fatal("different expressions should still fail when one side is NOT VALID")
	}
}

func TestComparePGTableSchemaInfo_skipOlderHNSW(t *testing.T) {
	cols := []pgColInfo{{Name: "embedding", DataType: "vector", NotNull: false}}
	src := &pgTableSchemaInfo{
		Columns: cols,
		Indexes: []pgIndexInfo{{
			Name: "idx_embedding",
			Def:  `CREATE INDEX idx_embedding ON public.t USING hnsw (embedding vector_cosine_ops)`,
		}},
	}
	tgt := &pgTableSchemaInfo{Columns: cols}
	if err := comparePGTableSchemaInfo(src, tgt, "t"); err == nil {
		t.Fatal("hnsw-only index difference should fail without a skip set")
	}
	if err := comparePGTableSchemaInfoSkip(src, tgt, "t", map[string]struct{}{"hnsw": {}}); err != nil {
		t.Fatal(err)
	}
}

func TestComparePGTableSchemaInfo_constraintDiffMessage(t *testing.T) {
	src := &pgTableSchemaInfo{
		Columns: []pgColInfo{{Name: "id", DataType: "integer", NotNull: true}},
		Constraints: []pgConstraintInfo{
			{Name: "chk_x", Type: "c", Def: "CHECK (id > 0)"},
		},
	}
	tgt := &pgTableSchemaInfo{
		Columns: []pgColInfo{{Name: "id", DataType: "integer", NotNull: true}},
		Constraints: []pgConstraintInfo{
			{Name: "chk_x", Type: "c", Def: "CHECK (id > 1)"},
		},
	}
	err := comparePGTableSchemaInfo(src, tgt, "t")
	if err == nil {
		t.Fatal("expected constraint mismatch")
	}
	msg := err.Error()
	for _, want := range []string{"chk_x", "源=", "目标=", "id > 0", "id > 1"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error should contain %q, got %q", want, msg)
		}
	}
}
