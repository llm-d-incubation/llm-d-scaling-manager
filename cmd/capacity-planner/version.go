package main

import (
	"context"
	"fmt"
	"io"
	"runtime/debug"
	"strconv"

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
// stamped, the commit's own time where Go stamped it (vcs.time), and
// whether the tree had changes not committed (vcs.modified).
func buildInfo() whatifapi.BuildInfo {
	b := whatifapi.BuildInfo{Release: version, Commit: learnrec.Commit(), BuildTime: buildTime}
	if info, ok := debug.ReadBuildInfo(); ok {
		withVCS(&b, info.Settings)
	}
	return b
}

// withVCS reads the commit time and the modified mark off Go's build
// settings into b.
func withVCS(b *whatifapi.BuildInfo, settings []debug.BuildSetting) {
	for _, s := range settings {
		switch s.Key {
		case "vcs.time":
			b.CommitTime = s.Value
		case "vcs.modified":
			b.Modified, _ = strconv.ParseBool(s.Value)
		}
	}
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
