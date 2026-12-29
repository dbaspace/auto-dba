//go:build linux

package hostlog

import (
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"testing"
)

func TestHostLogOpenAt2(t *testing.T) {
	if os.Geteuid() == 0 {
		if supported() {
			t.Fatal("root")
		}
		t.Skip("requires non-root fixture owner")
	}
	dir := t.TempDir()
	name := filepath.Join(dir, "sample.log")
	if err := os.WriteFile(name, []byte(sample), 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(name, filepath.Join(dir, "link.log")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(dir, "pipe.log"), 0400); err != nil {
		t.Fatal(err)
	}
	if _, err := safeDirectory(dir); err == nil {
		t.Fatal("writable")
	}
	// Prepare a disposable read-only directory and restore it for t.TempDir cleanup.
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	d, e := safeDirectory(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	uid := uint32(os.Getuid())
	for _, file := range []string{"link.log", "pipe.log", "../sample.log"} {
		if _, e := d.open(file, uid); e == nil {
			t.Fatal(file)
		}
	}
	f, e := d.open("sample.log", uid)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	if snap, e := f.snapshot(); e != nil || snap.Size != int64(len(sample)) {
		t.Fatal("snapshot", e)
	}
}
