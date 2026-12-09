package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/steadystate"
)

// seedIdentity is the writer a seed names (learnedStateWriter.Identity).
const seedIdentity = "capacity-planner seed"

// runSeed is `capacity-planner seed`: replay a recording through the
// controller's analyzers, at the controller's switches, and write what the
// saturation analyzer learned as a seed ConfigMap (LEARNED_STATE_SEED) --
// the controller's own snapshot document, keyed per variant by the engine
// configuration it was learned under.
func runSeed(ctx context.Context, args []string, out, warn io.Writer) error {
	fs := newFlags("seed", out)
	recording := fs.String("recording", "", "the learner recording (.jsonl or .jsonl.gz) to fit from (required)")
	name := fs.String("name", "", "the seed ConfigMap's name, the value of LEARNED_STATE_SEED (required)")
	namespace := fs.String("namespace", "", "the controller's namespace, where the seed must live (required)")
	switches := fs.String("switches", "", "the controller's "+config.AnalyzerSwitchesKey+", as it is set: the replay runs the analyzers under it, "+
		"so the state is what that controller would have learned; empty runs every switch at its default")
	dst := fs.String("o", "", "where to write the ConfigMap YAML; stdout when empty")
	if ok, err := parse(fs, args); !ok {
		return err
	}
	if *recording == "" || *name == "" || *namespace == "" {
		return usagef("-recording, -name and -namespace are required")
	}
	sets, rejected := steadystate.AnalyzerSwitchSets(config.ParseAnalyzerSwitches(*switches))
	if len(rejected) > 0 {
		return usagef("-switches: not a switch the controller takes: %s", strings.Join(rejected, ", "))
	}
	src, err := openRecording(*recording, false)
	if err != nil {
		return usageError{err}
	}
	defer func() { _ = src.Close() }()
	state, at, err := learnreplay.LearnedStateFrom(ctx, src.open, learnreplay.Options{Switches: sets})
	if err != nil {
		return err
	}
	cm, err := steadystate.LearnedStateSeedConfigMap(*name, *namespace, seedIdentity, state, at)
	if err != nil {
		return err
	}
	raw, err := yaml.Marshal(cm)
	if err != nil {
		return err
	}
	for _, doc := range cm.Data {
		sum := sha256.Sum256([]byte(doc))
		// The digest the controller logs as seedDigest when it reads the
		// seed, so a run can be matched to the seed it started from.
		fmt.Fprintf(warn, "%s: seed: %d variants as of %s, digest %s\n", progName, len(state.Config),
			at.UTC().Format("2006-01-02T15:04:05Z"), hex.EncodeToString(sum[:]))
	}
	if *dst == "" {
		_, err = out.Write(raw)
		return err
	}
	return writeFileAtomic(*dst, func(w io.Writer) error {
		_, err := w.Write(raw)
		return err
	})
}
