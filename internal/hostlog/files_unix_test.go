//go:build darwin || linux

package hostlog

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

type syntheticDirectory struct {
	root  string
	names []string
}
type syntheticFile struct{ *os.File }

func (f syntheticFile) snapshot() (Snapshot, error) {
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil || !regular(&st, uint32(os.Getuid())) {
		return Snapshot{}, ErrUnavailable
	}
	info, e := f.Stat()
	if e != nil {
		return Snapshot{}, e
	}
	return Snapshot{uint64(st.Dev), st.Ino, st.Size, info.ModTime().UnixNano()}, nil
}
func (d *syntheticDirectory) Close() error { return nil }
func (d *syntheticDirectory) open(name string, uid uint32) (opened, error) {
	d.names = append(d.names, name)
	file := filepath.Join(d.root, name)
	var st unix.Stat_t
	if !identifier.MatchString(name) || unix.Lstat(file, &st) != nil || !regular(&st, uid) {
		return nil, ErrUnavailable
	}
	f, e := os.Open(file)
	if e != nil {
		return nil, e
	}
	return syntheticFile{f}, nil
}
func TestHostLogReadOnly(t *testing.T) {
	s := &syntheticDirectory{root: t.TempDir()}
	marker := "2026-12-29T01:01:00Z ERROR never-run: private-marker https://example.invalid/\n"
	name := filepath.Join(s.root, "service0.log")
	if err := os.WriteFile(name, []byte(marker), 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(name, filepath.Join(s.root, "link.log")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(s.root, "pipe.log"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.root, "multi.log"), []byte("secret"), 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(s.root, "multi.log"), filepath.Join(s.root, "alias.log")); err != nil {
		t.Fatal(err)
	}
	uid := uint32(os.Getuid())
	for _, v := range []string{"link.log", "pipe.log", "alias.log", "multi.log", "../escape"} {
		if _, e := s.open(v, uid); e == nil {
			t.Fatal(v)
		}
	}
	if _, e := s.open("service0.log", uid+1); e == nil {
		t.Fatal("owner")
	}
	for _, mode := range []uint32{unix.S_IFSOCK, unix.S_IFBLK, unix.S_IFCHR, unix.S_IFDIR, unix.S_IFREG | 0022} {
		var st unix.Stat_t
		st.Nlink = 1
		// Interpret flags with a stat of the native platform.
		switch mode {
		case unix.S_IFSOCK:
			st.Mode = unix.S_IFSOCK
		case unix.S_IFBLK:
			st.Mode = unix.S_IFBLK
		case unix.S_IFCHR:
			st.Mode = unix.S_IFCHR
		case unix.S_IFDIR:
			st.Mode = unix.S_IFDIR
		default:
			st.Mode = unix.S_IFREG | 0022
		}
		if regular(&st, 0) {
			t.Fatal(mode)
		}
	}
	f, e := s.open("service0.log", uid)
	if e != nil {
		t.Fatal(e)
	}
	snap, e := f.snapshot()
	f.Close()
	if e != nil {
		t.Fatal(e)
	}
	r, _, j := fixture(marker)
	rule := &r.sources[0].Files[0]
	rule.Owner = &uid
	rule.Inline.Snapshot = snap
	r.root = func(path string) (directory, error) {
		if path != j.Directory {
			t.Fatal("root")
		}
		return s, nil
	}
	s.names = nil
	before, _ := os.Stat(name)
	files, _ := os.ReadDir(s.root)
	res, e := r.Run(t.Context(), j)
	if e != nil || len(res.Records) != 1 || len(s.names) != 1 || s.names[0] != "service0.log" {
		t.Fatal("selected", e)
	}
	j.Filter.Keyword = "private-marker"
	res, e = r.Run(t.Context(), j)
	if e != nil || len(res.Records) != 0 {
		t.Fatal("unapproved keyword")
	}
	after, _ := os.Stat(name)
	body, e := os.ReadFile(name)
	again, _ := os.ReadDir(s.root)
	if e != nil || string(body) != marker || !os.SameFile(before, after) || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime()) || !reflect.DeepEqual(files, again) {
		t.Fatal("fixture changed")
	}
	for _, config := range []string{"link.log", "pipe.log", "absent", "service0.log"} {
		var p Policy
		if !errors.Is(LoadFile(filepath.Join(s.root, config), &p), ErrPolicy) {
			t.Fatal("invalid policy accepted")
		}
	}
}
