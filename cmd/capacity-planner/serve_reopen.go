package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// maxVersionHashes bounds the recordings hashed for their version at once
// (SourceVersion): each is a read of the whole file. A request past it waits
// for one to end, or for its own end.
const maxVersionHashes = whatifapi.DefaultMaxInputs

// versionSlots is the server's hashes in flight, one token each.
type versionSlots chan struct{}

// SourceVersion names the bytes a recording source reads now, without
// resolving it (whatifapi.SourceIdentifier): the file the name gives, by its
// identity, size and modification time, and the SHA-256 of its bytes as they
// lie on disk. The server answers a reopen from what the same request on the
// same version resolved to, and resolves again once any of them moves.
//
// The hash is a read of the whole file, its cost the file's size: about
// 100 ms for 133 MB. At most maxVersionHashes run at once, and a hash stops
// when ctx ends. Given previous, a version this named before, and a file
// whose identity, size and modification time are still previous's, it is
// previous, unread: the server's check that a resolve read the version it
// looked up. A file rewritten in place with the same size and time is then
// not seen; a reopen hashes it again and sees it.
//
// A Prometheus source's version is the window it reads (prometheusVersion):
// the live window holds still while it is read and for a while after. A
// source this cannot name, a file that changed while it was hashed, or a
// request that ended, is none either: the request is then resolved, and
// refused, as before.
func (s *servedSources) SourceVersion(ctx context.Context, req whatifapi.InputsRequest, previous string) (string, bool) {
	if req.Source != nil && req.Source.Kind == whatifapi.SourcePrometheus {
		return s.prometheusVersion(ctx, *req.Source, previous)
	}
	if req.Source == nil || req.Source.Kind != whatifapi.SourceRecording {
		return "", false
	}
	path, release, err := s.recordingPath(*req.Source)
	if err != nil {
		return "", false
	}
	if release != nil {
		defer release()
	}
	f, err := os.OpenFile(path, os.O_RDONLY|openNonBlock, 0)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	return s.fileVersion(ctx, f, path, previous)
}

// fileVersion is SourceVersion of f, the file opened under path: the
// version of the bytes a resolve that opened it reads.
func (s *servedSources) fileVersion(ctx context.Context, f *os.File, path, previous string) (string, bool) {
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() {
		return "", false
	}
	stat := strings.Join([]string{path, fileIdentity(before), strconv.FormatInt(before.Size(), 10),
		strconv.FormatInt(before.ModTime().UnixNano(), 10)}, "\x00")
	if previous != "" && strings.HasPrefix(previous, stat+"\x00") {
		return previous, true
	}
	if !s.hashSlots().take(ctx) {
		return "", false
	}
	defer s.hashSlots().give()
	h := sha256.New()
	if _, err := io.Copy(h, ctxReader{ctx, io.NewSectionReader(f, 0, before.Size())}); err != nil {
		return "", false
	}
	// The bytes hashed are the version only if the file still is the one
	// opened, as it was, under its name (recordingSource.unchanged).
	now, err := f.Stat()
	if err != nil || !sameVersion(before, now) {
		return "", false
	}
	if at, err := os.Stat(path); err != nil || !os.SameFile(before, at) || !sameVersion(before, at) {
		return "", false
	}
	return stat + "\x00" + hex.EncodeToString(h.Sum(nil)), true
}

// hashSlots is the server's versionSlots, made on first use.
func (s *servedSources) hashSlots() versionSlots {
	s.hashOnce.Do(func() { s.hashes = make(versionSlots, maxVersionHashes) })
	return s.hashes
}

// take takes a slot, or reports false once ctx ends first.
func (v versionSlots) take(ctx context.Context) bool {
	select {
	case v <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// give returns a slot.
func (v versionSlots) give() { <-v }

// ctxReader is r, stopped with ctx's error once ctx ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

// Read is r's Read, or nothing and ctx's error once ctx has ended: a hash of
// a large file stops between reads, not at its end.
func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
