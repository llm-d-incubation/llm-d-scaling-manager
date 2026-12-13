package whatifapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GET /v1/version answers the build the server was given (Config.Build),
// the one the CLI's version command prints, and every panel page has the
// element that shows it. The build time and the commit time are left out
// where not stamped. Other methods are not routed to it.
func TestVersionAnswersTheServersBuild(t *testing.T) {
	b := BuildInfo{Release: "v9.8.7", Commit: "22d7b7658fd9aba678ccccaa9a125bd7a808e217", BuildTime: "2026-12-13T09:00:00Z", CommitTime: "2026-12-13T07:25:46Z"}
	rec := get(New(Config{Resolver: &stubResolver{}, Build: b}).Handler(), VersionPath, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/json", strings.Split(rec.Header().Get("Content-Type"), ";")[0])
	assert.JSONEq(t, `{"schemaVersion": 1, "build": {"release": "v9.8.7", "commit": "22d7b7658fd9aba678ccccaa9a125bd7a808e217",
		"buildTime": "2026-12-13T09:00:00Z", "commitTime": "2026-12-13T07:25:46Z"}}`, rec.Body.String())

	rec = get(New(Config{Resolver: &stubResolver{}, Build: BuildInfo{Release: "unreleased", Commit: "unknown"}}).Handler(), VersionPath, "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"schemaVersion": 1, "build": {"release": "unreleased", "commit": "unknown"}}`, rec.Body.String())

	for _, page := range []string{"index.html", "panelview.html"} {
		assert.Contains(t, pageText(t, page), `id="buildver"`, "%s shows the build", page)
	}
}
