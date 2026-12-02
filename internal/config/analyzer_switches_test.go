package config

import (
	"slices"
	"testing"
)

// LLMSM_ANALYZER_SWITCHES is empty by default; the settings ConfigMap and the
// environment set it, the settings winning, and a change reads as needing a
// restart. Names are checked by the engine, not here.
func TestAnalyzerSwitchesKey(t *testing.T) {
	t.Run("empty when unset", func(t *testing.T) {
		t.Setenv("PROMETHEUS_BASE_URL", "https://prometheus:9090")
		cfg, err := Load(nil, "")
		if err != nil {
			t.Fatalf("Load() failed: %v", err)
		}
		if got := cfg.AnalyzerSwitches(); len(got) != 0 {
			t.Errorf("AnalyzerSwitches() = %v with the key unset, want none", got)
		}
	})

	t.Run("from the settings ConfigMap, over the environment", func(t *testing.T) {
		t.Setenv("PROMETHEUS_BASE_URL", "https://prometheus:9090")
		t.Setenv(AnalyzerSwitchesKey, "from-env")
		cfg, err := LoadWithSettings(nil, "", map[string]string{AnalyzerSwitchesKey: " b, a ,b\n c "})
		if err != nil {
			t.Fatalf("LoadWithSettings() failed: %v", err)
		}
		if got, want := cfg.AnalyzerSwitches(), []string{"b", "a", "c"}; !slices.Equal(got, want) {
			t.Errorf("AnalyzerSwitches() = %v, want %v", got, want)
		}
		if changed := cfg.SettingsRestartChanged(Settings{Restart: map[string]string{AnalyzerSwitchesKey: "a"}}); !slices.Contains(changed, AnalyzerSwitchesKey) {
			t.Errorf("SettingsRestartChanged() = %v, want %s: it is read only at start", changed, AnalyzerSwitchesKey)
		}
	})

	t.Run("any list is taken by the settings parser", func(t *testing.T) {
		s, rep := ParseSettings(map[string]string{AnalyzerSwitchesKey: "no-such-switch,slo-v2-nl-line"}, "default")
		if len(rep.Rejected) != 0 || len(rep.Unknown) != 0 {
			t.Fatalf("rejected %v unknown %v, want none", rep.Rejected, rep.Unknown)
		}
		if s.Restart[AnalyzerSwitchesKey] != "no-such-switch,slo-v2-nl-line" {
			t.Errorf("restart %v, want the list as written", s.Restart)
		}
	})
}

func TestParseAnalyzerSwitches(t *testing.T) {
	for in, want := range map[string][]string{
		"":              nil,
		" , ,":          nil,
		"a":             {"a"},
		"a,b":           {"a", "b"},
		"a b\tc\n":      {"a", "b", "c"},
		"b,a,b":         {"b", "a"},
		" a , , b ,a  ": {"a", "b"},
	} {
		if got := ParseAnalyzerSwitches(in); !slices.Equal(got, want) {
			t.Errorf("ParseAnalyzerSwitches(%q) = %v, want %v", in, got, want)
		}
	}
}

// The same entries in another order or spacing are no change; another entry
// is one, and so is the key going away.
func TestAnalyzerSwitchesKey_RestartChangeIsByEntries(t *testing.T) {
	t.Setenv("PROMETHEUS_BASE_URL", "https://prometheus:9090")
	cfg, err := LoadWithSettings(nil, "", map[string]string{AnalyzerSwitchesKey: "a,b=false"})
	if err != nil {
		t.Fatalf("LoadWithSettings() failed: %v", err)
	}
	changed := func(v string) bool {
		s := Settings{Restart: map[string]string{}}
		if v != "" {
			s.Restart[AnalyzerSwitchesKey] = v
		}
		return slices.Contains(cfg.SettingsRestartChanged(s), AnalyzerSwitchesKey)
	}
	if changed(" b=false  a ") {
		t.Error("reordered entries read as a change")
	}
	if !changed("a,b") {
		t.Error("b=false to b read as no change")
	}
	if !changed("") {
		t.Error("the key removed read as no change")
	}
}

// The environment alone sets it.
func TestAnalyzerSwitchesKey_FromTheEnvironment(t *testing.T) {
	t.Setenv("PROMETHEUS_BASE_URL", "https://prometheus:9090")
	t.Setenv(AnalyzerSwitchesKey, "a, b=false")
	cfg, err := Load(nil, "")
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}
	if got, want := cfg.AnalyzerSwitches(), []string{"a", "b=false"}; !slices.Equal(got, want) {
		t.Errorf("AnalyzerSwitches() = %v, want %v", got, want)
	}
}
