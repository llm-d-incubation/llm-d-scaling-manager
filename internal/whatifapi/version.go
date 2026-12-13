package whatifapi

import (
	"net/http"
)

// VersionPath is the route a server's build is read at.
const VersionPath = "/v1/version"

// BuildInfo is the build a server runs, as the CLI's version command prints
// it: the release it was linked for, the commit it was built from, and when.
type BuildInfo struct {
	// Release is the release the binary was linked for ("unreleased" from a
	// checkout).
	Release string `json:"release"`
	// Commit is the full commit the binary was built from, or "unknown".
	Commit string `json:"commit"`
	// BuildTime is when the binary was built (RFC 3339), where the build
	// stamped it; empty otherwise.
	BuildTime string `json:"buildTime,omitempty"`
	// CommitTime is the commit's own time (RFC 3339), where Go stamped it
	// into a binary built from a checkout; empty otherwise.
	CommitTime string `json:"commitTime,omitempty"`
	// Modified is true for a binary built from a tree with changes not
	// committed (vcs.modified): Commit is then not all it was built from.
	Modified bool `json:"modified,omitempty"`
}

// VersionResponse is GET /v1/version: the server's build, which every
// panel page shows in its header.
type VersionResponse struct {
	SchemaVersion int       `json:"schemaVersion"`
	Build         BuildInfo `json:"build"`
}

// handleVersion writes the server's build (Config.Build). It reads nothing
// and changes nothing.
func (s *Server) handleVersion(w http.ResponseWriter, _ *http.Request) {
	body, err := marshal(VersionResponse{SchemaVersion: SchemaVersion, Build: s.build})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeBody(w, body)
}
