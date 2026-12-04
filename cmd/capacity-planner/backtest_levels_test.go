package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The load driver's log: each LEVEL line starts a level that holds for its
// hold or until the next starts, and a RUNAWAY line cuts its level short.
// Every other line is passed over, CRLF line ends too.
func TestParseLevelLog(t *testing.T) {
	log := strings.Join([]string{
		"2026-11-20T10:00:00Z 3 levels, 840 s, 4000 requests, seed 7: alternating",
		"2026-11-20T10:00:05Z LEVEL 1 rate=4 in=1000 out=200 ca2=1 hold=300s",
		"2026-11-20T10:02:35Z STATUS level=1 ok=600 (+120) err=0 inflight=3",
		"2026-11-20T10:05:05Z LEVEL 2 rate=4 in=4000 out=50 ca2=1 hold=300s\r",
		"2026-11-20T10:09:00Z LEVEL 3 rate=8.5 in=1000 out=200 ca2=1.5 hold=240s",
		"2026-11-20T10:11:00Z RUNAWAY level=3 rule=inflight inflight=512",
		"2026-11-20T10:11:15Z RUNAWAY level=3 rule=inflight inflight=600",
	}, "\n")
	got, err := parseLevelLog([]byte(log))
	require.NoError(t, err)
	at := func(s string) time.Time { x, _ := time.Parse(time.RFC3339, s); return x }
	assert.Equal(t, []whatifapi.BacktestLevel{
		{N: 1, Start: at("2026-11-20T10:00:05Z"), End: at("2026-11-20T10:05:05Z"), Rate: 4, PromptTokens: 1000, OutputTokens: 200},
		{N: 2, Start: at("2026-11-20T10:05:05Z"), End: at("2026-11-20T10:09:00Z"), Rate: 4, PromptTokens: 4000, OutputTokens: 50},
		{N: 3, Start: at("2026-11-20T10:09:00Z"), End: at("2026-11-20T10:11:00Z"), Rate: 8.5, PromptTokens: 1000, OutputTokens: 200},
	}, got)

	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.log")
	require.NoError(t, os.WriteFile(empty, []byte("no levels here\n"), 0o600))
	_, err = readLevels(empty)
	require.Error(t, err)
	assert.Equal(t, 2, exitCode(err))
	assert.Contains(t, err.Error(), "holds no LEVEL line")
}

// A level backtest of the q32 staircase: without markers its levels are
// the rate changes; given as the driver's log, the same levels are the
// markers, and every step names its level and the share of its window
// inside it.
func TestBacktestStepsByLevels(t *testing.T) {
	var out strings.Builder
	args := append(slices.Clone(backtestQ32), "--steps-by", "levels", "-o", "json")
	require.NoError(t, run(t.Context(), args, &out, &out), out.String())
	var bt whatifapi.BacktestResponse
	require.NoError(t, jsonStrict([]byte(out.String()), &bt), out.String())
	require.NotNil(t, bt.Levels)
	assert.Equal(t, whatifapi.StepsByLevels, bt.StepsBy)
	assert.Equal(t, whatifapi.LevelsDetected, bt.Levels.Source)
	require.Greater(t, bt.Levels.Levels, 1, "the staircase has more than one level")
	assert.Equal(t, bt.Levels.Levels, len(bt.Steps)+len(bt.Levels.Skipped), "every level has a step or a reason")
	for _, s := range bt.Steps {
		require.NotNil(t, s.Level)
		assert.Equal(t, s.Level.Start, s.Start)
		assert.True(t, s.Level.Share > 0 && s.Level.Share <= 1, "level %d share %g", s.Level.N, s.Level.Share)
	}

	// The same levels, as the driver logs them.
	var log strings.Builder
	levels := make([]whatifapi.BacktestStepLevel, 0, len(bt.Steps))
	for _, s := range bt.Steps {
		levels = append(levels, *s.Level)
	}
	for _, l := range levels {
		fmt.Fprintf(&log, "%s LEVEL %d rate=5 in=1000 out=100 ca2=1 hold=%ds\n", l.Start.UTC().Format(time.RFC3339), l.N, int(l.End.Sub(l.Start).Seconds()))
	}
	path := filepath.Join(t.TempDir(), "driver.log")
	require.NoError(t, os.WriteFile(path, []byte(log.String()), 0o600))
	out.Reset()
	args = append(slices.Clone(backtestQ32), "--levels", path, "-o", "json")
	require.NoError(t, run(t.Context(), args, &out, &out), out.String())
	var marked whatifapi.BacktestResponse
	require.NoError(t, jsonStrict([]byte(out.String()), &marked), out.String())
	require.NotNil(t, marked.Levels)
	assert.Equal(t, whatifapi.LevelsGiven, marked.Levels.Source)
	require.NotEmpty(t, marked.Steps)
	for _, s := range marked.Steps {
		require.NotNil(t, s.Level)
		assert.Equal(t, "in=1000 out=100", s.Level.Shape)
	}

	// As text: the levels line, and each step's level.
	var text strings.Builder
	require.NoError(t, writeBacktestText(&text, &marked))
	assert.Contains(t, text.String(), "steps by load level (markers)")
	assert.Contains(t, text.String(), "of the window inside it]")
	t.Logf("%d levels detected, %d skipped; %d marked, %d skipped", bt.Levels.Levels, len(bt.Levels.Skipped), marked.Levels.Levels, len(marked.Levels.Skipped))
}
