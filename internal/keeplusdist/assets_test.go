package keeplusdist

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenRejectsUnknownName(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "keeplus-linux-amd64"), []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../keeplus-linux-amd64", "keeplus-linux-amd64/../x", "keeplus-windows-amd64", ""} {
		if _, err := Open([]string{dir}, name); err == nil {
			t.Fatalf("name %q should be rejected", name)
		}
	}
	got, err := Open([]string{dir}, "keeplus-linux-amd64")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(got) != "keeplus-linux-amd64" {
		t.Fatalf("path %s", got)
	}
	list := List([]string{dir})
	if len(list) != 4 {
		t.Fatalf("len %d", len(list))
	}
	found := false
	for _, it := range list {
		if it.Name == "keeplus-linux-amd64" {
			found = it.Exists && it.Size == 3 && it.Label == "Linux amd64"
		}
		if it.Name == "keeplus-darwin-arm64" && it.Exists {
			t.Fatal("missing file reported as present")
		}
	}
	if !found {
		t.Fatal("linux amd64 missing from list")
	}
}
