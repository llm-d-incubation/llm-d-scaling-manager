package controllerstatus

import (
	"strings"
	"testing"
)

// TestKEDAAbsentIsPublishedOnlyWhenSet: the key is absent unless the
// controller found KEDA absent at start, so a cluster with KEDA publishes
// what it did before.
func TestKEDAAbsentIsPublishedOnlyWhenSet(t *testing.T) {
	p, _ := newTestPublisher(t, &writes{})
	if got, found := p.Data()[KeyKEDAAbsent]; found {
		t.Fatalf("%s = %q before it was set, want it absent", KeyKEDAAbsent, got)
	}
	p.SetKEDAAbsent("every model is passive")
	if got := p.Data()[KeyKEDAAbsent]; !strings.Contains(got, "passive") {
		t.Errorf("%s = %q, want the detail", KeyKEDAAbsent, got)
	}
	var nilP *Publisher
	nilP.SetKEDAAbsent("x")
}
