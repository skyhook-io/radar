#!/usr/bin/env bash
# Bootstrap a Sveltos management cluster and two managed clusters on kind,
# with Flux on the management cluster applying the Sveltos ClusterProfiles.
# This is the chain Radar's Sveltos integration shows:
#   Flux Kustomization -> ClusterProfile -> ClusterSummary per cluster
#   -> Helm release / objects on each managed cluster.
#
# Subcommands:
#   up        Create the three clusters (if missing), install Sveltos + Flux,
#             register the managed clusters, publish and apply the profiles.
#   publish   Re-push scripts/sveltos-demo/profiles to the local registry and
#             reconcile Flux (after editing a profile).
#   spoke-down | spoke-up
#             Stop or start spoke-b's container (SveltosCluster connection Down).
#   status    Inventory profiles, summaries and releases.
#   down      Delete the clusters and the registry.
#   help      Show this message.
#
# Prerequisites: kind, kubectl, docker, flux CLI (pushes the profiles as an
# OCI artifact). Read scripts/sveltos-demo/README.md first.

set -euo pipefail

PREFIX="${PREFIX:-radar-sveltos}"
MGMT="${PREFIX}-mgmt"
SPOKES=(spoke-a spoke-b)
REGISTRY="${PREFIX}-registry"
REGISTRY_PORT="${REGISTRY_PORT:-5011}"
SVELTOS_VERSION="${SVELTOS_VERSION:-v1.18.0}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
FIXTURES_DIR="${SCRIPT_DIR}/sveltos-demo"
FLEET_NS=fleet

if [ -t 1 ] && [ -z "${NO_COLOR:-}" ]; then
  C_BLUE='\033[34m'; C_GREEN='\033[32m'; C_YELLOW='\033[33m'; C_RED='\033[31m'; C_DIM='\033[2m'; C_RESET='\033[0m'
else
  C_BLUE=''; C_GREEN=''; C_YELLOW=''; C_RED=''; C_DIM=''; C_RESET=''
fi
step() { printf "${C_BLUE}==> %s${C_RESET}\n" "$1"; }
ok()   { printf "${C_GREEN}    ✓ %s${C_RESET}\n" "$1"; }
warn() { printf "${C_YELLOW}    ! %s${C_RESET}\n" "$1"; }
fail() { printf "${C_RED}    ✗ %s${C_RESET}\n" "$1"; exit 1; }
note() { printf "${C_DIM}    %s${C_RESET}\n" "$1"; }

spoke_cluster() { echo "${PREFIX}-$1"; }
kmgmt() { kubectl --context "kind-${MGMT}" "$@"; }

require() {
  for bin in kind kubectl docker flux shasum; do
    command -v "$bin" >/dev/null || fail "$bin not found on PATH"
  done
}

create_cluster() {
  local name="$1"
  if kind get clusters 2>/dev/null | grep -qx "$name"; then
    ok "cluster $name exists"
    return
  fi
  # kind switches the current kubectl context to the new cluster; keep the
  # user's own context so the demo never redirects their other work.
  local prev; prev="$(kubectl config current-context 2>/dev/null || true)"
  kind create cluster --name "$name" --wait 120s >/dev/null
  [ -n "$prev" ] && kubectl config use-context "$prev" >/dev/null
  ok "created cluster $name"
}

start_registry() {
  if [ "$(docker inspect -f '{{.State.Running}}' "$REGISTRY" 2>/dev/null)" != "true" ]; then
    docker rm -f "$REGISTRY" >/dev/null 2>&1 || true
    docker run -d --restart=always --name "$REGISTRY" -p "127.0.0.1:${REGISTRY_PORT}:5000" registry:2 >/dev/null
  fi
  docker network connect kind "$REGISTRY" >/dev/null 2>&1 || true
  ok "registry $REGISTRY on localhost:${REGISTRY_PORT} (kind network: ${REGISTRY}:5000)"
}

install_sveltos() {
  step "Installing Sveltos ${SVELTOS_VERSION} on ${MGMT}"
  # The release manifest carries Prometheus ServiceMonitors; kind has no
  # Prometheus Operator CRDs, so those documents are dropped before applying.
  curl -fsSL "https://raw.githubusercontent.com/projectsveltos/sveltos/${SVELTOS_VERSION}/manifest/manifest.yaml" \
    | awk 'BEGIN{RS="\n---\n"; ORS="\n---\n"} !/\nkind: ServiceMonitor\n/' \
    | kmgmt apply --server-side --force-conflicts -f - >/dev/null
  kmgmt -n projectsveltos rollout status deploy/addon-controller --timeout=300s >/dev/null
  ok "addon-controller ready"
}

install_flux() {
  step "Installing Flux on ${MGMT}"
  flux install --context "kind-${MGMT}" --components=source-controller,kustomize-controller >/dev/null
  ok "Flux source-controller + kustomize-controller ready"
}

# Registers a managed cluster the way `sveltosctl register cluster` does: a
# kubeconfig Secret named <name>-sveltos-kubeconfig plus a SveltosCluster.
# The kubeconfig uses the node's address on the kind docker network, which is
# what management-cluster Pods can reach, and what each spoke publishes in
# kube-public/cluster-info (the address a connected Radar reports to Hub).
register_spoke() {
  local spoke="$1" version="$2"
  local cluster; cluster="$(spoke_cluster "$spoke")"
  local kubeconfig; kubeconfig="$(kind get kubeconfig --internal --name "$cluster")"
  kmgmt create namespace "$FLEET_NS" --dry-run=client -o yaml | kmgmt apply -f - >/dev/null
  kmgmt -n "$FLEET_NS" create secret generic "${spoke}-sveltos-kubeconfig" \
    --from-literal=kubeconfig="$kubeconfig" --dry-run=client -o yaml | kmgmt apply -f - >/dev/null
  kmgmt apply -f - >/dev/null <<EOF
apiVersion: lib.projectsveltos.io/v1beta1
kind: SveltosCluster
metadata:
  name: ${spoke}
  namespace: ${FLEET_NS}
  labels:
    env: demo
    name: ${spoke}
    podinfo-version: "${version}"
spec:
  kubeconfigKeyName: kubeconfig
EOF
  ok "registered ${FLEET_NS}/${spoke} (podinfo-version=${version})"
}

publish_profiles() {
  step "Publishing profiles to oci://localhost:${REGISTRY_PORT}/sveltos-fixtures:demo"
  local rev; rev="demo@sha1:$(cat "${FIXTURES_DIR}"/profiles/*.yaml | shasum | cut -c1-12)"
  flux push artifact "oci://localhost:${REGISTRY_PORT}/sveltos-fixtures:demo" \
    --path="${FIXTURES_DIR}/profiles" --source="local/radar-sveltos-demo" --revision="$rev" >/dev/null
  ok "pushed $rev"
  sed "s#radar-sveltos-registry#${REGISTRY}#" "${FIXTURES_DIR}/bootstrap/flux-source.yaml" | kmgmt apply -f - >/dev/null
  flux reconcile source oci sveltos-fixtures --context "kind-${MGMT}" -n flux-system >/dev/null 2>&1 || true
  flux reconcile kustomization platform-addons --context "kind-${MGMT}" -n flux-system >/dev/null 2>&1 \
    || warn "Flux Kustomization platform-addons did not report Ready yet; run 'status'"
  ok "Flux Kustomization flux-system/platform-addons applied the profiles"
}

wait_for_summaries() {
  step "Waiting for Sveltos to report on both clusters"
  for _ in $(seq 1 60); do
    local n; n="$(kmgmt -n "$FLEET_NS" get clustersummaries --no-headers 2>/dev/null | wc -l | tr -d ' ')"
    [ "$n" -ge 10 ] && { ok "$n ClusterSummaries"; return; }
    sleep 5
  done
  warn "ClusterSummaries still appearing; run 'status' in a minute"
}

cmd_up() {
  require
  step "Creating clusters"
  create_cluster "$MGMT"
  for s in "${SPOKES[@]}"; do create_cluster "$(spoke_cluster "$s")"; done
  start_registry
  install_sveltos
  install_flux
  step "Registering managed clusters in namespace ${FLEET_NS}"
  register_spoke spoke-a 6.17.0
  register_spoke spoke-b 99.0.0
  publish_profiles
  wait_for_summaries
  cmd_status
  note "kubectl config use-context kind-${MGMT}   # management cluster"
}

cmd_status() {
  step "Profiles"
  kmgmt get clusterprofiles,profiles -A 2>/dev/null || true
  step "ClusterSummaries (${FLEET_NS})"
  kmgmt -n "$FLEET_NS" get clustersummaries \
    -o custom-columns='NAME:.metadata.name,CLUSTER:.spec.clusterName,FEATURES:.status.featureSummaries[*].featureID,STATUS:.status.featureSummaries[*].status,HELM:.status.helmReleaseSummaries[*].status' 2>/dev/null || true
  step "SveltosClusters"
  kmgmt -n "$FLEET_NS" get sveltosclusters 2>/dev/null || true
  for s in "${SPOKES[@]}"; do
    step "Helm releases on ${s}"
    kubectl --context "kind-$(spoke_cluster "$s")" get secrets -A -l owner=helm \
      -o custom-columns='NS:.metadata.namespace,NAME:.metadata.labels.name,STATUS:.metadata.labels.status' 2>/dev/null || true
  done
}

cmd_down() {
  kind delete cluster --name "$MGMT" >/dev/null 2>&1 || true
  for s in "${SPOKES[@]}"; do kind delete cluster --name "$(spoke_cluster "$s")" >/dev/null 2>&1 || true; done
  docker rm -f "$REGISTRY" >/dev/null 2>&1 || true
  ok "deleted ${MGMT}, the spokes and ${REGISTRY}"
}

case "${1:-help}" in
  up) cmd_up ;;
  publish) require; publish_profiles ;;
  spoke-down) docker stop "$(spoke_cluster spoke-b)-control-plane" >/dev/null; ok "spoke-b stopped" ;;
  spoke-up) docker start "$(spoke_cluster spoke-b)-control-plane" >/dev/null; ok "spoke-b started" ;;
  status) cmd_status ;;
  down) cmd_down ;;
  *) sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//' ;;
esac
