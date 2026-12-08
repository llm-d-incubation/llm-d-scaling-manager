package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/go-logr/logr"
	flag "github.com/spf13/pflag"
	"github.com/spf13/viper"
	ctrl "sigs.k8s.io/controller-runtime"
)

// flagBindings maps viper keys (= env var names = config file keys) to pflag names.
var flagBindings = map[string]string{
	"METRICS_BIND_ADDRESS":           "metrics-bind-address",
	"HEALTH_PROBE_BIND_ADDRESS":      "health-probe-bind-address",
	"LEADER_ELECT":                   "leader-elect",
	"LEADER_ELECTION_LEASE_DURATION": "leader-election-lease-duration",
	"LEADER_ELECTION_RENEW_DEADLINE": "leader-election-renew-deadline",
	"LEADER_ELECTION_RETRY_PERIOD":   "leader-election-retry-period",
	"REST_CLIENT_TIMEOUT":            "rest-client-timeout",
	"METRICS_SECURE":                 "metrics-secure",
	"WATCH_NAMESPACE":                "watch-namespace",
	"WATCH_NAMESPACES_LIVE":          "watch-namespaces-live",
	"LLMSM_KEDA_NAMESPACE":           "keda-namespace",
	"V":                              "v",
	"WEBHOOK_CERT_PATH":              "webhook-cert-path",
	"WEBHOOK_CERT_NAME":              "webhook-cert-name",
	"WEBHOOK_CERT_KEY":               "webhook-cert-key",
	"METRICS_CERT_PATH":              "metrics-cert-path",
	"METRICS_CERT_NAME":              "metrics-cert-name",
	"METRICS_CERT_KEY":               "metrics-cert-key",
}

const (
	// DefaultOptimizationInterval is the optimize-loop cadence used when
	// GLOBAL_OPT_INTERVAL is unset or unusable. It matches the value shipped in
	// config/base/manager/manager-configmap.yaml.
	DefaultOptimizationInterval = 15 * time.Second

	// MinOptimizationInterval is the shortest usable GLOBAL_OPT_INTERVAL. The
	// value drives the polling executor directly, so anything shorter would spin
	// the optimize loop against Prometheus and the API server.
	MinOptimizationInterval = time.Second
)

// sanitizeOptimizationInterval returns interval, or DefaultOptimizationInterval
// when it is unusable. raw is the value as written by the operator, logged so the
// cause is visible.
//
// Two misconfigurations land here: viper yields 0 for a value it cannot parse,
// and nanoseconds for a unit-less one ("15" parses as 15ns, which is positive and
// would otherwise look valid). Neither is worth refusing to start over — the
// controller keeps running at the default cadence and says so.
func sanitizeOptimizationInterval(interval time.Duration, raw string) time.Duration {
	if interval >= MinOptimizationInterval {
		return interval
	}
	ctrl.Log.Error(
		fmt.Errorf("GLOBAL_OPT_INTERVAL must be at least %v", MinOptimizationInterval),
		"Unusable optimization interval, using default",
		"value", raw,
		"parsed", interval,
		"default", DefaultOptimizationInterval,
	)
	return DefaultOptimizationInterval
}

// learnedHorizon returns the learned-state horizon key was set to, or 0 when
// it is unset or reads as zero. raw is the value as written and parsed what
// viper made of it.
//
// Zero means "use the default" downstream (capacity.Horizons.Sanitized), and
// says so silently, because an unset key is the ordinary case. But viper also
// returns 0 for a value it cannot parse -- `30d` and `7d` (Go has no day
// unit), `abc`, ` 24h` with a leading space -- and for a deliberate `0`. Those
// were set, so they are reported here, where the value as written is still
// known; Sanitized only ever sees the 0. A set value that parses to something
// non-zero is passed through as written, and Sanitized names it if it is below
// the floor.
func learnedHorizon(log logr.Logger, key, raw string, parsed time.Duration) time.Duration {
	if strings.TrimSpace(raw) == "" || parsed != 0 {
		return parsed
	}
	log.Error(
		fmt.Errorf("%s=%q is not a usable duration", key, raw),
		"Unusable learned-state horizon, using default",
		"key", key,
		"value", raw,
		"note", "write a Go duration with a unit, e.g. 168h for 7 days; there is no d unit, and 0 does not disable eviction")
	return 0
}

// ErrNoPrometheusURL is the load error when no source names Prometheus.
var ErrNoPrometheusURL = errors.New("prometheus configuration is required but not found")

// Load loads and validates the unified configuration.
// Precedence: flags > env > config file > defaults
// The main configuration is read from a mounted YAML file, but can be overridden
// by environment variables or command-line flags.
// Returns the loaded Config object.
// Returns error if required configuration is missing or invalid (fail-fast).
// flagSet may be nil (e.g. in tests that don't set CLI flags).
func Load(flagSet *flag.FlagSet, configFilePath string) (*Config, error) {
	return LoadWithSettings(flagSet, configFilePath, nil)
}

// LoadWithSettings is Load with the data of the settings ConfigMap
// (SettingsConfigMapName), nil when there is none. Its restart and advanced
// keys that are set and valid take precedence over the flags, the environment
// and config.yaml: settings > flags > env > config file > defaults. Its live
// keys are not read here; the ConfigMap reconciler puts them in force
// (Config.ApplySettings).
func LoadWithSettings(flagSet *flag.FlagSet, configFilePath string, settings map[string]string) (*Config, error) {
	cfg := &Config{}

	// A keda value in the settings that is neither auto nor absent stops the
	// start, as it does from LLMSM_KEDA: falling through to auto would take
	// the KEDA path on a cluster that serves KEDA, the one the operator
	// meant to refuse.
	if v, ok := settings[SettingKEDA]; ok {
		if _, err := ParseKEDAMode(v); err != nil {
			return nil, fmt.Errorf("config validation failed: the settings ConfigMap's %s: %w", SettingKEDA, err)
		}
	}

	if err := loadConfig(cfg, flagSet, configFilePath, settings); err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}

	// Validate required configuration (fail-fast)
	if err := Validate(cfg); err != nil {
		return nil, fmt.Errorf("config validation failed: %w", err)
	}

	ctrl.Log.Info("Configuration loaded successfully")
	return cfg, nil
}

// setLoaderDefaults sets the built-in default of every loader key that has one.
func setLoaderDefaults(v *viper.Viper) {
	v.SetDefault("METRICS_BIND_ADDRESS", "0")
	v.SetDefault("HEALTH_PROBE_BIND_ADDRESS", ":8081")
	v.SetDefault("LEADER_ELECT", false)
	v.SetDefault("LEADER_ELECTION_ID", "72dd1cf1.llm-d.ai")
	v.SetDefault("LEADER_ELECTION_LEASE_DURATION", 60*time.Second)
	v.SetDefault("LEADER_ELECTION_RENEW_DEADLINE", 50*time.Second)
	v.SetDefault("LEADER_ELECTION_RETRY_PERIOD", 10*time.Second)
	v.SetDefault("REST_CLIENT_TIMEOUT", 60*time.Second)
	v.SetDefault("METRICS_SECURE", true)
	v.SetDefault("WATCH_NAMESPACE", "")
	v.SetDefault("WATCH_NAMESPACES_LIVE", false)
	v.SetDefault("LLMSM_KEDA_NAMESPACE", "")
	v.SetDefault(KEDAModeKey, string(KEDAModeAuto))
	v.SetDefault("V", 0)
	v.SetDefault("WEBHOOK_CERT_PATH", "")
	v.SetDefault("WEBHOOK_CERT_NAME", "tls.crt")
	v.SetDefault("WEBHOOK_CERT_KEY", "tls.key")
	v.SetDefault("METRICS_CERT_PATH", "")
	v.SetDefault("METRICS_CERT_NAME", "tls.crt")
	v.SetDefault("METRICS_CERT_KEY", "tls.key")
	v.SetDefault("LLMSM_SCALE_TO_ZERO", DefaultScaleToZeroEnabled)
	v.SetDefault("LLMSM_LIMITED_MODE", false)
	v.SetDefault("LLMSM_STICKY_SCALE_DOWN", true)
	v.SetDefault("LLMSM_POOL_SELECTED_SUPPLY", true)
	v.SetDefault(AnalyzerSwitchesKey, "")
	v.SetDefault("LLMSM_PASSIVE", false)
	v.SetDefault("SCALE_FROM_ZERO_ENGINE_MAX_CONCURRENCY", 10)
	// Matches config/base/manager/manager-configmap.yaml so a deployment without
	// the ConfigMap key runs at the same cadence as the shipped default.
	v.SetDefault("GLOBAL_OPT_INTERVAL", DefaultOptimizationInterval.String())
	// Not read through viper's defaults (parsePrometheusCacheConfigFromViper
	// defaults them itself), but set here so a config.yaml value can be told
	// apart from the default (managerConfigContributes).
	cache := defaultPrometheusCacheConfig()
	v.SetDefault("PROMETHEUS_METRICS_CACHE_TTL", cache.TTL.String())
	v.SetDefault("PROMETHEUS_METRICS_CACHE_CLEANUP_INTERVAL", cache.CleanupInterval.String())
	v.SetDefault("PROMETHEUS_METRICS_CACHE_FETCH_INTERVAL", cache.FetchInterval.String())
	v.SetDefault("PROMETHEUS_METRICS_CACHE_FRESH_THRESHOLD", cache.FreshnessThresholds.FreshThreshold.String())
	v.SetDefault("PROMETHEUS_METRICS_CACHE_STALE_THRESHOLD", cache.FreshnessThresholds.StaleThreshold.String())
	v.SetDefault("PROMETHEUS_METRICS_CACHE_UNAVAILABLE_THRESHOLD", cache.FreshnessThresholds.UnavailableThreshold.String())
}

// loadConfig loads configuration with precedence:
// settings > flags > env > config file > defaults.
func loadConfig(cfg *Config, flagSet *flag.FlagSet, configFilePath string, settings map[string]string) error {
	cfg.mu.Lock()
	defer cfg.mu.Unlock()

	v := viper.New()
	setLoaderDefaults(v)

	// Load from config file (mounted in the container) — sits between env and
	// defaults in precedence. A path that does not exist is not an error: the
	// manager ConfigMap is optional now that the settings ConfigMap carries
	// the same values, and the Deployment mounts its volume optional
	// (config/base/manager/deployment.yaml). A directory at the path is what a
	// subPath mount of an absent ConfigMap leaves, so it counts as absent too.
	fileRead := false
	if configFilePath != "" {
		if st, statErr := os.Stat(configFilePath); errors.Is(statErr, fs.ErrNotExist) || (statErr == nil && st.IsDir()) {
			ctrl.Log.Info("No config file at the configured path; reading the settings ConfigMap, flags, environment and defaults",
				"path", configFilePath)
		} else {
			v.SetConfigFile(configFilePath)
			if err := v.ReadInConfig(); err != nil {
				return fmt.Errorf("failed to read config file %s: %w", configFilePath, err)
			}
			fileRead = true
			ctrl.Log.Info("Loaded config from file", "path", configFilePath)
		}
	}

	// Bind environment variables (precedence above config file, below flags)
	v.AutomaticEnv()

	// Bind pflag flags (precedence above env for explicitly-set flags)
	if flagSet != nil {
		for viperKey, flagName := range flagBindings {
			if f := flagSet.Lookup(flagName); f != nil {
				_ = v.BindPFlag(viperKey, f)
			}
		}
	}

	// The settings ConfigMap, above everything else.
	cfg.settings = loadSettingsLayer(v, flagSet, settings, fileRead)

	// Read resolved values into Config. WATCH_NAMESPACE is normalised once, here
	// (blanks, spaces and repeats dropped), so " , " is cluster scope everywhere
	// rather than namespace-scoped with no namespace.
	cfg.infrastructure = infrastructureConfig{
		metricsAddr:          v.GetString("METRICS_BIND_ADDRESS"),
		probeAddr:            v.GetString("HEALTH_PROBE_BIND_ADDRESS"),
		enableLeaderElection: v.GetBool("LEADER_ELECT"),
		leaderElectionID:     v.GetString("LEADER_ELECTION_ID"),
		leaseDuration:        v.GetDuration("LEADER_ELECTION_LEASE_DURATION"),
		renewDeadline:        v.GetDuration("LEADER_ELECTION_RENEW_DEADLINE"),
		retryPeriod:          v.GetDuration("LEADER_ELECTION_RETRY_PERIOD"),
		restTimeout:          v.GetDuration("REST_CLIENT_TIMEOUT"),
		secureMetrics:        v.GetBool("METRICS_SECURE"),
		watchNamespace:       NormalizeWatchNamespace(v.GetString("WATCH_NAMESPACE")),
		loggerVerbosity:      v.GetInt("V"),
		optimizationInterval: sanitizeOptimizationInterval(
			v.GetDuration("GLOBAL_OPT_INTERVAL"), v.GetString("GLOBAL_OPT_INTERVAL")),
		// Left as written when they parse, including below-floor values: the
		// analyzer sanitizes them field by field (capacity.Horizons.Sanitized)
		// and the engine logs which ones it replaced, so the floor lives with
		// the thing that owns the horizons rather than being enforced twice.
		// Unset reads 0, which it takes as "use the default" without a word.
		// A value that was set and reads as 0 -- unparseable, or a deliberate
		// 0 -- is reported here instead, with the value as written
		// (learnedHorizon): past this point it is indistinguishable from unset.
		learnedEpisodeGap: learnedHorizon(ctrl.Log, "LEARNED_STATE_EPISODE_GAP",
			v.GetString("LEARNED_STATE_EPISODE_GAP"), v.GetDuration("LEARNED_STATE_EPISODE_GAP")),
		learnedVariantTimeout: learnedHorizon(ctrl.Log, "LEARNED_STATE_VARIANT_TIMEOUT",
			v.GetString("LEARNED_STATE_VARIANT_TIMEOUT"), v.GetDuration("LEARNED_STATE_VARIANT_TIMEOUT")),
		learnedBucketRetention: learnedHorizon(ctrl.Log, "LEARNED_STATE_BUCKET_RETENTION",
			v.GetString("LEARNED_STATE_BUCKET_RETENTION"), v.GetDuration("LEARNED_STATE_BUCKET_RETENTION")),
		learnedStateSnapshot: v.GetBool("LEARNED_STATE_SNAPSHOT"),
		learnedStateSeed:     strings.TrimSpace(v.GetString("LEARNED_STATE_SEED")),
		kedaHPARepair:        v.GetBool("KEDA_HPA_REPAIR"),
		dsetRoleWriter:       v.GetBool("DSET_ROLE_WRITER"),
		kedaNamespace:        v.GetString("LLMSM_KEDA_NAMESPACE"),
		kedaMode:             KEDAMode(strings.TrimSpace(v.GetString(KEDAModeKey))),
		analyzerSwitches:     ParseAnalyzerSwitches(v.GetString(AnalyzerSwitchesKey)),
	}

	cfg.tls = tlsConfig{
		webhookCertPath: v.GetString("WEBHOOK_CERT_PATH"),
		webhookCertName: v.GetString("WEBHOOK_CERT_NAME"),
		webhookCertKey:  v.GetString("WEBHOOK_CERT_KEY"),
		metricsCertPath: v.GetString("METRICS_CERT_PATH"),
		metricsCertName: v.GetString("METRICS_CERT_NAME"),
		metricsCertKey:  v.GetString("METRICS_CERT_KEY"),
	}

	cfg.features = featureFlagsConfig{
		scaleToZeroEnabled:          v.GetBool("LLMSM_SCALE_TO_ZERO"),
		limitedModeEnabled:          v.GetBool("LLMSM_LIMITED_MODE"),
		stickyScaleDownEnabled:      v.GetBool("LLMSM_STICKY_SCALE_DOWN"),
		poolSelectedSupply:          v.GetBool("LLMSM_POOL_SELECTED_SUPPLY"),
		poolGroup:                   v.GetString("POOL_GROUP"),
		passive:                     v.GetBool("LLMSM_PASSIVE"),
		scaleFromZeroMaxConcurrency: v.GetInt("SCALE_FROM_ZERO_ENGINE_MAX_CONCURRENCY"),
	}

	cfg.saturation = scalingPolicyConfig{
		global:           make(ScalingPolicySet),
		globalPolicy:     make(ScalingPolicySet),
		namespaceConfigs: make(map[string]ScalingPolicySet),
	}

	// Prometheus cache config from config file / env / defaults
	cfg.prometheus.cache = parsePrometheusCacheConfigFromViper(v)

	// Prometheus connection config from config file / env
	promBaseURL := v.GetString("PROMETHEUS_BASE_URL")
	if promBaseURL == "" {
		return fmt.Errorf("%w: set %s in the %s ConfigMap "+
			"(or PROMETHEUS_BASE_URL in config.yaml or the environment)", ErrNoPrometheusURL, SettingPrometheusURL, SettingsConfigMapName())
	}
	cfg.prometheus.baseURL = promBaseURL
	cfg.prometheus.bearerToken = v.GetString("PROMETHEUS_BEARER_TOKEN")
	cfg.prometheus.tokenPath = v.GetString("PROMETHEUS_TOKEN_PATH")
	cfg.prometheus.insecureSkipVerify = v.GetBool("PROMETHEUS_TLS_INSECURE_SKIP_VERIFY")
	cfg.prometheus.allowHTTP = v.GetBool("PROMETHEUS_ALLOW_HTTP")
	cfg.prometheus.caCertPath = v.GetString("PROMETHEUS_CA_CERT_PATH")
	cfg.prometheus.clientCertPath = v.GetString("PROMETHEUS_CLIENT_CERT_PATH")
	cfg.prometheus.clientKeyPath = v.GetString("PROMETHEUS_CLIENT_KEY_PATH")
	cfg.prometheus.serverName = v.GetString("PROMETHEUS_SERVER_NAME")
	cfg.prometheus.queryNamespace = strings.TrimSpace(v.GetString("PROMETHEUS_QUERY_NAMESPACE"))

	return nil
}

// parsePrometheusCacheConfigFromViper reads Prometheus cache configuration from
// a viper instance (which may have loaded values from file, env, or defaults).
func parsePrometheusCacheConfigFromViper(v *viper.Viper) *CacheConfig {
	defaults := defaultPrometheusCacheConfig()

	config := &CacheConfig{
		TTL:                 parseDurationOrDefault(v.GetString("PROMETHEUS_METRICS_CACHE_TTL"), defaults.TTL),
		CleanupInterval:     parseDurationOrDefault(v.GetString("PROMETHEUS_METRICS_CACHE_CLEANUP_INTERVAL"), defaults.CleanupInterval),
		FetchInterval:       parseDurationOrDefault(v.GetString("PROMETHEUS_METRICS_CACHE_FETCH_INTERVAL"), defaults.FetchInterval),
		FreshnessThresholds: DefaultFreshnessThresholds(),
	}

	if t := v.GetString("PROMETHEUS_METRICS_CACHE_FRESH_THRESHOLD"); t != "" {
		config.FreshnessThresholds.FreshThreshold = parseDurationOrDefault(t, defaults.FreshnessThresholds.FreshThreshold)
	}
	if t := v.GetString("PROMETHEUS_METRICS_CACHE_STALE_THRESHOLD"); t != "" {
		config.FreshnessThresholds.StaleThreshold = parseDurationOrDefault(t, defaults.FreshnessThresholds.StaleThreshold)
	}
	if t := v.GetString("PROMETHEUS_METRICS_CACHE_UNAVAILABLE_THRESHOLD"); t != "" {
		config.FreshnessThresholds.UnavailableThreshold = parseDurationOrDefault(t, defaults.FreshnessThresholds.UnavailableThreshold)
	}

	return config
}

// parseDurationOrDefault parses a duration string and returns the default if parsing fails.
func parseDurationOrDefault(s string, def time.Duration) time.Duration {
	if s == "" {
		return def
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return def
	}
	return d
}

// defaultPrometheusCacheConfig returns default Prometheus cache configuration
func defaultPrometheusCacheConfig() *CacheConfig {
	return &CacheConfig{
		TTL:                 30 * time.Second,
		CleanupInterval:     1 * time.Minute,
		FetchInterval:       30 * time.Second,
		FreshnessThresholds: DefaultFreshnessThresholds(),
	}
}
