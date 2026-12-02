package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// A reopen of a recording file that has not changed is a lookup: no pass
// over the file, and the same bytes. A file rewritten since, with the same
// bytes and a new modification time, with other bytes, or replaced by a
// rename, is read again, and answered as a fresh server answers it. Before,
// every open replayed the recording: 1-4 s on a lab recording, 7 minutes on
// a production-sized day.
func TestServeReopenIsALookup(t *testing.T) {
	gz, err := os.ReadFile(olsSweep)
	require.NoError(t, err)
	plain, err := gunzipped(gz)
	require.NoError(t, err)
	dir := t.TempDir()
	path := filepath.Join(dir, "rec.jsonl.gz")
	require.NoError(t, os.WriteFile(path, gz, 0o644))
	passes := 0
	src := &servedSources{recordings: dir, warn: io.Discard, onPass: func(int) { passes++ }}
	h := whatifapi.New(whatifapi.Config{Resolver: src, WhatifSchema: "schema-v3"}).Handler()
	req := whatifapi.InputsRequest{Model: "model-02", Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "rec.jsonl.gz"}}
	open := func() (int, string) {
		t.Helper()
		passes = 0
		code, body := apiPost(t, h, "/v1/inputs", req)
		require.Equal(t, http.StatusOK, code, "%s", body)
		return passes, string(body)
	}
	fresh := func() string {
		t.Helper()
		f := whatifapi.New(whatifapi.Config{Resolver: &servedSources{recordings: dir, warn: io.Discard}, WhatifSchema: "schema-v3"}).Handler()
		code, body := apiPost(t, f, "/v1/inputs", req)
		require.Equal(t, http.StatusOK, code, "%s", body)
		return string(body)
	}
	n, first := open()
	require.Positive(t, n, "the first open read no pass")
	n, again := open()
	assert.Zero(t, n, "the reopen of an unchanged file read it again")
	assert.Equal(t, first, again, "the reopen answered other bytes")

	later := time.Now().Add(time.Hour)
	for name, rewrite := range map[string]func(){
		"same bytes, new time": func() {
			require.NoError(t, os.WriteFile(path, gz, 0o644))
			require.NoError(t, os.Chtimes(path, later, later))
		},
		"other bytes": func() { require.NoError(t, os.WriteFile(path, plain, 0o644)) },
		"replaced by a rename": func() {
			fi, err := os.Stat(path)
			require.NoError(t, err)
			next := path + ".next"
			b, err := os.ReadFile(path)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(next, b, 0o644))
			require.NoError(t, os.Chtimes(next, fi.ModTime(), fi.ModTime()))
			require.NoError(t, os.Rename(next, path))
		},
	} {
		t.Run(name, func(t *testing.T) {
			rewrite()
			n, body := open()
			assert.Positive(t, n, "a rewritten file was answered from the version before")
			assert.Equal(t, fresh(), body, "the file as it now is")
			n, _ = open()
			assert.Zero(t, n, "the reopen of the rewritten file read it again")
		})
	}
}

// A version is a read of the whole file, bounded by its request: one whose
// request ended is none, and the request is resolved as before. Given the
// version named before and a file whose identity, size and time did not
// move, it is that version, unread; once they move it is read again.
func TestSourceVersionIsBoundedByItsRequest(t *testing.T) {
	gz, err := os.ReadFile(olsSweep)
	require.NoError(t, err)
	dir := t.TempDir()
	path := filepath.Join(dir, "rec.jsonl.gz")
	require.NoError(t, os.WriteFile(path, gz, 0o644))
	src := &servedSources{recordings: dir, warn: io.Discard}
	req := whatifapi.InputsRequest{Model: "model-02", Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "rec.jsonl.gz"}}
	v, ok := src.SourceVersion(context.Background(), req, "")
	require.True(t, ok)
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	_, ok = src.SourceVersion(ended, req, "")
	assert.False(t, ok, "a version read for a request that ended")
	again, ok := src.SourceVersion(ended, req, v)
	assert.True(t, ok, "the version before was read again")
	assert.Equal(t, v, again)
	later := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(path, later, later))
	_, ok = src.SourceVersion(ended, req, v)
	assert.False(t, ok, "a file whose time moved was not read again")
	moved, ok := src.SourceVersion(context.Background(), req, v)
	require.True(t, ok)
	assert.NotEqual(t, v, moved)
}

// At most maxVersionHashes versions are hashed at once: with every slot
// taken, a version waits until its request ends and is none, while one that
// reads previous needs no slot; a slot given back is taken, and given back
// again when the hash ends.
func TestSourceVersionWaitsForASlot(t *testing.T) {
	gz, err := os.ReadFile(olsSweep)
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "rec.jsonl.gz"), gz, 0o644))
	src := &servedSources{recordings: dir, warn: io.Discard}
	req := whatifapi.InputsRequest{Model: "model-02", Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "rec.jsonl.gz"}}
	v, ok := src.SourceVersion(context.Background(), req, "")
	require.True(t, ok)
	slots := src.hashSlots()
	require.Zero(t, len(slots), "a slot not given back")
	for range maxVersionHashes {
		require.True(t, slots.take(context.Background()))
	}
	short, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, ok = src.SourceVersion(short, req, "")
	assert.False(t, ok, "a version hashed past the bound")
	again, ok := src.SourceVersion(context.Background(), req, v)
	assert.True(t, ok, "a version that reads previous waited for a slot")
	assert.Equal(t, v, again)
	slots.give()
	again, ok = src.SourceVersion(context.Background(), req, "")
	require.True(t, ok, "a slot given back was not taken")
	assert.Equal(t, v, again)
	assert.Len(t, slots, maxVersionHashes-1, "the hash did not give its slot back")
}
