//go:build unix

package main

import (
	"fmt"
	"os"
	"syscall"
)

// openNonBlock opens a pipe without waiting for a writer, so that the server
// can refuse it (openRecording); a regular file reads as it does without it.
const openNonBlock = syscall.O_NONBLOCK

// fileIdentity is the device and inode of the file fi states: two names of
// one file give the same, a file replaced by a rename another.
func fileIdentity(fi os.FileInfo) string {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
	}
	return ""
}
