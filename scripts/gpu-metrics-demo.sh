#!/usr/bin/env bash
# Fake GPU nodes, GPU Pods and a static DCGM exposition scraped by Prometheus.
# Read scripts/gpu-metrics-demo/README.md first.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEMO_DIR="$SCRIPT_DIR/gpu-metrics-demo"
FIXTURES="$SCRIPT_DIR/../internal/prometheus/testdata/gpu_metrics_demo"
CLUSTER_NAME=radar-gpu-metrics-demo
CTX="kind-$CLUSTER_NAME"
STATE_DIR="${RADAR_GPU_DEMO_STATE:-${TMPDIR:-/tmp}/radar-gpu-metrics-demo}"
while [ "${STATE_DIR%/}" != "$STATE_DIR" ] && [ "$STATE_DIR" != / ]; do STATE_DIR="${STATE_DIR%/}"; done
export KUBECONFIG="$STATE_DIR/kubeconfig"
NS=radar-gpu-demo
STALE_AGE_SECONDS="${STALE_AGE_SECONDS:-1200}"
RADAR_URL="${RADAR_URL:-http://localhost:9384}"

kctl() { kubectl --kubeconfig "$KUBECONFIG" --context "$CTX" "$@"; }

kind_config() {
  printf 'kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnodes:\n  - role: control-plane\n'
  for _ in 1 2 3 4 5; do printf '  - role: worker\n'; done
}

fake_gpu_nodes() {
  local n
  for n in $(jq -r '.[].node' "$FIXTURES/nodes.json"); do
    local spec
    spec="$(jq -c --arg n "$n" '.[] | select(.node == $n)' "$FIXTURES/nodes.json")"
    # shellcheck disable=SC2046
    kctl label node "$n" --overwrite radar.skyhook.io/synthetic=true "radar.skyhook.io/gpu-demo-case=$(jq -r .case <<<"$spec")" \
      $(jq -r '.labels | to_entries[] | "\(.key)=\(.value)"' <<<"$spec") >/dev/null
    kctl annotate node "$n" --overwrite \
      "radar.skyhook.io/synthetic=Fake GPU node for the gpu-metrics demo: its GPU capacity and labels are patched in; there is no device." >/dev/null
    jq -r '.annotations | to_entries[] | "\(.key)=\(.value)"' <<<"$spec" | while IFS= read -r a; do
      kctl annotate node "$n" --overwrite "$a" >/dev/null
    done
    kctl patch node "$n" --subresource=status --type=merge \
      -p "$(jq -c '{status: {capacity: .capacity, allocatable: .capacity}}' <<<"$spec")" >/dev/null
  done
  echo "Patched fake GPU capacity and labels onto 5 worker nodes."
}

# Fills the real Pod UIDs and the stale timestamp into the exposition and
# restarts the static server. Rerun whenever the demo Pods are recreated.
regen() {
  local stale_ms out v4 legacy
  stale_ms=$(( ($(date +%s) - STALE_AGE_SECONDS) * 1000 ))
  out="$(mktemp -d)"
  # shellcheck disable=SC2064
  trap "rm -rf $(printf %q "$out")" EXIT
  for f in dcgm-v4.prom dcgm-legacy.prom; do
    local text pod uid
    text="$(sed "s/__STALE_TS_MS__/$stale_ms/g" "$FIXTURES/$f")"
    for pod in $(grep -o '__UID_[a-z0-9-]*__' <<<"$text" | sort -u | sed 's/^__UID_//; s/__$//'); do
      uid="$(kctl -n "$NS" get pod "$pod" -o jsonpath='{.metadata.uid}')"
      [ -n "$uid" ] || { echo "Pod $NS/$pod has no UID" >&2; exit 1; }
      text="${text//__UID_${pod}__/$uid}"
    done
    if grep -q '__[A-Z_]*__' <<<"$text"; then echo "Unfilled placeholder in $f" >&2; exit 1; fi
    printf '%s\n' "$text" >"$out/$f"
  done
  v4="$out/dcgm-v4.prom"; legacy="$out/dcgm-legacy.prom"
  kctl -n monitoring create configmap dcgm-fixture --from-file="$v4" --from-file="$legacy" --dry-run=client -o yaml | kctl apply -f - >/dev/null
  kctl -n monitoring rollout restart deployment/dcgm-fixture >/dev/null
  kctl -n monitoring rollout status deployment/dcgm-fixture --timeout=120s >/dev/null
  echo "Exposition regenerated: train-uid's pod_uid is the live UID; the stale GPU's samples are stamped ${STALE_AGE_SECONDS}s ago."
}

# kind writes through a symlinked kubeconfig and kubectl runs a kubeconfig's exec
# plugins, so a state path planted in a shared /tmp must never be used.
state_dir_safe() {
  mkdir -p -m 700 "$STATE_DIR"
  if [ -L "$STATE_DIR" ] || [ ! -O "$STATE_DIR" ] || [ -L "$KUBECONFIG" ] || { [ -e "$KUBECONFIG" ] && [ ! -O "$KUBECONFIG" ]; }; then
    echo "Refusing to use $KUBECONFIG: it and its directory must be yours and neither a symlink." >&2
    exit 1
  fi
}

up() {
  if ! kind get clusters | grep -qx "$CLUSTER_NAME"; then
    kind_config | kind create cluster --name "$CLUSTER_NAME" --kubeconfig "$KUBECONFIG" --config - --wait 120s
  else
    kind export kubeconfig --name "$CLUSTER_NAME" --kubeconfig "$KUBECONFIG"
  fi
  fake_gpu_nodes
  kctl apply -f "$DEMO_DIR/infra.yaml" >/dev/null
  kctl apply -f "$FIXTURES/pods.yaml" >/dev/null
  kctl -n "$NS" wait pod --all --for=condition=Ready --timeout=180s >/dev/null
  regen
  kctl -n monitoring rollout status deployment/prometheus --timeout=180s >/dev/null
  printf 'Ready. Isolated kubeconfig: %s (context %s)\nWait ~30s for two scrapes, then: bash %s check\n' "$KUBECONFIG" "$CTX" "$0"
}

prom_query() {
  kctl -n monitoring exec deploy/prometheus -c prometheus -- \
    wget -q -O - "http://127.0.0.1:9090/api/v1/query?query=$(jq -rn --arg q "$1" '$q|@uri')"
}

FAILS=0
expect() { # description, actual, expected
  if [ "$2" = "$3" ]; then printf '  ok    %s\n' "$1"; else printf '  FAIL  %s: got %s, want %s\n' "$1" "$2" "$3"; FAILS=$((FAILS + 1)); fi
}

prom_count() { prom_query "$1" | jq '.data.result | length'; }

check_prometheus() {
  local w=radar-gpu-metrics-demo-worker uid q
  uid="$(kctl -n "$NS" get pod train-uid -o jsonpath='{.metadata.uid}')"
  echo "Prometheus series:"
  q='DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO{pod="train-uid",pod_uid="'"$uid"'"}'
  expect "v4 exclusive series carries train-uid's live pod_uid" "$(prom_count "$q")" 1
  q='DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO{pod="infer-name",pod_uid=""}'
  expect "v4 name-only series has no pod_uid" "$(prom_count "$q")" 1
  q='DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO{pod="idle-zero"}'
  expect "fresh 0% reading" "$(prom_query "$q" | jq -r '.data.result[0].value[1]')" 0
  q='DCGM_FI_DEV_GPU_UTIL{pod=~"ts-a|ts-b"}'
  expect "time-sliced legacy readings copied onto both Pods" \
    "$(prom_query "$q" | jq -r '"\(.data.result | length) series, value \([.data.result[].value[1]] | unique | join(","))"')" "2 series, value 61"
  q='DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO{GPU_I_PROFILE="1g.5gb",pod="mig-slice"}'
  expect "MIG slice series" "$(prom_count "$q")" 1
  q='DCGM_FI_DEV_GPU_UTIL{pod="hami-vgpu"}'
  expect "HAMi legacy series" "$(prom_count "$q")" 1
  q='DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO{hostname="'"$w"'",gpu="3"}'
  expect "stale GPU 3 absent from an instant query" "$(prom_count "$q")" 0
  expect "stale GPU 3 present in the last hour" "$(prom_count "last_over_time($q[1h])")" 1
  q='count({__name__=~"DCGM_FI_.*",hostname="'"${w}5"'"} or {__name__=~"DCGM_FI_.*",Hostname="'"${w}5"'"})'
  expect "no DCGM series for ${w}5" "$(prom_count "$q")" 0
}

radar_get() { curl -fsS "$RADAR_URL/api/prometheus/gpu/$1"; }

check_radar() {
  local w=radar-gpu-metrics-demo-worker r
  if ! curl -fsS -o /dev/null "$RADAR_URL/api/health" 2>/dev/null; then
    echo "Radar is not reachable at $RADAR_URL; skipped the Radar route checks (set RADAR_URL)."
    return
  fi
  echo "Radar GPU telemetry ($RADAR_URL):"
  r="$(radar_get cluster)"
  expect "cluster: status / schema / devices (stale GPU absent on instant reads)" \
    "$(jq -r '"\(.status) \(.schema) \(.devices | length)"' <<<"$r")" "available mixed 6"
  pod_case() { # pod, jq projection, expected
    expect "Pod $1" "$(radar_get "workloads/Pod/$NS/$1" | jq -r "$2")" "$3"
  }
  local dev='.status + " " + (.devices[0] | "\(.sharing) \(.provenance) \(.readingScope)")'
  local reading='" " + (.devices[0] | "\(.computePercent | round) \(.computeMetricFamily) fb \(.fbUsedBytes)/\(.fbTotalBytes)")'
  pod_case train-uid "$dev + \" \" + .schema + $reading" "available exclusive uid_verified pod openmetrics 83 gr_engine_util_ratio fb 64424509440/85520809984"
  pod_case infer-name "$dev + $reading" "available exclusive pod_label_only pod 42 gr_engine_util_ratio fb 17179869184/85520809984"
  pod_case idle-zero "$dev + \" \" + (.devices[0] | \"\(.computePercent) \(.fresh)\")" "available exclusive pod_label_only pod 0 true"
  pod_case ts-a "$dev + \" \" + .schema + \" \" + ([.devices[0].coResidentPods[].name] | join(\",\"))" "available time_sliced device_only device legacy ts-a,ts-b"
  pod_case ts-b "$dev + \" \" + (.devices[0].computePercent | tostring)" "available time_sliced device_only device 57"
  pod_case mig-slice "$dev + \" \" + .devices[0].migProfile" "available mig pod_label_only pod 1g.5gb"
  pod_case hami-vgpu "$dev + $reading" "available hami device_only device 24 gr_engine_active fb 4194304000/24146608128"
  pod_case no-exporter '.status' "no_series_for_target"
  expect "node ${w}5 (no exporter)" "$(radar_get "nodes/${w}5" | jq -r .status)" "no_series_for_target"
  expect "node $w instant: stale GPU 3 absent" "$(radar_get "nodes/$w" | jq -r '[.devices[].gpu] | join(",")')" "0,1,2"
  expect "node $w range=1h: GPU 3 stale" \
    "$(radar_get "nodes/$w?range=1h" | jq -r '.devices[] | select(.gpu == "3") | "\(.fresh) \(.provenance)"')" "false device_only"
}

case "${1:-help}" in up|regen|check|status|port-forward|down) state_dir_safe ;; esac

case "${1:-help}" in
  up) up ;;
  regen) regen ;;
  check)
    check_prometheus
    check_radar
    [ "$FAILS" -eq 0 ] || { echo "$FAILS check(s) failed."; exit 1; }
    echo "All checks passed."
    ;;
  status) kctl get nodes -L radar.skyhook.io/gpu-demo-case; kctl -n "$NS" get pods -o wide; kctl -n monitoring get pods ;;
  port-forward) kctl -n monitoring port-forward svc/prometheus-server 39091:80 ;;
  down) kind delete cluster --name "$CLUSTER_NAME" --kubeconfig "$KUBECONFIG" ;;
  *) printf 'Usage: bash %s {up|regen|check|status|port-forward|down}\nRead %s/README.md first.\n' "$0" "$DEMO_DIR" ;;
esac
