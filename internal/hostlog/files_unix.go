//go:build darwin || linux

package hostlog

import "golang.org/x/sys/unix"

// Inspect only the pinned object. Read access is checked by the subsequent
// read-only open, and effective write permissions separately via faccessat2.
func regular(st *unix.Stat_t, owner uint32) bool {
	return st.Mode&unix.S_IFMT == unix.S_IFREG && st.Uid == owner && st.Nlink == 1 && st.Mode&0022 == 0
}
