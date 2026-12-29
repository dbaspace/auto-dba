package hostlog

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostLogExamples(t *testing.T) {
	docs, e := os.ReadFile("../../docs/pat-host-logs.md")
	if e != nil {
		t.Fatal(e)
	}
	parts := bytes.Split(docs, []byte("```json\n"))
	if len(parts) != 6 {
		t.Fatal("example count")
	}
	block := func(i int) []byte {
		v, _, ok := bytes.Cut(parts[i], []byte("\n```"))
		if !ok {
			t.Fatal("fence")
		}
		return v
	}
	var policy Policy
	var cfg AgentConfig
	var idx Index
	path := filepath.Join(t.TempDir(), "approved.json")
	if err := os.WriteFile(path, block(1), 0600); err != nil {
		t.Fatal(err)
	}
	if LoadFile(path, &policy) != nil || Strict(block(2), &cfg) != nil || Strict(block(3), &idx) != nil || !cfg.Thresholds.valid() {
		t.Fatal("config")
	}
	q, f, e := Parse(bytes.NewReader(block(4)), instant)
	if e != nil {
		t.Fatal(e)
	}
	j, rule, e := policy.Resolve(policy.Rules[0].Identity, q, f, "example", instant)
	if e != nil || rule.Peer == "" {
		t.Fatal("policy", e)
	}
	r, d, _ := fixture(sample)
	r.sources = cfg.Sources
	r.root = func(dir string) (directory, error) {
		if dir != q.Directory {
			t.Fatal("directory")
		}
		return d, nil
	}
	src := cfg.Sources[0]
	d.files["orders.log"] = &memoryFile{ReaderAt: strings.NewReader("2026-12-29T01:00:00Z ERROR upstream timeout\n"), snap: idx.Snapshot}
	d.files["orders.idx"] = &memoryFile{ReaderAt: bytes.NewReader(block(3)), snap: Snapshot{1, 5, int64(len(block(3))), 1}}
	d.files["errors.log"] = &memoryFile{ReaderAt: strings.NewReader(""), snap: src.Files[1].Inline.Snapshot}
	x, e := r.Run(t.Context(), j)
	if e != nil {
		t.Fatal(e)
	}
	out := reportFor(t, j, x)
	var expected Report
	if json.Unmarshal(block(5), &expected) != nil || out.Analysis.Matches != expected.Analysis.Matches || out.Records[0] != expected.Records[0] || out.Files[0].Coverage == nil || *out.Files[0].Coverage != *expected.Files[0].Coverage || out.Files[0].Bytes != expected.Files[0].Bytes || out.Partial != expected.Partial {
		t.Fatal("example response differs", out.Files[0].Bytes, out.Partial)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if LoadFile(path, &Policy{}) != ErrPolicy || LoadFile("", &Policy{}) != ErrPolicy {
		t.Fatal("invalid policy accepted")
	}
}
