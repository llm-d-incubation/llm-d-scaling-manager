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
lives. When it ends, paste a fresh value into the same file: a running
`serve` reads it on its next request, with no restart. More in [Without a token: your browser session](README.md#without-a-token-your-browser-session).

## 3. Start the planner

```bash
export GRAFANA=https://<grafana host>
export NAMESPACE=<model namespace>
export ENGINE_ARGS="<the decode Deployment's engine arguments, space-separated>"
bin/capacity-planner serve --grafana ${GRAFANA} \
  --bearer-token-file grafana-token \
  --namespace ${NAMESPACE} --kube-state-metrics --engine vllm --engine-args "${ENGINE_ARGS}"
```

With a browser session, replace `--bearer-token-file grafana-token` with
`--grafana-cookie-file grafana-cookie`. Give one of the two, not both.

The planner finds the Prometheus data source itself and prints its name
and UID on start. If Grafana has several and none is the default, it
stops and lists them: add `--grafana-datasource <name or UID>` with one
of those.

The panel prices with the validated model. `serve` has no
`--prefill-queue-tail`: that opt-in, unvalidated TTFT model is a flag of
`replicas-to-slo`, `slo-to-rate`, `at-replicas`, `backtest` and `day-plan`,
and an API request turns it on with `"prefillQueueTail": true`.

`serve` keeps each window it reads in your user cache directory
(`capacity-planner/windows`; it prints the path and the newest file's age on
start), so that a restart reads only the minutes since. The files hold the
cluster's metrics as your Grafana user read them: never the cookie or the
token. They are owner-only. To clear them, delete that directory; to keep
none, add `--no-cache`; to keep them elsewhere, `--cache-dir <dir>`. See
[The live window](api.md#the-live-window).

The learned state is kept in the same directory, so a restart starts warm.
Like the windows, a state file holds the cluster's metrics: see
[The learned state](api.md#the-learned-state).

## 4. Open the panel

Open <http://127.0.0.1:8080/panel>. The server listens on your laptop's
loopback only. Read the page with
[The capacity panel](page-and-commands.md#the-capacity-panel).

## 5. The controller's lines

Where your Prometheus keeps the controller's series, the panel draws them,
labelled `controller`. Where it does not, the Live tab draws a controller
replayed over the window, labelled
`controller (replayed, no quota/inventory)`, in a release that has it.
Otherwise it draws the planner's figure, labelled
`planner (controller not on this source)`.

The route that replays the controller in every release: capture the
window, turn it into a recording, and serve it with `--replay`.

```bash
bin/capacity-planner capture --grafana ${GRAFANA} \
  --bearer-token-file grafana-token \
  --namespace ${NAMESPACE} --kube-state-metrics --engine vllm --engine-args "${ENGINE_ARGS}" \
  --from <start, RFC 3339> --to <end, RFC 3339> -o run.capture.jsonl.gz
bin/capacity-planner generate -in run.capture.jsonl.gz -o run.jsonl.gz
mkdir -p recordings && mv run.jsonl.gz recordings/
bin/capacity-planner serve --recordings ./recordings --replay run.jsonl.gz --inputs-cache-size 2Gi
```

Then open `/panel` as in step 4. See
[Replay a recording as if it were live](page-and-commands.md#replay-a-recording-as-if-it-were-live).

## If it does not work

| What you see | Why | What to do |
| --- | --- | --- |
| `access to Prometheus refused`, `401`, with a token | The token expired, was revoked or is mistyped. | Ask for a new token and write it to the file again. |
| `access to Prometheus refused`, `401`, saying the Grafana session ended; the panel says `Grafana session ended: paste a fresh cookie` | You logged out of Grafana, or the session expired. | Sign in again, copy the new `grafana_session` value, write it to the file, and press Retry. `serve` reads the file again; no restart. For a run of days, use a token instead: it does not end with your session. |
| `access to Prometheus refused`, `403` | The account or your user may not query this data source. | Ask a Grafana admin for query access to the data source. |
| `--grafana ... is not an https URL` | The Grafana address is `http://`. | Use the `https://` address. The planner never sends a credential over http. |
| `several Prometheus data sources and none is the default` | Grafana has more than one, and the planner will not guess. | Add `--grafana-datasource` with a name or UID from the list it prints. |
| `lists no Prometheus data source your user can see` | Your user sees no Prometheus data source in Grafana. | Ask a Grafana admin for access to one. |
| `--bearer-token-file and --grafana-cookie-file both sign in` | Both flags are set. | Keep one. |
| The panel shows "waiting for the window" for a minute or more | The first read of a window runs many queries through Grafana, one after another. Two minutes is normal. The status line counts the time. | Wait. If it ends in an error, see the other rows. |
| Queries time out on a long window | Grafana's `[dataproxy] timeout` (30 s by default) limits every request. | Read a shorter window, or ask your admin to raise that timeout. |
| `address already in use` on start | Something else listens on port 8080. | Add `--listen 127.0.0.1:8081` and open that port. |
