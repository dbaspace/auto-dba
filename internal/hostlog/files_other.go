//go:build !linux

package hostlog

// The non-Linux controller can issue requests, but cannot act as a reader.
func supported() bool                         { return false }
func safeDirectory(string) (directory, error) { return nil, ErrUnavailable }
