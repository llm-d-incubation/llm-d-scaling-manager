# Install and run the capacity panel on a Mac

Use this when someone gave you the capacity planner as a pack of files and
you want the [capacity panel](page-and-commands.md#the-capacity-panel) on
your Mac. The planner runs on your Mac, reads your Prometheus through
Grafana, and changes nothing in the cluster.

**You need:**

- A Mac with Apple silicon (arm64) or an Intel CPU (amd64).
- Grafana access that can query the Prometheus data source of the cluster
  your models run in.
- The namespace your models run in, and the engine arguments of the decode
  and prefill Deployments.
- Your router's configuration files, one per role.

## 1. Download

Put these files in one folder, for example `~/capacity-planner`:

- the binary for your Mac: `capacity-planner-<version>-darwin-arm64` on
  Apple silicon, `capacity-planner-<version>-darwin-amd64` on Intel;
- `SHA256SUMS`;
- the router configuration files and `run-panel.sh` from
  [examples/router](examples/router/): a prefill EPP
  (`router-config.yaml`), a decode EPP (`router-config-decode.yaml`) and the
  coordinator in front of them (`router-coordinator.yaml`). If your router
  runs other settings, export your own instead
  ([how](README.md#give-the-panel-your-router-configuration)) and keep the
  same file names.

Not sure which Mac you have? `uname -m` prints `arm64` on Apple silicon and
`x86_64` on Intel.

## 2. Check the download

```bash
cd ~/capacity-planner
B=capacity-planner-<version>-darwin-arm64   # or -darwin-amd64 on Intel
grep " ${B}$" SHA256SUMS | shasum -a 256 -c -
```

It must print the file name and `OK`. If it prints `FAILED`, or nothing, download the
file again; do not run it.

## 3. Let macOS run it

A file downloaded with a browser is quarantined, and macOS refuses to open
it ("cannot be opened because the developer cannot be verified"). Remove the
quarantine mark and make the file executable:

```bash
xattr -d com.apple.quarantine ${B}   # "No such xattr" means it was not quarantined: fine
chmod +x ${B}
./${B} version
```

`version` prints the release and the commit it was built from.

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
chmod +x run-panel.sh
export GRAFANA_URL=https://<your-grafana-url>
export GRAFANA_COOKIE_FILE=grafana-cookie   # or GRAFANA_TOKEN_FILE=grafana-token
./run-panel.sh
```

It finds the darwin binary next to it for your Mac's CPU (or set
`PLANNER=<path to the binary>`). `NAMESPACE`, `ACCELERATOR` and `LISTEN`
override its defaults. It stops with a plain message when a setting or a
file is missing.

For another fleet, or to see every flag, run `serve` yourself:

```bash
export GRAFANA=https://<your-grafana-url>
export NAMESPACE=<namespace>
export DECODE_ARGS="<the decode Deployment's engine arguments, space-separated>"
export PREFILL_ARGS="<the prefill Deployment's engine arguments, space-separated>"
./${B} serve --grafana ${GRAFANA} \
  --grafana-cookie-file grafana-cookie \
  --namespace ${NAMESPACE} --kube-state-metrics --engine vllm \
  --accelerator <accelerator, e.g. NVIDIA-H100-80GB-HBM3> \
  --engine-args "${DECODE_ARGS}" --prefill-engine-args "${PREFILL_ARGS}" \
  --router-config role=prefill:router-config.yaml \
  --router-config role=decode:router-config-decode.yaml \
  --router-config coordinator=router-coordinator.yaml \
  --listen 127.0.0.1:8080
```

- With a token, replace `--grafana-cookie-file grafana-cookie` with
  `--bearer-token-file grafana-token`. Give one of the two, not both.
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
| macOS says the file "cannot be opened" or "is damaged" | Run the `xattr -d com.apple.quarantine` line of step 3 on that file. |
| `permission denied` when you run it | Run `chmod +x` on it (step 3). |
| `bad CPU type in executable` | You have the binary for the other CPU. Check `uname -m` and use the matching file. |
| `shasum` prints `FAILED` | The download is damaged or not the one listed. Download it again. |
| `access to Prometheus refused`, `401` | Your Grafana session ended or the token expired. Write a fresh value to the same file; a running server reads it on its next request. |
| `access to Prometheus refused`, `403` | Your Grafana user may not query the data source. Ask a Grafana admin for access. |
| `address already in use` | Port 8080 is taken. Use `--listen 127.0.0.1:8081` and open that port. |
| "waiting for the window" for a minute or more | Normal on the first read. Wait. |

More in the [laptop guide's table](grafana-laptop.md#if-it-does-not-work)
and [Capacity planner: troubleshooting](troubleshooting.md).
