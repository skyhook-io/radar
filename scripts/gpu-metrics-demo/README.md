# GPU metrics demo

A disposable kind cluster, `radar-gpu-metrics-demo`, for Radar's DCGM GPU
telemetry (`docs/gpu-telemetry.md`, engine in `internal/prometheus/gpu.go`).
**Everything GPU in it is synthetic**: no node has a GPU, no exporter talks to
DCGM. Five kind workers get GPU capacity and NVIDIA/HAMi labels patched in,
pause-container Pods request those GPUs and are really scheduled, and a static
file server plays dcgm-exporter for Prometheus to scrape. Nodes, Pods and the
server carry the label `radar.skyhook.io/synthetic=true` and an annotation
saying so; the exposition files start with a `# SYNTHETIC` comment.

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
only when `RADAR_URL` (default `http://localhost:9384`) answers.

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
