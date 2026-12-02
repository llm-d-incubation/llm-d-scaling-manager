//go:build !unix

package main

import "os"

// openNonBlock is no flag off unix, where opening a file waits on no FIFO.
const openNonBlock = 0

// fileIdentity is empty off unix: the key a source is looked up by
// (servedSources.SourceVersion) then rests on the size, the modification
// time and the hash of the bytes.
func fileIdentity(os.FileInfo) string { return "" }
