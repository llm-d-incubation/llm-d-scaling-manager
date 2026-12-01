package preflight

import (
	"context"
	"strings"
	"testing"
)

// TestKEDACRD_PassiveWithoutKEDA: on a controller running passive without
// KEDA (issue #487), an absent CRD is "absent: passive only", a PASS, so the
// status reads ready, and the other keda.* checks do not apply. A model the
// configuration sets active still FAILs keda.crd, naming the model, and the
// other keda.* checks run. The preflight Job (no NoKEDA) FAILs as before.
// Negative control: on the parent commit, keda.crd FAILs in the first case
// and ready reads "not ready: keda.crd".
func TestKEDACRD_PassiveWithoutKEDA(t *testing.T) {
	others := []string{"keda.version", "keda.networkpolicy", "keda.mtls"}
	cases := []struct {
		name     string
		noKEDA   func() (bool, []string)
		want     Status
		detail   string
		othersNA bool
	}{
		{name: "passive only", noKEDA: func() (bool, []string) { return true, nil },
			want: Pass, detail: "absent: passive only", othersNA: true},
		{name: "a model set active", noKEDA: func() (bool, []string) { return true, []string{"team-a/acme/chat"} },
			want: Fail, detail: "team-a/acme/chat"},
		{name: "KEDA path kept (an error at start)", noKEDA: func() (bool, []string) { return false, nil },
			want: Fail, detail: "KEDA is not installed"},
		{name: "the preflight Job", want: Fail, detail: "KEDA is not installed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t).remove("CustomResourceDefinition", "scaledobjects.keda.sh")
			env := f.env(t)
			env.NoKEDA = tc.noKEDA
			rep := Run(context.Background(), env)
			r := only(t, rep, "keda.crd")
			if r.Status != tc.want || !strings.Contains(r.Detail, tc.detail) {
				t.Errorf("keda.crd %s %q, want %s containing %q", r.Status, r.Detail, tc.want, tc.detail)
			}
			_, ready := Summarize(rep)
			if namesKEDA := strings.Contains(ready, "keda.crd"); namesKEDA != (tc.want == Fail) {
				t.Errorf("ready %q: names keda.crd = %v, want %v", ready, namesKEDA, tc.want == Fail)
			}
			for _, name := range others {
				if got := notApplicable(rep, name); got != tc.othersNA {
					t.Errorf("%s not applicable = %v, want %v", name, got, tc.othersNA)
				}
			}
		})
	}
}

// TestKEDACRD_PresentIgnoresNoKEDA: with the CRD served, NoKEDA changes
// nothing: keda.crd passes on the CRD, and the other checks run.
func TestKEDACRD_PresentIgnoresNoKEDA(t *testing.T) {
	f := newFixture(t)
	env := f.env(t)
	env.NoKEDA = func() (bool, []string) { return false, nil }
	rep := Run(context.Background(), env)
	if r := only(t, rep, "keda.crd"); r.Status != Pass || strings.Contains(r.Detail, "passive only") {
		t.Errorf("keda.crd %s %q, want the CRD's PASS", r.Status, r.Detail)
	}
	if notApplicable(rep, "keda.version") {
		t.Error("keda.version skipped with KEDA present")
	}
}
