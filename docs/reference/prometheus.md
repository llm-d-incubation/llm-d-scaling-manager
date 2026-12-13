# Prometheus integration

The scaling manager reads its inputs (vLLM, EPP) from Prometheus and publishes
its own metrics for Prometheus to scrape. This page covers connecting it to
Prometheus, securing that connection, every metric it publishes, and the shipped
alerts.

## Configuration

The scaling manager supports two methods for configuring Prometheus connectivity:

### 1. Environment variables (recommended)

Set the Prometheus settings as environment variables on the controller
Deployment:

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: scaling-manager-controller-manager
  namespace: <controller-namespace>
spec:
  template:
    spec:
      containers:
      - name: manager
        env:
        # Required: Prometheus server URL
        - name: PROMETHEUS_BASE_URL
          value: "https://prometheus-k8s.monitoring.svc.cluster.local:9091"

        # Optional: TLS configuration
        - name: PROMETHEUS_TLS_INSECURE_SKIP_VERIFY
          value: "false"  # production: verify, with PROMETHEUS_CA_CERT_PATH set.
                          # The shipped Kubernetes config sets "true"; see the table.

        - name: PROMETHEUS_CA_CERT_PATH
          value: "/etc/prometheus-certs/ca.crt"

        - name: PROMETHEUS_CLIENT_CERT_PATH
          value: "/etc/prometheus-certs/client.crt"

        - name: PROMETHEUS_CLIENT_KEY_PATH
          value: "/etc/prometheus-certs/client.key"

        - name: PROMETHEUS_SERVER_NAME
          value: "prometheus-k8s.monitoring.svc.cluster.local"

        # Optional: Bearer token authentication
        - name: PROMETHEUS_BEARER_TOKEN
          valueFrom:
            secretKeyRef:
              name: prometheus-token
              key: token
```

**Environment Variable Reference:**

| Variable | Required | Description | Default |
|----------|----------|-------------|---------|
| `PROMETHEUS_BASE_URL` | Yes | Prometheus server URL (HTTPS only in production) | - |
| `PROMETHEUS_ALLOW_HTTP` | No | Allow a plain `http://` `PROMETHEUS_BASE_URL` (dev/test only; cannot be combined with TLS settings or bearer token auth) | `false` |
| `PROMETHEUS_TLS_INSECURE_SKIP_VERIFY` | No | Skip TLS certificate verification. The binary and the shipped config (`config/base/manager/manager-configmap.yaml`) default to `false`. The installer sets `"true"` only for the kube-prometheus-stack it deploys itself on Kubernetes, which has no CA to give the controller, or, on an upgrade, a Prometheus the controller already ran unverified with no CA. Any other HTTPS Prometheus stays verified. In production set `"false"` and point `PROMETHEUS_CA_CERT_PATH` at the CA that signed Prometheus's certificate | `false`; `"true"` for the Prometheus the installer deploys on Kubernetes, or kept on an upgrade |
| `PROMETHEUS_CA_CERT_PATH` | No | Path to CA certificate for TLS verification | - |
| `PROMETHEUS_CLIENT_CERT_PATH` | No | Path to client certificate for mutual TLS | - |
| `PROMETHEUS_CLIENT_KEY_PATH` | No | Path to client private key for mutual TLS | - |
| `PROMETHEUS_SERVER_NAME` | No | Expected server name in TLS certificate | - |
| `PROMETHEUS_BEARER_TOKEN` | No | Bearer token for Prometheus authentication | - |

### 2. ConfigMap configuration

Or set them in the controller's ConfigMap, inside its `config.yaml` key (mounted
at `/etc/scaling-manager/config.yaml`). They are read at startup, so restart the controller
after a change.

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: scaling-manager-manager-config
  namespace: <controller-namespace>
data:
  config.yaml: |
    PROMETHEUS_BASE_URL: "https://prometheus-k8s.monitoring.svc.cluster.local:9091"
    PROMETHEUS_TLS_INSECURE_SKIP_VERIFY: "false"
    PROMETHEUS_CA_CERT_PATH: "/etc/prometheus-certs/ca.crt"
    PROMETHEUS_CLIENT_CERT_PATH: "/etc/prometheus-certs/client.crt"
    PROMETHEUS_CLIENT_KEY_PATH: "/etc/prometheus-certs/client.key"
    PROMETHEUS_SERVER_NAME: "prometheus-k8s.monitoring.svc.cluster.local"
```

Do not put a bearer token in the ConfigMap; use the Secret-backed env variable
above.

**Priority:** environment variables first, then the ConfigMap. With neither
setting `PROMETHEUS_BASE_URL`, the controller fails to start.

### Metrics Endpoint

The controller serves `/metrics` on port 8443 over HTTPS (`--metrics-secure=true`),
behind the Service `scaling-manager-controller-manager-metrics-service`. A caller needs a
bearer token whose identity may `get` the non-resource URL `/metrics`; anything
else gets `401`/`403`. To read it by hand, see
[Monitoring](monitoring.md#the-metrics-that-answer-specific-questions).

### ServiceMonitor configuration

The install ships the ServiceMonitor in
[`config/base/monitoring/servicemonitor.yaml`](../../config/base/monitoring/servicemonitor.yaml),
rendered as `scaling-manager-controller-manager-metrics-monitor` in the controller's namespace:
```yaml
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: scaling-manager-controller-manager-metrics-monitor
  namespace: <controller-namespace>
  labels:
    release: kube-prometheus-stack
spec:
  selector:
    matchLabels:
      control-plane: controller-manager
      app.kubernetes.io/name: scaling-manager
  endpoints:
  - port: https
    scheme: https
    interval: 10s
    path: /metrics
    bearerTokenFile: /var/run/secrets/kubernetes.io/serviceaccount/token
    tlsConfig:
      insecureSkipVerify: true
```

Prometheus scrapes with its own ServiceAccount token, so that account needs the
install's metrics-reader ClusterRole (`scaling-manager-metrics-reader-<hash>`, `get` on
`/metrics`; the suffix is per install). Pass
`PROMETHEUS_SA=<namespace>/<serviceaccount>` to grant your Prometheus
([installer options](install-options.md)). On Kubernetes the install binds it to the
first of these trusted sources:

1. `PROMETHEUS_SA`, when set;
2. the one non-default account of the Prometheus CRs in the namespace an
   explicitly set `PROMETHEUS_URL` addresses;
3. the kube-prometheus-stack this install deploys (`DEPLOY_PROMETHEUS=true`,
   with the URL in `MONITORING_NAMESPACE`).

A Prometheus the installer only detected is never granted. With none of the
three, it creates no binding and warns; `make check-prereqs` lists the binding
as optional.

Only those sources write or repoint the binding:

- A `make setup-prereqs` re-run with none of them (say an upgrade that left out
  the first install's `PROMETHEUS_SA` or `PROMETHEUS_URL`) **keeps** an existing
  binding and warns. The warning names the bound account, how to repoint it
  (`PROMETHEUS_SA=<namespace>/<serviceaccount>`, printed as the install's own
  `make setup-prereqs` command) and how to remove it
  (`kubectl delete clusterrolebinding scaling-manager-metrics-reader-rolebinding-<suffix>`).
- A binding the re-run cannot read is left alone and reported as unknown, with
  a `kubectl get clusterrolebinding <name> -o yaml` to check it.
- The controller-only phase (`make deploy-scaling-manager`) never reads, reports or patches
  the binding.



## Security considerations

### TLS configuration

**What ships:** the manager ConfigMap verifies (`PROMETHEUS_TLS_INSECURE_SKIP_VERIFY: "false"`).
For a Prometheus run by the Prometheus Operator, the installer gives the
controller the CA itself (next section), so the connection is verified with no
flags. It turns verification off for one Prometheus only, and only when it
cannot copy that CA: the kube-prometheus-stack it deploys itself
(`DEPLOY_PROMETHEUS=true`, and a `PROMETHEUS_URL` naming
`kube-prometheus-stack-prometheus.<MONITORING_NAMESPACE>.svc`).

On an upgrade, a Prometheus the controller already ran unverified with no CA
stays unverified unless the installer can copy its CA (see the
[upgrade note](upgrade-and-uninstall.md#prometheus-tls-verification-is-on-by-default)).

Any other HTTPS Prometheus stays verified, because the controller sends it a
token. If its certificate comes from a private CA the installer cannot find,
the install stops before it reports success, and the controller cannot connect
until you do one of these:

- name the CA: `PROMETHEUS_SECRET_NAME`/`PROMETHEUS_SECRET_NS` or
  `PROMETHEUS_CA_FILE` (next section), or mount it yourself and re-run with
  `PROMETHEUS_CA_CERT_PATH=<file>` (steps below), or
- re-run the install with `PROMETHEUS_TLS_INSECURE_SKIP_VERIFY=true`, on a
  development cluster only.

### Prometheus with TLS (e.g. kube-prometheus-stack on a managed GPU cloud)

A kube-prometheus-stack with web TLS (`prometheus.prometheusSpec.web.tlsConfig`)
needs no flags. The plain install command:

```bash
NAMESPACE=<namespace> make deploy-scaling-manager
```

does all of this:

1. **Address.** Picks the Service the certificate names, normally
   `<release>-kube-prometheus-stack-prometheus.<namespace>.svc[.cluster.local]`,
   never `prometheus-operated` when the certificate does not name it
   ([how the address is chosen](install-options.md#how-the-prometheus-address-is-chosen)).
2. **CA.** Copies the CA from the Secret the Prometheus resource's
   `web.tlsConfig` names: key `ca.crt`, else `tls.crt` (a self-signed serving
   certificate is its own CA). Only certificates are copied, never `tls.key`.
   The copy is Secret `scaling-manager-prometheus-ca` in the controller's namespace, mounted
   read-only at `/etc/scaling-manager-prometheus-ca`, with
   `PROMETHEUS_CA_CERT_PATH=/etc/scaling-manager-prometheus-ca/ca.crt` and verification on.
   On the [one-manifest install](../guides/kubectl-install/),
   `scaling-manager-admin.sh install --prometheus-ca FILE` creates the same
   Secret and sets `caFromSecret: "true"`.
3. **Probe.** Before it reports success, connects from a one-shot Pod in the
   controller's namespace with that CA and verification on. A refused
   certificate stops the install with the reason.

The Secret it copies from lives in the monitoring namespace. The admin phase
(`make setup-prereqs`, or a single-command install) can read it and makes the
copy; a later `INSTALL_PHASE=scaling-manager` run by a namespace admin uses that copy. Only
when no copy exists and the run may not read the source does it stop, printing
the command an admin runs. It never falls back to skipping verification.

Overrides, all optional:

| Variable | Use |
|---|---|
| `PROMETHEUS_URL` | the address, used as given (and still checked) |
| `PROMETHEUS_SECRET_NAME`, `PROMETHEUS_SECRET_NS` | the Secret to copy the CA from |
| `PROMETHEUS_CA_FILE` | a local CA file to copy instead |
| `PROMETHEUS_CA_CERT_PATH` | a CA you mount yourself; the installer copies nothing |
| `PROMETHEUS_TLS_PROBE=false`, `PROMETHEUS_TLS_PROBE_IMAGE` | skip the probe, or run it with another curl image |

To check whether this is your problem:

```bash
kubectl logs -n "$LLMSM_NS" deploy/scaling-manager-controller-manager | grep -m1 x509
```

No output means there is nothing to do.

Re-runs keep `PROMETHEUS_CA_CERT_PATH` and the verification setting the
controller runs with, for the same `PROMETHEUS_URL`, so a re-run does not undo
either ([upgrade note](upgrade-and-uninstall.md#prometheus-tls-verification-is-on-by-default)).
When a re-run changes a Prometheus setting, the installer restarts the
controller, which reads them only when it starts.

The installer warns about both cases during the install, and repeats it on the
`TLS:` line of the summary at the end: an HTTPS connection it does not verify,
and one it verifies with no CA set. The OpenShift overlays verify against the
service CA.

**Production Deployments:**
- Always use HTTPS endpoints (`https://`)
- Mount the CA that signed the Prometheus certificate into the controller, then point
  the controller at it (steps below)
- Never set `PROMETHEUS_TLS_INSECURE_SKIP_VERIFY=true` in production

**Mounting a Prometheus CA.** The controller runs with a read-only root filesystem,
so the CA must arrive as a volume. With the CA in `ca.crt` and the controller in
`$LLMSM_NS`:

```bash
# Store the CA in a Secret next to the controller
kubectl create secret generic prometheus-ca -n "$LLMSM_NS" --from-file=ca.crt=ca.crt

# Mount it into the manager container
kubectl patch deployment scaling-manager-controller-manager -n "$LLMSM_NS" --type=json -p='[
  {"op":"add","path":"/spec/template/spec/volumes/-","value":{"name":"prometheus-ca","secret":{"secretName":"prometheus-ca"}}},
  {"op":"add","path":"/spec/template/spec/containers/0/volumeMounts/-","value":{"name":"prometheus-ca","mountPath":"/etc/prometheus-certs","readOnly":true}}]'
```

Then re-run the install with the path. It writes
`PROMETHEUS_CA_CERT_PATH`, turns verification on and restarts the controller.
Add every other variable you installed with:

```bash
PROMETHEUS_CA_CERT_PATH=/etc/prometheus-certs/ca.crt NAMESPACE=<namespace> make deploy-scaling-manager
```

Without the installer, set `PROMETHEUS_CA_CERT_PATH: "/etc/prometheus-certs/ca.crt"`
and `PROMETHEUS_TLS_INSECURE_SKIP_VERIFY: "false"` in `scaling-manager-manager-config`
(key `config.yaml`), and restart the controller
(`kubectl rollout restart deployment/scaling-manager-controller-manager -n "$LLMSM_NS"`).

- **GitOps:** put the same volume and mount in a kustomize patch, as
  `config/components/openshift/deployment-patch.yaml` does for its serving cert.
- **Installer re-runs** keep both keys, because the controller runs with them.
  A volume and mount you added with `kubectl patch` survive re-runs. With
  GitOps, keep them in your overlay.

**The other direction, the controller's `/metrics`:** the shipped ServiceMonitor
scrapes it with `insecureSkipVerify: true`, because the controller generates a
self-signed serving certificate in memory. To verify that scrape, start the
controller with `--metrics-cert-path` pointing at a mounted certificate and put
its CA in the ServiceMonitor's `tlsConfig`, as the OpenShift overlay does with
the service CA.

**Development/Testing:**
- You may set `PROMETHEUS_TLS_INSECURE_SKIP_VERIFY=true` for local clusters
- Example (port-forwarding to Prometheus):
  ```bash
  # Terminal 1: Port forward Prometheus
  kubectl port-forward -n monitoring svc/prometheus-k8s 9091:9091

  # Terminal 2: Set environment for local development
  export PROMETHEUS_BASE_URL=https://127.0.0.1:9091
  export PROMETHEUS_TLS_INSECURE_SKIP_VERIFY=true
  ```
- If your Prometheus is reachable only over plain HTTP (e.g. `kube-prometheus-stack`'s
  default in-cluster service), install with
  `smt install --prometheus-url http://<prometheus>:9090 --allow-http`, on
  every `smt install` run. It sets the `prometheusAllowHTTP` setting and
  applies the controller without `PROMETHEUS_TOKEN_PATH`, which the release
  files set and the controller refuses to send over HTTP; it also repairs a
  controller already crash-looping on it. By hand: [Install in one
  namespace](../guides/install-in-namespace/README.md#2-settings-and-the-preflight-check).
  The controller also refuses `PROMETHEUS_TLS_INSECURE_SKIP_VERIFY`,
  `PROMETHEUS_SERVER_NAME`, a CA or client certificate beside an http URL; the
  preflight FAILs each with the command that removes it. Where each value is
  read from: [advanced configuration](configuration-advanced.md). Everything
  travels in cleartext, so use it only on a trusted network (dev/test or a
  secured in-cluster path).

### EPP metrics token

The controller scrapes the EPP's `/metrics` with the token of a dedicated
ServiceAccount, `scaling-manager-epp-metrics-reader`, whose only grant is `get` on the
`/metrics` non-resource URL. The token comes from a legacy
`kubernetes.io/service-account-token` Secret, `scaling-manager-epp-metrics-token`, mounted at
`/var/run/secrets/epp-metrics/token`. It **does not expire**, and it can read
`/metrics` endpoints and nothing else.

**To rotate it**, delete the Secret and re-apply the install (or `kubectl apply`
the Secret again). The token controller fills in a new token, and the old one
stops working once the Secret is gone. The controller re-reads the file on every
EPP scrape, so it picks up the new token once the kubelet updates the volume
(typically within a minute), with no restart.

**Why not a projected token:** a projected volume issues tokens only for the
Pod's own ServiceAccount. Switching would mean binding the reader role to the
controller's ServiceAccount and dropping the dedicated one, and the documented
`kubectl get secret scaling-manager-epp-metrics-token` reads (this page's monitoring
examples, the scale-to-zero and utilization-share guides) and the e2e suite all
use the Secret today.

### PromQL injection prevention

The scaling manager guards its queries against PromQL injection:

1. **Parameter Escaping**: All query parameters (namespace, model ID, variant name) are automatically escaped:
   - Backslashes are escaped: `\` → `\\`
   - Double quotes are escaped: `"` → `\"`

2. **Namespace Validation**: Namespace values are validated before use in PromQL queries to prevent malicious label matchers

**Example - Safe Query Construction:**
```go
// User input (potentially malicious)
namespace := `prod",malicious="value`

// the value is escaped automatically
escapedNamespace := EscapePromQLValue(namespace)
// Result: `prod\",malicious=\"value`

// Safe PromQL query
query := fmt.Sprintf(`vllm_kv_cache_usage{namespace="%s"}`, escapedNamespace)
// Result: vllm_kv_cache_usage{namespace="prod\",malicious=\"value"}
// Prometheus treats this as a literal string, preventing injection
```

This stops a crafted value from reading another namespace's metrics or adding
label matchers that change a query's result.



### The router's namespace label

The router (EPP) does not put a namespace on its own metrics. The controller
reads the `namespace` label Prometheus adds when it scrapes the router, and
uses it to tell apart two namespaces that serve the same model name. That
applies to the router's queue (`llm_d_epp_flow_control_queue_size` and
`_bytes`), its arrival rate, its latency series, and the
`LLMSMModelParkedWhileRequestsRefused` alert, which matches it to the model's
`exported_namespace`.

ServiceMonitors and PodMonitors add the label. If a custom scrape job drops it,
the arrival rate reads zero, and every namespace reads the router's queue as
its own. Keep the label on router series.

## llm-d-scaling-manager metrics

The metrics below describe the scaling manager's decisions and its own health.
All are served at `/metrics`.

### Notes on **name_space**s in metrics
On the scaling manager's metrics, `namespace` is the **controller's**
namespace. The workload's namespace is `exported_namespace`. An example, from a
test install whose controller ran in `scaling-manager-system`:
```text
{
  "metric": "llmsm_desired_replicas",
  "labels": {
    "accelerator_type": "A100",
    "container": "manager",
    "endpoint": "https",
    "exported_namespace": "llm-d-sim",    <==== model namespace
    "instance": "10.244.0.73:8443",
    "job": "scaling-manager-controller-manager-metrics-service",
    "namespace": "scaling-manager-system",  <=== controller namespace
    "pod": "scaling-manager-controller-manager-<hash>",
    "service": "scaling-manager-controller-manager-metrics-service",
    "variant_name": "scaling-manager-va"
  },
  "value": "2"
}
```

### Configuration metrics

### `llmsm_config_info`
- **Type**: Gauge
- **Description**: The scaling manager configuration information (value is always 1)
- **Labels**:
  - `analyzer_name`: Name of the saturation analyzer in use
  - `limiter_enabled`: Whether the limiter is enabled (`true`, `false`)
  - `scale_to_zero_enabled`: Whether scale-to-zero is enabled (`true`, `false`)
  - `analyzer_switches`: the analyzer switches `LLMSM_ANALYZER_SWITCHES` set at start, sorted and comma-separated, a switch set off as `name=false`; empty when none ([analyzer switches](configuration-advanced.md#analyzer-switches))
- **Use Case**: Info-style metric to expose the scaling manager configuration via labels for monitoring and debugging
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_config_info",
      "container": "manager",
      "endpoint": "https",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "limiter_enabled": "false",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "scale_to_zero_enabled": "false",
      "service": "scaling-manager-controller-manager-metrics-service"
    },
    "value": [
      1778846184.925,
      "1"
    ]
  }
  ```

### `llmsm_engine_config`
- **Type**: Gauge
- **Description**: The engine configuration each variant runs, as the scaling manager read it from the scale target's launch flags (value is always 1). One series per variant. The series stays while the variant exists, also through a cycle in which an analyzer does not report it, and goes on the next cycle that analyzes the model after the variant is removed, or when the model itself goes.
- **Labels**:
  - `namespace` (scraped as `exported_namespace`), `model_name`, `variant_name`: the variant
  - `accelerator`, `gpus`: the hardware its learned state is filed under. On a fleet whose pods sit on two GPU products this is the last product that resolved, not this cycle's reading, so it can differ from what discovery reports for the same variant
  - `fingerprint`: a 16-hex-digit digest of the labels below. Two variants of one model on the same `accelerator` and `gpus` with the same `fingerprint` run the same engine configuration as far as the scaling manager can tell, and may share a learned latency line when `enableLearnedStateReuse` is on ([scaling policy](scaling-policy.md))
  - `fingerprint_version`: the digest's format. A new version changes every fingerprint at once, so learned state keyed on the old ones starts cold after an upgrade. Version 4 added `max_num_active_seqs`; v0.10.2 and earlier publish 3
  - `engine`, `weight_dtype`, `quantization`, `gpu_memory_utilization`, `block_size`, `kv_cache_dtype`, `tensor_parallel_size`, `num_gpu_blocks_override`, `total_kv_tokens_override`, `effective_max_batched_tokens`, `max_num_seqs`, `max_num_active_seqs`, `max_model_len`, `enforce_eager`: the flags that are hashed, after defaults. `max_num_active_seqs` is vLLM's `--max-num-active-seqs`, `0` when it is not set or could not be read (an unread value is listed in `unresolved`, as for the other flags); a rollout that changes only it is a change of the engine's arguments
  - `unresolved`: the flags the scaling manager could not read, for example a value given as an unexpanded `$VARIABLE`. Those flags carry their defaults in the labels above. **Empty is the good case.** A variant with anything here is not used as a key for sharing a latency line
  - `image`: the engine container's image. Two variants with identical flags on different engine releases get different fingerprints
  - `data_parallel_size`, `pipeline_parallel_size`, `expert_parallel`, `speculative_config`, `kv_connector`, `kv_offloading_size`, `kv_offloading_backend`, `prefix_caching_disabled`: the layout and features of a wide-EP or P/D engine, also hashed. `speculative_config` is vLLM's `--speculative-config` re-encoded with sorted keys, or SGLang's `--speculative-*` flags as `key=value` pairs; `kv_connector` is the `kv_connector` of `--kv-transfer-config`, or SGLang's `--disaggregation-transfer-backend`
  - `model`, `model_revision`: the checkpoint served (vLLM's positional model or `--model`, SGLang's `--model-path`, and `--revision`). `model_unresolved` is `true` when it was given as a variable the scaling manager could not resolve, or after the flags where a flag may have taken it as its value; such a variant is not used as a key for sharing a latency line, and does not take another variant's measured capacity (two unread checkpoints may be an FP8 and a BF16 build of one model), though its own learned state is still restored after a restart
  - `sharing_unresolved`: flags read for identity whose value could not be interpreted, each as `flag="value as written"` -- typically a parallel size computed when the pod starts, such as `data_parallel_size="$((LWS_GROUP_SIZE * DP_SIZE_LOCAL))"`. As with `model_unresolved`, such a variant does not share a latency line or take another variant's measured capacity -- the same text can be a 2x8 group in one LeaderWorkerSet and a 4x8 group in another -- and its own learned state is still restored after a restart. vLLM's `-tp`, `-dp` and `-pp` and its `--speculative-config.<key>` spelling are read
  - `memory_layout`: flags that size or reshape what one replica holds and that no other label names, as sorted `key=value` pairs: vLLM's `--kv-cache-memory-bytes`, `--enable-eplb`, `--num-redundant-experts`, `--eplb-config` (re-encoded with sorted keys) and `--all2all-backend`, the `VLLM_ALL2ALL_BACKEND` env var (`env.VLLM_ALL2ALL_BACKEND`), and SGLang's `--enable-dp-attention` and `--moe-a2a-backend`. Empty is the common case. A value that cannot be read, including the env var set by `valueFrom`, goes to `sharing_unresolved` instead; one set by `envFrom` is not seen
  - Only the leader pod's flags are read; the workers of a LeaderWorkerSet group are taken to run the same ones
- **Use Case**: Answers "why did these two variants share (or not share) what they learned?" and "did the scaling manager read this engine's configuration correctly?". Compare `fingerprint` across variants of a model, and alert on a non-empty `unresolved`:
  ```promql
  llmsm_engine_config{unresolved!=""}
  ```

### `llmsm_config_optimization_interval_seconds`
- **Type**: Gauge
- **Description**: Optimization interval in seconds
- **Labels**: None (global configuration)
- **Use Case**: Track how frequently the optimization loop runs
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_config_optimization_interval_seconds",
      "container": "manager",
      "endpoint": "https",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service"
    },
    "value": [
      1778846184.925,
      "30"
    ]
  }
  ```

### Learned state

What the saturation analyzer learned, and where it came from. A variant priced
from a figure a sibling measured, and the snapshot that carries learned state
across a restart, are otherwise visible only in the logs.

### `llmsm_learned_state_borrowed`
- **Type**: Gauge
- **Description**: 1 while a variant is priced from a figure a sibling variant learned, on a replica that reported this cycle. That is a replica of its own; or, for a `k2` borrow, a warm-pool bridge while the bridge is all that carries the variant, since the variant's capacity is then the bridge's. Absent when the variant uses only its own figures, or has no replica reporting.
- **Labels**:
  - `namespace` (scraped as `exported_namespace`), `model_name`, `variant_name`: the variant that borrows
  - `quantity`: `k2` -- a sibling's measured k2, used only where it is lower than this variant's own capacity (`P2-borrow` in the [cycle log](cycle-log.md)); or `itl-line` -- a sibling's fitted ITL line, shared when `enableLearnedStateReuse` is on ([scaling policy](scaling-policy.md))
  - `donor`, `donor_namespace`: the sibling variant it was learned on. A k2 is borrowed only within the variant's own namespace. An ITL line is shared by engine configuration -- same model, accelerator, GPU count and configuration fingerprint -- so its lender can be any such variant, in this namespace or another, whatever its name
- **Use Case**: Answers "is this variant priced from its own measurement?" A canary or a newly scaled-out variant borrows until it saturates and measures for itself; one that borrows for days never saturates, which is the case the k2 borrow's relaxation exists for:
  ```promql
  llmsm_learned_state_borrowed{quantity="k2"}
  ```

### `llmsm_learned_state_borrow_relaxed`
- **Type**: Gauge
- **Description**: How far a variant's k2 borrow has relaxed back to its own figure: 0 at full strength for the first 30 minutes of serving, then rising linearly toward 1 over the next 6 hours of serving. Serving means a Ready replica of the variant's own with requests on it in that output-length bucket: a variant that is idle, parked or mid-rollout holds its place, so the gauge can stay flat overnight. When the relaxation completes the variant is on its own figure again: the borrow ends, and this series and the `k2` series of `llmsm_learned_state_borrowed` disappear, so the gauge never reads 1. When replicas in different output-length buckets borrow at different stages, the least relaxed is reported.
- **Labels**: `namespace` (scraped as `exported_namespace`), `model_name`, `variant_name`. Present only while `llmsm_learned_state_borrowed{quantity="k2"}` is.

### `llmsm_learned_state_k2_source`
- **Type**: Gauge
- **Description**: 1 for the source of the k2 a variant is priced on, named as the [cycle log](cycle-log.md) names it: `P1-obs` (measured this cycle), `P2-hist` (the variant's own earlier measurement), `P2-borrow` (a sibling's measurement), `P2-prior` (the variant's own measurement under engine arguments it no longer runs), `P3-k2` (derived from the engine flags), `P4-k1` (no k2: the KV cache, or the stored capacity estimate for an engine that publishes no cache configuration) or `P1-obs-unadmitted` (a saturated warm-pool bridge, or a saturated Ready replica of a variant mid-rollout, priced at its reading for one cycle where that is lower, and never recorded). It reads `k1-bound` when the k2, from whichever source, is at or above k1: the KV cache prices the replica, and `analyzer-result`'s `reason` still names the k2's source. It reads `planner-fill` when the replica was priced at the capacity planner's fill (the saturation analyzer's `decode-at-planner-fill` replay switch) rather than at min(k1, k2), whether the fill is under k1 or not. Taken from the lower-median replica by capacity, the one `reason` names; with an even replica count the price averages the central pair, and this is the lower of the two. One series per variant. Absent when no replica of the variant reported this cycle.
- **Labels**: `namespace` (scraped as `exported_namespace`), `model_name`, `variant_name`, `role`, `source`.
- **Use Case**: Answers "is this variant priced on a measurement, and whose?" `P3-k2` and `P4-k1` mean nothing has been measured for the output length being served.

### `llmsm_learned_state_k2_age_seconds`
- **Type**: Gauge
- **Description**: Seconds since the k2 a variant is priced on was last measured: the variant's own window for `P1-obs` and `P2-hist`, the donor's for `P2-borrow`, and the window the earlier measurement came from for `P2-prior`. It is the age of the measurement, not of its last use: a figure in use every cycle is read every cycle and still ages. Absent for `P3-k2`, `P4-k1`, `P1-obs-unadmitted`, `k1-bound` and `planner-fill`, where no measured k2 prices the replica. Like the other analyzer series, it is deleted on a cycle in which no replica of the model reported, and keeps its last value through a cycle whose collection or analysis failed -- so during a long collection outage it stops growing, and an alert on it does not fire; `LLMSMMetricsCollectionFailing` reports that outage instead.
- **Labels**: as `llmsm_learned_state_k2_source`.
- **Use Case**: A k2 is only ever measured while a replica is saturated, and a low k2 orders enough replicas that none saturates again -- so a too-low figure can price a fleet for weeks without anything correcting it. An old `P2-hist` at a large fleet is that case:
  ```promql
  llmsm_learned_state_k2_age_seconds{source="P2-hist"} > 86400
    and on (exported_namespace, model_name, variant_name)
  max by (exported_namespace, model_name, variant_name) (llmsm_analyzer_observed_replicas) > 4
  ```
  An old figure is not wrong by itself: a fleet sized correctly does not saturate either. The alert says where to look; a measurement is renewed only by a burst that saturates a replica.

### `llmsm_learned_state_last_admitted_timestamp_seconds`
- **Type**: Gauge
- **Description**: When the reading newest in the key that priced a variant was admitted, in Unix seconds, per learner. Read it as `time() - x`, the age of the evidence. Unlike `llmsm_learned_state_k2_age_seconds` it is a time, not an age, so it keeps growing through a stalled analyzer, a failed collection or a parked model. After a controller restart a restored figure shows a time older than the restart until its learner admits a reading; `restored: true` on its [`learner-write`](cycle-log.md#learner-write---v3) lines says the same. Each learner has its own meaning of admitted: `k2` a saturated reading, `mu` a completion rate written beside it (an exact repeat is not one, and mu's freshness is a different clock, logged and not published here), `itl`, `slo` and `throughput` a reading the saturation, slo or throughput analyzer's ITL line kept, `start` a replica start. An ITL line whose window has aged out, or holds nothing since a restart, rests on a held slope and reads when that slope was fitted. An ITL intercept restored on its own, with no line yet, reads when it was last fitted, from the restart's first cycle; one restored with no time shows no series until a line prices. An intercept put aside under other engine arguments and taken back keeps its time, so the next snapshot carries it; one a snapshot brought back already put aside has none. 0 means the figure has no stamp, as old as can be: a start estimate restored from a document without one. On a cycle no key priced the variant, the series keeps its last value. It goes when that key is forgotten (`llm-d.ai/forget-learned-state`) or evicted with no key in its place, including a key whose only window was set aside under other engine arguments, and when the variant is really gone: missing from the variants KEDA has called about, and its scale target (Deployment or LeaderWorkerSet) is deleted or being deleted. A variant or model parked at zero replicas keeps it, and so does a variant KEDA has stopped calling about while its scale target stands: a KEDA outage or a typo in a trigger does not resolve an alert on this series. A read of the target that fails, Forbidden included, keeps it. In every case a variant missing that way for 24 hours loses the series, so a ScaledObject deleted with its Deployment left behind ends there.
- **Labels**: `namespace` (scraped as `exported_namespace`), `model_name`, `variant_name`, `role`, `learner` (`k2`, `mu`, `itl`, `slo`, `throughput`, `start`). At most six series per variant: no key, bucket or pod is a label. A decode variant has `k2`, `mu`, `itl` and `start` once each has priced it, and `slo` and `throughput` when its policy lists those analyzers; a prefill variant has no `itl` or `slo`.
- **Use Case**: Evidence that has stopped renewing, whatever the reason:
  ```promql
  time() - llmsm_learned_state_last_admitted_timestamp_seconds{learner="mu"} > 86400
  ```
  An old figure is not wrong by itself: a fleet sized correctly does not saturate, and k2 and mu are measured only at saturation.

### `llmsm_learned_state_restores_total`
- **Type**: Counter
- **Description**: Variants whose restored learned state was checked against their engine configuration after a controller restart (`LEARNED_STATE_SNAPSHOT`, see [installer options](install-options.md#learned-state-across-a-restart)), counted on the variant's first cycle.
- **Labels**: `outcome`, each published at 0 from startup:
  - `whole`: the configuration matched; everything was restored;
  - `args`: the arguments matched on another engine image; everything but the ITL baseline was restored;
  - `prior`: the arguments differed; the measured capacity was kept as a lower-only figure (`P2-prior`), and the old saturated throughput holds the throughput floor hold-only -- it may keep the fleet, never grow it -- for at most 30 minutes plus 6 hours of serving;
  - `incomplete`: the configuration could not be read completely; the measured capacity and saturated throughput were kept as the variant's own when it runs the same unread configuration it was saved under, and otherwise as for `prior`; nothing, when the snapshot recorded no engine arguments for the variant;
  - `differs`: a snapshot from an older release whose configuration differs; only the measured capacity was kept, as a lower-only figure;
  - `seed-ignored`: entries from the seed ConfigMap (`LEARNED_STATE_SEED`) whose engine configuration is not the one the variant runs, whole and read completely; nothing was kept. A seed that matches counts as `whole`.
- **Use Case**: After a restart, `incomplete` or `differs` well above `whole` and `args` means the snapshot was mostly kept as lower-only figures -- flags the controller cannot resolve, or an upgrade that changed how configurations are identified. Many `prior` means many rollouts while the controller was down ([troubleshooting](troubleshooting.md#capacity-priced-high-after-a-restart)).

### `llmsm_learned_state_snapshot_bytes`, `llmsm_learned_state_snapshot_budget_bytes`, `llmsm_learned_state_snapshot_dropped_entries`
- **Type**: Gauge
- **Description**: The size of the learned-state snapshot document last written, the bound it had to fit (the smaller of 700 KiB and 900 KiB less what other versions' documents take of the ConfigMap), and how many entries that write left out to fit it, least recently used first. Set on each successful write; they read 0 until the first, and on a replica that is not the leader. An `llmsm_learned_state_snapshot_bytes` above 0 on the leader confirms the store is writing.
- **Use Case**: A fleet of a few hundred variants can reach the bound. Each write then leaves out the windows of the variants idle longest, which a restart prices at derived or k1 until they saturate again:
  ```promql
  max(llmsm_learned_state_snapshot_dropped_entries) > 0
    or max(llmsm_learned_state_snapshot_bytes / llmsm_learned_state_snapshot_budget_bytes) > 0.9
  ```

### `llmsm_learned_state_snapshot_errors_total`
- **Type**: Counter
- **Description**: Failed reads and writes of the learned-state snapshot ConfigMap `scaling-manager-learned-state`.
- **Labels**: `operation`: `read` or `write`. Both are published at 0 from startup.
- **Use Case**: A rising `write` count is typically Forbidden -- the Role `scaling-manager-learned-state-role` or its binding is missing: the snapshot is still read and restored (the manager Role reads it, in every install mode), but nothing learned since is kept, and the next restart restores it as it was when writing stopped. A rising `read` count is an API server or network error, or an edited or removed `scaling-manager-manager-role` in the controller's namespace; it blocks every write until a read succeeds, so the stored state is never overwritten from an empty memory. One exception: a snapshot that was read but cannot be parsed also counts as a `read` error, once, and is replaced by the next write (the log says `it will be replaced`). The shipped alert `LLMSMLearnedStateSnapshotFailing` fires on either:
  ```promql
  sum by (namespace, operation) (increase(llmsm_learned_state_snapshot_errors_total[15m])) > 0
  ```

### Metrics collection observability

### `llmsm_metrics_collection_duration_seconds`
- **Type**: Histogram
- **Description**: Duration of metrics collection operations in seconds
- **Labels**:
  - `query_type`: Type of metrics query being executed
- **Buckets**: 0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5
- **Use Case**: Monitor metrics collection performance and identify slow queries
- ***Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_metrics_collection_duration_seconds_bucket",
      "container": "manager",
      "endpoint": "https",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "le": "0.001",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "query_type": "cache_config",
      "service": "scaling-manager-controller-manager-metrics-service"
    },
    "value": [
      1778846184.925,
      "0"
    ]
  }
  ```

### `llmsm_metrics_collection_errors_total`
- **Type**: Counter
- **Description**: Total number of metrics collection errors
- **Labels**:
  - `query_type`: Type of metrics query that failed. `pod_list` is the controller's per-namespace Pod listing, a Kubernetes API read rather than a Prometheus query. `pool_list` is the per-namespace InferencePool listing that decides which replicas the router can reach; on a failure the namespace's supply is counted without that check. A pool kind the API server does not serve is not a failure. `router_latency` is the router's TTFT histogram and TPOT mean the `slo` analyzer reads. `learner_recording` is a query only a learner recording reads (the TTFT inputs: per-pod histograms and means, the API server's HTTP handler and end-to-end means, the router's TPOT, flow-control wait and request-processing histograms and its render mean, the flow-control pools; with `LEARNER_RECORDING_ROUTER_DETAIL=true`, the router's per-request token histograms too); these run only while `LEARNER_RECORDING_DIR` names a directory, so the series never appears otherwise, and a failure there leaves scaling untouched: it shows on this counter and does not raise `LLMSMMetricsCollectionFailing`. `ttft_inputs` is a per-pod query the shadow TTFT pricing reads (the queue minimum, the computed-prefill-token histogram, the KV transfer time, the mean queue time and the mean prefill time): these run in a namespace with a model whose policy has a TTFT target and lists the `slo` analyzer, and while recording. While recording, the mean queue and prefill time count here, not under `learner_recording`. The mean queue time also reaches scaling: the saturation analyzer's prefill busy-share bound subtracts it from the TTFT, so in a namespace with a TTFT target, for every model there, that bound rests on the measured queue, as it does on a recording. A failure does not raise `LLMSMMetricsCollectionFailing` either: the pricing reads the input as unknown and flags it, and the bound compares the whole TTFT, as in a namespace without a TTFT target. `slo_model_inputs` is a query only the slo analyzer's v2 latency models read, issued with its switch `slo-v2-inputs` on ([v2 latency models](#slo-analyzer-v2-latency-models)); its failure does not alert either, and the input reads missing. A `router_latency`, `learner_recording`, `ttft_inputs` or `arrival_rate` failure is counted once per query the controller ran, not once per model that read its result in the same cycle. Before the TTFT recorder (R1) `router_latency` counted once per model per failed query, so with several models in a namespace the same outage now reads a lower rate. `arrival_rate` counted once per model too until it was fixed (ev-shindin/llm-scaling-manager#461), so it also reads a lower rate on namespaces with several models
  - `reason`: Reason for the error. For `pod_list` and `pool_list`: `forbidden`, `unavailable` or `other`
- **Use Case**: Track metrics collection failures and identify problematic queries. A failed `pod_list` makes the controller treat every Pod in that namespace as Ready and present for the cycle, so a not-Ready Pod's saturated reading can become its variant's k2; a steady rate of `pod_list` errors (`reason="forbidden"` after an RBAC change) is worth an alert
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_metrics_collection_errors_total",
      "container": "manager",
      "endpoint": "https",
      "instance": "10.244.2.59:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "query_type": "kv_cache",
      "reason": "bad_data",
      "service": "scaling-manager-controller-manager-metrics-service"
    },
    "value": [
      1778854211.669,
      "3"
    ]
  }
  ```

### `llmsm_metrics_pods_discovered`
- **Type**: Gauge
- **Description**: Number of pods discovered for a namespace
- **Labels**:
  - `namespace`: Kubernetes namespace
- **Use Case**: Monitor pod discovery to ensure all replicas are being tracked
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_metrics_pods_discovered",
      "container": "manager",
      "endpoint": "https",
      "exported_namespace": "llm-d-sim-dual",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service"
    },
    "value": [
      1778846184.925,
      "1"
    ]
  }
  ```

### `llmsm_metrics_freshness_status`
- **Type**: Gauge
- **Description**: Freshness status of metrics for each variant
- **Labels**:
  - `variant_name`: Name of the variant
  - `status`: Status of metrics freshness (`fresh`, `stale`, `missing`, `unavailable`)
- **Use Case**: Track metric staleness to ensure autoscaling decisions are based on current data
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_metrics_freshness_status",
      "container": "manager",
      "endpoint": "https",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service",
      "status": "fresh",
      "variant_name": "smoke-test-dual-shared-va"
    },
    "value": [
      1778846184.925,
      "2"
    ]
  }
  ```

### `llmsm_pod_mapping_miss_total`
- **Type**: Counter
- **Description**: Total number of pods whose metrics could not be attributed to a managed scaler — the pod locator's `ownerReferences` walk reached no owning HPA/ScaledObject. Makes the otherwise-silent skip observable.
- **Labels**:
  - `namespace`: Kubernetes namespace of the unattributed pod
  - `reason`: Why the pod was unattributed (currently always `unresolved`)
- **Use Case**: Alert on a rising rate of unattributed pods — usually a scaler missing the `llm-d.ai/managed` annotation, or a pod whose `ownerReferences` chain does not reach one
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_pod_mapping_miss_total",
      "container": "manager",
      "endpoint": "https",
      "instance": "10.244.2.59:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "exported_namespace": "llm-d-sim",
      "reason": "unresolved",
      "service": "scaling-manager-controller-manager-metrics-service"
    },
    "value": [
      1778854211.669,
      "2"
    ]
  }
  ```

### KEDA external scaler metrics

### `llmsm_scaler_undecided_answers_total`
- **Type**: Counter
- **Description**: `GetMetrics` answers the KEDA external scaler gave with no usable decision behind them. Without one the scaler answers the target's current replica count, so the HPA holds; this counts those answers. See [before the first decision](scaledobject-trigger.md#before-the-first-decision-and-the-fallback).
- **Labels**:
  - `namespace`: the ScaledObject's namespace (scraped as `exported_namespace`; see the note on namespaces above)
  - `reason`: `no-decision` (a target the scaling manager plans but has not decided yet, normally the first cycle after a restart or a leader change), `stale` (its last decision is older than the decision TTL, 60 s or three optimization intervals, whichever is longer: no engine is republishing it), or `not-managed` (the trigger metadata does not parse, so no engine will ever decide it)
- **Use Case**: Which reason, and how fast. A counter grows on every poll of every undecided target, so its rate says more about polling than about how many models are frozen: alert on `llmsm_scaler_undecided_targets`, not on this.

### `llmsm_scaler_undecided_targets`
- **Type**: Gauge
- **Description**: ScaledObjects the KEDA external scaler is currently answering without a usable decision (with the target's current replica count). A ScaledObject enters on an undecided `GetMetrics` answer and leaves on the next decided one, when it is no longer registered, or two minutes after its last undecided answer (KEDA stops asking about a target parked at zero or deleted). Read at scrape time; a namespace with none has no series.
- **Labels**:
  - `namespace`: the ScaledObject's namespace (scraped as `exported_namespace`)
- **Use Case**: Non-zero for a cycle or two after a restart or leader change is expected. Alert when it stays above 0 for 10 minutes: those models' replica counts are frozen. The shipped rules do, as `LLMSMScalerTargetsUndecided` (see [Alerting Rules](#alerting-rules)). `llmsm_scaler_undecided_answers_total` says why. The controller logs `external scaler has no decision for this target` each time a ScaledObject enters the set, naming it, and `external scaler has a decision for this target again` when it leaves on a decision.

  ```yaml
  - alert: LLMSMScalerTargetsUndecided
    expr: max by (exported_namespace) (llmsm_scaler_undecided_targets) > 0
    for: 10m
  ```

### `llmsm_scaler_panics_total`
- **Type**: Counter
- **Description**: Panics in the KEDA external scaler's gRPC handlers that were recovered and answered with `Internal`, so one failing call does not take the controller down. Any non-zero value is a bug; the stack trace is in the controller log under `KEDA external scaler handler panicked`.
- **Labels**:
  - `method`: the full gRPC method, for example `/externalscaler.ExternalScaler/GetMetrics`
- **Use Case**: Alert on any increase.

### `llmsm_scaler_tls_refusals_total`
- **Type**: Counter
- **Description**: TLS handshakes the KEDA external scaler refused, with scaler TLS on: a client without an accepted certificate, a plaintext dial, or a client that rejected the scaler's certificate (`remote error: tls: bad certificate`). A connection closed before it sent anything is not counted. The controller log names each refused client, at most once per remote host per minute (`refused a TLS handshake`).
- **Labels**: optional `controller_instance`
- **Use Case**: A steady rate beside served calls is a stray client (a ScaledObject without the `authenticationRef`, a probe). A steady rate with nothing served is `llmsm_scaler_keda_unreachable`.

### `llmsm_scaler_keda_unreachable`
- **Type**: Gauge
- **Description**: `1` while the external scaler, on mutual TLS, refused at least three TLS handshakes within the last five minutes, the first and last at least a minute apart, and served no call or open stream: no client, KEDA included, reaches it. One stray connection, or a prober that dials once, does not raise it. KEDA-driven discovery then finds no model (`No active Variants found` every cycle) and nothing scales, while every Pod reads Ready. `scalerUnreachable` in `scaling-manager-controller-status` carries the count and the last reason; the controller logs an error when it turns on. Evaluated every 15 seconds. With TLS off the series is absent, not `0`: alert on `== 1`, not on absence.
- **Labels**: optional `controller_instance`
- **Use Case**: Page on it. The shipped rules do, as `LLMSMExternalScalerUnreachable` (see [Alerting Rules](#alerting-rules)). Likely causes, by the last refusal reason: `remote error: tls: bad certificate` or `certificate signed by unknown authority` from KEDA's Pod, a KEDA operator that kept its connection, with the CA and client certificate it first read, after the scaler's CA changed (the namespace or the CA Secret was replaced): restart it. KEDA's copy of the certificates not matching the scaler: `make setup-prereqs`, then restart KEDA. `first record does not look like a TLS handshake`, a ScaledObject dialling the TLS address in plaintext ([troubleshooting](troubleshooting.md#scaledobject-ready-false-or-targets-unknown)).

  ```yaml
  - alert: LLMSMExternalScalerUnreachable
    expr: max by (namespace) (llmsm_scaler_keda_unreachable) == 1
    for: 5m
  ```

### KEDA HPA repair metrics

Published only while the [KEDA HPA repair](keda.md#the-controller-repair-keda_hpa_repair)
(`KEDA_HPA_REPAIR`) is on, by the leader.

### `llmsm_keda_unwired_hpas`
- **Type**: Gauge
- **Description**: HPAs KEDA built for a ScaledObject that names this scaler, with no External metric from the scaler, as of the last read of the namespace (every 30 seconds). Such an HPA scales on the CPU default, so the scaling manager's decisions reach nothing. An HPA younger than 30 seconds is not counted yet. When a namespace cannot be read, its last value stays: unread is unknown, not zero.
- **Labels**: `namespace` (the HPA's; scraped as `exported_namespace`), optional `controller_instance`
- **Use Case**: Above 0 for a minute or two after a controller restart is the repair at work. Above 0 for 10 minutes means KEDA did not re-derive the HPA: the shipped rules alert, as `LLMSMKEDAHPAUnwired`.

  ```yaml
  - alert: LLMSMKEDAHPAUnwired
    expr: max by (exported_namespace) (llmsm_keda_unwired_hpas) > 0
    for: 10m
  ```

### `llmsm_keda_hpa_rewires_total`
- **Type**: Counter
- **Description**: Annotations the repair put on an unwired HPA so KEDA derives it again. It asks once the HPA is 30 seconds old, then again after 30 seconds, doubling up to 10 minutes, until KEDA wires it.
- **Labels**: `namespace` (the HPA's; scraped as `exported_namespace`), `outcome`: `requested` (the HPA was annotated), `forbidden` (the controller may not patch HPAs), `failed` (any other error); optional `controller_instance`
- **Use Case**: `requested` says how often controller restarts leave HPAs unwired on your KEDA. Any `forbidden` means the controller has no `patch` on `horizontalpodautoscalers`: the repair was not turned on through the installer (`KEDA_HPA_REPAIR=true`), which grants it.

### `llmsm_keda_hpa_wiring_unread`
- **Type**: Gauge
- **Description**: `1` when the repair's last pass could not list the HPAs of a namespace or read a ScaledObject that owns one, so it does not know whether those HPAs are wired and repairs none of them; `0` when it read everything. The controller logs `Could not read every HPA or ScaledObject` when it turns on.
- **Labels**: optional `controller_instance`
- **Use Case**: The shipped rules alert after 15 minutes, as `LLMSMKEDAHPAWiringUnread`. Usually the controller has no `get` and `list` on `horizontalpodautoscalers`: the repair was not turned on through the installer (`KEDA_HPA_REPAIR=true`), which grants them.

### Passive mode

### `llmsm_passive_mode`
- **Type**: Gauge
- **Description**: `1` for the [passive mode](scaling-policy.md#passive) a variant's trigger is in, `0` for the other three. `active`: scaled as usual. `hold`: our trigger is alone on the ScaledObject and answers the live replica count, so nothing moves it. `observe`: our trigger sits beside others, answers `0`, and KEDA scales on the others. `observe-unsafe`: as `observe`, but a `scalingModifiers` formula names our trigger, which is unsupported. Published by the leader every cycle, for a passive variant at zero replicas too; a variant that leaves the fleet loses its series. An active variant at zero replicas has no series.
- **Labels**: `namespace`, `model_name`, `variant_name`, `mode`, optional `controller_instance`
- **Use Case**: Compare a passive model's would-be count with the real one, with nothing else installed. Join on `exported_namespace`, the workload's namespace ([why](#notes-on-name_spaces-in-metrics)):

```promql
# what the controller would run, minus what runs; max by drops the other
# labels (accelerator_type, pod, instance) so the two sides match one to one
max by (exported_namespace, variant_name) (llmsm_desired_replicas)
  - max by (exported_namespace, variant_name) (llmsm_current_replicas)
  and on(exported_namespace, variant_name)
  max by (exported_namespace, variant_name) (llmsm_passive_mode{mode=~"hold|observe|observe-unsafe"} == 1)
```

### Optimization metrics

### `llmsm_optimization_duration_seconds`
- **Type**: Histogram
- **Description**: Duration of optimization loop cycles in seconds
- **Labels**:
  - `status`: Status of the optimization cycle (`success`, `error`)
- **Buckets**: 0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10
- **Use Case**: Monitor optimization loop performance and identify slow optimization cycles
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_optimization_duration_seconds_bucket",
      "container": "manager",
      "endpoint": "https",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "le": "0.01",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service",
      "status": "success"
    },
    "value": [
      1778846184.925,
      "191"
    ]
  }
  ```

### `llmsm_models_processed`
- **Type**: Gauge
- **Description**: Number of models processed in the last optimization cycle
- **Labels**: None (global metric)
- **Use Case**: Track how many models are being processed per optimization cycle to understand workload
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_models_processed",
      "container": "manager",
      "endpoint": "https",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service"
    },
    "value": [
      1778846184.925,
      "1"
    ]
  }
  ```

### Saturation and capacity metrics

### `llmsm_saturation_utilization`
- **Type**: Gauge
- **Description**: Per-variant utilization ratio from saturation analysis: TotalDemand / TotalCapacity from the analyzer result — **unbounded above**, where > 1.0 means demand exceeds supply. The value is capacity-weighted, so it stays correct for mixed-capacity replicas.
- **Labels**:
  - `variant_name`: Name of the variant
  - `namespace`: Kubernetes namespace
  - `model_name`: Model name served by the variant
  - `accelerator_type`: Type of accelerator being used
- **Use Case**: Monitor KV cache utilization to understand saturation levels and trigger scaling decisions
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_saturation_utilization",
      "accelerator_type": "H100",
      "container": "manager",
      "endpoint": "https",
      "exported_namespace": "llm-d-sim-dual",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "model_name": "unsloth/Meta-Llama-3.1-8B",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service",
      "variant_name": "smoke-test-dual-shared-va"
    },
    "value": [
      1778846184.925,
      "0"
    ]
  }
  ```

### `llmsm_spare_capacity`
- **Type**: Gauge
- **Description**: Spare capacity; >0 indicates scale-down headroom (per-role for P/D-disaggregated models, model-level otherwise). Use the `unit` label to interpret the value: `continuous` → **token surplus** from the **Token-based analyzer** (`max(0, TotalSupply - TotalDemand/scaleDownBoundary)`); empty → a 0.0-1.0 threshold-relative fraction from the **Percentage-based analyzer** (`kvCacheThreshold - avg KV usage`).
- **Labels**:
  - `variant_name`: Name of the variant
  - `namespace`: Kubernetes namespace
  - `model_name`: Model name served by the variant
  - `unit`: `continuous` (Token-based analyzer — a token magnitude) or empty (Percentage-based analyzer — 0.0-1.0 fraction)
- **Use Case**: Track available capacity headroom to prevent saturation and optimize resource allocation
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_spare_capacity",
      "unit": "continuous",
      "container": "manager",
      "endpoint": "https",
      "exported_namespace": "llm-d-sim-dual",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "model_name": "unsloth/Meta-Llama-3.1-8B",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service",
      "variant_name": "smoke-test-dual-shared-va"
    },
    "value": [
      1778846184.925,
      "12000"
    ]
  }
  ```

### `llmsm_required_capacity`
- **Type**: Gauge
- **Description**: Required capacity; >0 indicates scale-up needed (per-role for P/D-disaggregated models, model-level otherwise). Use the `unit` label to interpret the value: `continuous` → **token demand** from the **Token-based analyzer**; `binary` → 0/1 scale-up signal from the **Percentage-based analyzer**.
- **Labels**:
  - `variant_name`: Name of the variant
  - `namespace`: Kubernetes namespace
  - `model_name`: Model name served by the variant
  - `unit`: `continuous` (Token-based analyzer — a token magnitude) or `binary` (Percentage-based analyzer — 0/1 signal)
- **Use Case**: Identify when additional capacity is needed and understand the magnitude of demand
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_required_capacity",
      "container": "manager",
      "endpoint": "https",
      "exported_namespace": "llm-d-sim-dual",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "model_name": "unsloth/Meta-Llama-3.1-8B",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service",
      "variant_name": "smoke-test-dual-shared-va"
    },
    "value": [
      1778846184.925,
      "0"
    ]
  }
  ```

### `llmsm_kv_cache_tokens_used`
- **Type**: Gauge
- **Description**: Total KV cache tokens currently in use across all replicas of a variant (sum of vLLM TokensInUse).
- **Labels**:
  - `variant_name`: Name of the variant
  - `namespace`: Kubernetes namespace
  - `model_name`: Model name served by the variant
- **Use Case**: Monitor absolute KV cache token usage across variant replicas
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_kv_cache_tokens_used",
      "container": "manager",
      "endpoint": "https",
      "exported_namespace": "llm-d-sim-dual",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "model_name": "unsloth/Meta-Llama-3.1-8B",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service",
      "variant_name": "smoke-test-dual-shared-va"
    },
    "value": [
      1778846184.925,
      "0"
    ]
  }
  ```

### Pipeline stage visibility metrics

### `llmsm_decisions_limited_total`
- **Type**: Counter
- **Description**: Total number of scaling decisions constrained by the limiter. This tracks how often the limiter prevents scaling actions due to resource constraints.
- **Labels**:
  - `variant_name`: Name of the variant
  - `namespace`: Kubernetes namespace
  - `limiter_name`: Name of the limiter that constrained the decision: a quota entry's `name`, or `gpu-limiter` for the physical limiter, or `node-fit` when the pools held the GPUs but no node held a whole replica ([A replica must fit one node](gpu-limiter.md#a-replica-must-fit-one-node)). Two Kueue borrowing rules, not scarcity, are named too: `pd-pair-borrows-whole` (a P/D pair borrows only whole, and its next pair would straddle guaranteed and borrowed capacity) and `lender-cannot-reclaim` (the free GPUs are lent only by `LowerPriority` lenders that do not outrank the model) ([quota limiter](quota-limiter.md))
  - The physical limiter goes by three names: its `type` in the `limiters:` list is `gpu-inventory` (or `inventory`), the controller status lists it under the `name` its entry gives it, and metrics, Events, `limitedBy` in the log and this label always call it `gpu-limiter`, whatever its entry is named. Name no quota entry `gpu-limiter`, `node-fit`, `pd-pair-borrows-whole` or `lender-cannot-reclaim`, so each value means one thing. Such an entry is rejected ([reserved names](quota-limiter.md#reserved-names)).
  - One value per decision. When two limiters leave exactly as little, this label names the first in the `limiters:` order; the `ResourceConstrained` Event and `limitedByAlso` in the `scaling-decision` line name the others.
- **Use Case**: Monitor how frequently resource limiters are constraining scaling decisions to understand capacity bottlenecks
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_decisions_limited_total",
      "container": "manager",
      "endpoint": "https",
      "exported_namespace": "llm-d-sim-dual",
      "instance": "10.244.2.60:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "limiter_name": "gpu-limiter",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service",
      "variant_name": "smoke-test-dual-shared-va"
    },
    "value": [
      1778855539.730,
      "1"
    ]
  }
  ```

### Suggested and provided replicas

For each variant the scaling manager decided this cycle, these series show
how many replicas the analyzers asked for (X, **suggested**), how many the
variant gets (Y, **provided**), and why the two differ. Quotas, a short GPU
inventory and the nodes can make Y smaller than X. The utilization share can
make it smaller (it lent the variant's GPUs to another model) or larger (it
gave the variant another model's GPUs).

The `mode` label says whether Y is applied:

| `mode` | what Y is |
| --- | --- |
| `active` | the target the scaling manager sets: the value of `llmsm_desired_replicas`, which KEDA reads |
| `shadow` | the utilization share plans the variant but sets nothing (the utilization share is in shadow mode, or the group holds a passive model). Y is the target the share would set: where its moves would end. The active share gets there over several cycles, one move at a time. `llmsm_desired_replicas` stays the ordinary optimizer's target |
| `passive` | the model is passive, so nothing is applied. Y is what the scaling manager would provide if the model were active: its would-be target, fitted to the nodes, and moved as the share would move it. `llmsm_desired_replicas` is the would-be target without node fit |

So shadow and passive figures read the same way as active ones, and you can
try the share or a model in shadow or passive mode first and see what it would
do. Filter on `mode="active"` for what is applied now.

The numbers always add up: X − Y equals the sum of `llmsm_replicas_short` minus
`llmsm_replicas_borrowed`. These series only report. They change no decision.

Every series below also carries `controller_instance` when `CONTROLLER_INSTANCE`
is set, and the workload's namespace is scraped as `exported_namespace`. A
variant with no decision this cycle (its metrics could not be collected) has
none of them. A variant, reason or quota pool that goes away, or a variant
whose `mode` changes, loses its old series in the next cycle.

| metric | type | labels | meaning |
| --- | --- | --- | --- |
| `llmsm_replicas_suggested` | gauge | `namespace`, `model_name`, `variant_name`, `role`, `mode`, `learner` | X: the replicas the analyzers ask for before any limiter, the variant's `maxReplicaCount` and the utilization share. Equal to `llmsm_replicas_provided` unless one of those changed the target. X keeps the release hysteresis, as Y does: a replica is released only once demand falls under the scale-down boundary (`scaleDownBoundary`), so on a flat or falling load X can sit above the count the demand alone sizes, the count the capacity planner's day plan calls needed. `learner` is empty (absent in PromQL) for the analyzers' own ask. With `learner="ttft-mixture"`, a would-be figure, never applied, for the prefill variant of a model with `mode` `passive` or `shadow` (with the utilization share in shadow, an active model's own target is still applied): what the analyzers would ask with the SLO analyzer sizing prefill on the v2 TTFT model (see [SLO analyzer v2 latency models](#slo-analyzer-v2-latency-models)). That series has no `llmsm_replicas_provided` beside it. |
| `llmsm_replicas_provided` | gauge | same, without `learner` | Y: the replicas the variant gets, after the limiters and the utilization share. With `mode="active"`, the same value as `llmsm_desired_replicas`. |
| `llmsm_replicas_short` | gauge | same as `llmsm_replicas_provided`, plus `reason`, `limiter_name` | How many of the suggested replicas one reason took away. Present only while positive. |
| `llmsm_replicas_borrowed` | gauge | same as `llmsm_replicas_provided` | Y − X when the utilization share gave the variant more than the analyzers asked for; `0` otherwise. This is not Kueue cohort borrowing. |
| `llmsm_quota_remaining_after_suggested_gpus` | gauge | `limiter_name`, `scope`, `accelerator` | GPUs a quota pool would have left if every variant it covers got its suggestion: the pool's limit, minus what is held now, minus the GPUs the suggestions add (or plus the GPUs they free). Negative means the suggestions do not fit in the quota. For a Kueue quota the limit is the guaranteed (nominal) figure, so a negative value can still be covered by borrowing from the cohort. `scope` is the namespace for a namespace-scoped quota, `cluster` otherwise. An unlimited pool has no series. |

`role` is `prefill` or `decode` for a P/D model, `both` otherwise.

The `reason` values of `llmsm_replicas_short`:

| reason | what took the replicas | `limiter_name` |
| --- | --- | --- |
| `quota` | a quota entry ran out, or a Kueue borrowing rule held the replica back | the quota entry's `name`, or `pd-pair-borrows-whole` / `lender-cannot-reclaim` for the borrowing rules |
| `gpu` | the physical GPU inventory ran out | empty |
| `node-fit` | the pools had the GPUs, but no node had room for a whole replica | empty |
| `max-replicas` | the variant's own `maxReplicaCount` | empty |
| `share-lent` | the utilization share lowered the variant to give its GPUs to another model | empty |

A shortfall is counted per role: when a limit or `maxReplicaCount` holds one
variant back and another variant of the same role gets the replicas instead,
nothing is short.

Models short of what they need now, and by how much:

```promql
sum by (exported_namespace, model_name) (llmsm_replicas_short{mode="active"}) > 0
```

The same, split by cause, which tells you what to change (a bigger quota, more
GPUs, a higher `maxReplicaCount`):

```promql
sum by (exported_namespace, model_name, reason, limiter_name) (llmsm_replicas_short{mode="active"})
```

What the utilization share would move if you turned shadow mode off:

```promql
sum by (exported_namespace, model_name) (llmsm_replicas_short{mode="shadow", reason="share-lent"})
sum by (exported_namespace, model_name) (llmsm_replicas_borrowed{mode="shadow"})
```

Y fits the quota on every cycle, all modes together: the share hands the
spare GPUs to one variant at a time. To check that over a window, sum Y
within each scrape first, then take the peak (here for replicas of one GPU
each):

```promql
max_over_time(sum(llmsm_replicas_provided)[1h:15s])
```

Summing each variant's own `max_over_time` instead can read above the
quota: when the share moves a spare replica from one variant to another
inside the window, both maxima count it.

Quota pools that cannot hold every model's suggestion:

```promql
llmsm_quota_remaining_after_suggested_gpus < 0
```

The `ResourceConstrained` Event carries the same two numbers, for example
`... (limited by team-quota): suggested 5 replicas, provided 3`.

### `llmsm_gpu_discovery_up`
- **Type**: Gauge
- **Description**: Indicates whether GPU discovery is on (1) or off (0). GPU discovery is enabled when a physical (`gpu-inventory`) limiter is declared in `limiters:`. This metric helps operators understand whether the scaling manager is actively discovering GPU resources.
- **Labels**: None (global metric, optional `controller_instance` label when multi-instance deployment is used)
- **Use Case**: Monitor GPU discovery status to ensure resource discovery is functioning when expected
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_gpu_discovery_up",
      "container": "manager",
      "endpoint": "https",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service"
    },
    "value": [
      1778846184.925,
      "1"
    ]
  }
  ```

### `llmsm_pod_access_denied`
- **Type**: Gauge
- **Description**: `1` while a namespace-scoped controller with a `gpu-inventory` limiter in force (alone or beside quota limiters) may not list Pods cluster-wide, so the GPUs other namespaces hold on shared nodes cannot be counted; `0` otherwise. Under quota limiters alone, or none, nothing reads that count, so it stays `0`. Absent on a cluster-scoped controller.
- **Labels**: optional `controller_instance`
- **Use Case**: while `1`, GPU usage counts only the controller's own namespace, so the physical limiter can admit scale-ups onto nodes other namespaces fill. See [GPU limiter](gpu-limiter.md#when-policy-demands-a-limiter-the-controller-cannot-serve).

### `llmsm_watch_namespace_unreadable`
- **Type**: Gauge
- **Description**: `1` for each namespace a namespace-scoped controller managing a list (`--watch-namespace=a,b`) is told to watch and may not read: `reason="forbidden"` when its RoleBinding there is gone, `reason="namespace-not-found"` when the namespace is. The controller starts and keeps managing the namespaces it can read, leaves this one unmanaged, and asks again every minute; once it may read it again, it restarts to cache it. Absent for a namespace it reads, and on a controller that watches one namespace or all.
- **Labels**: `namespace`, `reason`, optional `controller_instance`
- **Use Case**: alert on any series: a team's models are not being scaled. Restore the Role and RoleBinding there (`make setup-prereqs`), or take the namespace out of `LLMSM_WATCH_NS`.

### `llmsm_config_rejected_entries`
- **Type**: Gauge
- **Description**: entries of a scaling-policy ConfigMap rejected at its last load (an invalid value or wrong type). A rejected entry keeps the previous entry under its key, if there was one. The series is removed when the ConfigMap is deleted.
- **Labels**: `namespace`, `configmap`, optional `controller_instance`
- **Use Case**: any value above 0 means the ConfigMap does not say what is running. The `ConfigEntryRejected` event on the ConfigMap names the entry.
- **Settings ConfigMap**: under the settings ConfigMap's name, the series counts the `LLMSM_ANALYZER_SWITCHES` entries the controller refused at start, whether the value was set in that ConfigMap or in the environment; the controller log names them. No event is sent. The count stays until the controller restarts, since the switches it describes stay in force until then, even if the ConfigMap is deleted. It is absent when none was refused ([analyzer switches](configuration-advanced.md#analyzer-switches)).

### `llmsm_config_unknown_keys`
- **Type**: Gauge
- **Description**: keys in a scaling-policy ConfigMap's entries that the schema does not define, at its last load. They are ignored; the entries still apply. The series is removed when the ConfigMap is deleted.
- **Labels**: `namespace`, `configmap`, optional `controller_instance`
- **Use Case**: a value above 0 is usually a misspelled key whose setting is not in force. The `ConfigEntryUnknownKeys` event names it and its line.

### `llmsm_config_ignored_fields`
- **Type**: Gauge
- **Description**: fields in a scaling-policy ConfigMap's entries whose value cannot be used, at its last load: a `scaleToZero.retentionPeriod` that is not a duration or is under 30s, or a negative `shapeChangeHoldSeconds`. Each acts as unset, so the layer below applies; the entries still apply. The series is removed when the ConfigMap is deleted.
- **Labels**: `namespace`, `configmap`, optional `controller_instance`
- **Use Case**: a value above 0 means a setting you wrote is not in force. The `ConfigFieldIgnored` event names the entry, field and value. Each field is also counted in `llmsm_errors_total{error_type="Ignored unusable saturation scaling config field"}`.

### `llmsm_node_access_denied`
- **Type**: Gauge
- **Description**: `1` while a physical GPU limiter declared alone cannot read nodes, `0` when it can. Absent when no physical limiter is configured — nothing is asking for them. Beside a quota it stays `0`: the physical limiter is skipped, the quota still bounds, and `llmsm_constraint_provider_skipped{reason="node_read_denied"}` reports it.
- **Labels**: optional `controller_instance`
- **Use Case**: the combination that fails with no other symptom. A GPU-aware limiter allocates out of per-accelerator pools, so without nodes every variant is charged to no pool, receives no budget, and stops scaling up — and an unresolved accelerator is otherwise a normal state, so nothing else complains. Alert on `llmsm_node_access_denied == 1`; the shipped `LLMSMNodeAccessDenied` rule does.

### `llmsm_policy_namespace_unverified`
- **Type**: Gauge
- **Description**: `1` when the controller took limiters and quotas from its own ConfigMap because reading the Namespaces that decide the policy source (`scaling-manager-policy`, or the `scaling-manager.llmd.ai/policy-namespace` label on the managed namespace) was Forbidden; `0` otherwise. Set once at startup.
- **Labels**: optional `controller_instance`
- **Use Case**: a `1` means a cluster policy may be published that this controller cannot see, so it may run under a weaker bound than an admin believes. Grant the read with `NAMESPACE=<ns> make setup-prereqs` or `make enable-physical-limiter`. The shipped `LLMSMPolicyNamespaceUnverified` rule (warning, after 10m) alerts on it, by `namespace`: a controller-level gauge carries no model namespace. See [GPU limiter](gpu-limiter.md#what-the-controller-does-with-that).

### `llmsm_constraint_provider_skipped`
- **Type**: Gauge
- **Description**: `1` while a declared GPU limiter is left out of scaling decisions. The series is removed when it bounds again, so no series means every declared limiter is in force.
- **Labels**: `provider` (the limiter's name: `gpu-limiter` for the physical one, the entry name for a quota), `reason` (`unobserved`: its GPU usage has not been observed; a Kueue-backed quota never read is not listed here, see `llmsm_kueue_never_read`; `failed`: it could not compute its constraints; `no_constraints`: it answered with no constraints at all, which a shipped limiter does not do, so read it as a bug and report it; `node_read_denied`: `gpu-inventory` declared beside a quota on a controller that may not list nodes), optional `controller_instance`
- **Use Case**: a skipped limiter lifts its bound. The others still apply, because a decision must fit every limiter that answered, but nothing checks what the skipped one would deny. A short `unobserved` after a restart is normal; anything sustained is not:
  ```promql
  max_over_time(llmsm_constraint_provider_skipped[10m]) == 1
  ```
  The shipped `LLMSMConstraintProviderSkipped` rule (warning, after 10m) alerts on it.

### `llmsm_scale_from_zero_wake_unchecked_total`
- **Type**: Counter
- **Description**: scale-from-zero wakes published with no GPU capacity check although limiters are declared: every limiter was unavailable and no constraints younger than 5 minutes were on hand.
- **Labels**: `namespace` (the model's; read as `exported_namespace`), optional `controller_instance`
- **Use Case**: any increase is a wake that may land on a full accelerator. Read with `llmsm_constraint_provider_skipped`, which says which limiters were out.

### `llmsm_scale_from_zero_queue_fallback_active`
- **Type**: Gauge
- **Description**: `1` while the scale-from-zero engine is reading the EPP flow-control queue from Prometheus because the **direct EPP scrape is failing**, `0` while the direct scrape works. The scaling manager reads the wake signal by scraping the EPP pod directly (pod IP, EPP metrics port, projected bearer token) — the one metric path that does not go through Prometheus — so it fails independently of everything else. The fallback keeps models waking; it does not make the direct path healthy.
- **Labels**: `pool` (namespaced InferencePool, e.g. `llm-d-sim/optimized-baseline`), optional `controller_instance`
- **Absence is meaningful**: the series is published on every healthy scrape, so a pool the scaling manager is watching always has one. No series at all means the scaling manager is not reading that pool — a different problem from the fallback being active.
- **Use Case**: Alert on a sustained `1`. Wakes still happen but are slower — bounded by the Prometheus scrape interval instead of the engine's 100 ms loop — and the underlying cause (EPP metrics token, EPP tokenreview RBAC, or a NetworkPolicy blocking pod-IP egress from the scaling manager namespace) will not fix itself. See [troubleshooting](troubleshooting.md#the-epp-scrape-is-failing-but-the-scaling-manager-still-wakes-models-slowly).
- **Example alert**:
  ```promql
  max_over_time(llmsm_scale_from_zero_queue_fallback_active[10m]) == 1
  ```

### `llmsm_available_gpus`
- **Type**: Gauge
- **Description**: Number of currently available GPUs grouped by accelerator type (e.g., "H100", "A100"). When `llmsm_gpu_discovery_up` is 1, this shows the number of currently available GPUs. When `llmsm_gpu_discovery_up` is 0, this metric shows the number of GPUs that were available at the last successful discovery. Only available in clusters such as OpenShift where the scaling manager can iterate over node objects. There are no exclusions such as tainted nodes or GPUs operating in different modes such as MIG.
- **Labels**:
  - `accelerator_vendor`: Name of the GPU vendor
  - `accelerator_model`: Full name of the accelerator
  - `accelerator_type`: Type of accelerator (short name of the accelerator)
- **Use Case**: Track the number of GPUs discovered by the scaling manager and available for allocation
- **Example**:
  ```json
  {
      "metric": {
        "__name__": "llmsm_available_gpus",
        "accelerator_model": "NVIDIA-H100-SXM5-80GB",
        "accelerator_type": "H100",
        "accelerator_vendor": "nvidia.com",
        "container": "manager",
        "endpoint": "https",
        "instance": "10.244.2.55:8443",
        "job": "scaling-manager-controller-manager-metrics-service",
        "namespace": "scaling-manager-system",
        "pod": "scaling-manager-controller-manager-<hash>",
        "service": "scaling-manager-controller-manager-metrics-service"
      },
      "value": [
        1778847371.083,
        "4"
      ]
    }
  ```

### `llmsm_enforcer_modifications_total`
- **Type**: Counter
- **Description**: Total number of decision modifications made by the enforcer. The enforcer applies policy constraints (e.g., "scale_to_zero", "minimum_replicas") to scaling decisions.
- **Labels**:
  - `policy_type`: Type of enforcement policy applied
- **Use Case**: Monitor how often the enforcer modifies scaling decisions to enforce policies and understand policy impact
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_enforcer_modifications_total",
      "container": "manager",
      "endpoint": "https",
      "instance": "10.244.2.62:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "policy_type": "scale_to_zero",
      "service": "scaling-manager-controller-manager-metrics-service"
    },
    "value": [
      1778859222.859,
      "1"
    ]
  }
  ```

### `llmsm_optimizer_active`
- **Type**: Gauge
- **Description**: Indicates which optimizer is currently active. Value is 1 for the active optimizer and 0 for inactive optimizers. Only one optimizer should be active at a time.
- **Labels**:
  - `optimizer_name`: Name of the optimizer
- **Use Case**: Track which optimization strategy is currently in use for scaling decisions
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_optimizer_active",
      "container": "manager",
      "endpoint": "https",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "namespace": "scaling-manager-system",
      "optimizer_name": "cost-aware",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service"
    },
    "value": [
      1778846184.925,
      "1"
    ]
  }
  ```

### Ceilings, wakes, start times and warm pool metrics

Every series below also carries `controller_instance` when `CONTROLLER_INSTANCE`
is set, and is scraped with the workload's namespace as `exported_namespace`.

| metric | type | labels | meaning | read it when |
| --- | --- | --- | --- | --- |
| `llmsm_variant_at_max_replicas` | gauge | `namespace`, `variant_name` | `1` while the variant's target sits on its own `maxReplicaCount`. Not a GPU shortage (that is `llmsm_decisions_limited_total`): the operator's ceiling binds, so the fix is a higher `maxReplicaCount`, not more GPUs. | Alone it is normal (a well-sized variant under load). With utilization above the scale-up threshold, demand is going unserved. |
| `llmsm_unmeasured_queue` | gauge | `namespace`, `model_name` | Requests queued in EPP flow control for a model with **no** attributed replica to act on. `0` is normal, including for an idle model at zero. | Non-zero: traffic queues while the scaling manager is blind to the pods serving it. Usual causes: FMA launcher pods not scraped, a PodMonitor selecting a port the pods do not declare, ownerReferences that reach no scale target. |
| `llmsm_unrouted_replicas` | gauge | `namespace`, `model_name`, `variant_name` | Replicas of a variant that no InferencePool selects, in a model some pool does select. They are not counted as supply. For a variant **held** because its pod template matches no pool, it is every replica the variant runs. No series when every replica is selected. | Non-zero: the router sends these replicas nothing. A held variant also has a `HeldNotInInferencePool` Event; release it by adding labels to its pod template that a pool selects. |
| `llmsm_model_replicas` | gauge | `namespace`, `model_name` | Replicas serving a model, summed across its variants. Exists to join against EPP metrics, which carry `model_name` and the router's namespace (added at scrape time) but no variant. | `0` with demand is a parked model that did not wake; see the `LLMSMModelParkedWhileRequestsRefused` alert. |
| `llmsm_scale_from_zero_wake_seconds` | histogram | `namespace`, `model_name` | Time from the first activation published to the model being observed serving. Buckets 1 s to 300 s. | Wakes are slow. With a warm pool or FMA the distribution is bimodal; a shift toward the slow mode is the regression. |
| `llmsm_saturation_metrics_up` | gauge | `variant_name`, `namespace` | `1` when the variant got a fresh decision this cycle; `0` when the analyzer knew the variant but its saturation and capacity gauges were not refreshed. | Gate alerts on the saturation gauges with this, rather than trusting a stale value. |
| `llmsm_replica_start_seconds` | histogram | `variant_name`, `namespace` | Pod creation to Ready, one observation per replica started. Buckets 5 s to 900 s. | Scale-ups land late. It is also an input: the demand floor projects the queue over the start time. |
| `llmsm_replica_start_seconds_estimate` | gauge | `variant_name`, `namespace`, `source` | The controller's start estimate for the variant. `source` is `seed` (the ScaledObject's `replicaStartSeconds`, nothing measured yet), `default` (70 s, neither), `blended` (one or two of the variant's pods measured: the value blends the seed or default with them, so it lies between the two) or `measured` (three or more pods). Sizing never uses a start shorter than a measured one (`sizedSeconds` in the `replica-start-measured` line). Before v0.11.0-rc1, `seed` meant the 70 s default. | It disagrees with the histogram: the controller is sizing on a belief the cluster does not bear out. |
| `llmsm_warmpool_free_pods` | gauge | `pool` | Warm-pool Pods that can serve a wake now (every instance asleep, none loading). Compare with the pool's `sleepMinSize`. | Below `sleepMinSize` for long. See [operating the warm pool](../guides/warm-pool/operating.md). |
| `llmsm_warmpool_borrow_total` | counter | `namespace`, `model_name`, `outcome` | Attempts to cover a scale-up from the pool. `outcome`: `hit`, `blocked` (the model was resident but every holding Pod was busy: add Pods), `miss` (resident nowhere: fix the warm set). | The hit rate drops. |
| `llmsm_warmpool_bridge_seconds` | histogram | `namespace`, `model_name` | How long a borrowed Pod served before ordinary replicas took over. Should track the ordinary start time. | It sits near `maxHoldSeconds`: ordinary scale-ups are failing and the pool is masking it. |
| `llmsm_unattributed_gpus` | gauge | none | GPUs held by variants whose accelerator could not be resolved. Charged to no accelerator pool, so every pool looks freer than it is. | Any non-zero value: set a GPU product `nodeSelector` or `nodeAffinity` on the workload. |
| `llmsm_analyzer_demand` | gauge | `analyzer_name`, `namespace`, `model_name`, `role` | Demand D per analyzer, in that analyzer's unit. `role` is empty for a non-P/D model. | A desired count looks wrong: desired is `ceil(demand / target)`. |
| `llmsm_analyzer_target` | gauge | `analyzer_name`, `namespace`, `model_name`, `variant_name` | Per-replica target P, in the same unit as demand. | Same. |
| `llmsm_analyzer_observed_replicas` | gauge | `analyzer_name`, `namespace`, `model_name`, `variant_name` | Replicas that reported metrics in the analyzer's last cycle. Compare with the target's **ready** replicas. | Lower than ready: a scrape gap. Higher: something the scale target does not own is serving the model. |

**Never sum the `llmsm_analyzer_*` series across `analyzer_name`.** Each analyzer
publishes in its own units, and `analyzer_name="CompositeSignal"` repeats the
decision in saturation's units, so a sum counts demand at least twice. For
what the optimizer acted on, filter on `analyzer_name="CompositeSignal"`; for
one analyzer's own reading, filter on its name. When another analyzer asks
for more replicas, the composite's `llmsm_analyzer_demand` is raised to what
those replicas are worth at saturation's per-replica target, so it is a target
rather than a measured load; saturation's own series still shows the measured
demand. The composite's `llmsm_analyzer_target` is saturation's, except for a
variant another analyzer decides in a role with variants on more than one
accelerator: there it is the target at which that demand needs the replicas
the analyzer asked for.

### SLO Analyzer Metrics

Published for a model whose policy lists the `slo` analyzer and sets
[`slo` targets](scaling-policy.md#slo-observes-bounds-decode-packing), while the model has
replicas. On this release they describe, and do not decide: no replica count
is computed from them.

- **Lifetime.** A model's series are replaced every cycle, and deleted with its
  other analyzer series when its Variants go. A model that stays but
  stops publishing -- it parks at zero, or its policy stops listing `slo` --
  keeps its last values for ten minutes, then loses them.
- **Runbook.** The SLO alerts, and an empty SLO dashboard row, are worked
  through in [A model misses, or is never judged against, its SLO](troubleshooting.md#a-model-misses-or-is-never-judged-against-its-slo).
  All three carry `component: slo`: the analyzer only observes on this
  release (a `tpot` target only bounds how far saturation packs decode), so
  route on it if a tuning finding should go to a ticket queue rather than
  page.
- **Labels.** Every series also carries `controller_instance` when
  `CONTROLLER_INSTANCE` is set. Prometheus scrapes the model's namespace as
  `exported_namespace`; `namespace` is then the controller's. **In PromQL, match
  on `exported_namespace`.**

The router records a request when its stream **completes**, so every judged
figure below counts completed streaming requests only. A request that is shed,
times out or is abandoned is not in it, so attainment reads high under
overload. And the windows around a scale-up are not judged, which is when
misses happen, so judged attainment describes the fleet in steady state and
reads higher than what clients saw over a whole run.

| metric | type | labels | meaning | read it when |
| --- | --- | --- | --- | --- |
| `llmsm_slo_target_seconds` | gauge | `namespace`, `model_name`, `objective`, `statistic` | The target the policy declares. `objective` is `ttft` or `tpot`; `statistic` is `mean` for TPOT (its percentile, such as `p95`, where `slo.tpot.percentile` is set) and `p90` (or the configured percentile) for TTFT. | Plotting the observed figure against it. |
| `llmsm_slo_observed_seconds` | gauge | `namespace`, `model_name`, `objective`, `statistic` | What the router (the llm-d EPP) measured over 5 minutes. For TPOT, the request-weighted mean; for TTFT, the percentile. The router's TTFT starts before its flow-control queue, so it includes the time a request waited there. `+Inf` when the percentile falls past the router's largest bucket; Grafana does not plot `+Inf`, so on the dashboard it is a gap like "not judged" -- read `llmsm_slo_attainment_ratio` beside it. **Absent** in three cases: fewer than `max(50, 1000 ÷ (100 − p))` requests completed in the window (100 at p90, 200 at p95, 1000 at p99; 50 for the TPOT mean); the window is excluded (`llmsm_slo_excluded`); or the router reports nothing for the objective. | Above the target: the SLO is being missed. |
| `llmsm_slo_attainment_ratio` | gauge | `namespace`, `model_name`, `objective`, `statistic` | TTFT only: the share of completed streaming requests whose TTFT was within the target. Exact when the target is a bucket bound of the router's histogram, interpolated between bounds otherwise; the upstream router's bounds near common targets are 1, 1.25, 1.5, 2, 3, 4 and 5 s. Absent in the same cases as `observed`. | Below the percentile (0.90 for `statistic="p90"`): the target is missed for more requests than the SLO allows. |
| `llmsm_slo_objective_ratio` | gauge | `namespace`, `model_name`, `objective`, `statistic` | TTFT only: the share of requests the objective promises within its target, `0.90` for `statistic="p90"`. Present whenever the objective is set. | `LLMSMModelSLOAttainmentLow` compares the request-weighted `llmsm_slo_attainment_ratio` with it. |
| `llmsm_slo_window_requests` | gauge | `namespace`, `model_name`, `objective`, `statistic` | Requests the router recorded for **this objective** over the window, judged or not. Present whenever the router reported that objective's histogram. For TPOT it is `0`, not absent, when clients do not send `stream_options.include_usage` (the router needs the usage block to count output tokens). Counts streaming requests only: nothing publishes the share of the model's traffic it is. | Present with `observed` absent and `excluded` all 0: too few requests to judge. Absent on a busy model: the router's histograms are not scraped. |
| `llmsm_slo_excluded` | gauge | `namespace`, `model_name`, `objective`, `reason` | `1` for the reason this objective's window is not judged this cycle, `0` for the others; all `0` while it is judged. The reasons and rules are listed below the table. | Expected around every wake and scale-up. The share of time excluded, for either objective, is `avg_over_time(max by (exported_namespace, model_name) (llmsm_slo_excluded)[1d:5m])`. Near 1: the fleet never holds still long enough to be judged. |
| `llmsm_slo_fill` | gauge | `namespace`, `model_name`, `variant_name`, `objective` | The KV fill, as a fraction of physical KV, the variant's SLO capacity is priced at, before any scale-up headroom: where its mean inter-token latency meets the TPOT target, clamped to the ITL band (`analyzerTuning.itlBand.minObservableK`, `analyzerTuning.itlBand.maxObservableK`; [0.15, 0.80] by default), and lowered to the fill the engine can reach when `max_num_seqs` (or `--max-num-active-seqs`, when lower or when `max_num_seqs` is not stated) binds. Clamped or capped, the line's ITL there is below the target. Absent when the variant could not be priced: see `llmsm_slo_source`. | Compare with `kvCacheThreshold` (0.80 by default), the fill saturation prices a replica at before headroom. Lower: the target needs more replicas than the tier gives; [scaling-policy](scaling-policy.md#slo-observes-bounds-decode-packing) has the query for how many. At 0.80, the top of the clamp, the target does not bind; with a `kvCacheThreshold` above 0.80 it cannot show slack. |
| `llmsm_slo_predicted_itl_seconds` | gauge | `namespace`, `model_name`, `variant_name` | The mean inter-token latency the variant's fitted line predicts at the fill it would actually run at, once `scaleUpThreshold` headroom is applied, never below the bottom of the fitted range. | It is the latency margin an SLO tier would really have. It differs per accelerator for the same `scaleUpThreshold`. |
| `llmsm_slo_source` | gauge | `namespace`, `model_name`, `variant_name`, `source` | `1` for where the variant's SLO pricing came from, `0` for the others. See the source values below. Absent for a variant not priced for TPOT (a prefill variant). | See the source values below. |
| `llmsm_slo_predicted_ttft_seconds` | gauge | `namespace`, `model_name`, `variant_name`, `statistic`, `learner`, `model`, `source`, `provisional` | Shadow, prefill variants of a P/D model only. The TTFT predicted at the variant's current rate, at the objective's percentile, `learner="slo"`. For a model the v2 models run for, also `mean`, `p90` and `p95`, and the v2 model's figures under `learner="ttft-mixture"` (see [SLO analyzer v2 latency models](#slo-analyzer-v2-latency-models)). **It is an estimate, not a bound:** at the assumed prompt spread it reads high, and at the spread actually sent it reads low. Absent when the model refuses the rate, or when `llmsm_slo_ttft_reason` is a refusal. | Against `llmsm_slo_observed_seconds{objective="ttft"}`, with the query below. Nothing sizes from it. See [reading the TTFT prediction](#reading-the-ttft-prediction). |
| `llmsm_slo_ttft_unmet` | gauge | `namespace`, `model_name`, `variant_name`, `statistic` | `1` when the current rate misses the target: the prediction is above it, or the rate is at or over the prefill knee or the decode flow-control onset, or above the prefill flow-control onset where the gate's wait is not priced (by default; with the opt-in `slo-ttft-router-wait` or `slo-ttft-router-wait-in-prefill` on, only past 0.9 of the prefill knee), or `llmsm_slo_ttft_reason` is `target-below-floor`, which is `1` at any rate unless only an assumed decode term puts the floor over the target. `0` only with a prediction, when it meets the target. Absent otherwise, which includes that assumed case. | `1` with no prediction: read `llmsm_slo_ttft_refused`, or the reason for `target-below-floor`. |
| `llmsm_slo_ttft_replica_requests_per_second` | gauge | `namespace`, `model_name`, `variant_name`, `statistic` | The requests per second per prefill replica at which the TTFT meets the target, at the current replica count and imbalance. Absent unless the reason is `priced`. Carries the prediction's error: see below. | Below `rate(vllm:request_success_total[1m])` on the variant's prefill pods, per pod: the model says the target needs more prefill replicas. With several prefill variants the rate is the model's whole rate over all their replicas. |
| `llmsm_slo_ttft_vp_source` | gauge | `namespace`, `model_name`, `variant_name`, `statistic`, `vp_source` | `1` for where the variant's prefill capacity `V_P` came from, `0` for the others: `busy-minutes`, `peak-under-queue`, `back-pressure-bound`, `inverted`, `service-line`, `none`. `inverted` is read from prefill pods whose engine queue stayed empty, and stands only where the three sources that need a queue have none. `service-line` is read from the prefill engines' own timing (prefill time against computed tokens a request) and appears only with the saturation analyzer's switch `prefill-vp-service-line`, off in the controller. | `peak-under-queue` and `back-pressure-bound` are lower bounds: the rate reads low, the safe side. `inverted` is no bound: within 5% over a fourfold load on the staircase, and 7 to 19% low under bursty arrivals, which asks for more prefill, the cost side. |
| `llmsm_slo_ttft_reason` | gauge | `namespace`, `model_name`, `variant_name`, `statistic`, `reason` | `1` for the reason of the pricing, `0` for the others. See the reasons below. A refusal is a reason here, never a number. | Anything but `priced` means no per-replica rate this cycle. |
| `llmsm_slo_ttft_refused` | gauge | `namespace`, `model_name`, `variant_name`, `statistic`, `reason` | `1` for why the model refused the current rate as past what the fleet serves, `0` for the other: `saturated` (at or over the prefill knee), `above-decode-onset` (at or over the decode flow-control onset). `llmsm_slo_ttft_reason` stays the answer at the target, usually `priced`, beside it. | Any `1`: the fleet is past what it serves at any TTFT. Expect no prediction, and `llmsm_slo_ttft_unmet` `1`. |
| `llmsm_slo_ttft_flag` | gauge | `namespace`, `model_name`, `variant_name`, `statistic`, `flag` | `1` for each flag on the answer, `0` for the others. See the flags below. All `0` when neither call answered. | What the figures rest on. |
| `llmsm_slo_ttft_joint_input` | gauge | `namespace`, `model_name`, `variant_name`, `input` | Shadow, and only for a model with exactly one prefill and one decode variant; `variant_name` is the prefill variant. A controller restart empties the window: the inputs come back after 4 readings each, once pods have run steady for 2 minutes, and the two decode lines only once the load has moved by 10%. One input of the joint prefill and decode TTFT model, learned from the engines' histograms: `prefill-work-seconds` (a prefill pod's work per request with no sharing), `prompt-tokens` (the prompt it was read at), `overhead-seconds` (`a0`, the prefill pod's time around its compute, unstretched), `prefill-utilization`, `itl-alpha-seconds` and `itl-beta-seconds` (ITL against the decode batch), `decode-steps` and `decode-fixed-seconds` (the decode pod's TTFT less its pull, against ITL), `output-tokens`: each present while it is learned. `pull-seconds` (the KV pull's work with no sharing, at the running prefill utilization) is present only while `llmsm_slo_ttft_joint_reason` is `priced`. No `statistic` label: the joint series are means. | Nothing acts on it. See [the proposal](../proposals/slo-capacity-planner-ttft.md#as-built-j1). |
| `llmsm_slo_ttft_joint_mean_seconds` | gauge | `namespace`, `model_name`, `variant_name` | Shadow, as `llmsm_slo_ttft_joint_input`. The joint model's mean TTFT at the running fleet and rate, router hop included. Absent unless `llmsm_slo_ttft_joint_reason` is `priced`. | Against the router's mean TTFT. Validated only on vLLM, 2+2 fleets, Poisson arrivals ([the model row](../proposals/slo-capacity-planner-ttft.md#the-model-row)); unvalidated on any other fleet shape, engine or arrival pattern. |
| `llmsm_slo_ttft_joint_reason` | gauge | `namespace`, `model_name`, `variant_name`, `reason` | Shadow. `1` for why the joint model has no mean, or `priced`, `0` for the others: `priced`, `no-prefill-capacity`, `no-overhead`, `no-pull`, `no-itl-line`, `no-decode-own-line`, `no-output-length`, `no-replicas`, `saturated`, `batch-unheld` (the decode batch cannot hold the rate), `input-invalid`. | `no-prefill-capacity` while no prefill pod has read an empty queue with a prefill time. |
| `llmsm_slo_ttft_joint_flag` | gauge | `namespace`, `model_name`, `variant_name`, `flag` | Shadow. `1` for each flag on the joint mean, `0` for the others; all `0` with no mean: `OverheadMeasured` (on every mean: `a0` comes from the prefill pods' histograms, not from the fit S1's `a` comes from), `PullUnseen` (the prefill utilization is past the highest bucket the pull was read at: the pull is priced at that bucket, which reads low), `RouterHopAssumed` (no fit of the router hop: priced at 20 ms). | Apart from `llmsm_slo_ttft_flag`, which is S1's answer's alone. |

The `llmsm_slo_excluded` reasons and rules:

- **`zero-replicas`:** waking from zero.
- **`starting`:** a replica not yet Ready and younger than 30 minutes. An older
  not-Ready Pod was Ready and failed its probe: a flap, and not a start.
- **`unobserved`:** the analyzer did not analyze the model on the cycle before:
  after a controller restart or leader change, after its first configuration,
  or after a cycle the engine skipped it, as it does a woken model whose Pods
  have no metrics yet.
- **How long:** the window (5 minutes), then a grace of the longer of 120 s and
  1.5 times the longest mean request, at most 30 minutes, because the window's
  requests complete, and are recorded, after it.
- **Which objective:** TTFT on a transient of any variant (decode back-pressure
  delays first tokens); TPOT only on one of a decode or aggregated variant, so a
  prefill replica starting leaves TPOT judged.
- **Unschedulable capacity is judged.** A Deployment Pod that cannot be
  scheduled is never "starting". A multi-Pod LeaderWorkerSet group, which lists
  no Pod ages, stops counting as starting after 30 minutes pending
  continuously, so its blocked scale-up is judged after 30 minutes plus the
  window and grace.

The `llmsm_slo_source` values:

- **`own`:** a full fit of the variant's inter-token latency against KV fill.
- **`pinned`:** the replicas sat at too similar a fill to fit a slope and an
  intercept, so the intercept is pinned to one this variant was measured at.
  Normal for long stretches on a balanced fleet.
- **`pinned-default`:** the same, pinned to the built-in 6 ms floor, because no
  full fit has happened since the controller started or since the variant's
  line was last forgotten (unseen for `LEARNED_STATE_VARIANT_TIMEOUT`, 24 hours
  by default), including after every controller restart. Not a measurement: on a large accelerator the real
  intercept is several times 6 ms, so the fitted slope is too steep. Then
  `llmsm_slo_fill` reads low for a target above the window's mean latency and
  high for one below it, and a target below the real floor can read feasible
  when no fill meets it. A whole-node
  replica rarely spans enough fill for a full fit, so it can stay here.
- **`no-line`:** too few readings in the window and no earlier fit to fall
  back on: a new variant warming up, replicas that report no inter-token
  latency, or replicas outside the band -- below a fill of 0.15 (an idle
  fleet) or above 0.80 (an overloaded one), which can last. A variant that has
  fitted once keeps its last slope through such a stretch and reads `pinned`
  or `pinned-default` instead, for up to `LEARNED_STATE_BUCKET_RETENTION`
  (7 days by default) after that fit and only while its engine arguments are
  unchanged; the `slo-variant` log line says so (`lineSlopeHeld`,
  `lineSlopeAge`). After a controller restart the slope is gone. A replica above 0.80 still counts when its running batch is exactly
  the `--max-num-seqs` set on the engine (or `--max-num-active-seqs`, if
  lower), requests are waiting, and it
  preempted nothing in the last minute (vLLM only: SGLang publishes no
  preemption counter). The band is `analyzerTuning.itlBand.minObservableK` and
  `analyzerTuning.itlBand.maxObservableK` in the scaling policy. The `slo-variant` log line counts
  which (`belowBand`, `aboveBand`).
- **`declined`:** enough readings, and the fit refused them: most often a card
  whose latency sits below the 6 ms default intercept, so the slope comes out
  negative. It lasts; the variant is not priced.
- **`no-output-length`:** no replica has reported an output length, so neither
  demand nor the per-request footprint is known. `llmsm_analyzer_demand` for
  `analyzer_name="slo"` then reads `0`, meaning unknown, not idle.
- **`infeasible`:** no fill in range meets the target on this accelerator, at
  any load.
- **`input-invalid`:** a reading was missing or non-finite.

**Alerting.** Three alerts ship (see [the shipped alerts](#the-shipped-alerts)):
`LLMSMModelSLOAttainmentLow`, `LLMSMModelSLOMissed` and `LLMSMModelSLOUnjudged`. To write your own, copy their
gates from `config/components/prometheus-alerts/prometheusrule.yaml`, whose
comments say why each is there:

- `max by (exported_namespace, model_name, objective, statistic)` on each side
  of every join, so a controller restart's overlapping series still join;
- misses counted against judged minutes, never against wall-clock minutes;
- `changes(llmsm_slo_window_requests[5m]) > 0`, so frozen series cannot fire;
- `max_over_time(llmsm_model_replicas[5m])`, so a model parked for 5 minutes
  does not fire and a restart's gap does not resolve a firing alert;
- for "set for the hour", `count_over_time(...[1h:1m]) >= 55`, not 60:
  Prometheus 3 ranges are left-open, so 60 fails on any gap in the series,
  such as a restart's;
- for "unjudged", a cause to act on, so a quiet model does not fire.

### Reading the TTFT prediction

The `llmsm_slo_ttft_*` series and `llmsm_slo_predicted_ttft_seconds` are **shadow
figures**: no replica count reads them, and the analyzer's own result for a
prefill variant stays no-data. They appear for each prefill variant of a P/D
model whose policy lists the `slo` analyzer and sets `slo.ttft`. An aggregated
variant publishes none.

The `slo-ttft-variant` log line has every input behind a figure, but it is at
verbosity 3 and the default is 2, so it is not in a default log. The series here
carry what you act on.

**The prediction is not a bound.** It was checked against the router on 14
light-load points of one small model, on one prefill pod with no queue, 7 at
p90 and 7 at p95. Which way it errs depends on the prompt spread:

- **With no prompt histogram, which is what you get today,** it assumes a spread
  of 2 and reads **high**: over the router at 6 of 7 points at p90, worst 3.15x,
  and at 7 of 7 at p95, worst 4.13x. That is a wrong spread hiding a missing
  term, not a margin.
- **With the spread the load generator actually sent,** it reads **low**: under
  at 5 of 7 points at p90 and 4 of 7 at p95, worst 33% under. Two terms are
  missing: decode's spread, and the prefill engine's overhead on long prompts.
- **At saturation** the model refuses the rate: no prediction,
  `llmsm_slo_ttft_refused` `1`, and `llmsm_slo_ttft_unmet` `1`.
- Bursty arrivals, several prefill pods and flow control have not been scored.

To compare it with the router, with one prefill variant per model:

```promql
max by (exported_namespace, model_name, statistic) (llmsm_slo_predicted_ttft_seconds{learner="slo"})
  / on (exported_namespace, model_name, statistic)
max by (exported_namespace, model_name, statistic) (llmsm_slo_observed_seconds{objective="ttft"})
```

With several prefill variants, `max` takes the worst variant against the
model's mixed figure.

The `llmsm_slo_ttft_reason` values:

- **`priced`:** the per-replica rate is published.
- **`no-estimate`:** no capacity estimate from this cycle.
- **`no-decode-side`:** flow control is on and no decode line prices, so the
  point where the decode gate closes cannot be placed. Nothing is priced.
- **`decode-bound`:** decode sets the rate, so more prefill replicas cannot
  raise it. The prediction stays; the per-replica rate does not.
- **`routing-bound`:** on two or more pods, one pod has taken at least 80% of
  the work, learned over minutes or on every one of the last 5 cycles. The fix
  is the router's scoring, not replicas. The prediction stays; the per-replica
  rate does not.
- **`no-prefill-capacity`:** no `V_P`. P1 learns it only from a pod that
  queued. For a model with exactly one prefill and one decode variant it is
  also learned without a queue (`vp_source` `inverted`): from 4 readings of a
  prefill pod whose engine queue stayed empty, once the pod has run steady for
  2 minutes. Both are lost at a controller restart. SGLang always reads this:
  it publishes no prefill time for the inverted source, and P1 refuses it.
- **`no-fixed-latency`:** no fixed latency `a`: it needs low-load minutes with
  varied prompts.
- **`no-traffic`:** no prompt length to price, or no output length with a
  decode line.
- **`target-below-floor`:** no fleet meets the target: the TTFT at no load is
  at or above it. `llmsm_slo_ttft_unmet` reads `1` at any rate, with no prediction.
  Where only an assumed decode term puts the floor over the target (the flags
  name it), `llmsm_slo_ttft_unmet` is absent instead: learn or supply the term first.
- **`target-near-floor`:** the target is over the TTFT at no load, but under
  the top of that floor's band when V_P and f are each 15% worse than learned:
  it is at the prefill TTFT floor for the prompt, and no fleet is shown to meet
  it. `llmsm_slo_ttft_unmet` reads `1` at any rate. The capacity planner sizes
  prefill at the least target clear of that band instead, and says so.
- **`no-prefill-replicas`**, **`no-decode-replicas`**, **`no-capacity`**,
  **`no-batch-cap`**, **`too-many-slots`**, **`input-invalid`:** a reading the
  model needs is missing or unusable. At verbosity 3, the `slo-ttft-variant`
  log line says which (`rateRefused`).
- **`aggregated-unsupported`:** the model has no prefill role (its pods serve
  prefill and decode on one engine), and no aggregated TTFT model is
  validated: the controller does not predict its TTFT. The reading is there
  so the objective reads as unsupported, not as missing.
- **`no-imbalance`**, **`saturated`**, **`above-decode-onset`:** kept for the
  set; the rate at the target stays below both limits, so a current rate past
  them reads `llmsm_slo_ttft_refused`, not one of these.

The `llmsm_slo_ttft_flag` values. A cycle with a refusal and no answer from the
model reads all of them `0`, including the two marked "on every answer":

| flag | meaning |
| --- | --- |
| `UnvalidatedTTFT` | On every answer: the model has not passed its validation. |
| `AssumedPromptSpread` | No computed-token histogram read, or no request in it: a spread of 2 is assumed. SGLang has no such histogram. |
| `AssumedPoissonArrivals` | On every answer: Poisson arrivals are assumed, which over-promises on bursty traffic. |
| `AssumedImbalance` | The imbalance `f` was not learned at this pod count: assumed, at least 1.5. With the opt-in replay switch `slo-ttft-imbalance-across-counts` (off by default), read off a curve fitted to the counts that were learned, or 1.15 with none. The capacity planner reads the curve by default where some count was learned (`--imbalance-across-counts=false` turns it off). |
| `ImbalanceNotSustained` | One pod read 80% of the work or more, but not over the whole window: priced at that high `f`, not `routing-bound`. |
| `OutputSpreadUnread` | A decode line was priced with no output-length histogram: the KV a request holds takes no spread of output lengths, which over-promises by 7 to 44% on a real spread. |
| `VPLowerBound` | `V_P` is a lower bound. |
| `AFromEngineTiming` | Capacity planner only, never on this metric: the fixed latency `a` was fitted from the prefill engines' own timing, because the fleet had too few quiet minutes. TTFT on such a fleet is not validated. |
| `TierLoadUnmeasured` | Capacity planner only, never on this metric, and only with the replay switch `slo-ttft-tier-load` on (off by default): the prefill pods served 1% of the prompt or more from a host, disk or peer tier, and no KV transfer series priced loading it (`vllm:kv_offload_load_*`, `vllm:nixl_*`). TTFT leaves that load out and reads low by it. |
| `TierSplitUnread` | Capacity planner only, never on this metric, and only with the replay switch `slo-ttft-tier-load` on: the prefill pods computed noticeably less than the whole prompt, and the recording has no cached tokens by tier (`vllm:prompt_tokens_cached_by_source`). Where those hits came from, and what they cost to load, is unknown: TTFT leaves any load out. |
| `VPFromEarlierInWindow` | Capacity planner only, never on this metric: `V_P` is the peak under a prefill queue read earlier in the recording than the 6 hours the controller keeps; the assumed line says when. A lower bound. |
| `KneeAtServedWork` | Capacity planner only, never on this metric: a prefill knee priced from a lower bound of `V_P` was raised to the rate the prefill Pods' sustained computed-token work (5 minutes with the prefill backlog not growing, at the Pod count priced, in the last 6 hours) serves at the prompt priced. The knee is at least that rate. |
| `ServedWorkUnsteady` | Capacity planner only, never on this metric: a prefill knee priced from a lower bound of `V_P` was not raised to the work served, because at the Pod count priced the prefill Pods served 5 minutes only with their backlog growing. A burst carried with a queue building is not a rate they hold. The knee stays at its lower bound. |
| `VPAtServedWork` | Capacity planner only, never on this metric, and only with the replay switch `prefill-vp-at-served-work` on (off by default): a prefill knee on a lower bound of `V_P` was floored at the prefill Pods' sustained work, and `V_P` was raised by the same ratio for the TTFT, so the TTFT is priced from the `V_P` the knee rests on. Still a lower bound. |
| `PSByEngineConfig` | Capacity planner only, never on this metric, and only with the replay switch `slo-ttft-ps-by-engine` on (off by default): the prefill queue was priced as processor sharing because the prefill engine's flags say it shares its steps (chunked prefill with `--max-num-seqs` above 1). |
| `PSSlotsExceeded` | Capacity planner only, with `PSByEngineConfig`: at the rate priced the busiest prefill Pod likely holds more prompts than `--max-num-seqs` times its data-parallel ranks, so the TTFT is the larger of processor sharing's and first come's. |
| `RankMixtureTTFT` | Capacity planner only, `backtest --experimental-ttft=v2`: the TTFT was priced by the experimental rank-mixture model (processor sharing per prefill rank, a fitted KV-deferral wait, a cost per prompt token). Always outside the validated region. |
| `AggregatedAtCompletions` | Capacity planner only, `backtest --experimental-ttft=v2agg`: the aggregated model priced the step at the pods' completions, because the step read no router arrival rate. A rate past the knee reads there as one at about the knee, and is not refused. |
| `RankMixtureAbstained` | Capacity planner only, `backtest --experimental-ttft=v2`: the experimental model abstained, because an identifiability check failed. The prompt slope is not identified, the spread is not calibrated (fit window under 12 h) or not identified (it ends at its upper bound), `a0` is negative, the service line is not identified, or the ranks' own rates or `--max-num-seqs` are not read. The TTFT is the planner's own; the answer's `rankMixture.abstained` says why. |
| `RankMixtureShortFitWindow` | Capacity planner only, with `RankMixtureTTFT`: the experimental model (v2 or v2nl-line) was fitted on a window shorter than 12 hours because `--rank-mixture-min-fit-window` (`rankMixtureMinFitWindow`) lowered the minimum, or because `backtest --rank-mixture-ident-spread` replaced it. The window's own checks read fewer hours and loads than the default asks. |
| `RankMixtureSpreadUnidentified` | Capacity planner only, `backtest --rank-mixture-ident-spread` with `--experimental-ttft=v2`: the self-check folds did not solve for the spread, so the TTFT is priced at a spread of 1 instead of abstaining. |
| `RankMixtureLoadExtrapolated` | Capacity planner only, `backtest --rank-mixture-ident-spread`: the TTFT was priced at a rate above the highest rate the fit window was fitted at. It is priced all the same, past the loads the fit saw. |
| `RankMixtureMeasuredShape` | Capacity planner only, `backtest --rank-mixture-measured-shape` with `--experimental-ttft=v2`: the non-queue part's shape was drawn from its measured parts (the prefill engine's pre-queue overhead, the decode engine's first token and the router's remainder) at v2's fitted level, so each step's mean is v2's and only the shape moved. Off by default. |
| `RankMixtureFitP90Closed` | Capacity planner only, `backtest --rank-mixture-fit-p90-closure` with `--experimental-ttft=v2`: the fit window's own p90 gap was closed after the spread's calibration, and `a0` was floored at the fixed latency the window measures outside the prefill queue (the prefill engine's pre-queue overhead plus the router's hop). Off by default. |
| `RankMixtureKVWaitMean` | Capacity planner only, `backtest --rank-mixture-kv-wait-mean` with `--experimental-ttft=v2`: the KV-deferral wait was fitted to the engines' measured mean queue time and the share waiting over 0.3 s, in place of the 0.3 s and 1 s edges. Off by default. |
| `RankMixturePerRequestSlope` | Capacity planner only, `backtest --rank-mixture-per-request-slope` with `--experimental-ttft=v2`: each request's prompt moved its non-queue part at the slope the fit window's steps show within them (the router TTFT's spread against the step's prompt histogram), and the between-step slope set the level only, so each step's mean is v2's. Off by default. |
| `RankMixtureSlowestPod` | Capacity planner only, `backtest --rank-mixture-slowest-pod` with `--experimental-ttft=v2`: the TTFT's p90 and p95 were read at the slowest pod, by the excess the fit window's per-pod TTFT measures over the pool, not over the pooled mixture; the mean is the pool's. Off by default. |
| `RankMixtureStructural` | Capacity planner only, `backtest --rank-mixture-structural` with `--experimental-ttft=v2`: the TTFT was priced as a fixed latency, the router's hop, the step's measured engine queue and a cost for each uncached, device-cached and host-cached token, the costs fitted across the prefill pods within each step, in place of v2's constant, prompt slope and KV-deferral wait. Off by default. |
| `RankMixtureStructuralHeld` | Learner replay only, with `slo-v2-structural` or `slo-v2-structural-level` refitting with a fit in use: a per-token cost was held at the fit in use's value, because the fit window's pods did not vary that tier's tokens enough to fit it (n_eff under 500). The planner's backtest fits from nothing and holds no cost. |
| `RankMixtureStructuralLevel` | Capacity planner only, `backtest --rank-mixture-structural-level` with `--experimental-ttft=v2`: the TTFT's mean was moved onto the structural TTFT's level (its fixed latency, the router's hop, the step's measured engine queue and each token tier's cost), and each quantile by the same ratio, so each quantile over the mean is v2's own. On by default in `backtest` for `--experimental-ttft=v2` (provisional: client CV, confirmation pending on two new client days; never in fleet pricing), where no other tail switch but `--rank-mixture-slowest-pod` is given; `--rank-mixture-structural-level=false` turns it off. The controller does not use it. |
| `RankMixtureAggStructural` | Capacity planner only, `backtest --rank-mixture-agg-structural` with `--experimental-ttft=v2agg`: the aggregated model priced the step's mean at its structural level (a fixed latency, the step's measured router processing and engine queue, and a cost a token fitted across the pods within each step), in the mode the flag names. Off by default. The controller does not use it. |
| `LimitedPSHeavyTraffic` | Capacity planner only, with `RankMixtureTTFT`: a prefill rank's utilization is above 0.9, where the limited processor sharing approximation is not taken to hold. |
| `LPSHeavyTail` | Capacity planner only, with `RankMixtureTTFT`: the busiest prefill rank is at a utilization of 0.7 or more with a sojourn tail index under 2 (or a service tail index of 1 or under), where the two-moment limited processor sharing form is not known to hold. A flag only; the figure is priced as before. |
| `RelaxationLong` | Capacity planner only, with `RankMixtureTTFT`: the busiest prefill rank relaxes over more than a tenth of the step, so the step's rate is not one the rank settled at. |
| `KVDeferralOutside` | Capacity planner only, with `RankMixtureTTFT`: the ranks' utilization is outside the range the KV-deferral wait was fitted over. |
| `AggregatedTPOTLine` | Capacity planner only, a backtest on an aggregated fleet: the mean TPOT the planner refused was priced from the aggregated TPOT line (`--agg-tpot-line`, or the class table's `select` on an aggregated fleet, provisional). The controller does not use it. |
| `TPOTDistribution` | Capacity planner only, `backtest --experimental-tpot=v2`: the TPOT percentile was priced by the experimental per-request TPOT distribution around the planner's mean TPOT. Always outside the validated region. |
| `TPOTDistributionShortFit` | Capacity planner only, with `TPOTDistribution`: the experimental TPOT distribution was fitted on fewer than 24 five-minute steps because `--tpot-dist-min-fit-steps` (`tpotDistMinFitSteps`) lowered the minimum. Its renewal coefficient and self-check folds read fewer steps than the default asks. |
| `TPOTDistributionAbstained` | Capacity planner only, `backtest --experimental-tpot=v2`: the experimental distribution did not price. `--max-num-seqs` is not read, sequences would wait for a decode slot, the fit window holds under two hours of steps with the router's TPOT histogram and the output lengths, or the spread ends at its bound. The percentile is the planner's own; the answer's `tpotDistribution.abstained` says why. |
| `AdaptedBandFloor` | Capacity planner only, never on this metric: the decode latency line was read with the KV-fill band's floor lowered to the fill the fleet had, because it never filled far enough above the default floor. |
| `ResidenceUnread` | Capacity planner only, never on this metric, and only with the replay switch `decode-residence-pull` on: a P/D decode was priced without the KV pull in the time a request holds its KV, because the decode engine read no TTFT, or read it with requests waiting for decode capacity or in a window whose decode backlog is unread. An engine without `num_requests_waiting_by_reason` never says why its requests wait, so there the backlog is always unread and the switch prices no residence. |
| `BusiestRankFill` | Capacity planner only, never on this metric, and only in a replay run with the switch `moe-dp-busiest-rank` on (replay-only: no CLI flag or API field sets it): the decode latency line, its KV-fill band and every fill in the answer are the busiest engine rank's, for a data-parallel MoE engine whose ranks step in lockstep. A replica is priced at the sequences of its mean fill: the busiest rank's fill over the busiest/mean ratio the recording read. |
| `ITLBatchTerm` | Capacity planner only, never on this metric, and never set by a released planner: only a developer's replay with the switch `itl-batch-term` on. The decode latency at every priced fill is the line's plus a term that grows with the batch tokens per engine rank past a roofline, fitted on the residuals of the variant's own line over its running request counts. |
| `AssumedITLB` | Capacity planner only, never on this metric: the decode latency line's intercept B was stated (`--assume-itl-b`, API `assume.itlB` or `assume.itlBFromFloor`) in place of the 6 ms default, and its slope refitted through it. |
| `VPAboveSlopeBound` | `V_P` is above what the low-load fit allows: one of the two is wrong. |
| `VPShapeMoved` | The mean prompt is more than 1.2 times away from the one `V_P` was learned at, with no curve to rescale by and no per-request part of the work measured to price it along. The capacity planner also raises it, curve or not, where the prefix hits moved from those `V_P` was learned at: the hit rate by more than 0.1, or the whole prompt by more than 1.2 times with a hit rate above 0.1 on either side. The 0.1 is stated, not measured: no recording with prefix hits has been made. A cached token is not computed, but the computed ones attend over it, so `V_P` reads high at a higher hit rate. |
| `VPScaledToPrompt` | `V_P` was rescaled to a longer prompt. It read 1.5% high on the one measured point. It is raised too where `V_P`'s source measured the part of a request's work paid whatever the prompt, and the mean prompt is more than 1.2 times away from the one `V_P` was learned at: that part is held per request and the rest priced per token. |
| `SinglePromptBound` | Capacity planner only, never on this metric: the prefill was timed at one prompt size only, so a request's fixed cost and its cost per token cannot be told apart. At that size `V_P` is what was measured; at a shorter prompt the whole request time is treated as fixed, and at a longer one as cost per token: the side that costs more each way, so the capacity reads low off that size. |
| `TransferOmitted` | No decode pod read a KV transfer time: left out, so TTFT reads low. A pod with no NIXL connector, or an SGLang pod, has none. |
| `TransferHeld` | The fleet is busy, so the KV transfer time is its last quiet figure, at most 5 minutes old. Past that the busy figure stands, and TTFT reads high. |
| `DecodeEngineMeasured` | No decode line: decode's part is the decode engine's measured mean TTFT, held at the rate it was measured at. |
| `DecodeTermOmitted` | A decode line, but no fit of the decode engine's TTFT and no quiet row to read it from: the older, lower sum stands, so TTFT reads low. The `slo-ttft-variant` log's `decodeTermRefused` says why. |
| `DecodeStepSlopeAssumed` | A decode line and no fit. The usual reason is load that has not moved enough to learn how decode's TTFT follows step time; `decodeTermRefused` in the log says which. A quiet row's figure is held, and rises at an assumed slope of 10. |
| `DecodeTermStepLaw` | A decode line, and decode's part of the TTFT is the decode step law: a fixed part and the KV transfer per prompt token, learned on this deployment and started over when its engine configuration changes, plus k decode steps at the step time of the priced load. k, the steps a request waits before its first token, is pooled across the deployments the scaling manager has read. It stands ahead of the fit and of the held figure. |
| `DecodeStepCountPrior` | The step law's k is its prior, 7.4 steps, read from data on other fleets: no deployment here has moved its load enough to read its own. |
| `RouterHopAssumed` | No fit of the hop between the router and the engines, and no router rest learned either (`RouterRestLearned`): it is priced at an assumed 20 ms. `hopRefused` in the log says why: no router TTFT `_sum` and `_count` read, too few steady 5-minute windows, or a hop that read at or under zero. |
| `RouterRestLearned` | No fit of the hop, and the time outside both engines is the router's learned rest instead: its mean, or the coordinator's end to end, less both engines', learned with forgetting, with the router's request processing as a prompt line and the share of non-streamed requests priced at their generation. No replica count changes it. Learned whatever the switches, so a refused hop falls back to this measured remainder, not to the assumed 20 ms of `RouterHopAssumed`. |
| `DecodeTermFloored` | The decode term read under the older sum, which stands in its place: the term's fit does not hold here. |
| `DecodeTermPrefixHits` | More than 10% of the prompt comes from prefix hits. Decode's TTFT goes with the whole prompt and is priced at the part computed, so TTFT reads low. |
| `DecodeSideOmitted`, `DecodeTTFTUnmeasured` | No decode line and no measured TTFT: decode's part is left out, so TTFT reads low. They always come together. |
| `FlowControlInferredOff` | `slo.flowControl` is unset and the flow-control queue series does not exist. A scrape gap looks the same: declare it. |
| `FlowControlMismatch` | The declared `slo.flowControl` contradicts the series. Priced as declared; the log says so. |
| `AboveFlowControlOnset` | Past the prefill gate's onset where its wait is not priced: always by default, and past 0.9 of the prefill knee with the opt-in replay switch `slo-ttft-router-wait` or `slo-ttft-router-wait-in-prefill` on. A target read at that rate is counted as missed. The published rate is capped under it (bound `prefill flow-control onset`), so it never carries this flag: it shows only when the rate is refused and the flags published are the TTFT priced at the current rate's. |
| `FlowControlWaitPriced` | Always 0 unless one of two opt-in replay switches is on: `slo-ttft-router-wait` or `slo-ttft-router-wait-in-prefill`. `slo-ttft-router-wait` is off by default, as is the CLI's `--price-router-wait`. With it on, past the prefill gate's onset and up to 0.9 of the prefill knee: the gate's wait, at the router and behind the burst it sends to one prefill pod, is priced into the figure, the target is judged by the figure, and the published rate may stand there. Validated at one measured step that held, where it read at or above 0.9 of the client; it errs long. `slo-ttft-router-wait-in-prefill` is off by default, unlike the CLI's `--router-wait-in-prefill`, which is on. With it on, over the same range the router's wait is taken as already inside the prefill figure, which does not move, and the target is judged by it, as the capacity planner judges it by default. Measured on llm-d-router v1.0.0 only, where the figure read 1.33 to 3.39 times the router's TTFT past the onset; on v0.11.0 it reads short. |
| `HeldByDecodeAdmission` | The decode wait lowers the rate a little. Informational below `decode-bound`. |
| `SpreadBeyondProcessorSharing` | The prompt spread is wider than cv 0.25, where processor sharing has not been checked against a run: TTFT is the higher of processor sharing and the first-come queue. The assumed spread of 2 always raises it. |
| `PromptSpreadClamped` | The measured spread was above 3, or ran past the histogram with no context window to hold it: priced at 3. Where the prefill variant's `--max-model-len` is read, prompts past the histogram's last bound are held under it and the spread is read as an upper bound, without this flag. |
| `PromptSpreadAbovePeak` | The spread, assumed or measured, is above the one that prices the longest prompt at this percentile (2.22 at p90, 1.66 at p85), so a wider spread reads a shorter floor. At p85 and below the assumed 2 sets it. |
| `BelowFittedBand`, `KVBoundSlots` | Decode ran below its fitted band, or KV set its slots rather than the batch cap. |
| `AssumedVP`, `DecodeOnsetUnchecked` | Always 0 here. Listed so the series set does not change. |

### SLO analyzer v2 latency models

Shadow. The slo analyzer prices TTFT and TPOT with the capacity planner's v2
models (the rank-mixture TTFT, the renewal-lognormal TPOT) beside its own, so
you can compare both with what the router measured. They run for every
passive model (`llmsm_passive_mode` not `active`) and, while the utilization
share plans in shadow, for every model, where the model's policy lists the
`slo` analyzer (which publishes them): the controller moves nothing for
those, so the cost is the extra queries and fits. For an active model they
need the slo analyzer's switch `slo-v2-inputs`, off from the constructor until
the evidence from passive and shadow deployments turns it on. Active scaling
decisions never read them. Design:
[the proposal](../proposals/predicted-latency-in-controller.md); how to run
it: [compare the v2 latency models](../guides/compare-v2-latency-models/).

The v2 models fit on the model's last 13 hours of cycles, refit every 30
minutes, and price the current load at most once a minute. The TTFT model
calibrates its spread on 12 hours, the TPOT model needs 2: until the window
holds that much, coverage reads `window-short`. A fit that fails its checks
keeps the previous one for an hour. The window is forgotten when the
model's prefill or decode variant or its engine arguments change, on the
`llm-d.ai/forget-learned-state` annotation, and after the state timeout
without a cycle. It is not kept across a controller restart: after one, the
window fills again. A window keeps at most one cycle every 13 seconds, so
it holds as much at a 5 s cycle as at the default 15 s one. The controller
keeps the windows of at most 16 models at once, about 15 MiB each for a
large P/D model, so that a fleet of passive models stays inside the
controller's 512 MiB memory limit. A model past that reads coverage
`model-limit` and publishes no v2 figures until a window is freed: a model
leaves or is forgotten, or a model the v2 models no longer run for (it
turned active, or its policy dropped the `slo` analyzer) has gone an hour
without a cycle. A cycle whose variant pair or engine arguments do not
read (variant states missing, several variants of a role during a
migration) keeps the window and reads coverage `signal-missing`, for an
hour; unread longer, the window starts again.

Labels are `namespace` (the model's, scraped as `exported_namespace`) and
`model_name`, plus `controller_instance` when `CONTROLLER_INSTANCE` is set.
`objective` is `ttft` or `tpot`. A model's series are deleted when it is no
longer reconciled, and every series when a cycle reconciles no model.

| metric | type | labels | value |
| --- | --- | --- | --- |
| `llmsm_slo_model_coverage` | gauge | `objective`, `reason` | `1` for the one reason that holds, `0` for the others: `priced`; `abstained` (the model's checks refused the window, as the planner would, or the current rate); `signal-missing` (an input was not read this cycle and no fit prices); `window-short` (the window does not yet hold what the model fits on); `model-limit` (the controller already runs the v2 models for 16 models, so this one waits for one of them to leave) |
| `llmsm_slo_model_input_missing` | gauge | `objective`, `signal` | `1` for each input not read this cycle; absent for one that was |
| `llmsm_slo_predicted_ttft_seconds` | gauge | `variant_name`, `statistic` (`mean`, `p90`, `p95`, and the objective's percentile), `learner`, `model`, `source`, `provisional` | the TTFT at the prefill variant's current rate. `learner="slo"`: the analyzer's own model. `learner="ttft-mixture"`: the v2 rank mixture, at the serving prefill pods. `model`, `source` and `provisional` are set on a v2 figure only with the class table (below), and empty otherwise |
| `llmsm_slo_predicted_tpot_seconds` | gauge | `variant_name`, `statistic` (`mean`, `p90`, `p95`), `learner`, `model`, `source`, `provisional` | the per-request TPOT of a decode variant (the serving variant on a fleet with no decode role) at its current load. `learner="online"` (switch `slo-online-latency`, off in the controller): the router's measured TPOT at that statistic, anchored (an exponentially weighted mean over about a minute of cycles), published every cycle a router window of enough requests stands, whether or not a model priced one; the same for the TTFT series. `learner="slo"`: the mean is the analyzer's ITL line at the variant's current KV fill, and p90 and p95 are that mean times R_q, the planner's ratio read from the router's TPOT histograms over the window. `learner="tpot-distribution"`: p90 and p95 of the v2 distribution, placed around the same mean, which it does not publish again. `model`, `source` and `provisional` as on the TTFT series |
| `llmsm_slo_predicted_band_seconds` | gauge | `variant_name`, `objective`, `statistic`, `learner`, `bound` (`lower`, `upper`), `calibration` (`class`, `pooled`, `untested`, `own-fit`), `reason` (`model`, `anchored`) | the band around a predicted figure, at 80 % coverage. `learner="online"` (`reason="anchored"`, `calibration="own-fit"`): the online learner's figure at the running fleet, banded by the recent spread of the router's readings about it, behind the `slo-online-latency` replay switch, off in the controller. Otherwise (`reason="model"`) the band around a v2 figure the capacity planner would give one: the TTFT of `learner="ttft-mixture"` while it is fitted as the planner's v2nl-line (`slo-v2-nl-line` on; with the class table, while `model="rank-mixture-nl-line"` priced it), and the TPOT of `learner="slo"` (same `variant_name`, `statistic` and `learner`; `objective` says which). The `learner="slo"` TTFT and the `tpot-distribution` percentiles carry none. The shipped bands are calibrated per model class (the decode engine's MoE class) on held-out error; the controller reads no MoE class, so its band is the pooled row (`calibration="pooled"`), the same for a P/D and an aggregated model. The objective's own percentile (for example `p99`) reads the row pooled over every statistic. `calibration="untested"`: no held-out fold tested the row. Behind the `slo-latency-estimates` replay switch, which is off in the controller unless `LLMSM_ANALYZER_SWITCHES` turns it on ([analyzer switches](configuration-advanced.md#analyzer-switches)), so a released controller does not publish it by default. Nothing sizes on it |

With the replay switch `slo-class-table` (on by default, as in the capacity
planner's replay; a replay can turn it off), the v2 models pick their TTFT and TPOT
models by the fleet's class, from the planner's own table and in the
planner's own words, so that for the same fleet and window the controller and
the planner price with the same model and give the same figure. The class is
read from the window: prefill/decode or not, the median serving pods, and
whether the window spans 12 hours. The controller reads these over its own
13-hour window, so after a restart it reads a short window until 12 hours
have passed, and on a fleet whose pod count changed more than 13 hours ago
it can read other median pods than the planner, which reads the whole
recording. A prefill/decode fleet on a long window
fits the rank mixture as shipped, and nothing in its place where it
abstains; on a short window the NL-line variant without its modes; and the
TPOT distribution on a long window only. Every other class fits no v2 model:
its figures are the default model's alone, and a fit in use is dropped, not
held. A model the table chose that abstains holds the fit in use, under the
model that priced it, for up to an hour, as without the switch; a fallback
model, on an entry that names one, never replaces a fit so held. Each v2 figure then names the model that priced it in `model`
(`rank-mixture`, `rank-mixture-nl-line`, `renewal-lognormal`), its source in
`source` (`model`: the controller never prices a trend), and
`provisional="true"` where the table's entry rests on development evidence,
not a scored verdict (both entries today). The reason, in the planner's
words, is kept in the learner recording beside each figure, not published.
With the switch on, `slo-v2-nl-line`, `slo-v2-kv-hold` and
`slo-v2-remainder-spread` are not read: the table decides.

Each v2 learner also reports under its own name on the learner series
(`learner="ttft-mixture"`, `learner="tpot-distribution"`), with the source
`fitted`, `held` or `none` and the admission counts `admitted`, `idle`,
`refitted`, `held` and `over-budget`.

The `signal` values, by objective. A signal is read when at least one
serving pod of its role reports it, or the router does:

| objective | role | signals |
| --- | --- | --- |
| `ttft` | prefill pods | `prefill-pods`, `prefill-request-rate`, `prefill-ttft-mean`, `prefill-time-mean` (vLLM only), `queue-time-mean`, `computed-token-rate`, `computed-tokens-histogram` (vLLM only), `prompt-tokens-histogram` (SGLang: `--collect-tokens-histogram`), `queue-time-histogram` |
| `ttft` | decode pods | `decode-ttft-mean` |
| `ttft` | router | `router-ttft-histogram`, `router-ttft-mean`; `router-processing-histogram` only while the replay switch `slo-v2-remainder-spread` is on (off by default), and without changing the coverage reason |
| `tpot` | decode pods (every serving pod on a fleet with no decode role) | `decode-pods`, `decode-request-rate`, `itl-mean`, `output-tokens-histogram`, `running-requests` |
| `tpot` | router | `router-tpot-histogram`, `router-tpot-mean` |

`prefill-pods` missing means the model has no prefill role: the TTFT model
covers prefill/decode fleets only, with one prefill variant (and the TPOT
model one decode variant); with several, it abstains. A failed query the
switch alone added is counted in `llmsm_metrics_collection_errors_total`
under `query_type="slo_model_inputs"`.

Models whose TTFT model lacks an input, and which:

```promql
llmsm_slo_model_input_missing{objective="ttft"} == 1
```

The v2 TTFT p90 against the default's, and against what the router measured:

```promql
max by (exported_namespace, model_name) (llmsm_slo_predicted_ttft_seconds{statistic="p90", learner="ttft-mixture"})
  / on (exported_namespace, model_name)
max by (exported_namespace, model_name) (llmsm_slo_predicted_ttft_seconds{statistic="p90", learner="slo"})

max by (exported_namespace, model_name) (llmsm_slo_predicted_ttft_seconds{statistic="p90", learner="ttft-mixture"})
  / on (exported_namespace, model_name)
max by (exported_namespace, model_name) (llmsm_slo_observed_seconds{objective="ttft", statistic="p90"})
```

The prefill replicas the v2 TTFT model would ask for, beside the analyzers'
own ask, for passive and shadow models:

```promql
llmsm_replicas_suggested{role="prefill", learner="ttft-mixture"}
  - on (exported_namespace, model_name, variant_name, mode)
llmsm_replicas_suggested{role="prefill", learner=""}
```

### Utilization-share optimizer metrics

Published when the [utilization-share optimizer](scaling-policy.md#optimizer-cluster-default-only-live)
is selected. The exception is `llmsm_utilization_share_mode`, which the leader
publishes every cycle from its first, even with no active model.

- **Gauges** are replaced each cycle. A model or group that leaves takes its
  series with it. Switching the optimizer off, a cycle with no quota read, or a
  cycle with no active model deletes them all.
- **Counters and histograms** (`_transfers_total`, `_starts_total`,
  `_withheld_total`, `_claims_total`, `_donors_per_transfer`, `_release_seconds`)
  are never deleted and keep their last values after the optimizer is off. Use
  `rate()` or `increase()` to judge whether it is doing anything now.

The mode gauge:

| metric | type | labels | meaning |
| --- | --- | --- | --- |
| `llmsm_utilization_share_mode` | gauge | `mode`, optional `controller_instance` | `1` for the mode in force, `0` for the other three. `mode`: `off` (no `optimizer:` block, or an empty `type`), `invalid` (the block did not validate, or there is no `limiters:` list to give it a budget; today's optimizer runs and the limiters are unaffected), `shadow` (computes and reports, moves nothing), `active` (moves GPUs). Set by the leader at the start of every optimization cycle, so all four series exist from its first cycle and an alert can match the one it fears without `absent()`. A non-leader replica does not publish it. |

Two label sets for every other series, plus the optional `controller_instance` on both:

- **Role series** carry `namespace`, `model_name` and `role` (`decode`, `prefill`,
  or `both` for an aggregated model). `namespace` is the workload's namespace, so
  once Prometheus scrapes it, it appears as `exported_namespace`, as on every other
  per-model series (see [the note above](#notes-on-name_spaces-in-metrics)).
- **Group series** carry `accelerator_type` and `scope`: the namespace of a
  namespace quota group, or `cluster` for the cluster group. They carry no
  workload namespace; their `namespace` label is the controller's.

Published in shadow mode and when acting. While acting, `_target_gpus`,
`_actionable` and `_replicas_to_move` (and the blocked reasons) come from the
planner, which caps headroom at `maxHeadroomReplicas` only while the quota is
contended (`llmsm_utilization_share_headroom_capped`). Shadow mode has no
contention test and always caps, so on a quota whose peaks fit, its targets are
lower than what acting would move to:

| metric | type | labels | meaning |
| --- | --- | --- | --- |
| `llmsm_utilization_share_headroom` | gauge | role | The traffic spike the role absorbs before it must scale, as a fraction of its need. Negative when the role is short. Absent for a role with no demand. |
| `llmsm_utilization_share_target_gpus` | gauge | role | The GPU target the tolerance band is judged against (continuous, not whole replicas). |
| `llmsm_utilization_share_actionable` | gauge | role | `1` when the role is out of band and off its whole-replica target, so a move could fix it; else `0`. |
| `llmsm_utilization_share_actual` | gauge | role | The role's utilization at the GPUs it holds, on the scale of its `scaleUpThreshold`. Absent with no demand or no GPUs. |
| `llmsm_utilization_share_floor_excess_gpus` | gauge | role | GPUs the role's `minReplicaCount` holds above its need. Only the floor the owner configured counts: the last replica the optimizer never takes from a running role is not a floor here. |
| `llmsm_utilization_share_spare_gpus` | gauge | group | The group's budget minus every role's claim (need, raised to its floor). Negative when the quota is short. |
| `llmsm_utilization_share_replicas_to_move` | gauge | group | Replicas the whole-replica target would move. In shadow mode, what would be planned. |

Published only while the optimizer acts (`shadow: false`):

| metric | type | labels | meaning |
| --- | --- | --- | --- |
| `llmsm_utilization_share_promised_gpus` | gauge | group | GPUs released for a receiver and not yet held by it. |
| `llmsm_utilization_share_reserve_debt_gpus` | gauge | group | `reserveGPUs` spent and not yet refilled. |
| `llmsm_utilization_share_passive_shadow` | gauge | group | `1` while the group is planned in shadow because it holds a [passive](scaling-policy.md#passive) model, under an optimizer configured to act; `0` for every other group it plans. The log line says `would rebalance (shadow: the group holds a passive model)`. |
| `llmsm_utilization_share_headroom_capped` | gauge | group | `1` while the quota is contended -- its roles' peak needs over the swing window, in whole replicas, do not fit the budget together (a peak counts once two readings in a row reach it; while no role's peak is known -- a new group, or after a restart that restored no stored need history, until a swing window of history exists -- each counts at its `maxReplicas`, or the whole budget; a role joining a group whose peaks are known counts at what it holds) -- and each role's headroom is capped at `maxHeadroomReplicas` times its weight; `0` while the spare is spread by weight. Not published in a cycle the planner did not plan, such as the restart quiet period. The log says when it flips, with its `cause` (`peaks-unknown` or `peaks-exceed-budget`). |
| `llmsm_utilization_share_swinging` | gauge | role | `1` while the role is planned on its mean need because it reversed direction `stabilization.swingReversals` times (three by default) within the swing window (a transfer called off on a reversal counts as the move it would have made). It drops to `0` before the window ends once the role's need has stayed more than a quarter from its mean, on one side, for as long as a move takes and longer than any earlier swing in the window: the load moved for good. |
| `llmsm_utilization_share_in_flight` | gauge | group + `state` | Transfers in flight, by `state`: `releasing` (the donor has not released its GPUs yet) or `filling` (released, or an idle fill, and the receiver has not taken the GPUs yet). Both series exist for every active group, `0` when nothing is in flight. |
| `llmsm_utilization_share_effective_seconds` | gauge | group + `param`, `source` | A derived timing in force, for the group as a whole (from its slowest donor). `param`: `window`, `release-timeout`, `fill-timeout`, `reversal-hold`, `swing-window`. `source`: `measured` (the group's own releases), `scaledobject`, `pod` (termination grace), `default` (the cluster's default for an unset value), `policy` (`reversal-hold` and `swing-window` set by `utilizationShare.stabilization`). |
| `llmsm_utilization_share_transfers_total` | counter | group + `outcome`, `urgent` | Transfers that ended, by `outcome` (below), idle fills included. `urgent="true"` when the receiver was below its need. Every `outcome` × `urgent` series is published at `0` from a group's first acting cycle, so `increase()` sees the first transfer of each outcome. |
| `llmsm_utilization_share_starts_total` | counter | group + `kind`, `skipped_waits` | What the optimizer started, by `kind`: `transfer` (a donor's replica moved to a receiver; a donor set counts as one), `fill` (a model raised into the quota's unassigned GPUs), `refill` (a donor lowered to pay back `reserveGPUs`) or `return` (a model's headroom above `maxHeadroomReplicas` given back to the quota). `skipped_waits="true"` on a move that skipped the stabilization waits (`stabilization.skipWaitsWhen`). Every `kind` × `skipped_waits` series is published at `0` from a group's first acting cycle. |
| `llmsm_utilization_share_withheld_total` | counter | group + `reason` | Transfers not planned: `reversal-hold` (every move a hold withheld: a role that just gave cannot receive, or one that just received cannot give, until the reversal hold passes; a donor → receiver pair whose transfer was cancelled; a donor backing off after an aborted release; a donor that has given all it can) or `not-actionable` (a role out of band with no whole replica to move). Four reasons concern a model holding more than its need plus its headroom: `return-not-calm` (it keeps it because its load would be above `stabilization.returnSpareWhenLoadAtMost` on what it keeps), `return-pod-busy` (its load would let it go, but more than `returnSpareWhenLoadAtMost` x `queueLengthThreshold` requests -- 3 by default -- have been waiting on one of its pods for `consecutiveCyclesBeforeMove` cycles in a row; it keeps it for at most its scale-down window. A P/D decode pod counts only while its KV cache is full; prefill pods are not counted), `return-role-short` (it keeps it because another model is short of its need) and `return-receiver-unplaceable` (it keeps it because the only models below their target are ones no node can hold a new replica of: the controller sees the nodes and none can be emptied for them, so the GPUs would sit unassigned). `donor-peak`: while the quota holds every model's peak, a headroom move to a model already at its need that would leave the donor below its own recent peak (its peak over its scale-down window, or over the swing window once it has reached a peak twice within it, more than a scale-down window apart). `awaiting-return`: a short model left to the idle fill, instead of a transfer or a donor set, because returns still releasing will free a replica of it. `scale-down-band`: a model holding more than its need plus its headroom keeps the replica, because giving it back would take it below its scale-down boundary (its demand would sit above `scaleDownBoundary` on what it keeps), where today's optimizer would not scale it down either. Each is counted once per cycle it applies. |
| `llmsm_utilization_share_claims_total` | counter | group + `outcome` | Scale-from-zero wakes claiming a releasing transfer's GPUs: `redirected` (claimed), `refused-score` (the waking model does not outrank the receiver), `refused-fit` (the released pods cannot host its replica), `refused-held` (the model claimed one within the last two minutes), `none-releasing` (nothing to claim). A refusal is counted once per change, not per attempt. |
| `llmsm_utilization_share_donors_per_transfer` | histogram | group | Donor replicas that fund one receiver replica. |
| `llmsm_utilization_share_release_seconds` | histogram | group | Time from a transfer's start to its donor's GPUs being released. |

Transfer `outcome` values:

| outcome | meaning |
| --- | --- |
| `done` | The receiver holds the released GPUs. Also counts an idle fill (a receiver raised into GPUs the quota had free, with no donor) that landed. |
| `fill-timeout` | The donor released, but the receiver's new pods did not get the GPUs within the fill timeout. If they are still Pending, the receiver's raise is undone and it is not funded again for one release timeout; otherwise it keeps its higher target. |
| `aborted` | The donor did not release within the release timeout. Its replica count is restored, and it backs off before it is asked to give again. |
| `cancelled` | Demand reversed while the release was still in progress, and the transfer was called off. |
| `redirected` | A scale-from-zero wake claimed the GPUs being released; the original receiver is planned again. |
| `wrong-pod` | The donor shrank by a pod other than the one marked, so the GPUs did not come free where the receiver was planned; the receiver is not raised, and the donor stays one replica lower. Detected only for a transfer planned with node information, which names the pods that must go. Without it (a namespace-scoped install, or a transfer planned by count alone) a release is judged by count: another of the donor's pods leaving counts as the release. |

A sustained rise in `aborted`, `fill-timeout` or `wrong-pod` means transfers are
not landing. Alert on `increase()` of those outcomes (see
[monitoring](monitoring.md#the-metrics-that-answer-specific-questions)), and read
the blocked reasons below for which models are affected.

**Limits.** At most two transfers with a donor run per group at once
(`llmsm_utilization_share_in_flight` counts them, idle fills included), and a role
gives or receives at most two replicas per cycle. Two kinds of move are outside
both limits, so `in_flight{state="releasing"}` can read above `2`:

- **A move that skipped the waits, from its second cycle.** It starts without
  consulting the limit but counts in it, so other moves wait until it lands. When
  a receiver is at its scale-up threshold and a donor stays calm
  (`stabilization.skipWaitsWhen`; the donor judged on the higher of its current
  and peak need, two readings in a row, over its scale-down window, unless the
  receiver's bursts outlast a move), the first cycle moves at the usual pace and
  is limited as any other move. If the imbalance holds a second consecutive
  cycle, the receiver takes every replica it is short of its need in that cycle,
  from one donor or several (`starts_total{skipped_waits="true"}`). Its need
  here is the higher of its current need and, for a model planned on its average
  because its demand swings, that average. The replica of headroom above its
  need is an ordinary, paced move.
- **A spare return** (below). It never counts against the limit.

**No raise while giving.** A model still giving GPUs (a transfer, return or
refill still releasing) is not raised, by a transfer or a fill, until that
release lands. This also stops a move that skipped the waits from sending GPUs
back to a model mid-drain.

**Idle fills** move nothing from another model and are outside the concurrency
limit. A fill raises a model below its need by its whole shortfall at once, and a
model at or above its need by at most two replicas per cycle. The planner counts
what fills will give a receiver (only replicas whose pods fit free GPUs, where
node information exists) before it asks any donor to shrink.

**A spare return** is a model giving what it holds above its need plus its
headroom (`utilizationShare.maxHeadroomReplicas` times its weight) back to the
quota group's unassigned GPUs: a transfer with a donor and no receiver
(`starts_total{kind="return"}`).

- **When.** Only while the quota is contended: it cannot hold every model at its
  peak need over the last `stabilization.flappingWindow` at once
  (`llmsm_utilization_share_headroom_capped`). While no model's peak is known (a
  new group, or after a restart that finds no stored need history, until a
  window of history exists), each counts at its `maxReplicas`. A model is never
  capped below what the other models' peaks leave of the quota, so a model that
  bursts alone keeps its spare.
- **Start.** Once the model has held the extra for
  `stabilization.consecutiveCyclesBeforeMove` cycles in a row, while no model
  that can grow is short of its need, and while its load would stay at or below
  `stabilization.returnSpareWhenLoadAtMost`. Then all the extra goes in one
  cycle. While more than `returnSpareWhenLoadAtMost` x `queueLengthThreshold`
  requests wait on one of its pods for those cycles in a row, the return waits
  for at most the model's scale-down window (`return-pod-busy`).
- **Release.** It waits the model's scale-down window, as a scale-down does. Its
  GPUs stay assigned until its pod is gone: no model is raised into them before
  that, and the giving model is not raised by a fill meanwhile. It shows in
  `llmsm_utilization_share_in_flight{state="releasing"}` until the pod is gone and
  never reads as `filling` (there is no receiver). It ends in the cycle that sees
  the release, counted as
  `llmsm_utilization_share_transfers_total{outcome="done", urgent="false"}`, with
  its release time in `llmsm_utilization_share_release_seconds`.
- **Called off.** If the model's demand comes back inside the donor's scale-down
  window (short of its target again, or busier than `returnSpareWhenLoadAtMost`
  on what it keeps), the return is called off and counted `outcome="cancelled"`.
- **Restarts.** A return survives one: the mark on its pod records that it is a
  return, and a mark that claims a return with a receiver is rejected.
- **Never handed over.** If another model turns short while a return is
  releasing, the GPUs reach it through the idle fill once the replica is
  released.
- **Logs.** `Utilization share: spare returned to the quota` (with `donor` and
  `gpus`) when released; the `transfer started` line carries `returned` set to
  true.

Transfers are also recorded as Kubernetes Events on the scale targets they move;
see [Events](monitoring.md#events-on-the-models-scale-targets).

### `llmsm_model_scaling_blocked`

- **Type**: Gauge, `1` for each reason that holds. A series exists only while its reason holds, so no series means nothing is blocking.
- **Labels**: `namespace` (scraped as `exported_namespace`), `model_name`, `reason`, optional `controller_instance`. No `variant_name`, no `role`.
- Several reasons can hold at once.

Every reason the controller sets:

| reason | set by | means | do |
| --- | --- | --- | --- |
| `variant-floor` | scale-to-zero policy | scale-to-zero is on, but a variant has `minReplicaCount > 0`, so the model never parks | set every variant's `minReplicaCount` to 0, or turn scale-to-zero off for the model. Alert: `LLMSMModelWillNotScaleToZero` |
| `policy-forbids-zero` | scale-to-zero policy | every variant allows 0, but the model's resolved policy disables scale-to-zero | enable `scaleToZero` for every tier the model's variants name (the `default` entry or its `defaultPolicy` tier when they name none), or on the model's per-model entry, or raise `minReplicaCount`. Alert: `LLMSMModelWillNotScaleToZero` |
| `engine-unsupported` | scale-to-zero policy | the model runs both vLLM and SGLang, so no single request counter measures idleness; it is not parked | run one engine per model. Not alerted on by design |
| `activation-retention` | scale-to-zero policy | just woken from zero and held for its retention period | nothing; clears by itself |
| `no-wake-signal` | scale-from-zero | EPP exports no flow-control queue metric at all, so a parked model cannot wake | enable the EPP `flowControl` feature gate and restart the EPP. Alert: `LLMSMModelHasNoWakeSignal` |
| `wake-no-capacity` | scale-from-zero | requests are queued for a model at zero, but no serving set (a decode, and a prefill when one is required) fits the GPU budget or the nodes, so it is not woken. Set while the wake is refused; cleared when it wakes or its queue empties | read the log line `Scale-from-zero: no variant woken for a model with pending requests`: `gpuBudgets` is what it was measured against, `demand` what it asked for. Free GPUs or raise the quota. Also set while the model is in a borrowing cooldown (`borrowCooldown`) after a borrowed replica of it was released: until it ends, the wake places only into a free node hole and borrows none. See [will not wake](troubleshooting.md#a-model-will-not-wake-from-zero) |
| `wake-nominal-lent-out` | scale-from-zero | `wake-no-capacity` in a namespace whose ClusterQueue lent part of its nominal quota to a peer it cannot reclaim from: the wake was checked against its guaranteed figure plus the cohort's free pool, not its whole nominal | set `reclaimWithinCohort: Any` on the ClusterQueue if the model must wake into its nominal quota |
| `no-composite-signal` | steady-state engine | no listed analyzer could size any variant this cycle. With saturation listed, the model is sized on saturation's measured capacity alone; with it unlisted, the model holds where it is | check each listed analyzer: `llmsm_analyzer_target{model_name="<model>"}`, and run the controller at `--v=3` for the cycle log's `composite-contributors` line. Counted by the operational dashboard's *Models blocked from scaling* panel. Not alerted on |
| `quiet-period`, `marks-unreadable`, `whole-replica-short`, `awaiting-release`, `quota-short`, `floor-pinned`, `floors-exceed-quota`, `donors-at-floor`, `no-compatible-donor`, `no-node-fits`, `release-timeout`, `release-taken`, `release-shape-mismatch`, `reversal-hold`, `swinging`, `transfer-limit`, `burst-ending`, `fast-swing-capped`, `donor-not-steerable`, `donor-changing` | utilization-share optimizer, only while it acts | see the table below | see the table below |
| `lender-reclaimed`, `borrow-unplaced`, `nominal-lent-out`, `released-to-lender` | Kueue borrowing | see [reasons set by Kueue borrowing](#llmsm_model_scaling_blocked-reasons-set-by-kueue-borrowing) | same |

For the scale-to-zero reasons, see also
[when a model will not park](../guides/scale-to-zero/README.md#when-a-model-will-not-park).

### `llmsm_model_scaling_blocked` reasons set by the utilization-share optimizer

- **Type**: Gauge, `1` for each reason that holds; a series exists only while its reason holds.
- **Labels**: `namespace` (scraped as `exported_namespace`), `model_name`, `reason`, optional `controller_instance`.
- Set only while the optimizer acts. In shadow mode nothing is blocked by it, so none of these appear.
- There is no `role` label: a reason on a P/D model may come from either role. Cross-check
  `llmsm_utilization_share_headroom` and `llmsm_utilization_share_actionable`, which carry `role`,
  to see which one is short.
- `quiet-period` is set on every planned model of a group for one fill timeout after a controller
  restart, a leader change, or the optimizer starting to act; nothing in the group scales
  meanwhile. `marks-unreadable` freezes the group the same way, but until someone fixes the cause.
- Most reasons hold until something changes. `release-taken` and `release-shape-mismatch` expire
  one release timeout after the fill that set them timed out, and `donor-not-steerable` and
  `release-timeout` last only their back-off, so they come and go; alert on how often they appear
  rather than with a long `for:` (see [monitoring](monitoring.md#the-metrics-that-answer-specific-questions)).

| reason | what it means | what you can do |
| --- | --- | --- |
| `quiet-period` | The group is in the quiet period that follows a controller restart, a leader change, or the optimizer starting to act: for one fill timeout (`llmsm_utilization_share_effective_seconds{param="fill-timeout"}`, about three minutes with default timings) every planned model holds what it runs, or its restored target, and none scales up or down. A fill in flight before the restart has no mark, and its receiver's pods must not lose their GPUs meanwhile. | Nothing: it clears by itself. Expect it on every upgrade and leader change. |
| `marks-unreadable` | The controller cannot read the transfer marks on the group's donor pods, so it cannot start the group's ledger: every planned model of the group holds what it runs and none scales, up or down, until it can. One namespace it cannot list is enough to freeze the whole group. | Alert on it. The Error log line `could not read transfer marks; retrying next cycle` names the cause, typically a missing RBAC grant to list pods in a model's namespace. |
| `whole-replica-short` | The role holds less than its need although the group's needs add up to less than the quota: whole replicas cannot give every role its need (each need rounded up to its replica size, floors included, does not fit), so moves go to whichever role is worse off, by weight, and this one serves below its need. Common with 8-GPU replicas. | Raise the quota by a replica, lower a floor, or accept it: the role that gave is the one the optimizer judged better off. |
| `awaiting-release` | The model receives a transfer whose donor has not released its GPUs yet, or waits for returns still releasing that will free whole replicas of it (`withheld_total{reason="awaiting-return"}`). | Normally clears within one release. If it persists, check the donor's ScaledObject scale-down window and its pods' termination grace; transfers that time out show as `aborted`. |
| `quota-short` | The role holds less than its need and the whole group is short: no rebalance can cover it. | Raise the quota for that accelerator type, or lower demand. Weights decide who is cut. |
| `floor-pinned` | The model's `minReplicaCount` holds at least one replica more than it needs; GPUs the share would otherwise give to others. Only the configured `minReplicaCount` counts, not the last replica the optimizer keeps on any running role. | Lower `minReplicaCount` if the floor is not deliberate. |
| `floors-exceed-quota` | The configured floors (`minReplicaCount`) of the group's models add up to more than its budget. The last replica the optimizer keeps on a running role is not counted. | Lower floors or raise the quota; until then every model of the group shows this. |
| `donors-at-floor` | The role is short, and no other role holds more than its floor to give. | Lower another model's `minReplicaCount`, or raise the quota. |
| `no-compatible-donor` | The role is short and out of band, but no donor's pods can host one of its replicas: each of its pods needs a donor pod at least as large (for example, it runs 8-GPU pods and every donor runs 2-GPU pods). | Nothing to tune in the optimizer: give the model GPUs another way (a larger quota, or scale a compatible model down). See [troubleshooting](troubleshooting.md#a-model-shows-no-compatible-donor). |
| `no-node-fits` | The role is short, and no node can hold one of its replicas even if every pod the group's other models could give on that node went: pods the scaling manager does not plan hold the rest of each node. No transfer, donor set, return or idle fill can place it, so none is planned. Set every cycle the role stays short, whatever the other models give or keep; while it holds, `donors-at-floor`, `no-compatible-donor`, `reversal-hold`, `transfer-limit` and `burst-ending` are not set on the role. Needs node information (a cluster-scoped install, or the `gpu-inventory` limiter). | The GPUs are fragmented: keep the large model's nodes whole (a separate node pool or a taint), or use a bin-packing scheduler profile. See [troubleshooting](troubleshooting.md#a-large-model-cannot-be-placed). |
| `release-timeout` | The role's last release as a donor was aborted (it did not scale down within the release timeout), and it is backing off before it is asked to give again. Set only for an aborted release; a donor that could not be marked shows `donor-not-steerable` instead. | Check why it did not scale down in time: a long scale-down window, pods slow to terminate, or a ScaledObject not acting. |
| `donor-not-steerable` | The role was asked to give, but the pod that would go cannot be steered by a fault: a sibling's deletion cost left no room for the mark (a cost a user set at the int32 minimum, or no gap between an earlier transfer's mark and the lowest unmarked sibling), or the pod patch failed. Present only while it backs off (the back-off doubles with each failure in a row, up to 16 release timeouts), then it is asked again. Not set for a donor whose workload is changing (that is `donor-changing`), nor for one whose every pod is already given to transfers in flight: those are held with no back-off, and routine. | Check the deletion costs set on the donor's pods, and RBAC to patch pods. The `UtilizationShareDonorNotSteerable` Event on the donor and the controller log line `could not mark a donor pod` carry the cause. |
| `donor-changing` | A donor is held because its workload is changing: a rollout (by its status, or pods of two ReplicaSets or LWS revisions), a pod not yet created, scheduled or Ready, or an LWS group being replaced. The pod a lower count removes cannot be steered until it settles. Set on the held donor while it is not short itself, and on each model whose transfer from it was refused, while that model stays short, is not receiving, and is not held by `reversal-hold` or `transfer-limit` instead. The hold ends once the donor's workload reads stable for `stabilization.consecutiveCyclesBeforeMove` cycles in a row (two by default), and after one release timeout at the latest. Routine: no back-off, no Event. | Usually clears within a cycle or two of the pod becoming Ready. Present for long means the donor stays mid-rollout or has a pod that does not become Ready: the log line `donor held while its workload is changing` names the donor and the cause every cycle. |
| `reversal-hold` | The role is short and a move could fix it, but it gave GPUs within the reversal hold, so it may not receive yet. It is not reported when the role is at its scale-up threshold and some other role would stay calm after giving it a replica (its need at most 0.6 of what it keeps): that move does not wait for the hold, so naming the hold would mislead. A transfer that was cancelled before anything moved holds only that donor → receiver pair from starting again, and sets this reason on neither role. | Usually clears by itself; the hold lasts `llmsm_utilization_share_effective_seconds{param="reversal-hold"}` from the start of the transfer it gave in, about twice a release. Present for the whole hold means no other role is calm enough to give -- often a model whose burst of long outputs just ended, its draining backlog still read as need. Recurring means load on this model swings faster than transfers land. A model that must not start a burst short needs a floor: see [scaling policy](scaling-policy.md#for-model-owners-what-the-optimizer-may-take-and-how-to-protect-a-model). |
| `swinging` | The role reversed direction `stabilization.swingReversals` times (three by default) within the swing window (a transfer called off on a reversal counts as the move it would have made) and is planned on its mean need over that window, not its current one. It clears early once the role's need has stayed more than a quarter from its mean, on one side, for as long as a move takes and longer than any earlier swing in the window. | Nothing to tune: its load moves faster than the optimizer can follow. Give it headroom by weight or floor if it must not lag. A shorter `stabilization.flappingWindow` shortens it; a higher `stabilization.swingReversals` takes more swings to start it. |
| `transfer-limit` | The role is short and a move could fix it, but its group already has the most transfers with a donor in flight (two). Not reported for a role whose moves are currently unpaced: a hard imbalance held for a second cycle, from a calm donor, and its model's burst not expected to end within 1.25 times a move's latency -- including a model with no completed burst on record yet, whose end is not predicted. | Clears as transfers land. Persisting means transfers are slow to release; check `llmsm_utilization_share_in_flight{state="releasing"}` and the donors' scale-down windows. |
| `burst-ending` | The role is short with its hard imbalance confirmed (two cycles), but its model's burst is expected to end before a move would land and serve: what is left of its last completed burst, after as long as this one has lasted, is shorter than 1.25 times a move's latency. Its prefill and decode are judged together. It receives at the pace -- a replica a cycle, within the two-transfer limit -- not its whole shortfall at once, so its donors are not drained for GPUs that would arrive after the burst. Not set for a need that does not swing across a quarter of its peak, nor once the burst outlasts the last one. | Nothing, normally: it clears when the burst ends or outlasts its history. Persisting through long shortfalls means the model's bursts became longer than its record; it clears by itself once one outlasts it. A model that must serve short bursts in full needs a floor. |
| `fast-swing-capped` | The role's need swings faster than a move can follow (at least two completed bursts, all shorter than a move's latency, over a quarter of its peak) while another model of the group bursts for longer than a move and past its floor. Its headroom under the contended cap is set on its mean need over the swing window, below its current reading, so the idle GPUs it would take at each crest stay free for the long burst. | Nothing to tune: the model serves its crests from what it holds. If it must not lag at a crest, give it a floor or a higher weight. |
| `release-taken` | The role's last transfer timed out filling, and the GPUs its donors released were taken by a pod the scaling manager did not place. Needs node information. Reported for one release timeout after the fill timed out, then cleared; it returns if the next fill fails the same way. | Look for other workloads scheduling onto the same accelerator type. For a whole-node model, set a `priorityClassName` above the cluster's other GPU pods; it then evicts lower-priority pods whenever it waits, so it is the cluster owner's call (see [whole-node models](scaling-policy.md)). |
| `release-shape-mismatch` | The role's last transfer timed out filling: enough GPUs were free in total, but no node had enough for its largest pod. Needs node information. Reported for one release timeout after the fill timed out, then cleared. | GPUs are fragmented across nodes; the model needs a node with enough GPUs free at once. |

### `llmsm_model_scaling_blocked` reasons set by Kueue borrowing

Set every cycle by the steady-state engine, only for a namespace-scope Kueue
quota entry that counts borrowing. Each answers "why did this model drop?"; a
model that dropped with none of them present dropped because its demand fell.
See [replicas dropped](troubleshooting.md#replicas-dropped-under-kueue-borrowing).

| reason | what it means | what you can do |
| --- | --- | --- |
| `lender-reclaimed` | Kueue preempted a pod of the model for a lender reclaiming its nominal quota. Present for `borrowCooldown` after the preemption, while the model borrows nothing new. | Raise the model's guaranteed quota if it recurs. |
| `borrow-unplaced` | A variant has replicas that did not place (Unschedulable, or held at Kueue's admission gate). It grows on no borrowed GPUs meanwhile, and borrowed replicas still unplaced after `placementTimeout` are given back. | `kubectl describe pod` for the scheduling message; see `llmsm_kueue_unplaced_pods`. |
| `nominal-lent-out` | The limiter capped the model this cycle while part of its ClusterQueue's nominal quota is held by a peer it cannot reclaim from, so its guaranteed figure sits below nominal. A parked model kept from waking for the same cause shows `wake-nominal-lent-out` instead, set by scale-from-zero. | Set `reclaimWithinCohort: Any` on the ClusterQueue if the model must reach its nominal quota. |
| `released-to-lender` | Only with `releaseToNonReclaimingLenders`: the scaling manager lowered the model to give borrowed capacity back to a waiting lender Kueue does not reclaim for. Present until the release lands. | Nothing: the lender asked for what it lent. Raise the model's guaranteed quota if it recurs. |

### Kueue borrowing metrics

Published only for a namespace-scope Kueue quota entry; the borrowing series
only where it counts borrowing. Every other borrowing condition is a reason on
`llmsm_model_scaling_blocked` (above). `namespace` is scraped as
`exported_namespace`.

| metric | type | labels | value |
| --- | --- | --- | --- |
| `llmsm_quota_limit_gpus` | gauge | `limiter_name`, `namespace`, `accelerator`, `tier` | A namespace-scope quota entry's cap per namespace and accelerator. `tier="guaranteed"`: the cap without borrowing. `tier="borrowable"`: what the namespace may draw past it now, were no other namespace to draw first -- the smaller of its borrow cap (the queues' `borrowingLimit`, bounded by the entry and the namespace ResourceQuota) and the free GPUs of its cohorts' shared pools for that accelerator, after what is in flight. `0` where borrowing is not counted. No series for an unlimited guaranteed figure. |
| `llmsm_quota_borrow_withheld` | gauge | `limiter_name`, `namespace`, `accelerator`, `reason` | `1` for the reason borrowable is 0; deleted when the reason changes or clears. One reason per namespace, the first that applies, in this order. Withheld (borrowing not counted): `not-selected`, `lenders-unreadable`, `not-kueue-managed`, `resourcequota-unreadable`, `no-gpu-bound`, `multi-queue-namespace`, `kueue-version-unknown`, `kueue-version-untested`, `no-cohort`, `inactive`, `malformed`, `no-status`, `hierarchical-cohort`, `hierarchy-unknown`, `effective-quotas`, `fair-sharing`, `topology-aware`, `admission-checks`, `borrow-within-cohort`, `flavor-unpinned`, `co-resource-bound`. Frozen (nothing new borrowed, last figures kept): `stale`, `kueue-controller-down`. Counted, but 0 this cycle: `lender-cannot-reclaim`, `lender-waiting`, `cohort-pool-empty`, `no-borrow-cap`, `preemptions-unreadable`. What each means and what to do: [Borrowing is withheld](troubleshooting.md#borrowing-is-withheld). |
| `llmsm_kueue_unplaced_pods` | gauge | `namespace`, `variant_name` | Pods of a variant unplaced for longer than `placementTimeout`. Absent otherwise. |
| `llmsm_kueue_preempted_pods_total` | counter | `namespace`, `model_name` | Kueue preemptions of a model's capacity (a Workload evicted with reason `Preempted`), one per event: Workloads of the model preempted within a minute of each other count once, so a P/D pair, a LeaderWorkerSet or a pod group counts once. The name predates this. `0` from the first cycle that counts borrowing for the model. `LLMSMKueueBorrowThrashing` reads it. |
| `llmsm_borrow_releases_total` | counter | `namespace`, `model_name`, `cause` | Times the scaling manager gave borrowed capacity of a model back: one per model and cycle, however many variants it lowered, so a P/D pair counts once. `cause` is `placement-timeout`, or `kueue-gate` for a replica released after Kueue held it at its admission gate in a namespace that counts no borrowing (nothing borrowed; `LLMSMKueueBorrowThrashing` leaves that cause out, and its series starts at `0` from the first cycle that may release such a replica), or `lender-waiting` for capacity given back to a waiting lender Kueue does not reclaim for (only with `releaseToNonReclaimingLenders`; its series starts at `0` for the models a release in an opted-in cohort may lower, and `LLMSMKueueBorrowThrashing` leaves it out too). Kueue's preemptions are not counted here (see `llmsm_kueue_preempted_pods_total`). `0` from the first cycle that counts borrowing for the model. `LLMSMKueueBorrowThrashing` reads it. |
| `llmsm_kueue_borrow_drift_gpus` | gauge | `cluster_queue` | Per ClusterQueue in a cohort, the GPUs by which the borrowed figure the scaling manager computes (usage past nominal) differs from Kueue's `status.flavorsReservation` borrowed figure. 0 while they agree; above 0, Kueue accounts differently from what borrowing assumes. |
| `llmsm_kueue_lender_waiting_seconds` | gauge | `cohort`, `cluster_queue` | How long a lender ClusterQueue has waited for capacity it lent, published once the wait has lasted `lenderDebounce` over two fresh reads, and only while a namespace this controller governs still borrows in its cohort. New borrowing in the cohort stops earlier, at the first sighting (reason `lender-waiting`): the lender is counted, and the cohort borrows nothing new. By default only what Kueue would reclaim for a lender is counted as borrowable, so Kueue's preemption is what ends the wait; with `releaseToNonReclaimingLenders` the scaling manager also hands borrowed replicas back to a lender Kueue does not reclaim for. |
| `llmsm_kueue_never_read` | gauge | `limiter_name` | `1` for a quota entry with `kueue.enabled` that leaves an accelerator type at `-1` in its static caps and has never read Kueue successfully since the controller started. Its finite caps still bound meanwhile, and a type at `-1` is bounded only by the other limiters; Kueue still gates pods past its quota. It is not reported on `llmsm_constraint_provider_skipped`. Absent otherwise. `LLMSMKueueNeverRead` reads it. |
| `llmsm_kueue_borrowed_gpus` | gauge | `cohort`, `flavor` | GPUs this controller's models hold borrowed, past their guaranteed figures, per cohort and flavor. |
| `llmsm_kueue_controller_version_known` | gauge | `controller_instance`, when set | One value per controller: `1` while every quota entry that counts borrowing knows the Kueue version, read from the image tag or vouched for with `assumeTestedVersion: true`; `0` while one does not. `0` has two causes: an image that names no version (borrowing withheld as `kueue-version-unknown`), or a Deployment that cannot be read (borrowing frozen as `kueue-controller-down`; `assumeTestedVersion` turns this one into `1`). Published only while some entry counts borrowing and its read found a cohort; removed when no such entry is left, including when the entry is removed from the policy. `LLMSMKueueVersionUnknown` reads it, and stays quiet while `kueue-controller-down` holds. |
| `llmsm_kueue_borrow_cooldown_seconds` | gauge | (none) | The configured `borrowCooldown`, in seconds. `LLMSMKueueLenderWaitingPastCooldown` compares the wait against it. |
| `llmsm_kueue_borrow_release_latency_seconds` | gauge | `cohort` | Per cohort whose quota entries set `releaseToNonReclaimingLenders`, absent for every other: how long a release to a waiting lender there takes to land, in seconds -- the slowest KEDA scale-down window of the models a release there may lower, plus the HPA sync (15s), the KEDA poll and the pods' termination grace, each at the cluster's default when unset, capped at 1800. `LLMSMKueueLenderWaitingPastCooldown` adds it to the cooldown for that cohort's lenders alone. |
| `llmsm_kueue_lender_release_blocked` | gauge | `cohort`, `cluster_queue`, `reason` | `1` while a waiting lender Kueue does not reclaim for is handed nothing (`releaseToNonReclaimingLenders`). `reason` is `unservable` (what this controller could give back on the lender's flavor would not admit its next Workload, so nothing is handed back) or `taken-by-another-borrower` (a release landed and another borrower took it; nothing more goes to that lender while it waits), or `kueue-preempting` (Workloads Kueue preempted on its flavor still hold their quota while their pods stop; nothing is released until they do, at most 30 minutes after each eviction). A Warning `LenderReleaseBlocked` Event on the borrowing models says the same. |
| `llmsm_kueue_borrow_ledger_unread` | gauge | `reason` | `1` while the persisted release ledger (`borrowReleaseLedger` in `scaling-manager-controller-status`) cannot be read and a quota entry sets `releaseToNonReclaimingLenders`: no release to a lender is decided until it is. `reason` is `forbidden`, `read-error`, or `newer-version` (a newer build wrote it; it is kept, not overwritten). |

The same budget, per entry, namespace and accelerator, with `used` and an
`asOf` time, is in the `limiterBudgets` key of the `scaling-manager-controller-status`
ConfigMap (at most 200 entries; `truncated` counts the rest). `asOf` moves only
when a figure changes.

### Replica management metrics

### `llmsm_current_replicas`
- **Type**: Gauge
- **Description**: Current number of replicas for each variant
- **Labels**:
  - `variant_name`: Name of the variant
  - `namespace`: Kubernetes namespace
  - `accelerator_type`: Type of accelerator being used
- **Use Case**: Monitor current number of replicas per variant
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_current_replicas",
      "accelerator_type": "H100",
      "container": "manager",
      "endpoint": "https",
      "exported_namespace": "llm-d-sim-dual",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service",
      "variant_name": "smoke-test-dual-shared-va"
    },
    "value": [
      1778846184.925,
      "1"
    ]
  }
  ```

### `llmsm_desired_replicas`
- **Type**: Gauge
- **Description**: Desired number of replicas for each variant: the target KEDA reads. It is Y, the replicas **provided** after the limiters and the utilization share (`llmsm_replicas_provided{mode="active"}`), not X, what the analyzers asked for. See [Suggested and provided replicas](#suggested-and-provided-replicas) for X and the reasons the two differ.
- **Labels**:
  - `variant_name`: Name of the variant
  - `namespace`: Kubernetes namespace
  - `accelerator_type`: Type of accelerator being used
- **Use Case**: Expose the desired optimized number of replicas per variant
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_desired_replicas",
      "accelerator_type": "H100",
      "container": "manager",
      "endpoint": "https",
      "exported_namespace": "llm-d-sim-dual",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service",
      "variant_name": "smoke-test-dual-shared-va"
    },
    "value": [
      1778846184.925,
      "1"
    ]
  }
  ```

### `llmsm_desired_ratio`
- **Type**: Gauge
- **Description**: Ratio of the desired number of replicas and the current number of replicas for each variant
- **Labels**:
  - `variant_name`: Name of the variant
  - `namespace`: Kubernetes namespace
  - `accelerator_type`: Type of accelerator being used
- **Use Case**: Compare the desired and current number of replicas per variant, for scaling purposes
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_desired_ratio",
      "accelerator_type": "H100",
      "container": "manager",
      "endpoint": "https",
      "exported_namespace": "llm-d-sim-dual",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service",
      "variant_name": "smoke-test-dual-shared-va"
    },
    "value": [
      1778846184.925,
      "1"
    ]
  }
  ```

### `llmsm_replica_scaling_total`
- **Type**: Counter
- **Description**: Counts the controller's **decisions**, not replica moves. It is incremented once per cycle for each variant whose decision is not "no change" (target differs from current). The HPA and KEDA act on their own schedule, so this is not a count of what the HPA did: a target the HPA is slow to reach counts once per cycle until it gets there.
- **Labels**:
  - `variant_name`: Name of the variant
  - `namespace`: Kubernetes namespace
  - `direction`: `scale-up` or `scale-down`
  - `reason`: decision category: `V2` (the normal pipeline), `saturation-only mode`, `scale-from-zero`, `rescale`, `utilization-share`
- **Use Case**: Detect scaling thrashing — backs the `LLMSMReplicaScalingThrashing` alert — and audit decisions per variant. To see what actually moved, read the HPA (`kubectl describe hpa`) or `llmsm_current_replicas`.
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_replica_scaling_total",
      "direction": "scale-up",
      "namespace": "scaling-manager-system",
      "reason": "V2",
      "variant_name": "smoke-test-va"
    },
    "value": [
      1778846184.925,
      "3"
    ]
  }
  ```

### `llmsm_replicas_not_arriving`
- **Type**: Gauge
- **Description**: Replicas a variant asked for that are not Ready, once none has arrived for longer than twice the role's start time (at least 5 minutes). A replica arriving restarts that clock, so a rollout or a scale-up making progress is not reported. Absent otherwise. Supply counts only the Ready ones.
- **Labels**: `namespace` (the variant's; scraped as `exported_namespace`), `variant_name`, `role` (`prefill`, `decode` or `both`), `reason`: why, read from the variant's pods: `admission-rejected`, `unschedulable`, `scheduling-gated`, `image-pull`, `crash-loop`, `container-config`, `failed`, `not-ready`, `starting`, `no-pods` or `unknown`; optional `controller_instance`. One series per variant at most.
- **Use Case**: Backs `LLMSMReplicasNotArriving`. The node and the pods' own message are in the `ReplicasNotArriving` event and in `replicasNotArriving` of the controller-status ConfigMap; see [troubleshooting](troubleshooting.md#replicas-asked-for-never-arrive).

### Error tracking

### `llmsm_errors_total`
- **Type**: Counter
- **Description**: Total number of errors by component. The components are "collector", "analyzer", "optimizer", "limiter", "enforcer", and "controller". Some of the components currently may not have any `llmsm_errors_total` metrics. They may be available in future the scaling manager versions.
- **Labels**:
  - `component`: Component where the error occurred
  - `error_type`: Type or category of the error
- **Use Case**: Track error rates across different components to identify problematic areas and monitor system health
- **Example**:
  ```json
  {
    "metric": {
      "__name__": "llmsm_errors_total",
      "component": "controller",
      "container": "manager",
      "endpoint": "https",
      "error_type": "Failed to parse saturation scaling config entry",
      "instance": "10.244.2.55:8443",
      "job": "scaling-manager-controller-manager-metrics-service",
      "namespace": "scaling-manager-system",
      "pod": "scaling-manager-controller-manager-<hash>",
      "service": "scaling-manager-controller-manager-metrics-service"
    },
    "value": [
      1778850096.639,
      "1"
    ]
  }
  ```

### Service rate

What the saturation analyzer priced a variant's service rate on this cycle:
the ITL(k) line, the point it is evaluated at, and the per-replica completion
rate that comes out. They explain `llmsm_analyzer_target` and the throughput
floor rather than drive anything: these are observations of arithmetic the
analyzer already does, and none of them is a scaling input for KEDA or an HPA
to threshold. All are set from one record per variant per cycle, beside
`llmsm_analyzer_target`, and a series is deleted when its variant or model stops
being analyzed, and on a cycle whose collection returned no replica rows (a
model scaled to zero, or one whose pods are not scraped), so a parked fleet
does not keep its last rate. A cycle whose metrics query or analysis fails
deletes nothing: these series keep their last values, as `llmsm_analyzer_target`
does, so during a Prometheus outage they show the last cycle that priced the
model, not the current one.

Labels are the ones `llmsm_analyzer_target` and `llmsm_engine_config` carry, so the
three join directly. `namespace` is the **model's** namespace and arrives in
Prometheus as `exported_namespace` (see the note on namespaces above), plus
`controller_instance` when `CONTROLLER_INSTANCE` is set. Every value here is a
variant-level reading; the `derived-mu` log line carries the same quantities
per pod, at `--v=3`.

### `llmsm_itl_line_slope`
- **Type**: Gauge
- **Description**: Slope A of the line ITL(k) = A*k + B a decode or aggregated (unlabeled) variant would derive its service rate from, in seconds per unit of KV utilization. Whether the derived rate is the one in use is `llmsm_service_rate_per_replica`'s `source`: an own measured window with enough readings wins over it. The line is the variant's own fit, or one borrowed from a sibling with the same engine configuration (only when `enableLearnedStateReuse` is on). Absent while the variant has no line, and while none of its replicas reports (a variant parked at zero keeps its window for up to 30 minutes, and publishes none of it).
- **Labels**:
  - `namespace`: the model's namespace (scraped as `exported_namespace`)
  - `model_name`: model ID
  - `variant_name`: variant name
- **Use Case**: Watch the contention term a derived service rate rests on. The series does not say whose line it is: a slope that jumps can be the variant's own line refitted on different load, or the variant switching between its own line and a borrowed one. `llmsm_service_rate_per_replica{source="borrowed-line"}` tells the two apart while the borrowed line is the one in use.

### `llmsm_itl_line_intercept`
- **Type**: Gauge
- **Description**: Intercept B of the same line, in seconds: the inter-token latency the line predicts at an empty cache. It is not always a fitted hardware floor: when the readings span too little of k for a free fit, the intercept is pinned to a learned value, to one read from the replicas' latency at low load, or to the default (no label tells these apart; the `itl-fit` log line does), and only the slope is fitted, and a free fit on noisy readings can put it below zero. Present and absent with `llmsm_itl_line_slope`.
- **Labels**: as `llmsm_itl_line_slope`
- **Use Case**: Compare a variant's floor across accelerators; an intercept far from the card's usual figure is a fit on too narrow a range of k.

### `llmsm_itl_seconds_at_pricing_k`
- **Type**: Gauge
- **Description**: The line evaluated at `llmsm_pricing_k`, in seconds: the inter-token latency a derived service rate would be priced at. Present and absent with `llmsm_itl_line_slope`. A line that is zero or negative at the pricing k cannot derive a rate, and none of the three line series is published for it; `llmsm_itl_line_samples` still is.
- **Labels**: as `llmsm_itl_line_slope`
- **Use Case**: Compare against the ITL the engines report under load. A priced ITL well below the observed one means the derived rate over-states what a replica completes.

### `llmsm_itl_line_samples`
- **Type**: Gauge
- **Description**: How many (k, ITL) readings a decode or aggregated variant's **own** ITL window holds, published while it has no line too, zero included, and absent while none of its replicas reports. A line needs enough readings spread far enough apart in k; a variant priced on a borrowed line still reports its own count here.
- **Labels**: as `llmsm_itl_line_slope`
- **Use Case**: Explain an absent line. A fleet with no line produces no derived service rate, and the reason is almost always this count or the spread of k rather than anything wrong. A fresh fleet takes about 28 cycles from load start to fit.
- **Example**: serving decode or aggregated variants with no usable line this cycle, their own or a borrowed one:
  ```promql
  llmsm_itl_line_samples unless on (exported_namespace, model_name, variant_name) llmsm_itl_line_slope
  ```

### `llmsm_service_rate_per_replica`
- **Type**: Gauge
- **Description**: The saturated completion rate one replica of a variant is priced at, in requests per second: the median over the variant's own replicas that have one, never a warm pool bridge. One series per variant; `source` names the path that answered for the median replica. With an even replica count the rate averages the central pair, and `source` is the lower reading's, so a variant with one `measured` and one `derived` reading publishes a rate between the two, labelled with the source of the lower. Absent while no replica has a rate.
- **Labels**:
  - `namespace`, `model_name`, `variant_name`: as `llmsm_itl_line_slope`
  - `role`: `prefill`, `decode` or `both`
  - `source`: `derived` (from the variant's own ITL line at the pricing k), `borrowed-line` (the same, from a line a sibling with the same engine configuration fitted), `measured` (the variant's own saturated window for the output length being served), `neighbour` (a neighbouring output-length bucket's window, used until the served bucket has its own; or the variant's own bucket's window while the output length is in the middle of a large change, 20% past a bucket boundary, for up to the 2 minutes before the bucket moves) `lower-bound` (prefill only: the rate a prefill replica showed while queued behind a full decode; the true rate is at least this) `derived-aggregated` (an aggregated variant's own ITL line at the pricing k, priced by request shape and corrected for the time a request spends in prefill, sized from once it has matched the replicas' generated tokens for 3 cycles) or `derived-report-only` (an aggregated variant's own ITL line at the pricing k, reported only: such a line also carries the prefill the pods run between decode steps, so it depends on the request shape; the variant is sized as if it had no rate until the line has matched the replicas' generated tokens for 3 cycles, then the source is `derived-aggregated`, never above a measured rate of the variant's own). The throughput floor may hold a fleet on a `borrowed-line` or `neighbour` rate but not grow one -- nor on a `measured` window with too few readings, which the floor's `heldWhy=single-sample` reports. It may grow prefill on a `lower-bound` rate with two readings, up to twice the ready prefill fleet per cycle
  - `bound_by`: the resource whose knee sets the rate. `compute` where compute and latency do, else the resource whose knee (a measured, stated or derived one: an onset never reached does not count) is under it: `cpu` or `memory` (an engine pod's or a request-path pod's, against its limit) or `kv transfer` (read with `planner-kv-transfer` on). The rate is capped at that knee only where the resource's cap switch is on: `cap-at-memory` (on by default), `cap-at-cpu` and `cap-at-kv-transfer` (off by default), so with the defaults a `cpu` label names the next limit and moves no count. When `bound_by` changes, the old series is deleted, as when `source` does.
- **Use Case**: What one replica of the variant is priced to complete at saturation. It is the variant's own figure, not the floor's divisor: the floor works per role, takes the median over the role's replicas that read their own bucket (dropping neighbour and borrowed-line readings whenever one does), and adds the backlog. On a role with one variant and readings of one kind the two agree. A `source` that stays `neighbour` after a shape change means the fleet has not yet measured itself under the new shape. A `neighbour` lasting up to 2 minutes on a steady decode fleet is the output length passing 20% beyond a bucket boundary on noise; frequent ones mean the length sits near a boundary with large swings. Near a boundary a decode variant's `measured` rate can also read low: while the output length is more than 3% under its bucket's lower bound, a new reading is written no higher than the window's median, so the shorter side's higher readings do not raise it (about 8% of cycles at 6% noise around 530 tokens, about 18% at 10-15%). The rate is biased low then, which can order more replicas, and `source` stays `measured`.
- **Example**: variants priced on a neighbouring bucket's reading, and for how long:
  ```promql
  llmsm_service_rate_per_replica{source="neighbour"}
  ```

### `llmsm_pricing_k`
- **Type**: Gauge
- **Description**: The KV utilization an ITL line is evaluated at to derive a decode replica's service rate, published for every model the saturation analyzer runs on, including those with no decode role: `kvCacheThreshold` x `scaleUpThreshold`, clamped to the range a line is fitted over. Composed, so 0.68 with the shipped defaults, not the 0.85 that `k_sat` suggests.
- **Labels**:
  - `namespace`: the model's namespace (scraped as `exported_namespace`)
  - `model_name`: model ID
- **Use Case**: Settle which utilization the autoscaler targets when pricing a replica, without recomputing it from configuration.

### Decode packing under a TPOT target

Where a policy sets `slo.tpot` and lists the `slo` analyzer, saturation holds
each decode replica at the KV fill where its variant's ITL line reaches the
target ([how a TPOT target bounds decode packing](scaling-policy.md#how-a-tpot-target-bounds-decode-packing)).
These two series say, per decode variant, whether it did. They are read from
the replica the variant's per-replica capacity was taken from, the one
`llmsm_learned_state_k2_source` describes.

They are published only for a decode variant whose policy sets `slo.tpot` and
lists `slo`: one `llmsm_decode_packing_bound` series and two
`llmsm_decode_packing_k2_tokens` series per variant. Without a TPOT target,
for a prefill or aggregated variant, and for a variant no analyzer reports,
they are absent. They are deleted with the model. Labels are `namespace` (the
model's namespace, scraped as `exported_namespace`), `model_name` and
`variant_name`, plus `controller_instance` when `CONTROLLER_INSTANCE` is set.
Nothing scales on them: the bound is already in `llmsm_analyzer_target`.
A model with no replica rows (parked at zero, or its scrape lost) loses them
until it is priced again. The SLO analyzer's `llmsm_slo_fill` is the same
target read on its own fit of the line, so the two fills can differ. A
variant served only by warm-pool bridges reports the bridge's k2.

### `llmsm_decode_packing_bound`
- **Type**: Gauge, always 1
- **Description**: Whether the TPOT target bounded how far the decode variant is packed this cycle, and why.
- **Labels**:
  - `bound`: `itl` (the target lowered k2) or `none` (it did not)
  - `reason`: with `itl`, `slo-tpot`. With `none`: `k2-under-bound` (the bound is in force, and the k2 was already under it), or why the bound did not apply: `no-line` (the variant has no ITL line yet), `borrowed-line` (its line is a sibling's), `one-sided-line` (held at a prior), `above-band-line` (fitted above the ITL band), `default-intercept` (its intercept is the 6 ms default, not measured), `per-step-line` (a step-time line on a speculating engine), `target-unreachable` (the target is at or under the line's intercept, so no number of replicas meets it), `bad-band` (the ITL band is not a range inside (0, 1]), `no-kv-capacity` (the replica reports no KV capacity to hold k2 at)
- **Use Case**: A decode variant with a TPOT target that is sized as if it had none: every `reason` but `slo-tpot` and `k2-under-bound`. After 15 minutes of it the variant also gets one `DecodePackingBoundInert` Warning event ([Events](monitoring.md#events)).
- **Example**: decode variants whose TPOT target bounds nothing:
  ```promql
  llmsm_decode_packing_bound{bound="none", reason!="k2-under-bound"}
  ```

### `llmsm_decode_packing_k2_tokens`
- **Type**: Gauge
- **Description**: The decode variant's k2, the KV tokens one replica is priced to hold when busy, before the TPOT bound (`k2="unbounded"`) and after it (`k2="bounded"`). Equal where the bound held nothing.
- **Labels**: `k2`: `unbounded` or `bounded`
- **Use Case**: How much the target costs. `bounded / unbounded` is the share of the batch the target allows; at 0.5, decode needs about twice the replicas it would without the target, at the same load.
- **Example**:
  ```promql
  llmsm_decode_packing_k2_tokens{k2="bounded"}
    / ignoring (k2) llmsm_decode_packing_k2_tokens{k2="unbounded"}
  ```

### `llmsm_composite_contributor`
- **Type**: Gauge, 1 or 0
- **Description**: Whether a listed analyzer's need was among those the composite chose the variant's replicas from this cycle: 1 when it was, 0 when the policy lists the analyzer and it sized nothing for the variant (no reading this cycle, no figure for the variant, or its last informative result is past its staleness grace). The decision path (`C0-agree`, `C1-single`, `C4-no-signal`) is in the `composite-contributors` cycle log line at `--v=3`.
- **Labels**: `namespace`, `model_name`, `variant_name`, `analyzer_name` (an analyzer the policy lists to size the model: saturation where listed, and every other enabled entry; never the observe-only `slo` analyzer), plus `controller_instance` when `CONTROLLER_INSTANCE` is set. Deleted with the model.
- **Use Case**: A model sized on saturation alone while its policy lists throughput: the throughput analyzer dropped out, and the composite proceeded without it. The controller also logs, at Info, each listed analyzer that stops sizing the model (`a listed analyzer sizes no variant of the model`, with the reason) and each that sizes it again. `llmsm_analyzer_target` publishes every analyzer's own target whether or not it counted, so it cannot say this.
- **Example**: listed analyzers that sized nothing this cycle:
  ```promql
  llmsm_composite_contributor == 0
  ```

### Load distribution

How evenly the router spreads a model's load over the ready replicas of each
role. The scaling manager prices capacity per replica and demand for the whole
fleet, so a router that keeps one replica full while another idles is
not something more replicas fix. These series show it, and nothing scales on
them.

They are computed every cycle from the per-replica rows the analyzers already
read, so they cost no query. Labels are `namespace` (the **model's**
namespace, scraped as `exported_namespace`), `model_name` and `role`
(`prefill`, `decode` or `both`), plus `controller_instance` when
`CONTROLLER_INSTANCE` is set. A role's series are deleted on the cycle it has
no ready replica, and a model's when it is no longer reconciled or its metrics
could not be collected on any cycle for 2 minutes. A shorter collection
failure leaves the series at their last value.

One replica is classified on its busiest engine rank (for a pod of one rank,
the pod itself):

| class | test |
| --- | --- |
| saturated | KV cache at or over `kvCacheThreshold` (0.80 by default), the ceiling the saturation analyzer prices a replica as full at (a model set near 1.0 is barely ever saturated on KV, and decode of a model with a prefill variant, judged on KV alone, then hardly ever reads imbalanced), or a waiting queue at or over `queueLengthThreshold`. On a model with a prefill variant, decode is judged on KV alone: its waiting count also holds requests waiting for their remote KV. A decode variant with no prefill beside it serves whole requests, so its queue counts: a replica capped by `--max-num-seqs` can hold hundreds waiting with its KV under the threshold |
| idle | KV cache under 0.30, nothing waiting, and Ready for at least 2 minutes (the defaults of `loadImbalance.idleKvUsage` and `loadImbalance.idleAfterReady`, see [Advanced tuning](scaling-policy.md#advanced-tuning-analyzertuning-and-loadimbalance)). A replica that has just passed readiness has had no time to receive work, so a scale-up does not read as an idle replica. The 2 minutes run from the later of the Pod's Ready time and the cycle the controller first saw it Ready, so a node clock behind the controller's does not shorten them. For a LeaderWorkerSet group the Ready time is the latest of its leader's and its Ready workers', so a worker restarted on its own starts them again, and so does the latest worker going not Ready. A warm-pool Pod lent to the variant counts from when it was lent, not from its Ready time in the pool. A replica missing from one cycle's metrics, a missed scrape, keeps its time; one missing for more than a minute (or two and a half optimize intervals, whichever is longer) starts again, and so does a warm-pool Pod handed back and lent again (one handed back and lent again between two of the warm pool's passes, about 5 seconds apart, is not seen to leave, and keeps its time). A cycle whose collection failed, or found no series at all, is not an absence: every replica keeps its time through it, for up to 5 minutes (or two and a half optimize intervals, if longer); after that the model is forgotten |

KV is the collector's one-minute peak, the same reading the saturation tests
use. A replica whose KV figure is not a number is left out, like one that is
not Ready. The engines' running count is not collected, so the in-flight spread is
read from the waiting queue alone.

| metric | type | value |
| --- | --- | --- |
| `llmsm_load_ready_replicas` | gauge | ready replicas the other figures are over, warm-pool bridges included |
| `llmsm_load_kv_usage_max` | gauge | highest per-replica KV utilization (0-1) |
| `llmsm_load_kv_usage_mean` | gauge | mean per-replica KV utilization |
| `llmsm_load_kv_max_to_mean_ratio` | gauge | max / mean KV: 1 when even, up to the replica count when one replica holds everything. Absent with fewer than two ready replicas or a mean of 0 |
| `llmsm_load_queue_max_to_mean_ratio` | gauge | deepest waiting queue on one replica / mean queue, up to the replica count. Absent with fewer than two ready replicas or nothing waiting |
| `llmsm_load_idle_replicas_while_saturated` | gauge | idle replicas while at least one other is saturated; 0 otherwise |
| `llmsm_load_imbalanced` | gauge | 1 once the role has had an idle replica beside a saturated one on every cycle for 2 minutes by default (`loadImbalance.sustainFor`), longer than the one-minute window the figures are peaks over. It returns to 0 only after the role has read balanced on every cycle for 2 minutes by default (`loadImbalance.clearAfter`), so a one-cycle dip does not clear it |

The cycle `llmsm_load_imbalanced` turns to 1, the controller logs one line
starting `WARNING: load imbalanced across a role's replicas`. The line names
the busiest pod and the idle ones. The busiest pod is ranked by the signal
that judged it saturated: the deepest queue on `prefill` and `both`, the
fullest KV cache on `decode`. It is never one of the idle pods. On the cycle
the gauge returns to 0 it logs `load balanced again across a role's replicas`.
`LLMSMLoadImbalanced` alerts when it stays at 1 for 10 minutes, and keeps firing
for 15 minutes after it drops.

Example: roles whose busiest replica holds more than twice the mean KV, on
fleets of at least three:

```promql
llmsm_load_kv_max_to_mean_ratio > 2
  and on (exported_namespace, model_name, role) llmsm_load_ready_replicas >= 3
```

## Example queries

### Basic queries
```promql
# Current replicas by variant
llmsm_current_replicas

# Scaling decisions per second (decisions, not HPA moves)
rate(llmsm_replica_scaling_total[5m])

# Desired replicas by variant
llmsm_desired_replicas
```

### Advanced queries
```promql
# Scale-up decisions per second
rate(llmsm_replica_scaling_total{direction="scale-up"}[5m])

# Replica count mismatch
abs(llmsm_desired_replicas - llmsm_current_replicas)

# Scaling decisions by reason
sum by (reason) (rate(llmsm_replica_scaling_total[5m]))

# Optimization duration 95th percentile
histogram_quantile(0.95, rate(llmsm_optimization_duration_seconds_bucket[5m]))

# Saturation utilization by variant
llmsm_saturation_utilization

# KV cache utilization percentage
(llmsm_kv_cache_tokens_used / llmsm_kv_cache_tokens_capacity) * 100

# Variants requiring scale-up (token deficit)
llmsm_required_capacity{unit="continuous"} > 0

# High utilization — scale-up likely
llmsm_saturation_utilization > 0.85

# Little scale-down headroom left. llmsm_spare_capacity is an absolute token
# count, not a 0-1 ratio, so compare it against the utilization above rather
# than a fixed fraction.
llmsm_spare_capacity{unit="continuous"} == 0

# Models processed over time
llmsm_models_processed

# Metrics collection duration 99th percentile by query type
histogram_quantile(0.99, rate(llmsm_metrics_collection_duration_seconds_bucket[5m])) by (query_type)

# Metrics collection error rate
rate(llmsm_metrics_collection_errors_total[5m])

# Pods discovered per namespace
llmsm_metrics_pods_discovered

# Stale metrics by variant
llmsm_metrics_freshness_status{status="stale"}

# Fresh metrics ratio
sum(llmsm_metrics_freshness_status{status="fresh"}) / sum(llmsm_metrics_freshness_status)

# The scaling manager configuration info
llmsm_config_info

# Check if limiter is enabled
llmsm_config_info{limiter_enabled="true"}

# Optimization loop interval
llmsm_config_optimization_interval_seconds

# Total errors by component
llmsm_errors_total

# Error rate over time
rate(llmsm_errors_total[5m])

# Error rate by component
rate(llmsm_errors_total[5m]) by (component)

# Error rate by error type
rate(llmsm_errors_total[5m]) by (error_type)

# Decisions limited by limiter
llmsm_decisions_limited_total

# Decisions limited rate over time
rate(llmsm_decisions_limited_total[5m])

# Decisions limited by variant
rate(llmsm_decisions_limited_total[5m]) by (variant_name)

# Decisions limited by limiter type
rate(llmsm_decisions_limited_total[5m]) by (limiter_name)

# GPU discovery status
llmsm_gpu_discovery_up

# Check if GPU discovery is enabled
llmsm_gpu_discovery_up == 1

# Available GPUs by accelerator type
llmsm_available_gpus

# Total available GPUs across all types
sum(llmsm_available_gpus)

# Enforcer modifications total
llmsm_enforcer_modifications_total

# Enforcer modification rate over time
rate(llmsm_enforcer_modifications_total[5m])

# Enforcer modifications by policy type
rate(llmsm_enforcer_modifications_total[5m]) by (policy_type)

# Active optimizer
llmsm_optimizer_active

# Currently active optimizer (filter for value = 1)
llmsm_optimizer_active == 1
```

## Alerting rules

The scaling manager ships Prometheus alerting rules as a kustomize component,
[`config/components/prometheus-alerts`](../../config/components/prometheus-alerts/prometheusrule.yaml):
one PrometheusRule, `controller-manager-alerts`, group `scaling-manager.rules`, in the
controller's namespace. They are off by default.

### The shipped alerts

T = troubleshooting runbook on [Troubleshooting](troubleshooting.md). Each alert
also carries its runbook link in a `runbook_url` annotation, so Alertmanager
notifications link to it.

| alert | severity | for | fires when | what to do | runbook |
| --- | --- | --- | --- | --- | --- |
| `LLMSMLearnedStateSnapshotFailing` | warning | 15m | the learned-state snapshot has failed to read or write for 15 minutes (`operation` says which). A write failure is logged once, so this is the lasting signal; the next restart restores the snapshot as it was when writing stopped | `write`: an admin re-runs `NAMESPACE=<ns> make setup-prereqs` to restore `scaling-manager-learned-state-role` and its binding; `read`: check the API server and `scaling-manager-manager-role` | [T: restart](troubleshooting.md#capacity-priced-high-after-a-restart) |
| `LLMSMNodeAccessDenied` | critical | 2m | a `gpu-inventory` limiter is declared alone and the controller may not list nodes. **No variant scales up.** Beside a quota, `LLMSMConstraintProviderSkipped` fires instead | grant the controller's ServiceAccount get/list/watch on nodes (cluster admin: `make enable-physical-limiter` grants every controller it finds and verifies when it runs; re-run it after a new install), or remove the limiter | [T: controller not Ready](troubleshooting.md#the-controller-is-not-ready-or-crash-looping) |
| `LLMSMModelParkedWhileRequestsRefused` | critical | 5m | a model has 0 replicas and EPP returns `ServiceUnavailable` for it: traffic is being dropped. Fires whatever the cause, a missing wake signal (`no-wake-signal`) included | read `llmsm_model_scaling_blocked` for the model first; `wake-no-capacity` means a limiter had no room for the wake | [T: will not wake](troubleshooting.md#a-model-will-not-wake-from-zero) |
| `LLMSMModelHasNoWakeSignal` | warning | 10m | blocked reason `no-wake-signal`: EPP exports no flow-control queue, so a parked model cannot wake. Quiet while the model is parked and EPP refuses its requests: `LLMSMModelParkedWhileRequestsRefused` pages for that at critical, so one cause pages once | enable the EPP `flowControl` feature gate, then restart the EPP Deployment (it reads its config once at start) | [T: will not wake](troubleshooting.md#a-model-will-not-wake-from-zero) |
| `LLMSMScalerTargetsUndecided` | warning | 10m | `llmsm_scaler_undecided_targets` above 0 in a namespace: the scaler answers those ScaledObjects their current count, so their replica counts are frozen | `llmsm_scaler_undecided_answers_total` says why; the log line `external scaler has no decision for this target` names each one | [T: ScaledObject](troubleshooting.md#scaledobject-ready-false-or-targets-unknown) |
| `LLMSMExternalScalerUnreachable` | critical | 5m | `llmsm_scaler_keda_unreachable` is 1: the external scaler (mutual TLS) kept refusing handshakes (three or more over a minute or more, within five minutes) and served no call, so KEDA reaches nothing and no model is discovered | `scalerUnreachable` in `scaling-manager-controller-status` names the last refusal reason; `make verify-deployment` names the cause. KEDA's certificates from before a reinstall: restart KEDA's operator | [T: ScaledObject](troubleshooting.md#scaledobject-ready-false-or-targets-unknown) |
| `LLMSMKEDAHPAUnwired` | warning | 10m | `llmsm_keda_unwired_hpas` above 0 in a namespace: KEDA left HPAs of this scaler's ScaledObjects on the CPU default, and the repair's requests have not made it re-derive them. Only with `KEDA_HPA_REPAIR` on | restart the KEDA operator, or upgrade KEDA to 2.21; check `LLMSMExternalScalerUnreachable` and `outcome="forbidden"` on `llmsm_keda_hpa_rewires_total` | [T: HPA on CPU](troubleshooting.md#an-hpa-stays-on-the-cpu-default) |
| `LLMSMKEDAHPAWiringUnread` | warning | 15m | `llmsm_keda_hpa_wiring_unread` is 1: the repair cannot list HPAs or read a ScaledObject, so it repairs nothing there | re-run the install (or `make setup-prereqs`) with `KEDA_HPA_REPAIR=true`, which grants `get`, `list` and `patch` on `horizontalpodautoscalers` | [T: HPA on CPU](troubleshooting.md#an-hpa-stays-on-the-cpu-default) |
| `LLMSMModelSLOAttainmentLow` | warning | 2m | over the last 30 minutes fewer of a model's requests met its router-measured TTFT target than the objective promises (90% for `p90`), every judged request counted once, with at least 15 judged minutes holding at least half the requests, and no judged reading of the last 5 minutes meeting the objective, while the analyzer still publishes and the model has replicas | observe-only: a tuning finding, not an outage. Check the target can be met at all, then raise the floor or lower the model-level `scaleUpThreshold` (the `slo` entry's own band moves only its prediction), then find the cause in the runbook | [SLO runbook](troubleshooting.md#a-model-misses-or-is-never-judged-against-its-slo) |
| `LLMSMModelSLOMissed` | warning | 2m | in at least half of the judged minutes of the last 30, and at least 7 of them (one bad interval of a minute reaches six windows), a model's router-measured TPOT mean was above its declared target, while the analyzer still publishes and the model has replicas | observe-only: a tuning finding, not an outage. Check the target can be met at all, then raise the floor or lower the model-level `scaleUpThreshold` (the `slo` entry's own band moves only its prediction), then find the cause in the runbook | [SLO runbook](troubleshooting.md#a-model-misses-or-is-never-judged-against-its-slo) |
| `LLMSMModelSLOUnjudged` | info | 15m | a target set for 55 of the last 60 minutes, replicas present, nothing judged in the hour, and a cause to act on: excluded for at least half the hour, the router's series missing, or TPOT without requests while the router serves streaming requests. Not for too little traffic | the runbook's table: a fleet that never holds still, the router not scraped or not in the namespace, clients not streaming or not sending `include_usage` | [SLO runbook](troubleshooting.md#a-model-misses-or-is-never-judged-against-its-slo) |
| `LLMSMHighErrorRate` | warning | 5m | `llmsm_errors_total` above 6/min for one `component`/`error_type` | grep the controller log for the `error_type` text | [Logs](monitoring.md#the-logs) |
| `LLMSMMetricsCollectionFailing` | warning | 5m | `llmsm_metrics_collection_errors_total` above 5/min for one `query_type`/`reason`: decisions run on stale data. `query_type="learner_recording"`, `query_type="ttft_inputs"` and `query_type="slo_model_inputs"` are left out: those queries feed a learner recording, the shadow TTFT pricing and the slo analyzer's shadow v2 latency models. The one of them scaling reads, the mean queue time, only narrows the prefill busy-share bound, which reads a failure as an unknown queue, as in a namespace without a TTFT target. Their failures show on the counter and do not alert | check Prometheus reachability and the controller's Prometheus settings | [T: metrics stale](troubleshooting.md#metrics-stale-or-missing) |
| `LLMSMPolicyNamespaceUnverified` | warning | 10m | the controller may not read Namespaces, so it cannot tell whether an admin published cluster policy for it. It runs on its own ConfigMap, which may be weaker than the admin intends | (cluster admin) `NAMESPACE=<ns> make setup-prereqs`, then restart the controller: the value is set once at startup | [T: policy namespace unverified](troubleshooting.md#cluster-policy-is-not-applied-policy-namespace-unverified) |
| `LLMSMConstraintProviderSkipped` | warning | 10m | a declared limiter has been left out of decisions (`provider`, `reason`); the others still bound, so models scale past what it would allow | `node_read_denied`: (cluster admin) `make setup-prereqs`, or drop `gpu-inventory`. `failed`: the `GPU constraint provider skipped` log line says why | [T: GPUs held](troubleshooting.md#gpus-held-or-quota-spent) |
| `LLMSMGPUResourceExhausted` | warning | 5m | GPU-labeled nodes report zero allocatable GPUs of a type. Only with a `gpu-inventory` limiter | (cluster admin) check the nodes' allocatable GPUs and the device-plugin pods. No alert does not mean GPUs are free: the metric exists only with that limiter | [T: GPUs held](troubleshooting.md#gpus-held-or-quota-spent) |
| `LLMSMReplicaScalingThrashing` | warning | 10m | more than 2 cycles per minute for one variant whose decision was not `no-change`. The counter rises on every such cycle, so it fires on flapping **and** on a scale-up the workload never catches up with: actuation stuck, Pods Pending, slow replica starts | read the model's `scaling-decision` lines: `tgt` alternating is flapping; `tgt` steady above `curr` is actuation not landing | [T: flapping](troubleshooting.md#a-model-is-flapping), [T: actuation stuck](troubleshooting.md#desired-is-not-current-actuation-stuck) |
| `LLMSMReplicasNotArriving` | warning | 5m | `llmsm_replicas_not_arriving` above 0: a variant has fewer Ready replicas than it asked for, and none has arrived for longer than twice its start time (at least 5 minutes). Grouped without `reason`, so a cause that changes does not restart it | the `reason` label, then the `ReplicasNotArriving` event for the node and the pods' message; `admission-rejected` is a node for the platform to fix (cordon it) | [T: never arrive](troubleshooting.md#replicas-asked-for-never-arrive) |
| `LLMSMModelWillNotScaleToZero` | info | 15m | blocked reason `variant-floor` or `policy-forbids-zero`: the configuration asks to park and forbids it | make the two halves agree | [will not park](../guides/scale-to-zero/README.md#when-a-model-will-not-park) |
| `LLMSMKueueReaderStale` | warning | 5m | `llmsm_quota_borrow_withheld{reason="stale"}` in two or more namespaces of one quota entry, one alert per entry (the value is the count): the entry's Kueue read failed or is older than twice the refresh interval. Borrowing there is frozen: nothing new is borrowed, nothing is given back | the log line `external quota source unreadable` names the read; to hand capacity back meanwhile, lower the borrowing model's `maxReplicaCount` on its ScaledObject | [T: reader stale](troubleshooting.md#llmsmkueuereaderstale) |
| `LLMSMKueueReaderStaleNamespace` | warning | 5m | the same, per namespace, only while it is the entry's only stale namespace: an entry covering this namespace alone whose Kueue read failed, or this namespace's ResourceQuota read failing (at the default `refreshInterval` that becomes `resourcequota-unreadable` before 5 minutes) | as above | [T: reader stale](troubleshooting.md#llmsmkueuereaderstale) |
| `LLMSMKueueControllerDown` | warning | 5m | `llmsm_quota_borrow_withheld{reason="kueue-controller-down"}`, per quota entry: Kueue's API answers but no running Kueue controller is seen, or its Deployment or Lease cannot be read. Borrowing is frozen | check Kueue runs; a namespace-scoped install needs `KUEUE_NAMESPACE=<kueue-ns> make setup-prereqs` by a cluster admin | [T: controller down](troubleshooting.md#llmsmkueuecontrollerdown) |
| `LLMSMKueueLenderWaitingPastCooldown` | warning | 2m | `llmsm_kueue_lender_waiting_seconds`, less its cohort's `llmsm_kueue_borrow_release_latency_seconds` where that cohort has one, above `llmsm_kueue_borrow_cooldown_seconds`: a lender has waited longer than the configured `borrowCooldown`, and, in a cohort that sets `releaseToNonReclaimingLenders`, the time a release there takes to land, while a governed namespace still borrows in its cohort, and Kueue has not preempted for it | check the lender's pending Workload (`kubectl describe workload`): under `LowerPriority` it must outrank the borrowing model's priority; to free capacity by hand, lower the borrowing model's `maxReplicaCount` | [T: lender waiting](troubleshooting.md#llmsmkueuelenderwaitingpastcooldown) |
| `LLMSMKueueBorrowDrift` | warning | 15m | `llmsm_kueue_borrow_drift_gpus` above 0: the borrowed GPUs computed here differ from Kueue's own figure for a ClusterQueue | compare the queue's `status.flavorsReservation` with `limiterBudgets`; if it persists, set `countBorrowable: false` | [T: drift](troubleshooting.md#llmsmkueueborrowdrift) |
| `LLMSMKueueVersionUnknown` | warning | 10m | `llmsm_kueue_controller_version_known` is 0, per controller instance: the Kueue version cannot be read, so borrowing is withheld (`kueue-version-unknown`). Quiet while that instance reports `kueue-controller-down`, which `LLMSMKueueControllerDown` pages for | read the `kueue-controller-manager` image; for a tested release with a digest-only image, set `kueue.assumeTestedVersion: true` | [T: version unknown](troubleshooting.md#llmsmkueueversionunknown) |
| `LLMSMKueueVersionUntested` | info | 30m | `llmsm_quota_borrow_withheld{reason="kueue-version-untested"}`, per quota entry: Kueue runs a release outside the tested range, so borrowing is withheld and every namespace stays at nominal | run a tested Kueue release | [T: version untested](troubleshooting.md#llmsmkueueversionuntested) |
| `LLMSMKueueNeverRead` | warning | 10m | `llmsm_kueue_never_read` is 1: a Kueue-backed entry with a `-1` cap has never read Kueue, so the entry applies its static caps alone and only the other limiters bound a `-1` type. Not fail-closed: Kueue still gates pods past its quota, so the cost is churn, not over-allocation | the log line `external quota source unreadable and never read`; the Kueue CRDs; the controller's RBAC on ClusterQueues | [T: never read](troubleshooting.md#a-kueue-backed-quota-was-never-read) |
| `LLMSMKueuePodsUnplaced` | warning | 5m | `llmsm_kueue_unplaced_pods` above 0: pods unplaced past `placementTimeout` | `kubectl describe pod` for the scheduling message, and the Workload's admission | [T: replicas dropped](troubleshooting.md#replicas-dropped-under-kueue-borrowing) |
| `LLMSMKueueBorrowThrashing` | warning | 1m | `llmsm_borrow_releases_total` (causes `kueue-gate` and `lender-waiting` left out) plus `llmsm_kueue_preempted_pods_total`, increased over 1h, above 3.5 for one model: it lost borrowed capacity at least 4 times in an hour, released after a placement timeout, or preempted by Kueue (with an `Any` lender, preemption is the usual cause). Both count events: a P/D pair or a LeaderWorkerSet group lost together is one. 3.5, not 3, because `increase()` reads three losses as slightly more than 3 | raise the model's `nominalQuota`, lengthen `borrowCooldown`, or turn borrowing off for it | [T: replicas dropped](troubleshooting.md#replicas-dropped-under-kueue-borrowing) |
| `LLMSMUtilizationShareMarksUnreadable` | warning | 10m | blocked reason `marks-unreadable`: the controller cannot read the transfer marks on a group's donor pods, so every planned model of the group holds what it runs. It does not clear by itself | the Error line `Utilization share: could not read transfer marks; retrying next cycle` names the cause, typically a missing RBAC grant to list pods in one model's namespace | [T: optimizer](troubleshooting.md#the-optimizer-evaluates-but-never-moves-anything) |
| `LLMSMUtilizationShareFloorsExceedQuota` | warning | 15m | blocked reason `floors-exceed-quota`: the `minReplicaCount` floors of a group's models add up to more than its quota | lower a floor or raise the quota | [T: optimizer](troubleshooting.md#the-optimizer-evaluates-but-never-moves-anything) |
| `LLMSMUtilizationShareModeInvalid` | warning | 10m | `llmsm_utilization_share_mode{mode="invalid"}` is 1: the `optimizer:` block did not validate, and today's optimizer runs instead | the log line `Utilization share: invalid optimizer block; keeping today's optimizer` says why | [T: optimizer](troubleshooting.md#the-optimizer-evaluates-but-never-moves-anything) |
| `LLMSMLoadImbalanced` | warning | 10m | `llmsm_load_imbalanced` is 1 for a model's role: one ready replica saturated while another is idle, held for 10 minutes; keeps firing for 15 minutes after it clears. The router's choice: the role already has a replica it is not using | read the router's scheduling profile for that role: a `prefix-cache-scorer` weighted above `queue-scorer`, `active-request-scorer` and `kv-cache-utilization-scorer` is the usual cause; adding replicas is unlikely to help | [T: uneven load](troubleshooting.md#one-replica-is-saturated-while-others-idle) |
| `LLMSMOptimizationLoopStalled` | info | 15m | `llmsm_models_processed` is 0 or absent for 10 minutes | expected when no ScaledObject names this scaler. Otherwise check the controller pod, its log and Prometheus | [T: controller not Ready](troubleshooting.md#the-controller-is-not-ready-or-crash-looping) |

There is no alert on `engine-unsupported` on purpose: it is a standing property
of a model and would never clear.

### Installing the alerts

Set `DEPLOY_ALERTING_RULES=true` on the controller install. The installer adds
the `prometheus-alerts` component to the overlay it renders:

```bash
DEPLOY_ALERTING_RULES=true make deploy-scaling-manager NAMESPACE=<namespace>
```

Set it on **every** later install and upgrade: a re-run with
`DEPLOY_ALERTING_RULES=false` (the default) deletes `controller-manager-alerts`.

Prerequisites:

- the `PrometheusRule` CRD (Prometheus Operator);
- rights to create a PrometheusRule in the controller's namespace;
- a Prometheus that selects it. The rule carries `release:
  kube-prometheus-stack`; a different `ruleSelector` or `ruleNamespaceSelector`
  will not load it. On OpenShift, user-workload monitoring loads
  PrometheusRules from user namespaces.

To apply the rule by hand into an existing install instead:

```bash
kubectl apply -n "$NS" -f config/components/prometheus-alerts/prometheusrule.yaml
```

### Checking they loaded

```bash
kubectl get prometheusrule -n "$NS" controller-manager-alerts
```

Then open the Prometheus UI's `/alerts` page and look for the `scaling-manager.rules` group:

```bash
kubectl port-forward -n <monitoring-namespace> svc/kube-prometheus-stack-prometheus 9090:9090
# http://localhost:9090/alerts
```

| On the `/alerts` page | What it shows |
|---|---|
| The group header | `scaling-manager.rules`, and the rule file it came from, named `<namespace>-controller-manager-alerts-<uid>.yaml` |
| One row per alert | each alert in [The shipped alerts](#the-shipped-alerts), `INACTIVE` until it fires |
| A firing alert | `FIRING (n)` beside its name; opened, its expression, `for:`, `severity`, `summary` and `description`, and one row of labels per firing series |

A firing rule, through the API:

```bash
curl -s http://localhost:9090/api/v1/alerts | jq '.data.alerts[] | select(.labels.alertname | startswith("LLMSM"))'
```

### Consider adding

These are **not shipped**. They catch silent failures the shipped rules miss.
Tune each `for:` to your cycle and start times.

```promql
# Requests queue for a model the scaling manager cannot see (for: 5m).
llmsm_unmeasured_queue > 0

# Pods decided on with stale or missing metrics (for: 10m).
llmsm_metrics_freshness_status{status!="fresh"} > 0

# A variant whose saturation gauges stopped refreshing (for: 10m).
llmsm_saturation_metrics_up == 0

# At its own ceiling and still over the scale-up threshold: demand unserved
# (for: 15m). Replace 0.85 with your scaleUpThreshold.
(llmsm_variant_at_max_replicas == 1)
  and on (exported_namespace, variant_name)
  (max by (exported_namespace, variant_name) (llmsm_saturation_utilization) > 0.85)

# The decision is not being carried out (for: 15m): KEDA, the HPA or the
# workload is stuck. Longer than your replica start time plus the HPA windows.
llmsm_desired_replicas != llmsm_current_replicas
```

### Alerting rules e2e test

Two layers test the rules, and both read the alert list from
`config/components/prometheus-alerts/prometheusrule.yaml`, so a new alert needs no
test edit:

- `test/alerts` (run by `make test`, no cluster) checks that every expression names
  only metrics the controller defines, or a short list of EPP metrics.
- `test/e2e/prometheus_alerts_test.go` checks the rule **as deployed**: it exists,
  holds exactly the alerts in the manifest, each is well formed, and, when
  Prometheus is reachable, every rule is loaded and healthy. It runs only with
  `DEPLOY_ALERTING_RULES=true`; `make test-e2e-smoke-with-setup` sets that up. See
  [Testing](../developer-guide/testing.md).
