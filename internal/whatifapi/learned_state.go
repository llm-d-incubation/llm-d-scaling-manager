package whatifapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// A live window's learned state is the analyzers' state the inputs are read
// from: learned from the window's anchor on, and carried from one read of
// the window to the next (LearnedInfo). A Resolver that keeps it
// (LearnedStates) exports it as a file, GET /v1/state/export, and loads one,
// POST /v1/state/import: the file holds the recording learned from (the
// cluster's metrics as read), and never a cookie, a token or more of the
// Prometheus URL than its scheme and host.

// LearnedInfo is what a live window's inputs say of the learned state they
// were read from.
type LearnedInfo struct {
	// Warm says the state was carried from an earlier read of the window,
	// fed only the cycles since; false, cold, says it was replayed from the
	// anchor in this read.
	Warm bool `json:"warm"`
	// From is the anchor: the first instant the state learned from. It is
	// fixed until the window is LearnedAnchorCap past it, and then moves to
	// the start of the window shown.
	From time.Time `json:"from"`
	// Cycles is the model's cycles the state learned from.
	Cycles int `json:"cycles"`
	// Origin is where a warm state was first read from: "memory" (an
	// earlier read of this server), "disk" (the cache the server started
	// on) or "import" (a state file loaded).
	Origin string `json:"origin,omitempty"`
	// FoldsAt is the cycle the self-check's folds were cut at: the cycles
	// learned when the anchor was set. The folds, and the self-check, move
	// only when the anchor does.
	FoldsAt int `json:"foldsAt"`
	// Replaced, on an import's answer, is the state the import replaced,
	// nil where the window held none.
	Replaced *LearnedReplaced `json:"replaced,omitempty"`
}

// LearnedAnchorCap is the longest span a live window's state learns over:
// past it, the anchor moves to the start of the window shown, and the
// state is learned again from there.
const LearnedAnchorCap = 6 * time.Hour

// The origins of a warm learned state (LearnedInfo.Origin).
const (
	LearnedFromMemory = "memory"
	LearnedFromDisk   = "disk"
	LearnedFromImport = "import"
)

// LearnedStates is a Resolver that keeps the learned state of its live
// windows, and exports and imports it.
type LearnedStates interface {
	// ExportState is the state file of the live window of namespace and
	// model ("" the only one kept), and its file name.
	ExportState(ctx context.Context, namespace, model string) ([]byte, string, error)
	// ImportState loads a state file, checked before it is used (the
	// Resolver's own refusals are InputErrors), for the model asked (""
	// any). A file older than the state the window holds (its span ends
	// earlier, or as late with fewer cycles) is refused with a
	// NewerStateError unless replaceNewer is set; then it replaces it, and
	// LearnedInfo.Replaced says what went.
	ImportState(ctx context.Context, file []byte, model string, replaceNewer bool) (LearnedInfo, error)
}

// LearnedReplaced is the state an import replaced: where its span ended
// and its cycles, and whether it was newer than the one loaded.
type LearnedReplaced struct {
	To     time.Time `json:"to"`
	Cycles int       `json:"cycles"`
	Newer  bool      `json:"newer"`
}

// ReasonNewerState is the reason of a 409 on POST /v1/state/import: the
// window holds a newer state than the file; StateReplaceNewerParam=true
// replaces it all the same.
const ReasonNewerState = "NewerStateHeld"

// StateReplaceNewerParam is the query parameter of POST /v1/state/import
// that confirms replacing a newer state with the older file.
const StateReplaceNewerParam = "replaceNewer"

// NewerStateError refuses a state file older than the state the window
// holds: answered 409 with ReasonNewerState. Held and File are the two
// spans' ends and cycles.
type NewerStateError struct {
	Held, File LearnedReplaced
}

func (e NewerStateError) Error() string {
	return fmt.Sprintf("the window holds a newer learned state (%d cycles to %s) than this file (%d cycles to %s): "+
		"not replaced; import again with %s=true to replace it",
		e.Held.Cycles, e.Held.To.UTC().Format(time.RFC3339), e.File.Cycles, e.File.To.UTC().Format(time.RFC3339), StateReplaceNewerParam)
}

// StateImportPath is the path a learned state is imported at. With
// Kubernetes authentication it is authorized as post, as an upload is: it
// changes what the server answers every user of the window.
const StateImportPath = "/v1/state/import"

// MaxStateFileBytes bounds a state file imported, as sent (gzipped).
const MaxStateFileBytes = 512 << 20

// handleStateExport is GET /v1/state/export?namespace=&model=: the file.
func (s *Server) handleStateExport(w http.ResponseWriter, r *http.Request) {
	l, ok := s.resolver.(LearnedStates)
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("this server keeps no learned state (no --prometheus)"))
		return
	}
	q := r.URL.Query()
	body, name, err := l.ExportState(r.Context(), q.Get("namespace"), q.Get("model"))
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	_, _ = w.Write(body)
}

// handleStateImport is POST /v1/state/import?model=: the file as the body,
// answered with the state it loaded, or refused with why.
func (s *Server) handleStateImport(w http.ResponseWriter, r *http.Request) {
	l, ok := s.resolver.(LearnedStates)
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("this server keeps no learned state (no --prometheus)"))
		return
	}
	// Only a script sends this type: no form a page posts across sites is
	// read (readJSONUpTo).
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/gzip" {
		writeError(w, http.StatusUnsupportedMediaType, fmt.Errorf("content type %q, want application/gzip", r.Header.Get("Content-Type")))
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxStateFileBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Errorf("a state file is at most %s", Quantity(MaxStateFileBytes)))
			return
		}
		writeError(w, http.StatusBadRequest, fmt.Errorf("request body: %w", err))
		return
	}
	replace := false
	if v := r.URL.Query().Get(StateReplaceNewerParam); v != "" {
		if replace, err = strconv.ParseBool(v); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("%s=%q, want true or false", StateReplaceNewerParam, v))
			return
		}
	}
	// Loading replays the recording the file holds.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(s.longDeadline))
	info, err := l.ImportState(r.Context(), body, strings.TrimSpace(r.URL.Query().Get("model")), replace)
	if err != nil {
		writeErr(w, err)
		return
	}
	out, err := marshal(info)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeBody(w, out)
}
