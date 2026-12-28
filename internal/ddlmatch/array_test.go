package ddlmatch

import (
	"strings"
	"testing"
)

func TestArrayProof(t *testing.T) {
	const add = "ALTER TABLE public.t_0 ADD COLUMN c "
	const typ = "integer[] not null default '{}'::integer[]"
	parts, err := ProofForEngine("postgres", add+typ+"; COMMENT ON COLUMN public.t_0.c IS '类型[]';")
	if err != nil || len(parts) != 2 {
		t.Fatal(parts, err)
	}
	for _, input := range []string{"integer", "integer[][]", "text[]", "integer[] not null default '{1}'::integer[]", "integer[] not null default '{}'::text[]", "integer[][] not null default '{}'::integer[][]"} {
		p, err := ProofForEngine("postgres", add+input)
		if err != nil || p[0].Key == parts[0].Key {
			t.Fatal(input, p, err)
		}
	}
	for _, input := range []string{"integer[", "integer[]]", "integer[2]", "integer[1:2]", "integer[] default arr[]", "integer[] default '", "integer[] /*!unsafe*/", "integer[] /*+"} {
		if _, err := ProofForEngine("postgres", add+input); err == nil {
			t.Error(input)
		}
	}
	for _, engine := range []string{"mysql", "starrocks", ""} {
		if _, err := ProofForEngine(engine, add+typ); err == nil {
			t.Error(engine)
		}
	}
	raw := "COMMENT ON COLUMN public.\"t[]\".c IS '[]';"
	a, _ := Proof(raw)
	b, _ := ProofForEngine("postgres", raw)
	if len(a) != 1 || len(b) != 1 || a[0] != b[0] {
		t.Fatal(a, b)
	}
	if _, err := ProofForEngine("postgres", raw+"\n"+add+"integer["); err == nil || !strings.Contains(err.Error(), "第 2 条语句（第 2 行") {
		t.Fatal(err)
	}
}
