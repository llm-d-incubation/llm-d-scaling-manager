package domain

import (
	"strings"
	"testing"
)

// TestSourceWordsUnsetIsDefault holds a parameter the router configuration
// leaves unset to the words "default": the client's decode EPP sets no
// maxTokenConcurrency, and the panel read its token cap as "provided".
func TestSourceWordsUnsetIsDefault(t *testing.T) {
	unset := Param[float64]{Value: 1e6, Source: ParamProvided, Note: "maxTokenConcurrency not set: the router's default"}
	if w := unset.SourceWords(); !strings.HasPrefix(w, "default (") || !strings.Contains(w, "maxTokenConcurrency not set") {
		t.Errorf("an unset parameter reads %q, want it said as the router's default", w)
	}
	set := Param[float64]{Value: 20, Source: ParamProvided}
	if w := set.SourceWords(); w != "provided" {
		t.Errorf("a parameter the file sets reads %q, want provided", w)
	}
	other := Param[float64]{Value: 20, Source: ParamProvided, Note: "tokens mode: the cap is maxTokenConcurrency, not counted here"}
	if w := other.SourceWords(); w != "provided" {
		t.Errorf("a set parameter with another note reads %q, want provided", w)
	}
}
