# Build and run the capacity panel on a Mac

Use this to build the [capacity panel](page-and-commands.md#the-capacity-panel)
from source and run it on your Mac. The planner runs on your Mac, reads your
Prometheus through Grafana, and changes nothing in the cluster.

**You need:**

- A Mac, Apple silicon or Intel.
- Read access to this repository, and `git` with your GitHub SSH key or a
  token set up.
- The Xcode command line tools, for `make`: `xcode-select --install`.
- Go, at the version `go.mod` names (`go 1.26.0` or newer):
  `brew install go`, or the installer from <https://go.dev/dl/>.
- Grafana access that can query the Prometheus data source of the cluster
  your models run in.
- The namespace your models run in, and the engine arguments of the decode
  and prefill Deployments.
- Your router's configuration files, one per role.

Check the tools first:

```bash
git --version
make --version
go version        # must print go1.26.0 or newer
```

## 1. Get the source

```bash
git clone --branch client/capacity-planner-panel \
  git@github.com:llm-d-incubation/llm-d-scaling-manager.git
cd llm-d-scaling-manager
git log -1 --format='%h %s'
```

The last line prints the commit you are building. Keep it: the panel shows
the same commit, so you and whoever supports you know which code you run.

## 2. Build

```bash
make capacity-planner
./bin/capacity-planner version
```

The build takes a minute or two the first time, while Go downloads the
modules. `version` prints `unreleased (commit <sha>)`, the commit of step 1.

A binary you build yourself is not quarantined, so macOS runs it without a
Gatekeeper prompt.

## 3. The router files

[examples/router](examples/router/) holds `run-panel.sh` and the router
configuration of the example fleet: a prefill EPP (`router-config.yaml`), a
decode EPP (`router-config-decode.yaml`) and the coordinator in front of
them (`router-coordinator.yaml`). If your router runs other settings, export
your own ([how](README.md#give-the-panel-your-router-configuration)) and
replace these files, keeping the same names.

## 4. Connect to Grafana

Get a Grafana credential and save it in a file only you can read: a
service-account token (preferred) or your browser's `grafana_session`
value. Follow [step 2 of the laptop guide](grafana-laptop.md#2-get-a-credential).
Never put the credential on the command line or in a script.

## 5. Start the panel

`run-panel.sh` starts it with the engine arguments, namespace, accelerator
and router files of the example fleet. Give it your Grafana address and
your credential file:

```bash
export GRAFANA_URL=https://<your-grafana-url>
export GRAFANA_COOKIE_FILE=~/grafana-cookie   # or GRAFANA_TOKEN_FILE=~/grafana-token
docs/guides/capacity-planner/examples/router/run-panel.sh
```

It runs the `bin/capacity-planner` you built in step 2 (or set
`PLANNER=<path to the binary>`). `NAMESPACE`, `ACCELERATOR` and `LISTEN`
override its defaults. It stops with a plain message when a setting or a
file is missing.

For another fleet, or to see every flag, run `serve` yourself from the top
of the checkout:

```bash
B=bin/capacity-planner
R=docs/guides/capacity-planner/examples/router
export GRAFANA=https://<your-grafana-url>
export NAMESPACE=<namespace>
export DECODE_ARGS="<the decode Deployment's engine arguments, space-separated>"
export PREFILL_ARGS="<the prefill Deployment's engine arguments, space-separated>"
./${B} serve --grafana ${GRAFANA} \
  --grafana-cookie-file ~/grafana-cookie \
  --namespace ${NAMESPACE} --kube-state-metrics --engine vllm \
  --accelerator <accelerator, e.g. NVIDIA-H100-80GB-HBM3> \
  --engine-args "${DECODE_ARGS}" --prefill-engine-args "${PREFILL_ARGS}" \
  --router-config role=prefill:${R}/router-config.yaml \
  --router-config role=decode:${R}/router-config-decode.yaml \
  --router-config coordinator=${R}/router-coordinator.yaml \
  --listen 127.0.0.1:8080
```

- With a token, replace `--grafana-cookie-file ~/grafana-cookie` with
  `--bearer-token-file ~/grafana-token`. Give one of the two, not both.
- The three `--router-config` flags give the panel the gate your router
  runs: a prefill EPP, a decode EPP and the coordinator in front of them.
  With a single EPP, give `--router-config <file>` alone. See
  [Give the panel your router configuration](README.md#give-the-panel-your-router-configuration).
- The planner finds the Prometheus data source itself. If Grafana has
  several and none is the default, it stops and lists them: add
  `--grafana-datasource <name or UID>`.

Leave it running. Ctrl-C stops it.

## 6. Open the panel

Open <http://127.0.0.1:8080/panel> in your browser. The server answers on
your Mac only, never on your network. The first read of a window takes a
minute or two, because every query goes through Grafana.

## 7. Read the answer

- [Read the planner's answer](read-the-answer.md): the verdict, the knees,
  "at least", the self-check, and OUTSIDE VALIDATED REGION.
- [The capacity panel](page-and-commands.md#the-capacity-panel): every part
  of the page.

## If it does not work

| What you see | What to do |
| --- | --- |
| `git clone` says `Permission denied (publickey)` or `Repository not found` | Your GitHub account has no read access to the repository, or your SSH key is not set up. Ask for access, or clone over HTTPS with a token. |
| `make: command not found` | Install the Xcode command line tools: `xcode-select --install`. |
| `go: command not found`, or `go.mod requires go >= 1.26.0` | Install or upgrade Go (see "You need"), open a new terminal, and run `make capacity-planner` again. |
| the build stops downloading modules | Check the Mac can reach `proxy.golang.org`; behind a proxy, set `HTTPS_PROXY`. |
| `run-panel.sh: no planner found` | Run `make capacity-planner` at the top of the checkout (step 2), or set `PLANNER`. |
| `access to Prometheus refused`, `401` | Your Grafana session ended or the token expired. Write a fresh value to the same file; a running server reads it on its next request. |
| `access to Prometheus refused`, `403` | Your Grafana user may not query the data source. Ask a Grafana admin for access. |
| `address already in use` | Port 8080 is taken. Use `--listen 127.0.0.1:8081` and open that port. |
| "waiting for the window" for a minute or more | Normal on the first read. Wait. |

More in the [laptop guide's table](grafana-laptop.md#if-it-does-not-work)
and [Capacity planner: troubleshooting](troubleshooting.md).
