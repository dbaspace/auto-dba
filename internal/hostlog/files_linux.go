//go:build linux

package hostlog

import (
	"os"

	"golang.org/x/sys/unix"
)

type realFile struct {
	*os.File
	owner uint32
}
type realDirectory struct{ *os.File }

func (f realFile) snapshot() (Snapshot, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil || !regular(&st, f.owner) || !readOnly(int(f.Fd())) {
		return Snapshot{}, ErrUnavailable
	}
	return Snapshot{uint64(st.Dev), st.Ino, st.Size, st.Mtim.Nano()}, nil
}
func supported() bool { return os.Geteuid() != 0 }
func safeDirectory(name string) (directory, error) {
	if os.Geteuid() == 0 || !validDir(name) {
		return nil, ErrPolicy
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, name, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_CLOEXEC | unix.O_DIRECTORY,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	})
	if err != nil {
		return nil, ErrUnavailable
	}
	f := os.NewFile(uintptr(fd), "log-root")
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&0022 != 0 || !readOnly(fd) {
		f.Close()
		return nil, ErrPolicy
	}
	return realDirectory{f}, nil
}
func readOnly(fd int) bool {
	// Check the exact opened object, including supplementary groups and ACLs.
	err := unix.Faccessat2(fd, "", unix.W_OK, unix.AT_EMPTY_PATH|unix.AT_EACCESS)
	return err == unix.EACCES || err == unix.EROFS
}

func (d realDirectory) open(name string, owner uint32) (opened, error) {
	if !identifier.MatchString(name) {
		return nil, ErrScope
	}
	how := unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS}
	dir := int(d.Fd())
	pin, err := unix.Openat2(dir, name, &how)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer unix.Close(pin)
	var st unix.Stat_t
	if unix.Fstat(pin, &st) != nil || !regular(&st, owner) || !readOnly(pin) {
		return nil, ErrUnavailable
	}
	how.Flags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOCTTY
	fd, err := unix.Openat2(dir, name, &how)
	if err != nil {
		return nil, ErrUnavailable
	}
	f := realFile{os.NewFile(uintptr(fd), "log-data"), owner}
	var check unix.Stat_t
	if unix.Fstat(fd, &check) != nil || st.Dev != check.Dev || st.Ino != check.Ino || !regular(&check, owner) || !readOnly(fd) {
		f.Close()
		return nil, ErrUnavailable
	}
	return f, nil
}
