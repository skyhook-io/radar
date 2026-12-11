# GPU metrics demo

A disposable kind cluster, `radar-gpu-metrics-demo`, for Radar's DCGM GPU
telemetry (`docs/gpu-telemetry.md`, engine in `internal/prometheus/gpu.go`).
**Everything GPU in it is synthetic**: no node has a GPU, no exporter talks to
DCGM. Five kind workers get GPU capacity and NVIDIA/HAMi labels patched in,
pause-container Pods request those GPUs and are really scheduled, and a static
file server plays dcgm-exporter for Prometheus to scrape. Nodes, Pods and the
server carry the label `radar.skyhook.io/synthetic=true` and an annotation
saying so; the exposition files start with a `# SYNTHETIC` comment. Two opt-in
extras add made-up OpenCost prices and 24h of made-up history, so the GPU
efficiency advisory can fire locally ([below](#prices-and-24h-history-opt-in)).

```sh
bash scripts/gpu-metrics-demo.sh up            # make gpu-metrics-demo
bash scripts/gpu-metrics-demo.sh check         # make gpu-metrics-demo-check
bash scripts/gpu-metrics-demo.sh regen         # refill Pod UIDs + the stale timestamp
bash scripts/gpu-metrics-demo.sh status
bash scripts/gpu-metrics-demo.sh port-forward  # Prometheus on localhost:39091
bash scripts/gpu-metrics-demo.sh down
```

Requires Docker, kind, kubectl, jq and curl. The script uses its own kubeconfig
(`${TMPDIR:-/tmp}/radar-gpu-metrics-demo/kubeconfig`, override the directory with
`RADAR_GPU_DEMO_STATE`) and never touches your current context. `up` is
idempotent: it re-patches the nodes, reapplies the Pods and regenerates the
exposition.

## Connecting Radar

```sh
make build
./radar --kubeconfig "${RADAR_GPU_DEMO_STATE:-${TMPDIR:-/tmp}/radar-gpu-metrics-demo}/kubeconfig" --port 9384 --no-browser
RADAR_URL=http://localhost:9384 bash scripts/gpu-metrics-demo.sh check
```

The demo context lives only in that kubeconfig, so `kubectl config use-context`
cannot select it. For a visual test, hand the file to the launcher instead:
`KUBECONFIG="${RADAR_GPU_DEMO_STATE:-${TMPDIR:-/tmp}/radar-gpu-metrics-demo}/kubeconfig" ./scripts/visual-test-start.sh`.

No Prometheus flag is needed: Prometheus is the Service
`monitoring/prometheus-server`, one of the locations Radar auto-discovers, and
Radar reaches it by port-forward. To point at it by hand, run `port-forward`
and pass `--prometheus-url http://localhost:39091`. The store has no cluster
label, so GPU routes report `clusterScope.state: unlabeled` (single unlabeled
store), not a verified cluster.

`check` always verifies the raw series in Prometheus; it verifies Radar's routes
only when `RADAR_URL` (default `http://localhost:9384`) answers, and the
advisory routes only when Radar runs with `RADAR_GPU_ADVISORY=on`.

## The cases

| Case | Node (`radar-gpu-metrics-demo-…`) | Pod in `radar-gpu-demo` | Schema | What Radar should show |
|---|---|---|---|---|
| Exclusive, `pod_uid` verified | `worker` GPU 0 | `train-uid` | openmetrics | `available`, `exclusive`, `uid_verified`, `readingScope: pod`, 83% |
| Exclusive, matched by name | `worker` GPU 1 | `infer-name` | openmetrics | `available`, `exclusive`, `pod_label_only`, `pod`, 42% |
| Fresh measured 0% | `worker` GPU 2 | `idle-zero` | openmetrics | `available`, `computePercent: 0`, `fresh: true` — a reading, not missing data |
| Stale series | `worker` GPU 3 | none | openmetrics | instant reads: the GPU is **absent**; `?range=1h`: present, `fresh: false`, `device_only` |
| Time-sliced | `worker2` GPU 0 | `ts-a`, `ts-b` | legacy | both Pods: `time_sliced`, `device_only`, `readingScope: device`, 57%, `coResidentPods` ts-a, ts-b; never split per Pod |
| MIG instance | `worker3` GPU 0, `1g.5gb` slice 9 | `mig-slice` | openmetrics | `mig`, `pod_label_only`, `pod`, `migProfile: 1g.5gb` |
| HAMi | `worker4` GPU 0 | `hami-vgpu` | legacy | `hami`, `device_only`, `device` |
| No exporter | `worker5` | `no-exporter` | none | Node and Pod routes: `no_series_for_target` |

The cluster route answers `available`, `schema: mixed`, 6 devices (the stale GPU
is not one of them on an instant read).

What each node carries, and why the engine classifies it that way:

- `worker`: `nvidia.com/gpu.count=4`, capacity `nvidia.com/gpu=4`, `gpu.replicas=1`,
  `sharing-strategy=none` — GFD's labels for an unshared node. Exclusive needs the
  count label and a synced Pod cache; capacity above the count would read as sharing.
- `worker2`: GFD time-slicing labels (`sharing-strategy=time-slicing`,
  `gpu.replicas=4`, `-SHARED` product suffix) and capacity 4 on one GPU.
  dcgm-exporter copies a shared GPU's readings onto every Pod using it, so the
  fixture has the same values under `ts-a` and `ts-b`.
- `worker3`: capacity `nvidia.com/mig-1g.5gb=7`, no `nvidia.com/gpu`. The series
  carry `GPU_I_ID`/`GPU_CI_ID`/`GPU_I_PROFILE`. Only the profiling and framebuffer
  metrics are exported for the slice: DCGM does not report `DEV_GPU_UTIL` per MIG
  instance.
- `worker4`: HAMi's node annotations (`hami.io/node-nvidia-register`, handshake)
  and 10 virtual GPUs on one card; the Pod has the `hami.io/vgpu-node` annotation
  HAMi's scheduler would set. The Pod requests only `nvidia.com/gpu` — HAMi's
  `gpumem`/`gpucores` requests need HAMi's scheduler, which is not installed.
- `worker5`: a normal one-GPU node and a running GPU Pod, no series at all.

## Prices and 24h history (opt-in)

```sh
GPU_DEMO_PRICES=1 GPU_DEMO_HISTORY=1 make gpu-metrics-demo   # or: ... bash scripts/gpu-metrics-demo.sh up
RADAR_GPU_ADVISORY=on ./radar --kubeconfig "${RADAR_GPU_DEMO_STATE:-${TMPDIR:-/tmp}/radar-gpu-metrics-demo}/kubeconfig" --port 9384 --no-browser
RADAR_URL=http://localhost:9384 bash scripts/gpu-metrics-demo.sh check
```

Both are off by default, and nothing in the cases above changes when they are
on, except that the cluster route counts 9 devices instead of 6 with history.
Turn an option on with `up` (it also installs the scrape jobs on a cluster made
before they existed). Once on, it stays on for later `up`, `regen` and `check`
runs; set it to `0` to turn prices off. History can only be turned on when kind creates the
cluster (it needs two more workers) and only turned off with `down`. The files
live in `advisory/`.

**`GPU_DEMO_PRICES=1`: SYNTHETIC OpenCost prices.** The static server also serves
`opencost.prom`, made-up prices under OpenCost's metric names, scraped as job
`opencost`: `node_gpu_hourly_cost` (the price of **one** GPU, never to be divided
by the count), `node_gpu_count` and `node_total_hourly_cost`, per node, for the
nodes the cluster has. Two disagreements are deliberate:

| Node | Price per GPU | `node_gpu_count` | Node total | Why |
|---|---|---|---|---|
| `worker` | 4.10 | 4 | 19.20 | priced, count matches |
| `worker5` | 0.70 | **2** | 1.80 | the Node has 1 GPU: count mismatch |
| `worker6` (history) | 1.86 | 2 | 4.10 | priced, count matches; holds a firing GPU |
| `worker7` (history) | 3.40 | **2** | 7.30 | the Node has 1 GPU: count mismatch on a firing GPU |
| `control-plane` | 0.95 | 0 | 0.10 | OpenCost prices GPUs on every node, GPU or not |

`worker2`–`worker4` are priced with counts that match their physical GPUs.
These are not real prices. The file also carries `node_cpu_hourly_cost`,
`node_ram_hourly_cost` and a small CPU and memory allocation per demo Pod:
Radar picks Prometheus as its cost source only when allocation series exist, and
without one every GPU price would be withheld. Radar's Cost page therefore shows
the demo cluster too (38.02 an hour with history, all of it made up).

**`GPU_DEMO_HISTORY=1`: 24h of SYNTHETIC DCGM history.** The advisory
(`pkg/gpuadvisory`) fires only for one Pod, verified by `pod_uid`, alone on a
whole physical GPU, measured at least once every 10 minutes for 24 hours with a
time-weighted p95 of graphics activity under 5%, and Radar also refuses a Pod
created less than 24 hours ago. History mode makes that possible in minutes:

- kind creates two more workers: `worker6` (2 exclusive L40S) and `worker7`
  (1 exclusive A100 80GB), with the Pods `quiet-uid`, `bursty-uid` and
  `quiet-mismatch`, whose series carry `pod_uid` (`advisory/dcgm-advisory.prom`,
  job `dcgm-advisory`).
- `regen` generates one sample a minute for the 24h15m before now, for the Pods
  below (`advisory/backfill.awk`), and writes it into a freshly restarted Prometheus with
  `promtool tsdb create-blocks-from openmetrics`. Prometheus loads the blocks
  within a minute; the live scrape continues each series from there.
- It rewrites those Pods' `creationTimestamp` to before the history, straight in
  the kind cluster's etcd (the API server always stamps its own on create and
  never lets it change). This is why the scenario only exists in a throwaway
  cluster.

| Pod | Node, GPU | History | Advisory (node and Pod routes) |
|---|---|---|---|
| `quiet-uid` | `worker6` GPU 0 | 2–3%, a 4-minute burst to 30% every 4h | **fires**, p95 3% |
| `bursty-uid` | `worker6` GPU 1 | quiet, except 65% from 5h to 3h before `regen` | `activity_above_threshold`: p95 judges the whole day, not now |
| `quiet-mismatch` | `worker7` GPU 0 | like `quiet-uid` | **fires**; its node's OpenCost count disagrees |
| `train-uid` | `worker` GPU 0 | 75–83% | `activity_above_threshold` |
| `idle-zero` | `worker` GPU 2 | 0–1%, the same bursts | `no_pod_uid`: quiet, but the exporter sends no `pod_uid` |
| `ts-a`, `ts-b` | `worker2` GPU 0 | the live 61% | `time_sliced`: a shared GPU is never judged |

The window slides: `bursty-uid` starts firing once less than 5% of the window is
busy, about 20 hours after `regen`. With history on, `regen` restarts Prometheus
(its storage is an `emptyDir`) and writes a fresh day into the empty store, so
rerun it to reset the scenario, after recreating any history Pod (the old
history carries the old UID), or after anything else restarted Prometheus.

## Fixture and constraints

The exposition lives in `internal/prometheus/testdata/gpu_metrics_demo/`
(`dcgm-v4.prom`, `dcgm-legacy.prom`), with the node shapes (`nodes.json`) and
Pods (`pods.yaml`). The demo applies those files and
`TestGPUMetricsDemoFixture` (`internal/prometheus/gpu_metrics_demo_test.go`)
runs the engine over the same files, so change them in one place.

- **Metric and label names** follow dcgm-exporter's `etc/default-counters.csv`:
  at tag 4.8.4, `DCGM_FI_DEV_GPU_UTIL` (%), `DCGM_FI_DEV_FB_USED`/`FREE` (MiB),
  `DCGM_FI_PROF_GR_ENGINE_ACTIVE` (ratio); at tags 4.9.0 and 4.10.0,
  `DCGM_FI_DEV_GPU_UTIL_RATIO`, `DCGM_FI_DEV_FB_USED_BYTES`/`FREE_BYTES`,
  `DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO`. 4.10.0's built-in GPU labels
  (`internal/pkg/metriclabels/labels.go`) are `gpu`, `UUID`, `device`,
  `modelName`, `pci_bus_id`, `hostname` and the MIG labels; the Kubernetes ones
  are `namespace`, `pod`, `container` and, when enabled, `pod_uid`. Legacy files
  use `Hostname`.
- **One unrealistic shortcut.** Schemas are split by node (v4.10 on
  `worker`/`worker3`, legacy on `worker2`/`worker4`), but on `worker` one exporter
  emits `pod_uid` for one Pod and not for the next, so both attribution paths sit
  side by side. A real exporter does one or the other for every Pod.
- **Pod UIDs.** `train-uid`'s series carries `pod_uid="__UID_train-uid__"`; `regen`
  replaces it with the live UID and restarts the file server. Recreate that Pod
  without `regen` and the series names the old UID: Radar shows GPU 0 as
  `device_only` with `podUidMismatch: true`, and the Pod route answers
  `no_series_for_target`. Run `regen` (or `up`) after recreating any demo Pod.
- **The stale GPU** is the only series with an explicit timestamp, set by `regen`
  to 20 minutes ago (`STALE_AGE_SECONDS`). Prometheus ingests that sample once
  and inserts no staleness marker, so a query sees it only within its 5-minute
  lookback after the timestamp. Two consequences, both how the engine works:
  - An instant read evaluates at now, so the GPU is simply missing, never
    "stale". Staleness is visible only on `?range=` reads.
  - On a range read, the last point Prometheus returns is up to 5 minutes after
    the real sample, and the engine measures freshness from that point. A series
    that stopped therefore stays `fresh` for up to ~10 minutes; 20 minutes keeps
    this one clearly stale.
  The sample stays inside a 1-hour window for about 40 minutes after `regen`;
  `check` then fails on it until you run `regen` again, which appends a newer
  sample, again 20 minutes old.
- **No exporter** cannot also show `no_dcgm_series`: that state is decided for
  the whole store, which has DCGM series from the other nodes. A node or Pod
  with no series reads `no_series_for_target`.
- **Patched capacity** survives as long as the kubelet keeps running. After a
  Docker restart, run `up` again.
