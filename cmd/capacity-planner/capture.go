package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/api"
	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource"
)

// schemeHTTPS is the scheme the bearer token and TLS are for.
const schemeHTTPS = "https"

// defaultTimeout is how long one HTTP request to Prometheus may take: a
// range query over a long window at a short step is slow, and Prometheus'
// own query timeout defaults to 2 minutes, so a little more than that.
const defaultTimeout = 150 * time.Second

// repeated is a flag that may be given more than once.
type repeated []string

// String implements flag.Value: the values given, joined by commas.
func (r *repeated) String() string { return strings.Join(*r, ",") }

// Set implements flag.Value: one more value.
func (r *repeated) Set(v string) error { *r = append(*r, v); return nil }

// captureFlags is capture's flags, as given.
type captureFlags struct {
	prometheus, tokenFile, caFile string
	// cookieFile is --grafana-cookie-file: a Grafana session cookie, in
	// place of the token.
	cookieFile               string
	insecure                 bool
	timeout                  time.Duration
	namespace                string
	ksm                      bool
	roleOf                   repeated
	from, to                 string
	step                     time.Duration
	policy                   string
	engine, engineArgs       string
	prefillEngineArgs        argsFlag
	batchCap                 int
	gpus                     gpusFlag
	accelerator              string
	vllmVersion, engineImage string
	// modelConfig is --model-config: the served model's config.json.
	modelConfig string
	force       bool
	out         string
	// lmcacheNamespace is capture's --lmcache-namespace.
	lmcacheNamespace string
	// engineDetail is capture's --record-engine-detail.
	engineDetail bool
	// routerDetail is capture's --record-router-detail.
	routerDetail bool

	// grafana is --grafana, Grafana's base URL in place of --prometheus,
	// and grafanaDataSource --grafana-datasource, the data source's name
	// or UID. resolveGrafana turns them into prometheus, and keeps the
	// client that found the data source in grafanaClient, so every request
	// goes through one session.
	grafana, grafanaDataSource string
	grafanaClient              *http.Client
	// grafanaKnown, serve's, is the file the data source resolveGrafana
	// found is kept in, and read back from where the Grafana session is
	// refused at start (knownDataSources); empty keeps none.
	grafanaKnown string
}

func runCapture(ctx context.Context, args []string, out, warn io.Writer) error {
	fs := newFlags("capture", out)
	var f captureFlags
	f.registerWindow(fs)
	fs.StringVar(&f.namespace, "namespace", "", "the namespace whose models to capture (required)")
	fs.IntVar(&f.batchCap, "batch-cap", 0, "the engine's batch cap (--max-num-seqs); 0 leaves the engine's default")
	fs.StringVar(&f.out, "o", "", "where to write the capture, gzipped JSON lines (required)")
	fs.StringVar(&f.modelConfig, modelConfigFlag, "", modelConfigUsage+"; recorded with every variant, which must all serve one model")
	fs.StringVar(&f.lmcacheNamespace, "lmcache-namespace", "", "the namespace LMCache's multi-process server runs in, "+
		"where its series are checked; --namespace when empty")
	fs.BoolVar(&f.engineDetail, "record-engine-detail", false, "also record vLLM's prefill, decode and NIXL transfer time "+
		"histograms, and each variant's engine configuration from llmsm_engine_config and vllm:cache_config_info, "+
		"once per change (five more range queries)")
	fs.BoolVar(&f.routerDetail, "record-router-detail", false, "also record the router's per-request prompt, cached-prompt "+
		"and output token histograms per model, and its prefix producers' predicted cached tokens histogram per producer, "+
		"at every step (four more range queries, in --namespace only)")
	if ok, err := parse(fs, args); !ok {
		return err
	}
	if err := f.resolveGrafana(ctx, warn); err != nil {
		return err
	}
	opts, err := f.options("capture", warn)
	if err != nil {
		return redactedError(err, f.prometheus)
	}
	opts.LMCacheNamespace = f.lmcacheNamespace
	opts.RecordEngineDetail = f.engineDetail
	opts.RecordRouterDetail = f.routerDetail
	// Written beside -o and renamed over it once whole: a failed or
	// cancelled capture leaves the file that was there.
	var sum *whatifsource.Summary
	err = writeFileAtomic(f.out, func(w io.Writer) error {
		var err error
		sum, err = whatifsource.Capture(ctx, opts, w)
		return err
	})
	if err != nil {
		return redactedError(captureError(err), f.prometheus)
	}
	warnPrefillArgsBorrowed(warn, opts, sum.Variants)
	fmt.Fprintf(out, "captured %d steps of %s from %s to %s every %s: %d cycles, %d rows, %d variants, %d range queries, %d samples\n",
		sum.Steps, opts.Namespace, opts.From.Format(time.RFC3339), opts.To.Format(time.RFC3339), opts.Step,
		sum.Cycles, sum.Rows, len(sum.Variants), sum.RangeQueries, sum.Samples)
	for _, v := range sum.Variants {
		role := v.Role
		if role == "" {
			role = "both"
		}
		accel := v.Accelerator
		if v.AcceleratorMiB > 0 {
			accel = fmt.Sprintf("%s (%d MiB)", accel, v.AcceleratorMiB)
		}
		fmt.Fprintf(out, "  %s/%s  %s  %d GPU %s  %s\n", v.ModelID, v.Name, role, v.GpuCount, accel, engineText(&v.Params))
	}
	for _, flag := range sum.Flags {
		fmt.Fprintf(out, "  flag: %s\n", flag)
	}
	for _, note := range sum.Notes {
		fmt.Fprintf(out, "  note: %s\n", note)
	}
	lines, present, absent := whatifsource.OptionalText(sum.Optional)
	fmt.Fprintf(out, "optional series (cache tiers, offloading, KV transfer, TTFT outside the engines): %d present, %d absent, %d unchecked\n",
		present, absent, len(sum.Optional)-present-absent)
	for _, line := range lines {
		fmt.Fprintf(out, "  %s\n", line)
	}
	if opts.RecordEngineDetail {
		fmt.Fprintf(out, "engine configurations recorded: %d\n", sum.EngineConfigs)
	}
	fmt.Fprintln(out, whatifsource.ControllerText(sum.Controller))
	for _, line := range whatifsource.ControllerVariantsText(sum.ControllerVariants) {
		fmt.Fprintf(out, "  %s\n", line)
	}
	fmt.Fprintf(out, "wrote %s\n", f.out)
	return nil
}

// captureError is a failed capture's error with capture's exit code: 2 for
// the caller's input (whatifsource.IsInputError, or a usage error such as
// an output that cannot be created), 1 for anything else, a failed query
// included.
func captureError(err error) error {
	var u usageError
	switch {
	case whatifsource.IsInputError(err):
		return usageError{fmt.Errorf("capture: %w", err)}
	case errors.As(err, &u):
		return usageError{fmt.Errorf("capture: %w", u.error)}
	}
	return fmt.Errorf("capture: %w", err)
}

// windowFlags is the flags registerWindow registers but --prometheus, by
// name, read from the flag set it fills so that the two cannot disagree:
// the answer commands take them only with --prometheus.
func windowFlags() []string {
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	var f captureFlags
	f.registerWindow(fs)
	var names []string
	fs.VisitAll(func(fl *flag.Flag) {
		if fl.Name != "prometheus" {
			names = append(names, fl.Name)
		}
	})
	return names
}

// registerWindow registers the flags that say which window to read from
// Prometheus, and how: every capture flag but --namespace, --batch-cap and
// -o, which the answer commands register as flags of their own.
func (f *captureFlags) registerWindow(fs *flag.FlagSet) {
	fs.StringVar(&f.prometheus, "prometheus", "", "the Prometheus base URL (required)")
	fs.StringVar(&f.grafana, "grafana", "", "Grafana's https base URL, in place of --prometheus: the planner finds the Prometheus "+
		"data source itself and reads it through Grafana's data-source proxy, signed in with --grafana-cookie-file or --bearer-token-file")
	fs.StringVar(&f.grafanaDataSource, "grafana-datasource", "", "with --grafana, the Prometheus data source to read, by name or UID: "+
		"needed only where Grafana has several and none is the default")
	fs.StringVar(&f.tokenFile, "bearer-token-file", "", "a file holding a bearer token, sent to an https Prometheus only, and to its host only")
	fs.StringVar(&f.cookieFile, "grafana-cookie-file", "", "a file holding a Grafana browser session's grafana_session cookie, "+
		"in place of --bearer-token-file: sent to an https Grafana only, and to its host only; Grafana's rotations of it are written back to the file")
	fs.StringVar(&f.caFile, "ca-file", "", "a PEM file of the CAs that sign an https Prometheus' certificate, trusted in place of the system's")
	fs.BoolVar(&f.insecure, "insecure-skip-verify", false, "do not verify Prometheus' certificate (warned about on stderr)")
	fs.DurationVar(&f.timeout, "timeout", defaultTimeout, "how long one HTTP request to Prometheus may take")
	fs.BoolVar(&f.ksm, "kube-state-metrics", false, "read Pods, owners, readiness, GPUs and nodes from kube-state-metrics in the same Prometheus")
	fs.Var(&f.roleOf, "role-of", "ROLE=SELECTOR: the Pods the label selector picks serve ROLE (prefill, decode, both), as one variant; repeat per variant")
	fs.StringVar(&f.from, "from", "", "the window's start: RFC 3339 or Unix seconds, to the millisecond (required)")
	fs.StringVar(&f.to, "to", "", "the window's end: RFC 3339 or Unix seconds, to the millisecond (required)")
	fs.DurationVar(&f.step, "step", 15*time.Second, "the interval between cycles, taken as the run's optimize interval")
	fs.StringVar(&f.policy, "policy", "", "a scaling-policy entry (YAML), applied as the default entry; the defaults when absent")
	fs.StringVar(&f.engine, "engine", "vllm", "the inference engine the variants run: vllm or sglang")
	fs.StringVar(&f.engineArgs, "engine-args", "", "the engine's arguments, space-separated, for its parameters (kube-state-metrics has none); "+
		"the decode role's, and every role's without --prefill-engine-args")
	fs.Var(&f.prefillEngineArgs, "prefill-engine-args", "the prefill role's engine arguments, space-separated, in place of --engine-args; "+
		"given, even empty (the engine's defaults, not the decode role's arguments), --engine-args and --batch-cap are the decode role's only "+
		"and --batch-cap never applies to prefill")
	f.gpus = gpusFlag{n: 1}
	fs.Var(&f.gpus, "gpus-per-replica", "GPUs per replica: the whole group's for a LeaderWorkerSet (32 for 4 Pods x 8), not one Pod's; 1 where kube-state-metrics gives none, and given, it replaces what kube-state-metrics gives")
	fs.StringVar(&f.accelerator, "accelerator", "", "the accelerator, where kube-state-metrics gives none")
	fs.StringVar(&f.vllmVersion, "vllm-version", "", "the vLLM release the engines run (0.34), where kube-state-metrics shows none; it sets the defaults of the flags the engine is not given")
	fs.StringVar(&f.engineImage, "engine-image", "", "the engine container's image, where kube-state-metrics shows none; a vllm-openai tag names the vLLM release")
	fs.BoolVar(&f.force, "force", false, fmt.Sprintf("capture past %d steps times queries, or %d samples held in memory", whatifsource.MaxStepQueries, whatifsource.MaxSamples))
}

// options checks the flags and turns them into whatifsource.Options for
// the command cmd, writing what it warns about to warn. A capture also
// needs -o, which only capture has.
func (f captureFlags) options(cmd string, warn io.Writer) (whatifsource.Options, error) {
	var opts whatifsource.Options
	switch {
	case f.prometheus == "":
		return opts, usagef("%s needs --prometheus", cmd)
	case f.namespace == "":
		return opts, usagef("%s needs --namespace", cmd)
	case f.from == "" || f.to == "":
		return opts, usagef("%s needs --from and --to", cmd)
	case cmd == "capture" && f.out == "":
		return opts, usagef("capture needs -o")
	case f.step <= 0:
		return opts, usagef("--step %v is not positive", f.step)
	case f.timeout <= 0:
		return opts, usagef("--timeout %v is not positive", f.timeout)
	case !f.ksm && len(f.roleOf) == 0:
		return opts, usageError{whatifsource.ErrNoRoleMap}
	}
	from, err := parseTime(f.from)
	if err != nil {
		return opts, usagef("--from: %v", err)
	}
	to, err := parseTime(f.to)
	if err != nil {
		return opts, usagef("--to: %v", err)
	}
	if !to.After(from) {
		return opts, usagef("--to (%s) is not after --from (%s)", to.Format(time.RFC3339), from.Format(time.RFC3339))
	}
	for _, r := range f.roleOf {
		parsed, err := whatifsource.ParseRoleOf(r)
		if err != nil {
			return opts, usageError{err}
		}
		opts.RoleOf = append(opts.RoleOf, parsed)
	}
	if err := whatifsource.CheckRoleOf(opts.RoleOf); err != nil {
		return opts, usageError{err}
	}
	batchFlag := "--max-num-seqs"
	switch f.engine {
	case "vllm":
		opts.Engine = inferenceengine.EngineVLLM
	case "sglang":
		opts.Engine = inferenceengine.EngineSGLang
		batchFlag = "--max-running-requests"
	default:
		return opts, usagef("--engine %q is not vllm or sglang", f.engine)
	}
	if f.batchCap < 0 || f.gpus.n < 1 {
		return opts, usagef("--batch-cap must not be negative and --gpus-per-replica must be at least 1")
	}
	if f.vllmVersion != "" && !capacity.ParseVLLMVersion(f.vllmVersion).Known() {
		return opts, usagef("--vllm-version %q is not a vLLM release such as 0.34", f.vllmVersion)
	}
	opts.EngineArgs = strings.Fields(f.engineArgs)
	if f.prefillEngineArgs.set {
		// Not nil when given, even empty: a prefill engine run with no
		// arguments is not one run with the decode role's.
		opts.PrefillEngineArgs = append([]string{}, strings.Fields(f.prefillEngineArgs.s)...)
	}
	if opts.Engine == inferenceengine.EngineVLLM && len(opts.EngineArgs) == 0 {
		roles := "every role"
		if opts.PrefillEngineArgs != nil {
			roles = "the decode role"
		}
		fmt.Fprintf(warn, "capacity-planner: warning: no --engine-args: %s's engine fields (tensor parallel, memory share, "+
			"block, step budget, batch cap, KV connector) are vLLM's defaults, recorded as unresolved; "+
			"give the engine's arguments to record them\n", roles)
	}
	if f.batchCap > 0 && hasFlag(opts.EngineArgs, batchFlag) {
		fmt.Fprintf(warn, "capacity-planner: warning: --batch-cap %d and %s in --engine-args both set the batch cap, "+
			"and may disagree; give one of them\n", f.batchCap, batchFlag)
	}
	if f.policy != "" {
		p, err := readPolicy(f.policy)
		if err != nil {
			return opts, err
		}
		opts.Policy = &p
	}
	prom, err := f.client(warn)
	if err != nil {
		return opts, err
	}
	opts.Prometheus = prom
	opts.Namespace = f.namespace
	opts.From, opts.To, opts.Step = from, to, f.step
	opts.KubeStateMetrics = f.ksm
	opts.BatchCap, opts.GPUsPerReplica, opts.Accelerator = f.batchCap, f.gpus.n, f.accelerator
	opts.GPUsPerReplicaSet = f.gpus.set
	opts.VLLMVersion, opts.EngineImage = f.vllmVersion, f.engineImage
	if opts.ModelConfig, err = readModelConfigFlag(f.modelConfig); err != nil {
		return opts, err
	}
	opts.Force = f.force
	return opts, nil
}

// warnPrefillArgsBorrowed warns, once, when the capture found a prefill
// variant and gave it the decode role's --engine-args for want of
// --prefill-engine-args: its engine fields are recorded as unresolved. A
// fleet with no prefill variant is not warned.
func warnPrefillArgsBorrowed(warn io.Writer, opts whatifsource.Options, variants []learnreplay.CaptureVariant) {
	if opts.Engine != inferenceengine.EngineVLLM || opts.PrefillEngineArgs != nil || len(opts.EngineArgs) == 0 {
		return
	}
	for _, v := range variants {
		if domain.CanonicalRole(v.Role) == domain.RolePrefill {
			fmt.Fprintf(warn, "capacity-planner: warning: no --prefill-engine-args: prefill variant %s runs --engine-args, "+
				"the decode role's, and its engine fields are recorded as unresolved; give --prefill-engine-args to record them\n", v.Name)
			return
		}
	}
}

// hasFlag reports whether args sets flag, as --flag=value or --flag value.
func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag || strings.HasPrefix(a, flag+"=") {
			return true
		}
	}
	return false
}

// parseTime reads RFC 3339 or Unix seconds, fractions allowed, to the
// millisecond Prometheus keeps: a finer instant is truncated.
func parseTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC().Truncate(time.Millisecond), nil
	}
	sec, err := strconv.ParseFloat(s, 64)
	if err != nil || sec <= 0 {
		return time.Time{}, fmt.Errorf("%q is neither RFC 3339 nor Unix seconds", s)
	}
	return time.UnixMilli(int64(sec * 1000)).UTC(), nil
}

// client is the Prometheus API: TLS with the CA file or without
// verification, a timeout on every request, and the bearer token on https
// requests to Prometheus' own host only, as the controller sends it
// (internal/prometheus), or the Grafana session cookie under the same
// rules (grafanaSession). A token or cookie for an http Prometheus is
// refused: it would never be sent. With --grafana it is the client that
// found the data source (resolveGrafana).
func (f captureFlags) client(warn io.Writer) (promv1.API, error) {
	hc := f.grafanaClient
	if hc == nil {
		var err error
		if hc, err = f.httpClient(f.prometheus, warn); err != nil {
			return nil, err
		}
	}
	c, err := api.NewClient(api.Config{Address: f.prometheus, Client: hc})
	if err != nil {
		return nil, usageError{err}
	}
	return promv1.NewAPI(c), nil
}

// httpClient is the HTTP client for the Prometheus at raw, under client's
// rules; its transport is an accessCheck.
func (f captureFlags) httpClient(raw string, warn io.Writer) (*http.Client, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != schemeHTTPS) || u.Host == "" {
		return nil, usagef("--prometheus %q is not an http or https URL", raw)
	}
	if f.tokenFile != "" && f.cookieFile != "" {
		return nil, usagef("--bearer-token-file and --grafana-cookie-file both sign in: give one")
	}
	if u.Scheme != schemeHTTPS {
		switch {
		case f.tokenFile != "":
			return nil, usagef("--bearer-token-file is sent to an https Prometheus only, and %s is %s: use https, or drop the token", raw, u.Scheme)
		case f.cookieFile != "":
			return nil, usagef("--grafana-cookie-file is sent to an https Grafana only, and %s is %s: use https, or drop the cookie", raw, u.Scheme)
		case f.caFile != "" || f.insecure:
			return nil, usagef("--ca-file and --insecure-skip-verify are for an https Prometheus, and %s is %s", raw, u.Scheme)
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if u.Scheme == schemeHTTPS {
		if f.insecure {
			fmt.Fprintf(warn, "capacity-planner: warning: --insecure-skip-verify: %s's certificate is not verified; "+
				"anyone on the path can read and change what the capture reads\n", u.Host)
		}
		tc := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: f.insecure} //nolint:gosec // asked for by --insecure-skip-verify
		if f.caFile != "" {
			pem, err := os.ReadFile(f.caFile)
			if err != nil {
				return nil, usageError{err}
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, usagef("--ca-file %s holds no PEM certificate", f.caFile)
			}
			tc.RootCAs = pool
		}
		transport.TLSClientConfig = tc
	}
	var rt http.RoundTripper = transport
	if f.tokenFile != "" {
		b, err := os.ReadFile(f.tokenFile)
		if err != nil {
			return nil, usageError{err}
		}
		token := strings.TrimSpace(string(b))
		if token == "" {
			return nil, usagef("--bearer-token-file %s holds no token", f.tokenFile)
		}
		rt = bearer{base: transport, host: u.Host, token: token}
	}
	if f.cookieFile != "" {
		value, err := readGrafanaSession(f.cookieFile)
		if err != nil {
			return nil, err
		}
		rt = newGrafanaSession(transport, u, f.cookieFile, value, warn)
	}
	return &http.Client{Transport: accessCheck{base: rt, cookieFile: f.cookieFile}, Timeout: f.timeout}, nil
}

// bearer adds the token to https requests to Prometheus' own host only, so
// neither a redirect to plain http nor one to another host carries it. The
// HTTP client drops an Authorization header on a redirect to another host,
// but this round tripper sets it on every request it sends, the redirected
// ones included, so it checks the host itself.
type bearer struct {
	base  http.RoundTripper
	host  string
	token string
}

// RoundTrip implements http.RoundTripper: req with the token when it goes
// over https to Prometheus' host (compared without case, as a host name
// is), req as it is otherwise.
func (b bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme == schemeHTTPS && strings.EqualFold(req.URL.Host, b.host) {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.base.RoundTrip(req)
}

// accessCheck turns a response that refuses the request's credentials into
// whatifsource.ErrPrometheusAccess: every 401, and a 403 to any request but
// a POST. The Prometheus client asks a query by POST first and asks it
// again by GET on a 403, as a server that takes no POST answers, so a 403
// to a POST is left to that retry, and the GET's 403 is the refusal.
type accessCheck struct {
	base http.RoundTripper
	// cookieFile is --grafana-cookie-file, when the request signed in with
	// a Grafana session: its refusal says how to renew the session, and is
	// also whatifsource.ErrGrafanaSession.
	cookieFile string
}

// maxAccessMessage bounds the server's message an access error quotes.
const maxAccessMessage = 200

// RoundTrip implements http.RoundTripper.
func (a accessCheck) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := a.base.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	if err := a.refusal(req, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// refusal is the error resp is when it refuses req's credentials, having
// closed its body, and nil when it does not.
func (a accessCheck) refusal(req *http.Request, resp *http.Response) error {
	if resp.StatusCode != http.StatusUnauthorized && (resp.StatusCode != http.StatusForbidden || req.Method == http.MethodPost) {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	// A Grafana proxy names the refusal in a JSON message ("invalid API
	// key", "Access denied to datasource"); only that field is quoted.
	var body struct {
		Message string `json:"message"`
	}
	why := ""
	if json.Unmarshal(b, &body) == nil && body.Message != "" {
		m := body.Message
		if len(m) > maxAccessMessage {
			m = m[:maxAccessMessage]
		}
		why = fmt.Sprintf(" (%q)", m)
	}
	if a.cookieFile != "" {
		hint := "your Grafana user may not query this data source"
		if resp.StatusCode == http.StatusUnauthorized {
			hint = fmt.Sprintf("%s: it expired or was logged out; sign in to Grafana again, "+
				"and paste a fresh %s cookie value into %s: a running server reads it on its next request, "+
				"no restart needed", grafanaSessionEnded, grafanaSessionCookie, a.cookieFile)
		}
		return fmt.Errorf("%w: %w: %s answered %s%s (%s)", whatifsource.ErrPrometheusAccess, whatifsource.ErrGrafanaSession,
			req.URL.Host, resp.Status, why, hint)
	}
	return fmt.Errorf("%w: %s answered %s%s", whatifsource.ErrPrometheusAccess, req.URL.Host, resp.Status, why)
}

// argsFlag is a string flag that says whether it was given: an empty
// --prefill-engine-args is a role run with no arguments, not one that
// takes --engine-args.
type argsFlag struct {
	s   string
	set bool
}

func (a *argsFlag) String() string {
	if a == nil {
		return ""
	}
	return a.s
}

func (a *argsFlag) Set(s string) error {
	a.s, a.set = s, true
	return nil
}

// gpusFlag is --gpus-per-replica: its count, and whether it was given, which
// makes it replace what kube-state-metrics reads.
type gpusFlag struct {
	n   int
	set bool
}

func (g *gpusFlag) String() string {
	if g == nil {
		return ""
	}
	return strconv.Itoa(g.n)
}

func (g *gpusFlag) Set(s string) error {
	n, err := strconv.Atoi(s)
	if err != nil {
		return err
	}
	g.n, g.set = n, true
	return nil
}
