# Run the capacity panel on a laptop through Grafana

Use this when you can reach your metrics only through Grafana, from a Mac
or Linux laptop, and you want the [capacity panel](page-and-commands.md#the-capacity-panel)
for one namespace. The planner runs on your laptop, reads Prometheus
through Grafana's data-source proxy, and changes nothing in the cluster.

**You need:**

- Grafana access that can query the Prometheus data source.
- The namespace your models run in, and the decode Deployment's engine
  arguments.
- git, make, and Go (next step).

## 1. Build the planner

Install Go of the version in `go.mod` (`brew install go` on a Mac; your
package manager or [go.dev/dl](https://go.dev/dl/) on Linux), then build:

```bash
git clone -b <branch> https://github.com/llm-d-incubation/llm-d-scaling-manager
cd llm-d-scaling-manager
make capacity-planner
bin/capacity-planner version
```

The binary lands in `bin/capacity-planner`. `make build` builds the
controller, not the planner. Once this is in a release, download the
release binary instead ([Get the planner](README.md#get-the-planner)).

## 2. Get a credential

Use one of the two. Each goes in a file only you can read.

**A token (preferred).** Ask a Grafana admin for a service account with
the **Viewer** role and a token on it (Administration, Users and access,
Service accounts). It lasts until it is revoked, so it suits long runs.

```bash
read -rs -p "Grafana token: " TOKEN && (umask 077 && printf '%s' "${TOKEN}" > grafana-token); unset TOKEN
```

**Your browser session.** If you cannot get a token:

1. Sign in to Grafana in your browser.
2. Open the developer tools (**Cmd+Option+I** on a Mac, **F12** on Linux;
   in Safari, first turn on **Show features for web developers** in
   Settings, Advanced).
3. Open **Application**, Cookies (Chrome, Edge) or **Storage**, Cookies
   (Firefox, Safari), and pick your Grafana address.
4. Copy the **Value** of `grafana_session`.

```bash
read -rs -p "grafana_session value: " COOKIE && (umask 077 && printf '%s' "${COOKIE}" > grafana-cookie); unset COOKIE
```

The session ends when you log out of Grafana or it expires. Grafana
replaces the value about every 10 minutes; the planner writes each new
value back to the file, so a restart keeps working while the session
lives. More in [Without a token: your browser session](README.md#without-a-token-your-browser-session).

## 3. Find the data source's UID

In Grafana, open Connections, Data sources, and your Prometheus data
source. The UID is the last part of the address:
`.../connections/datasources/edit/<uid>`.

## 4. Start the planner

```bash
export GRAFANA=https://<grafana host>
export DS_UID=<data source UID>
export NAMESPACE=<model namespace>
export ENGINE_ARGS="<the decode Deployment's engine arguments, space-separated>"
bin/capacity-planner serve --prometheus ${GRAFANA}/api/datasources/proxy/uid/${DS_UID} \
  --bearer-token-file grafana-token \
  --namespace ${NAMESPACE} --kube-state-metrics --engine vllm --engine-args "${ENGINE_ARGS}" \
  --prefill-queue-tail
```

With a browser session, replace `--bearer-token-file grafana-token` with
`--grafana-cookie-file grafana-cookie`. Give one of the two, not both.

`--prefill-queue-tail` turns on an opt-in TTFT model of the prefill queue,
priced from the measured prompt sizes. It is not validated yet, so every
figure reads **OUTSIDE VALIDATED REGION**. That is expected. Leave the flag
out for the validated model.

## 5. Open the panel

Open <http://127.0.0.1:8080/panel>. The server listens on your laptop's
loopback only. Read the page with
[The capacity panel](page-and-commands.md#the-capacity-panel).

## 6. The controller's lines

Where your Prometheus keeps the controller's series, the panel draws them,
labelled `controller`. Where it does not, the Live tab draws a controller
replayed over the window, labelled
`controller (replayed, no quota/inventory)`, in a release that has it.
Otherwise it draws the planner's figure, labelled
`planner (controller not on this source)`.

The route that replays the controller in every release: capture the
window, turn it into a recording, and serve it with `--replay`.

```bash
bin/capacity-planner capture --prometheus ${GRAFANA}/api/datasources/proxy/uid/${DS_UID} \
  --bearer-token-file grafana-token \
  --namespace ${NAMESPACE} --kube-state-metrics --engine vllm --engine-args "${ENGINE_ARGS}" \
  --from <start, RFC 3339> --to <end, RFC 3339> -o run.capture.jsonl.gz
bin/capacity-planner generate -in run.capture.jsonl.gz -o run.jsonl.gz
mkdir -p recordings && mv run.jsonl.gz recordings/
bin/capacity-planner serve --recordings ./recordings --replay run.jsonl.gz --inputs-cache-size 2Gi
```

Then open `/panel` as in step 5. See
[Replay a recording as if it were live](page-and-commands.md#replay-a-recording-as-if-it-were-live).

## If it does not work

| What you see | Why | What to do |
| --- | --- | --- |
| `access to Prometheus refused`, `401`, with a token | The token expired, was revoked or is mistyped. | Ask for a new token and write it to the file again. |
| `access to Prometheus refused`, `401`, saying the Grafana session expired or was logged out | You logged out of Grafana, or the session expired. | Sign in again, copy the new `grafana_session` value, and write it to the file. |
| `access to Prometheus refused`, `403` | The account or your user may not query this data source. | Ask a Grafana admin for query access to the data source. |
| `is sent to an https ... only` | The Grafana address is `http://`. | Use the `https://` address. The planner never sends a credential over http. |
| `--bearer-token-file and --grafana-cookie-file both sign in` | Both flags are set. | Keep one. |
| Queries time out on a long window | Grafana's `[dataproxy] timeout` (30 s by default) limits every request. | Read a shorter window, or ask your admin to raise that timeout. |
| `address already in use` on start | Something else listens on port 8080. | Add `--listen 127.0.0.1:8081` and open that port. |
