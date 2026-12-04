package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The load driver's markers (hack/benchmark/staircase_load.py, read the
// same way by staircase_lib.parse_log): a LEVEL line as each level starts,
// and a RUNAWAY line where a stop rule ended one early.
var (
	levelLine   = regexp.MustCompile(`^(\S+) LEVEL (\d+) rate=(\S+) in=(\d+) out=(\d+) ca2=(\S+) hold=(\d+)s`)
	runawayLine = regexp.MustCompile(`^(\S+) RUNAWAY level=(\d+) `)
)

// readLevels is the levels in path: a JSON array of levels
// (whatifapi.BacktestLevel), or the load driver's log, whose LEVEL lines
// each start a level that holds for its hold, ends where the next starts
// if that is sooner, and ends at its RUNAWAY line where a stop rule cut it.
func readLevels(path string) ([]whatifapi.BacktestLevel, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, usageError{err}
	}
	if t := bytes.TrimSpace(b); len(t) > 0 && t[0] == '[' {
		var levels []whatifapi.BacktestLevel
		if err := json.Unmarshal(t, &levels); err != nil {
			return nil, usagef("--levels %s: %v", path, err)
		}
		if len(levels) == 0 {
			return nil, usagef("--levels %s holds no level", path)
		}
		return levels, nil
	}
	levels, err := parseLevelLog(b)
	if err != nil {
		return nil, usagef("--levels %s: %v", path, err)
	}
	if len(levels) == 0 {
		return nil, usagef("--levels %s holds no LEVEL line of the load driver's log, and is not a JSON array of levels", path)
	}
	return levels, nil
}

// parseLevelLog is the levels of the load driver's log b.
func parseLevelLog(b []byte) ([]whatifapi.BacktestLevel, error) {
	var levels []whatifapi.BacktestLevel
	stops := map[int]time.Time{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for line := 1; sc.Scan(); line++ {
		text := bytes.TrimRight(sc.Bytes(), "\r")
		if m := levelLine.FindSubmatch(text); m != nil {
			at, err := time.Parse(time.RFC3339, string(m[1]))
			if err != nil {
				return nil, fmt.Errorf("line %d: the time %q: %w", line, m[1], err)
			}
			n, _ := strconv.Atoi(string(m[2]))
			rate, err := strconv.ParseFloat(string(m[3]), 64)
			if err != nil {
				return nil, fmt.Errorf("line %d: the rate %q: %w", line, m[3], err)
			}
			in, _ := strconv.Atoi(string(m[4]))
			out, _ := strconv.Atoi(string(m[5]))
			hold, _ := strconv.Atoi(string(m[7]))
			levels = append(levels, whatifapi.BacktestLevel{N: n, Start: at.UTC(), End: at.UTC().Add(time.Duration(hold) * time.Second),
				Rate: rate, PromptTokens: in, OutputTokens: out})
			continue
		}
		if m := runawayLine.FindSubmatch(text); m != nil {
			n, _ := strconv.Atoi(string(m[2]))
			if _, seen := stops[n]; !seen {
				if at, err := time.Parse(time.RFC3339, string(m[1])); err == nil {
					stops[n] = at.UTC()
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for i := range levels {
		if i+1 < len(levels) && levels[i+1].Start.Before(levels[i].End) {
			levels[i].End = levels[i+1].Start
		}
		if t, ok := stops[levels[i].N]; ok && t.After(levels[i].Start) && t.Before(levels[i].End) {
			levels[i].End = t
		}
	}
	return levels, nil
}
