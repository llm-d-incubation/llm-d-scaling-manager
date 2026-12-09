package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// guideCommandLines is every capacity-planner command line in the bash
// blocks of the page, its continuation lines joined.
func guideCommandLines(page string) []string {
	var lines []string
	inBash, cur := false, ""
	for _, l := range strings.Split(strings.ReplaceAll(page, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "```"):
			inBash, cur = t == "```bash", ""
			continue
		case !inBash:
			continue
		}
		cur += " " + strings.TrimSuffix(t, `\`)
		if strings.HasSuffix(t, `\`) {
			continue
		}
		if strings.Contains(cur, "bin/capacity-planner ") {
			lines = append(lines, cur)
		}
		cur = ""
	}
	return lines
}

// Every flag a capacity-planner guide's command line passes is one its
// command defines: a page that passes serve a flag only the answer
// commands have fails at its reader's first copy.
func TestGuides_EveryCommandFlagIsDefined(t *testing.T) {
	pages, err := filepath.Glob("../../docs/guides/capacity-planner/*.md")
	require.NoError(t, err)
	require.NotEmpty(t, pages)
	helpFlag := regexp.MustCompile(`(?m)^  -([A-Za-z0-9-]+)`)
	quoted := regexp.MustCompile(`"[^"]*"|'[^']*'`)
	defined := map[string]map[string]bool{}
	checked := 0
	for _, page := range pages {
		b, err := os.ReadFile(page)
		require.NoError(t, err)
		for _, line := range guideCommandLines(string(b)) {
			_, rest, _ := strings.Cut(line, "bin/capacity-planner ")
			// One command line ends at a shell operator.
			for _, op := range []string{" && ", " | ", " ; ", " > ", " &"} {
				rest, _, _ = strings.Cut(rest, op)
			}
			// A quoted value (--engine-args "...") is no flag of its own.
			fields := strings.Fields(quoted.ReplaceAllString(rest, "VALUE"))
			if len(fields) == 0 {
				continue
			}
			cmd := fields[0]
			if _, ok := commands[cmd]; !ok {
				continue
			}
			if defined[cmd] == nil {
				text, code := runCmd(t, cmd, "-h")
				require.Equal(t, 0, code, "%s -h", cmd)
				defined[cmd] = map[string]bool{"h": true}
				for _, m := range helpFlag.FindAllStringSubmatch(text, -1) {
					defined[cmd][m[1]] = true
				}
			}
			for _, f := range fields[1:] {
				if !strings.HasPrefix(f, "-") {
					continue
				}
				name, _, _ := strings.Cut(strings.TrimLeft(f, "-"), "=")
				assert.True(t, defined[cmd][name], "%s: %s has no flag -%s, in: %s", filepath.Base(page), cmd, name, strings.TrimSpace(line))
				checked++
			}
		}
	}
	require.Greater(t, checked, 20, "the guides' command lines were not found")
	t.Logf("%d flags checked on %d commands", checked, len(defined))
}
