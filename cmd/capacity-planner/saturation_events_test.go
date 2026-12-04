package main

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// --saturation-events adds the decode answer's saturation events and moves
// nothing else: without it the output is the one before the flag, with it
// the same output plus the one key. The ols-sweep golden never queued to the
// threshold (a queue of 3 at most against 5), so the key reads no events:
// an empty list, not an absent key and not an invented event.
func TestSaturationEvents_OptInAndAdditive(t *testing.T) {
	args := slices.Concat([]string{"replicas-to-slo", "--recording", olsSweep, "-o", "json"}, workedShape)
	plain, code := runCmd(t, args...)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, plain)
	}
	if strings.Contains(plain, `"saturation"`) {
		t.Fatalf("the key without the flag:\n%s", plain)
	}
	with, code := runCmd(t, append(args, "--"+saturationEventsFlag)...)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, with)
	}
	knee := decodeOutput(t, with).Roles[0].Results.Knee.Answer
	if knee == nil || knee.Saturation == nil || knee.Saturation.Events == nil || len(knee.Saturation.Events) != 0 {
		t.Fatalf("want an empty events list on the knee:\n%s", with)
	}
	// With the one key taken out, the output is the plain one, key for key.
	var a, b map[string]any
	if err := json.Unmarshal([]byte(plain), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(with), &b); err != nil {
		t.Fatal(err)
	}
	roles := b["roles"].([]any)
	knees := 0
	for _, r := range roles {
		ans := r.(map[string]any)["results"].(map[string]any)["knee"]
		if ans == nil {
			continue
		}
		if m, ok := ans.(map[string]any)["answer"].(map[string]any); ok {
			if _, ok := m["saturation"]; ok {
				delete(m, "saturation")
				knees++
			}
		}
	}
	if knees != 1 {
		t.Fatalf("the key on %d knees, want 1", knees)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("the flag moved more than its key:\nplain:\n%s\nwith:\n%s", plain, with)
	}
}
