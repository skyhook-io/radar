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
# Opt-in extras, see the README's "Prices and 24h history". Unset keeps what the
# cluster already runs.
PRICES="${GPU_DEMO_PRICES:-}"
HISTORY="${GPU_DEMO_HISTORY:-}"
HISTORY_PROFILES="train-uid=busy idle-zero=quiet ts-a=steady ts-b=steady quiet-uid=quiet bursty-uid=bursty quiet-mismatch=quiet"

kctl() { kubectl --kubeconfig "$KUBECONFIG" --context "$CTX" "$@"; }

kind_config() {
  printf 'kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnodes:\n  - role: control-plane\n'
  local workers=5
  [ "$HISTORY" = 1 ] && workers=7
  for _ in $(seq "$workers"); do printf '  - role: worker\n'; done
}

# Defaults an unset option to what the cluster already runs.
resolve_options() {
  local served workers=0
  if [ -z "$PRICES" ]; then
    served="$(kctl -n monitoring get configmap dcgm-fixture --ignore-not-found -o 'jsonpath={.data.opencost\.prom}')"
    PRICES=0
    if grep -q '^node_gpu_hourly_cost' <<<"$served"; then PRICES=1; fi
  fi
  # kind creates the two extra workers only for history, so they mark it.
  if [ -n "$(kctl get node "${CLUSTER_NAME}-worker7" --ignore-not-found -o name)" ]; then workers=1; fi
  [ -n "$HISTORY" ] || HISTORY="$workers"
  if [ "$HISTORY" != 1 ] && [ "$workers" = 1 ]; then
    echo "This cluster was created for the 24h history scenario, which cannot be turned off in place: run down, then up." >&2
    exit 1
  fi
  if [ "$HISTORY" = 1 ] && [ "$workers" = 0 ]; then
    echo "The 24h history scenario needs two more workers, which kind adds only when it creates the cluster: run down, then GPU_DEMO_HISTORY=1 up." >&2
    exit 1
  fi
}

fake_gpu_nodes() { # nodes.json
  local n
  for n in $(jq -r '.[].node' "$1"); do
    local spec
    spec="$(jq -c --arg n "$n" '.[] | select(.node == $n)' "$1")"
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
  echo "Patched fake GPU capacity and labels onto $(jq length "$1") worker nodes."
}

# Fills the real Pod UIDs and the stale timestamp into the exposition and
# restarts the static server. Rerun whenever the demo Pods are recreated.
# The opt-in files are served as comment-only stubs while their option is off.
regen() {
  local stale_ms out src
  stale_ms=$(( ($(date +%s) - STALE_AGE_SECONDS) * 1000 ))
  out="$(mktemp -d)"
  # shellcheck disable=SC2064
  trap "rm -rf $(printf %q "$out")" EXIT
  for f in dcgm-v4.prom dcgm-legacy.prom dcgm-advisory.prom; do
    local text pod uid
    src="$FIXTURES/$f"
    if [ "$f" = dcgm-advisory.prom ]; then
      src="$DEMO_DIR/advisory/$f"
      [ "$HISTORY" = 1 ] || { echo "# GPU_DEMO_HISTORY is off." >"$out/$f"; continue; }
    fi
    text="$(sed "s/__STALE_TS_MS__/$stale_ms/g" "$src")"
    for pod in $(grep -o '__UID_[a-z0-9-]*__' <<<"$text" | sort -u | sed 's/^__UID_//; s/__$//'); do
      uid="$(kctl -n "$NS" get pod "$pod" -o jsonpath='{.metadata.uid}')"
      [ -n "$uid" ] || { echo "Pod $NS/$pod has no UID" >&2; exit 1; }
      text="${text//__UID_${pod}__/$uid}"
    done
    if grep -q '__[A-Z_]*__' <<<"$text"; then echo "Unfilled placeholder in $f" >&2; exit 1; fi
    printf '%s\n' "$text" >"$out/$f"
  done
  if [ "$PRICES" = 1 ]; then
    # OpenCost exports a price for every node the cluster has, and only those.
    local nodes
    nodes="$(kctl get nodes -o name | sed 's|^node/||' | paste -sd'|' -)"
    grep -E "^#|node=\"($nodes)\"" "$DEMO_DIR/advisory/opencost.prom" >"$out/opencost.prom"
  else
    echo "# GPU_DEMO_PRICES is off." >"$out/opencost.prom"
  fi
  kctl -n monitoring create configmap dcgm-fixture --from-file="$out/dcgm-v4.prom" --from-file="$out/dcgm-legacy.prom" \
    --from-file="$out/dcgm-advisory.prom" --from-file="$out/opencost.prom" --dry-run=client -o yaml | kctl apply -f - >/dev/null
  kctl -n monitoring rollout restart deployment/dcgm-fixture >/dev/null
  kctl -n monitoring rollout status deployment/dcgm-fixture --timeout=120s >/dev/null
  if [ "$HISTORY" = 1 ]; then
    # A fresh store (emptyDir), started after the new exposition is served, so
    # the day written below replaces the last one instead of overlapping it and
    # recreated Pods' old UIDs are gone.
    kctl -n monitoring rollout restart deployment/prometheus >/dev/null
    kctl -n monitoring rollout status deployment/prometheus --timeout=180s >/dev/null
  fi
  echo "Exposition regenerated: train-uid's pod_uid is the live UID; the stale GPU's samples are stamped ${STALE_AGE_SECONDS}s ago."
  [ "$PRICES" = 1 ] && echo "Serving the SYNTHETIC OpenCost prices."
  if [ "$HISTORY" = 1 ]; then backfill "$out"; fi
}

# The advisory refuses a Pod created inside its 24h window, and the API server
# stamps creationTimestamp itself, so the history Pods are rewritten straight
# into the kind cluster's etcd with an older one. The API server reads JSON from
# etcd as well as protobuf. Only ever do this to a throwaway cluster.
backdate_pods() { # unix seconds
  local ts etcd pod kv
  # Write only through the endpoint kind itself reports for the demo cluster.
  kind export kubeconfig --name "$CLUSTER_NAME" --kubeconfig "$KUBECONFIG" >/dev/null 2>&1 ||
    { echo "kind has no cluster $CLUSTER_NAME; refusing to write to etcd." >&2; exit 1; }
  ts="$(jq -rn --argjson t "$1" '$t | todate')"
  etcd="$(kctl -n kube-system get pod -l component=etcd -o name | head -n 1)"
  for kv in $HISTORY_PROFILES; do
    pod="${kv%%=*}"
    if [ "$(jq -rn --arg c "$(kctl -n "$NS" get pod "$pod" -o jsonpath='{.metadata.creationTimestamp}')" '$c | fromdate')" -le "$1" ]; then continue; fi
    kctl -n "$NS" get pod "$pod" -o json | jq -c --arg t "$ts" '.metadata.creationTimestamp = $t | del(.metadata.resourceVersion)' |
      kctl -n kube-system exec -i "${etcd#pod/}" -- etcdctl --endpoints=https://127.0.0.1:2379 --cacert=/etc/kubernetes/pki/etcd/ca.crt \
        --cert=/etc/kubernetes/pki/etcd/server.crt --key=/etc/kubernetes/pki/etcd/server.key put "/registry/pods/$NS/$pod" >/dev/null
  done
}

# Writes 24h of SYNTHETIC history, one sample a minute, for the Pods in
# HISTORY_PROFILES straight into Prometheus's TSDB, ending now, and backdates
# those Pods to before it. Call it only on a store regen has just reset.
backfill() { # dir with the filled expositions
  local end start q n i
  end=$(( $(date +%s) / 60 * 60 ))
  start=$(( end - 86400 - 900 ))
  backdate_pods $(( start - 60 ))
  awk -v start="$start" -v end="$end" -v profiles="$HISTORY_PROFILES" -v instance=dcgm-fixture.monitoring.svc:9400 \
    -f "$DEMO_DIR/advisory/backfill.awk" \
    job=dcgm-v4 "$1/dcgm-v4.prom" job=dcgm-legacy "$1/dcgm-legacy.prom" job=dcgm-advisory "$1/dcgm-advisory.prom" |
    kctl -n monitoring exec -i deploy/prometheus -c prometheus -- sh -c \
      'f=/prometheus/backfill.om; cat >"$f" && promtool tsdb create-blocks-from openmetrics "$f" /prometheus >/dev/null; rc=$?; rm -f "$f"; exit $rc'
  # Prometheus picks up new blocks on its next reload, within about a minute.
  q='count_over_time(DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO{pod="quiet-uid",pod_uid="'"$(kctl -n "$NS" get pod quiet-uid -o jsonpath='{.metadata.uid}')"'"}[24h])'
  for i in $(seq 36); do
    n="$(prom_query "$q" | jq -r '.data.result[0].value[1] // 0')"
    [ "$n" -ge 1440 ] && break
    sleep 5
  done
  if [ "$n" -lt 1440 ]; then echo "Prometheus did not load the backfilled history (quiet-uid has $n samples in the last 24h)." >&2; exit 1; fi
  echo "Backfilled 24h of SYNTHETIC DCGM history (quiet-uid has $n samples in the last 24h); history Pods created no later than $(jq -rn --argjson t $(( start - 60 )) '$t | todate')."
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
  resolve_options
  fake_gpu_nodes "$FIXTURES/nodes.json"
  if [ "$HISTORY" = 1 ]; then fake_gpu_nodes "$DEMO_DIR/advisory/nodes.json"; fi
  kctl apply -f "$DEMO_DIR/infra.yaml" >/dev/null
  kctl apply -f "$FIXTURES/pods.yaml" >/dev/null
  if [ "$HISTORY" = 1 ]; then kctl apply -f "$DEMO_DIR/advisory/pods.yaml" >/dev/null; fi
  kctl -n "$NS" wait pod --all --for=condition=Ready --timeout=180s >/dev/null
  kctl -n monitoring rollout status deployment/prometheus --timeout=180s >/dev/null
  regen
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

check_prices() {
  local w=radar-gpu-metrics-demo-worker per='node_gpu_hourly_cost, node_gpu_count, node_total_hourly_cost'
  echo "SYNTHETIC OpenCost prices:"
  price() { prom_query "$1{node=\"$2\"}" | jq -r '.data.result[0].value[1] // "none"'; }
  expect "$w ($per)" "$(price node_gpu_hourly_cost "$w") $(price node_gpu_count "$w") $(price node_total_hourly_cost "$w")" "4.1 4 19.2"
  expect "${w}5 claims 2 GPUs (the Node has 1)" "$(price node_gpu_count "${w}5")" 2
  expect "control-plane: a GPU price with no GPUs" "$(price node_gpu_hourly_cost "${CLUSTER_NAME}-control-plane") $(price node_gpu_count "${CLUSTER_NAME}-control-plane")" "0.95 0"
  if [ "$HISTORY" = 1 ]; then
    expect "${w}6 ($per)" "$(price node_gpu_hourly_cost "${w}6") $(price node_gpu_count "${w}6") $(price node_total_hourly_cost "${w}6")" "1.86 2 4.1"
    expect "${w}7 claims 2 GPUs (the Node has 1)" "$(price node_gpu_count "${w}7")" 2
  fi
}

# Series of $1 for which each of the last 1440 minute steps saw a sample at
# most 60s old, the test the advisory applies to each step.
minute_steps() { prom_query "count_over_time(((time() - timestamp($1)) <= 60)[24h:1m]) >= 1440" | jq '.data.result | length'; }

check_history() {
  local pod q day_ago
  echo "SYNTHETIC 24h history:"
  day_ago=$(( $(date +%s) - 86400 ))
  for pod in quiet-uid bursty-uid quiet-mismatch train-uid idle-zero; do
    q='DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO{pod="'"$pod"'"}'
    expect "$pod: a sample within every minute for 24h" "$(minute_steps "$q")" 1
    expect "$pod: history starts before the window" \
      "$(prom_query "min_over_time(timestamp($q)[25h:1m])" | jq --argjson d "$day_ago" '.data.result[0].value[1] | tonumber <= $d')" true
    expect "$pod: created more than 24h ago" \
      "$(kctl -n "$NS" get pod "$pod" -o jsonpath='{.metadata.creationTimestamp}' | jq -R --argjson d "$day_ago" 'fromdate <= $d')" true
  done
  q='DCGM_FI_DEV_GPU_UTIL{pod="ts-a"}'
  expect "ts-a (time-sliced): a sample within every minute for 24h" "$(minute_steps "$q")" 1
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
  local devices=6
  [ "$HISTORY" = 1 ] && devices=9
  expect "cluster: status / schema / devices (stale GPU absent on instant reads)" \
    "$(jq -r '"\(.status) \(.schema) \(.devices | length)"' <<<"$r")" "available mixed $devices"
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
  [ "$HISTORY" = 1 ] && check_radar_advisory
  return 0
}

check_radar_advisory() {
  local w=radar-gpu-metrics-demo-worker status
  status="$(curl -sS -o /dev/null -w '%{http_code}' "$RADAR_URL/api/prometheus/gpu/nodes/${w}6/advisory")"
  if [ "$status" = 404 ]; then
    echo "The advisory routes are off; skipped the advisory checks (start Radar with RADAR_GPU_ADVISORY=on)."
    return
  fi
  expect "advisory route answers" "$status" 200
  echo "Radar GPU efficiency advisory:"
  gpu_decision() { # node, gpu
    radar_get "nodes/$1/advisory" | jq -r --arg g "$2" '.devices[] | select(.gpu == $g) | if .fire then "fire p95<5: \((.p95Percent | type) == "number" and .p95Percent < 5)" else .reason end'
  }
  expect "quiet-uid (${w}6 GPU 0)" "$(gpu_decision "${w}6" 0)" "fire p95<5: true"
  expect "bursty-uid (${w}6 GPU 1): a 2h busy stretch" "$(gpu_decision "${w}6" 1)" "activity_above_threshold"
  expect "quiet-mismatch (${w}7 GPU 0)" "$(gpu_decision "${w}7" 0)" "fire p95<5: true"
  expect "train-uid (${w} GPU 0): busy" "$(gpu_decision "$w" 0)" "activity_above_threshold"
  expect "idle-zero (${w} GPU 2): quiet, no pod_uid" "$(gpu_decision "$w" 2)" "no_pod_uid"
  expect "ts-a/ts-b (${w}2 GPU 0): shared" "$(gpu_decision "${w}2" 0)" "time_sliced"
  expect "Pod quiet-uid's own advisory" \
    "$(radar_get "workloads/Pod/$NS/quiet-uid/advisory" | jq -r '[.devices[] | "\(.fire) \((.p95Percent | type) == "number" and .p95Percent < 5)"] | join(",")')" "true true"
}

case "${1:-help}" in up|regen|check|status|port-forward|down) state_dir_safe ;; esac

case "${1:-help}" in
  up) up ;;
  regen) resolve_options; regen ;;
  check)
    resolve_options
    check_prometheus
    [ "$PRICES" = 1 ] && check_prices
    [ "$HISTORY" = 1 ] && check_history
    check_radar
    [ "$FAILS" -eq 0 ] || { echo "$FAILS check(s) failed."; exit 1; }
    echo "All checks passed."
    ;;
  status) kctl get nodes -L radar.skyhook.io/gpu-demo-case; kctl -n "$NS" get pods -o wide; kctl -n monitoring get pods ;;
  port-forward) kctl -n monitoring port-forward svc/prometheus-server 39091:80 ;;
  down) kind delete cluster --name "$CLUSTER_NAME" --kubeconfig "$KUBECONFIG" ;;
  *) printf 'Usage: bash %s {up|regen|check|status|port-forward|down}\nRead %s/README.md first.\n' "$0" "$DEMO_DIR" ;;
esac
