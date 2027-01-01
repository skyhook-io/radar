#!/usr/bin/env bash
# Seed small, deliberately broken apps into an existing test cluster, and check
# that Radar reports exactly the problems they have.
# Read scripts/failures-demo/README.md before running.
set -euo pipefail

SEL=app.kubernetes.io/part-of=radar-failures-demo
FIXTURES="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/failures-demo/fixtures.yaml"
SCENARIOS=(healthy bad-config missing-config red-herring blocked-network)
RADAR_URL="${RADAR_URL:-http://localhost:9280}"
WAIT_SECONDS="${WAIT_SECONDS:-120}"

# Every issue Radar should report in the demo namespaces, and no others.
EXPECTED='radar-failures-bad-config Deployment/api crashloop
radar-failures-blocked-network NetworkPolicy/deny-all-ingress network_policy_denied
radar-failures-missing-config Deployment/checkout missing_config_ref
radar-failures-red-herring Deployment/batch-worker crashloop'

step() { printf '==> %s\n' "$1"; }
ok()   { printf '    ✓ %s\n' "$1"; }
fail() { printf '    ✗ %s\n' "$1" >&2; exit 1; }
usage() {
  cat <<EOF
Usage: $0 up|status|down [--context NAME]
       $0 check [--radar-url URL]

up      apply the scenarios
check   compare what a running Radar reports with what it should report
status  list the scenarios' Pods
down    delete the scenarios' namespaces

Without --context, the current context must start with radar-test- or kind-.
check asks the Radar at --radar-url (default: RADAR_URL or ${RADAR_URL}),
which must be connected to the cluster that has the scenarios.
EOF
}

MODE="${1:-help}"; [ $# -eq 0 ] || shift
CTX=''
while [ $# -gt 0 ]; do
  case "$1" in
    --context) [ -n "${2:-}" ] || fail '--context needs a name'; CTX="$2"; shift 2 ;;
    --radar-url) [ -n "${2:-}" ] || fail '--radar-url needs a URL'; RADAR_URL="$2"; shift 2 ;;
    *) fail "Unknown argument: $1" ;;
  esac
done

require() { local c; for c in "$@"; do command -v "$c" >/dev/null || fail "$c not found in PATH"; done; }
k() { kubectl --context "$CTX" --request-timeout=30s "$@"; }
use_context() {
  require kubectl
  if [ -z "$CTX" ]; then
    CTX="$(kubectl config current-context)"
    case "$CTX" in
      radar-test-*|kind-*) ;;
      *) fail "Refusing context '$CTX': pass --context NAME to use it" ;;
    esac
  fi
  step "Context: $CTX"
}

cmd_up() {
  use_context
  local s ns owned
  for s in "${SCENARIOS[@]}"; do
    ns="radar-failures-$s"
    [ -n "$(k get namespace "$ns" --ignore-not-found -o name)" ] || continue
    owned="$(k get namespace -l "$SEL" --field-selector "metadata.name=$ns" -o name)"
    [ -n "$owned" ] || fail "Namespace $ns exists without the label $SEL; refusing to touch it"
  done
  k apply -f "$FIXTURES" >/dev/null
  ok "Applied: ${SCENARIOS[*]}"
  echo "    Next: $0 check"
}

reported() {
  local namespaces
  namespaces="$(printf ',radar-failures-%s' "${SCENARIOS[@]}")"
  curl -fsS -m 20 "${RADAR_URL}/api/issues?namespaces=${namespaces#,}" |
    jq -r '.issues[] | "\(.namespace) \(.kind)/\(.name) \(.category)"' | LC_ALL=C sort
}

cmd_check() {
  require curl jq
  step "Asking Radar at $RADAR_URL (waits up to ${WAIT_SECONDS}s for the failures to develop)"
  local got='' deadline=$((SECONDS + WAIT_SECONDS))
  while :; do
    got="$(reported)" || fail "Couldn't read issues from $RADAR_URL"
    if [ "$got" = "$EXPECTED" ]; then
      ok "Radar reports exactly the 4 expected problems, and nothing on the healthy apps"
      return
    fi
    [ $SECONDS -lt "$deadline" ] || break
    sleep 3
  done
  echo "    '<' expected but not reported, '>' reported but not expected:"
  diff <(echo "$EXPECTED") <(echo "$got") | grep '^[<>]' | sed 's/^/    /' || true
  fail "Radar's issues don't match the scenarios"
}

cmd_status() {
  use_context
  local s
  for s in "${SCENARIOS[@]}"; do k get pods -n "radar-failures-$s" --no-headers | sed "s/^/    $s  /"; done
}

cmd_down() {
  use_context
  k delete namespace -l "$SEL" --ignore-not-found --timeout=120s --request-timeout=0
}

case "$MODE" in
  up|check|status|down) "cmd_$MODE" ;;
  help|-h|--help) usage ;;
  *) usage; exit 1 ;;
esac
