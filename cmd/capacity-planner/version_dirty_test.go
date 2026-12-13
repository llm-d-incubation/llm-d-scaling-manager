package main

import (
	"runtime/debug"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// A binary built from a tree with changes not committed says so (9q review
// m7): GET /v1/version carried the commit alone, and a modified build read
// as that commit.
func TestBuildInfoCarriesModified(t *testing.T) {
	var b whatifapi.BuildInfo
	withVCS(&b, []debug.BuildSetting{{Key: "vcs.time", Value: "2026-12-13T07:00:00Z"}, {Key: "vcs.modified", Value: "true"}})
	if !b.Modified || b.CommitTime != "2026-12-13T07:00:00Z" {
		t.Errorf("build info %+v, want modified and the commit time", b)
	}
	var c whatifapi.BuildInfo
	withVCS(&c, []debug.BuildSetting{{Key: "vcs.modified", Value: "false"}})
	if c.Modified {
		t.Errorf("a clean tree reads modified: %+v", c)
	}
}
