package main

import (
	"context"
	"fmt"
	"io"
	"runtime/debug"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// version is the release this binary was built for, set at link time by the
// release (-X main.version=vX.Y.Z); a build from a checkout is "unreleased".
// It must match the controller whose recordings the planner replays: both
// are released under one tag.
var version = "unreleased"

// buildTime is when the binary was built (RFC 3339), set at link time
// (-X main.buildTime=...); empty where the build did not stamp it.
var buildTime = ""

// buildInfo is the build the version command prints, for the server to
// answer (GET /v1/version): the release, the commit, the build time where
// stamped, and the commit's own time where Go stamped it (vcs.time).
func buildInfo() whatifapi.BuildInfo {
	b := whatifapi.BuildInfo{Release: version, Commit: learnrec.Commit(), BuildTime: buildTime}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.time" {
				b.CommitTime = s.Value
			}
		}
	}
	return b
}

// runVersion prints the release and the commit the binary was built from.
func runVersion(_ context.Context, args []string, out, _ io.Writer) error {
	fs := newFlags("version", out)
	if ok, err := parse(fs, args); !ok {
		return err
	}
	_, err := fmt.Fprintf(out, "%s %s (commit %s)\n", progName, version, learnrec.Commit())
	return err
}
