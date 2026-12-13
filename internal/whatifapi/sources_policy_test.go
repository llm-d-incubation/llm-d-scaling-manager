package whatifapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// GET /v1/sources says the policy the controller replay runs at, so the
// panel asks the replay by default only where serve was given --policy:
// without it the replay is no plan, and it priced dozens of fleets ahead of
// the What-if on every load.
func TestSourcesCarryTheControllerPolicy(t *testing.T) {
	for _, src := range []string{ControllerPolicyFile, ControllerPolicyDefaults} {
		h := New(Config{Resolver: &listingResolver{}, ControllerPolicy: &ControllerPolicy{ScaleUpThreshold: 0.85, ScaleDownBoundary: 0.7, Source: src}}).Handler()
		rec := get(h, "/v1/sources", "")
		require.Equal(t, http.StatusOK, rec.Code)
		var out SourcesResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
		require.NotNil(t, out.ControllerPolicy, "%s", rec.Body.String())
		require.Equal(t, src, out.ControllerPolicy.Source)
	}
	rec := get(New(Config{Resolver: &listingResolver{}}).Handler(), "/v1/sources", "")
	require.NotContains(t, rec.Body.String(), "controllerPolicy")
}
