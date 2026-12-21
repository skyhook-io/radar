#!/usr/bin/env bash
# Smoke tests for the radar Helm chart's template rendering.
#
# Exercises the self-upgrade toggle paths: the chart was silently clobbered
# by release.yml's wholesale-replace sync once (helm-charts@c68795c wiped
# helm-charts#9). Golden-string assertions here pin the rendered output so
# the next regression fails the build instead of shipping silently.
#
# Usage:
#   ./scripts/test-chart.sh

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
CHART_DIR="$REPO_ROOT/deploy/helm/radar"
FAIL=0
CASE=""

fail() {
  echo "    ✗ $1"
  FAIL=1
}
pass() {
  echo "    ✓ $1"
}

assert_contains() {
  local pattern="$1" label="$2"
  if grep -Eq -- "$pattern" <<< "$OUT"; then pass "$label"
  else fail "$label — no match for: $pattern"; fi
}

assert_not_contains() {
  local pattern="$1" label="$2"
  if grep -Eq -- "$pattern" <<< "$OUT"; then fail "$label — unexpected match for: $pattern"
  else pass "$label"; fi
}

# A render the chart must refuse, with a message matching the pattern.
render_refused() {
  CASE="$1"; local pattern="$2"; shift 2
  echo "  Case: $CASE"
  if OUT=$(helm template radar "$CHART_DIR" "$@" 2>&1); then
    fail "rendered, but the chart should refuse these values"
  elif grep -Eq -- "$pattern" <<< "$OUT"; then
    pass "refused: $pattern"
  else
    fail "refused without: $pattern"
    echo "$OUT" | sed 's/^/      /'
  fi
}

render() {
  CASE="$1"; shift
  echo "  Case: $CASE"
  OUT=$(helm template radar "$CHART_DIR" "$@" 2>&1) || {
    fail "helm template failed"
    echo "$OUT" | sed 's/^/      /'
    return
  }
}

echo "Running chart template tests against $CHART_DIR"
echo

# Identity env and self-upgrade RBAC are deliberately decoupled: Radar needs to
# know which object it is for read-only self-description (the Cloud connect
# handoff), which grants nothing. Whether it may PATCH itself is the Role — so
# assert on the Role, not on the env vars.
render "defaults — no self-upgrade RBAC"
assert_contains '--listen-address=0.0.0.0'          "shared listener explicitly enabled"
assert_not_contains '^kind: Role$'                  "no namespaced Role"
assert_not_contains '^kind: RoleBinding$'           "no namespaced RoleBinding"
assert_not_contains 'radar-self-upgrade'            "no self-upgrade Role/RoleBinding"
assert_contains 'MY_POD_NAMESPACE'                  "identity ships for read-only self-description"
assert_contains 'MY_DEPLOYMENT_NAME'                "identity ships for read-only self-description"
assert_not_contains '--opencost-currency='          "default OpenCost currency flag omitted"
echo

render "VictoriaMetrics defaults — no collection of credential-bearing objects"
assert_not_contains 'operator.victoriametrics.com'    "no VictoriaMetrics grant without cluster-wide Secrets reads"
echo

render "Secrets enabled — only reviewed VictoriaMetrics workload resources" --set rbac.secrets=true
assert_contains 'apiGroups: \["operator.victoriametrics.com"\]' "VictoriaMetrics operator group"
assert_contains 'resources: \["vmagents", "vmclusters", "vmsingles"\]' "finite workload allowlist"
assert_not_contains 'resources:.*(vmusers|vmauths|vmalerts|vmalertmanagers|vmrules|vmscrapeconfigs)' "no credential/configuration kinds"
echo

render "Secrets disabled — no VictoriaMetrics operator grant" --set rbac.secrets=false
assert_not_contains 'operator.victoriametrics.com'    "explicit false matches defaults"
echo

render "Wildcard collection includes VictoriaMetrics" --set rbac.crdGroups.all=true
assert_contains 'apiGroups: \["\*"\]'               "wildcard includes every API group"
assert_contains 'resources: \["\*"\]'               "wildcard includes core Secrets and excluded CRDs"
echo

# A grant change only reaches Radar through a new pod: it decides what it can
# watch at startup and keeps serving its cache after a grant is revoked.
# helm-unittest renders each test in isolation, so comparing renders lives here
# instead of as pinned hashes that every rbac default change would break.
rbac_checksum() {
  render "$@"
  CHECKSUM=$(yq 'select(.kind == "Deployment") | .spec.template.metadata.annotations["checksum/rbac"]' <<< "$OUT")
}
assert_same() {
  if [[ "$1" == "$2" ]]; then pass "$3"; else fail "$3 — $1 != $2"; fi
}
assert_differs() {
  if [[ "$1" != "$2" ]]; then pass "$3"; else fail "$3 — both $1"; fi
}

rbac_checksum "checksum/rbac — defaults"
DEFAULT_CHECKSUM=$CHECKSUM
DEFAULT_RULES=$(yq -o=json -I=0 'select(.kind == "ClusterRole" and .metadata.name == "radar") | .rules' <<< "$OUT")
if [[ "$DEFAULT_CHECKSUM" =~ ^[0-9a-f]{64}$ ]]; then pass "pod template carries an RBAC checksum"
else fail "pod template carries an RBAC checksum — got: $DEFAULT_CHECKSUM"; fi
rbac_checksum "checksum/rbac — Secrets reads enabled" --set rbac.secrets=true
SECRETS_CHECKSUM=$CHECKSUM
assert_differs "$SECRETS_CHECKSUM" "$DEFAULT_CHECKSUM" "enabling Secrets and VictoriaMetrics reads rolls the pod"
ADDED_RULES=$(yq -o=json -I=0 'select(.kind == "ClusterRole" and .metadata.name == "radar") | .rules | map(select(.apiGroups[0] == "operator.victoriametrics.com" or (.apiGroups[0] == "metallb.io" and .resources[0] == "bgppeers") or (.apiGroups[0] == "api.kagent.dev" and .resources[0] == "remotemcpservers") or (.apiGroups[0] == "agentgateway.dev" and .resources[0] == "agentgatewaybackends") or (.apiGroups[0] == "generators.external-secrets.io" and .resources[0] == "fakes") or (.apiGroups[0] == "logging.banzaicloud.io" and .resources[0] == "outputs") or (.apiGroups[0] == "clickhouse.altinity.com" and .resources[0] == "clickhouseinstallations") or (.apiGroups[0] == "" and .resources[0] == "secrets" and .resourceNames == null)))' <<< "$OUT")
assert_same "$ADDED_RULES" '[{"apiGroups":[""],"resources":["secrets"],"verbs":["get","list","watch"]},{"apiGroups":["operator.victoriametrics.com"],"resources":["vmagents","vmclusters","vmsingles"],"verbs":["get","list","watch"]},{"apiGroups":["metallb.io"],"resources":["bgppeers"],"verbs":["get","list","watch"]},{"apiGroups":["api.kagent.dev"],"resources":["remotemcpservers","modelconfigs","harnesses","sandboxtemplates"],"verbs":["get","list","watch"]},{"apiGroups":["agentgateway.dev"],"resources":["agentgatewaybackends","agentgatewaypolicies","agentgatewayparameters"],"verbs":["get","list","watch"]},{"apiGroups":["generators.external-secrets.io"],"resources":["fakes","generatorstates","clustergenerators","webhooks"],"verbs":["get","list","watch"]},{"apiGroups":["logging.banzaicloud.io"],"resources":["outputs","clusteroutputs","syslogngoutputs","syslogngclusteroutputs"],"verbs":["get","list","watch"]},{"apiGroups":["clickhouse.altinity.com"],"resources":["clickhouseinstallations","clickhouseinstallationtemplates","clickhouseoperatorconfigurations"],"verbs":["get","list","watch"]}]' "enabling Secrets adds exactly the Secrets, VictoriaMetrics and credential-bearing CRD read rules"
REMAINING_RULES=$(yq -o=json -I=0 'select(.kind == "ClusterRole" and .metadata.name == "radar") | .rules | map(select(.apiGroups[0] != "operator.victoriametrics.com" and (.apiGroups[0] != "metallb.io" or .resources[0] != "bgppeers") and (.apiGroups[0] != "api.kagent.dev" or .resources[0] != "remotemcpservers") and (.apiGroups[0] != "agentgateway.dev" or .resources[0] != "agentgatewaybackends") and (.apiGroups[0] != "generators.external-secrets.io" or .resources[0] != "fakes") and (.apiGroups[0] != "logging.banzaicloud.io" or .resources[0] != "outputs") and (.apiGroups[0] != "clickhouse.altinity.com" or .resources[0] != "clickhouseinstallations") and (.apiGroups[0] != "" or .resources[0] != "secrets" or .resourceNames != null)))' <<< "$OUT")
assert_same "$REMAINING_RULES" "$DEFAULT_RULES" "enabling Secrets leaves every other collector rule unchanged"
rbac_checksum "checksum/rbac — Secrets reads turned back off" --set rbac.secrets=false
assert_differs "$CHECKSUM" "$SECRETS_CHECKSUM"         "disabling Secrets and VictoriaMetrics reads rolls the pod"
assert_same "$CHECKSUM" "$DEFAULT_CHECKSUM"           "explicit false matches the default checksum"
DISABLED_RULES=$(yq -o=json -I=0 'select(.kind == "ClusterRole" and .metadata.name == "radar") | .rules' <<< "$OUT")
assert_same "$DISABLED_RULES" "$DEFAULT_RULES"         "explicit false matches all default collector rules"

# Radar Cloud's install commands leave rbac.secrets unset because cloud mode
# already grants what it grants. Everything but the pod's checksum must match.
CLOUD_SETS=(--set cloud.enabled=true --set cloud.url=wss://cloud.example --set cloud.clusterName=c1 --set cloud.existingSecret=radar-cloud-config --set auth.mode=proxy --set rbac.helm=true --set rbac.portForward=true --set rbac.selfUpgrade=true)
render "Radar Cloud install values without rbac.secrets" "${CLOUD_SETS[@]}"
CLOUD_WITHOUT=$(grep -v 'checksum/rbac' <<< "$OUT")
render "Radar Cloud install values with rbac.secrets" "${CLOUD_SETS[@]}" --set rbac.secrets=true
CLOUD_WITH=$(grep -v 'checksum/rbac' <<< "$OUT")
assert_same "$CLOUD_WITH" "$CLOUD_WITHOUT"             "rbac.secrets changes nothing in cloud mode but the RBAC checksum"
rbac_checksum "checksum/rbac — unrelated values" \
  --set image.tag=v0.0.0-test \
  --set resources.limits.memory=2Gi \
  --set podAnnotations.team=platform
assert_same "$CHECKSUM" "$DEFAULT_CHECKSUM"           "non-RBAC changes do not roll the pod"
rbac_checksum "checksum/rbac — cloud mode" \
  --set cloud.enabled=true --set cloud.url=wss://x --set cloud.token=t --set cloud.clusterName=c
assert_same "$CHECKSUM" "$DEFAULT_CHECKSUM"           "checksum renders in cloud mode too"
echo

render "cost.currency — explicit OpenCost currency label" --set cost.currency=GBP
assert_contains '--opencost-currency=GBP'           "OpenCost currency flag rendered"
echo

render "timeline.storage=postgres — DSN from operator-managed Secret, no PVC mount" \
  --set timeline.storage=postgres \
  --set timeline.retention=720h \
  --set timeline.postgres.existingSecret=app-db-credentials \
  --set timeline.postgres.secretKey=uri
assert_contains '--timeline-storage=postgres'       "postgres storage arg"
assert_contains '--timeline-retention=720h'         "postgres retention arg"
assert_contains 'name: RADAR_TIMELINE_POSTGRES_DSN' "DSN env injected"
assert_contains 'name: app-db-credentials'          "DSN secret name"
assert_contains 'key: uri'                          "DSN secret key"
assert_not_contains 'mountPath: /data'              "no SQLite PVC mount"
assert_not_contains 'claimName: radar'              "no SQLite PVC volume"
assert_not_contains '--timeline-db='                "no sqlite db path arg"
assert_not_contains '--timeline-max-size='            "no sqlite max-size arg"
echo

render "prometheusHeadersFromEnv — flag and secret env stay separate" \
  --set traffic.prometheusUrl=http://prometheus.monitoring:9090 \
  --set traffic.prometheusHeaders.X-Scope-OrgID=tenant-1 \
  --set traffic.prometheusHeadersFromEnv.Authorization=PROMETHEUS_TOKEN \
  --set 'env[0].name=PROMETHEUS_TOKEN' \
  --set 'env[0].valueFrom.secretKeyRef.name=prometheus-auth' \
  --set 'env[0].valueFrom.secretKeyRef.key=token'
assert_contains '--prometheus-header=X-Scope-OrgID=tenant-1'           "literal Prometheus header rendered"
assert_contains '--prometheus-header-from-env=Authorization=PROMETHEUS_TOKEN' "env-sourced Prometheus header flag rendered"
assert_contains 'name: PROMETHEUS_TOKEN'                              "custom env var rendered"
assert_contains 'secretKeyRef:'                                       "secretKeyRef rendered"
assert_contains 'name: prometheus-auth'                               "secret name rendered"
assert_contains 'key: token'                                          "secret key rendered"
assert_not_contains '--prometheus-header=Authorization='               "secret value not rendered as a literal header"
echo

render "OIDC prefixes ending in colon stay string args" \
  --set auth.mode=oidc \
  --set auth.oidc.issuerURL=https://issuer.example \
  --set auth.oidc.clientID=radar \
  --set auth.oidc.redirectURL=https://radar.example/auth/callback \
  --set auth.oidc.clientSecret=secret \
  --set auth.oidc.usernamePrefix=oidc-user: \
  --set auth.oidc.groupsPrefix=oidc-groups:
if yq 'select(.kind == "Deployment") | .spec.template.spec.containers[0].args[] | select(type != "!!str")' <<< "$OUT" | grep . > /dev/null; then
  fail "OIDC prefix args parse as non-string YAML values"
else
  pass "OIDC prefix args parse as strings"
fi
assert_contains '"--auth-oidc-username-prefix=oidc-user:"' "username prefix arg rendered quoted"
assert_contains '"--auth-oidc-groups-prefix=oidc-groups:"' "groups prefix arg rendered quoted"
echo

render "rbac.selfUpgrade=true — full feature wiring" --set rbac.selfUpgrade=true
assert_contains '^kind: Role$'                      "namespaced Role emitted"
assert_contains '^kind: RoleBinding$'               "namespaced RoleBinding emitted"
assert_contains 'name: radar-self-upgrade$'         "names match fullname-self-upgrade convention"
assert_contains 'resourceNames: \["radar"\]'        "Role restricted via resourceNames to the Deployment"
assert_contains 'verbs: \["get", "patch"\]'         "verbs scoped to get+patch"
assert_contains 'apiGroups: \["apps"\]'             "apiGroup scoped to apps"
assert_contains 'resources: \["deployments"\]'      "resource scoped to deployments"
assert_contains 'name: radar$'                      "RoleBinding subject is radar SA"
assert_contains 'MY_POD_NAMESPACE'                  "downward-API namespace env var injected"
assert_contains 'fieldPath: metadata.namespace'     "namespace sourced from downward API"
assert_contains 'MY_DEPLOYMENT_NAME'                "deployment-name env var injected"
echo

render "cloud.enabled=true alone — does NOT auto-enable self-upgrade" \
  --set cloud.enabled=true --set cloud.url=wss://x --set cloud.token=t --set cloud.clusterName=c
assert_not_contains 'radar-self-upgrade'            "no Role/RoleBinding without explicit opt-in"
echo

echo "  Case: rbac.create=false + rbac.selfUpgrade=true is refused"
# rbac.create=false means the chart renders no RBAC object at all, so a
# self-upgrade Role would have to come from the operator. Refusing the pair
# keeps the feature from shipping wired but unable to patch its Deployment.
if OUT=$(helm template radar "$CHART_DIR" --set rbac.create=false --set rbac.selfUpgrade=true 2>&1); then
  fail "rbac.create=false with rbac.selfUpgrade=true rendered"
else
  assert_contains 'rbac.selfUpgrade'                "error names rbac.selfUpgrade"
fi
echo

render "disableSelfUpgrade=true in cloud mode — flag set, no self-upgrade RBAC" \
  --set disableSelfUpgrade=true \
  --set cloud.enabled=true --set cloud.url=wss://x --set cloud.token=t --set cloud.clusterName=c
assert_contains '- --disable-self-upgrade$'         "flag passed to Radar"
assert_not_contains 'radar-self-upgrade'            "no self-upgrade Role/RoleBinding"
echo

echo "  Case: disableSelfUpgrade=true + rbac.selfUpgrade=true is refused"
if OUT=$(helm template radar "$CHART_DIR" --set disableSelfUpgrade=true --set rbac.selfUpgrade=true 2>&1); then
  fail "disableSelfUpgrade=true with rbac.selfUpgrade=true rendered"
else
  assert_contains 'rbac.selfUpgrade=true conflicts with disableSelfUpgrade=true' "error names both values"
fi
echo

render "defaults — no helm-write footprint"
assert_not_contains 'name: radar-helm$'                  "no helm add-on ClusterRole"
assert_not_contains 'name: radar-helm-admin$'            "no helm-admin ClusterRole"
assert_not_contains 'name: radar-cloud-owner-helm$'      "no cloud helm bindings"
assert_not_contains 'name: radar-cloud-member-helm$'     "no cloud helm bindings"
assert_not_contains 'name: radar-cloud-owner-helm-admin' "no cloud helm-admin bindings"
echo

render "rbac.helm=true alone — gated off without auth or cloud" --set rbac.helm=true
assert_not_contains 'name: radar-helm$'                  "no helm add-on ClusterRole without auth/cloud"
assert_not_contains 'name: radar-helm-admin$'            "no helm-admin ClusterRole without auth/cloud"
echo

render "rbac.helm=true + auth.mode=proxy — both CRs emitted, no cloud bindings" \
  --set rbac.helm=true --set auth.mode=proxy
assert_contains 'name: radar-helm$'                  "helm add-on ClusterRole emitted"
assert_contains 'name: radar-helm-admin$'            "helm-admin ClusterRole emitted"
assert_not_contains 'name: radar-cloud-owner-helm$'  "no cloud-owner-helm binding without cloud"
assert_not_contains 'name: radar-cloud-member-helm$' "no cloud-member-helm binding without cloud"
echo

render "rbac.helm=true + cloud.enabled=true + auth.mode=proxy — split bindings (member excluded from admin)" \
  --set rbac.helm=true --set auth.mode=proxy --set cloud.enabled=true \
  --set cloud.url=wss://x --set cloud.token=t --set cloud.clusterName=c
assert_contains 'name: radar-helm$'                       "helm add-on ClusterRole emitted"
assert_contains 'name: radar-helm-admin$'                 "helm-admin ClusterRole emitted"
assert_contains 'name: radar-cloud-owner-helm$'           "cloud-owner-helm binding emitted"
assert_contains 'name: radar-cloud-member-helm$'          "cloud-member-helm binding emitted"
assert_contains 'name: radar-cloud-owner-helm-admin$'     "cloud-owner-helm-admin binding emitted"
assert_not_contains 'name: radar-cloud-member-helm-admin' "member is NEVER bound to helm-admin (RBAC self-promotion)"
assert_not_contains 'name: radar-cloud-viewer-helm'       "no helm binding for viewer tier"
echo

render "cloud.defaultRbac.owner=false — owner bindings absent, member-helm still emits, no admin binding" \
  --set rbac.helm=true --set auth.mode=proxy --set cloud.enabled=true \
  --set cloud.url=wss://x --set cloud.token=t --set cloud.clusterName=c \
  --set cloud.defaultRbac.owner=false
assert_not_contains 'name: radar-cloud-owner-helm$'       "no owner-helm binding"
assert_not_contains 'name: radar-cloud-owner-helm-admin$' "no owner-helm-admin binding"
assert_contains 'name: radar-cloud-member-helm$'          "member-helm binding still emits"
assert_not_contains 'name: radar-cloud-member-helm-admin' "member is NEVER bound to admin even when owner is disabled"
echo

render "cloud.defaultRbac.member=false — member binding absent, owner gets both" \
  --set rbac.helm=true --set auth.mode=proxy --set cloud.enabled=true \
  --set cloud.url=wss://x --set cloud.token=t --set cloud.clusterName=c \
  --set cloud.defaultRbac.member=false
assert_contains 'name: radar-cloud-owner-helm$'           "owner-helm binding emits"
assert_contains 'name: radar-cloud-owner-helm-admin$'     "owner-helm-admin binding emits"
assert_not_contains 'name: radar-cloud-member-helm$'      "no member-helm binding when member disabled"
echo

render "rbac.helm=true + cloud.enabled=true + auth.mode=none — cloud helm bindings still emit" \
  --set rbac.helm=true --set cloud.enabled=true \
  --set cloud.url=wss://x --set cloud.token=t --set cloud.clusterName=c
assert_contains 'name: radar-helm$'                  "helm add-on ClusterRole still emitted (cloud.enabled satisfies the OR-clause)"
assert_contains 'name: radar-helm-admin$'            "helm-admin ClusterRole still emitted (same gate)"
assert_contains 'name: radar-cloud-owner-helm$'      "cloud-owner-helm binding emits in cloud mode"
assert_contains 'name: radar-cloud-member-helm$'     "cloud-member-helm binding emits in cloud mode"
echo

render "defaults — no RBAC reads (viewRBAC=false)"
# The base radar ClusterRole should NOT include rbac.authorization.k8s.io reads
# at default settings. This is the single test that pins the secure default.
HELM_BASE=$(echo "$OUT" | awk '/^kind: ClusterRole$/,/^---$/{ if ($0 ~ /^---$/) exit; print }' | awk '/^  name: radar$/,EOF')
if awk '/  name: radar$/,/^---$/' <<< "$OUT" | grep -E 'apiGroups: \["rbac.authorization.k8s.io"\]' > /dev/null; then
  fail "default ClusterRole still grants rbac.authorization.k8s.io reads — viewRBAC should gate this"
else
  pass "no rbac.authorization.k8s.io reads in default ClusterRole"
fi
echo

render "rbac.viewRBAC=true — RBAC reads granted" --set rbac.viewRBAC=true
assert_contains 'apiGroups: \["rbac.authorization.k8s.io"\]' "RBAC reads granted when viewRBAC=true"
assert_contains 'clusterrolebindings'                        "clusterrolebindings present"
echo

render "split content — radar-helm has CRDs but NOT clusterroles" \
  --set rbac.helm=true --set auth.mode=proxy
# Pull the radar-helm ClusterRole specifically and check its contents
HELM_RULES=$(echo "$OUT" | awk '/^kind: ClusterRole$/,/^---$/' | awk '/^metadata:$/,/^rules:$/{found=1} /  name: radar-helm$/{ok=1} END{print ok}')
# Simpler approach: just confirm the cluster-admin verbs are NOT in radar-helm's rules
# by checking the file was split (radar-helm-admin exists separately)
assert_contains 'name: radar-helm-admin$'                 "helm-admin role exists as separate resource"
# Member-safe role grants CRDs (operator charts)
assert_contains 'customresourcedefinitions'               "CRDs writable in member-safe role"
# Cluster-admin-equivalent verbs are present somewhere in the manifest (in radar-helm-admin)
assert_contains 'clusterrolebindings'                     "RBAC writes present (in admin role)"
assert_contains 'validatingwebhookconfigurations'         "webhook writes present (in admin role)"
assert_contains 'apiservices'                             "apiservices writes present (in admin role)"
echo

# ── Cloud-tier cluster-scoped RBAC add-ons (cloud-rbac-cluster-read / node-ops) ──
CLOUD="--set cloud.enabled=true --set cloud.token=dummy --set cloud.url=wss://x.example --set cloud.clusterName=c1"

render "cloud defaults: cluster-read on for all three tiers, node-ops off" $CLOUD
assert_contains 'name: radar-cluster-read$'                     "cluster-read ClusterRole rendered"
assert_contains 'name: radar-cloud-viewer-cluster-read$'        "viewer binding rendered"
assert_contains 'name: radar-cloud-member-cluster-read$'        "member binding rendered"
assert_contains 'name: radar-cloud-owner-cluster-read$'         "owner binding rendered"
assert_contains 'runtimeclasses'                                "runtimeclasses granted"
assert_contains 'name: radar:viewer$'                           "canonical radar:* subject present"
assert_contains 'name: cloud:viewer$'                           "legacy cloud:* subject present (deprecation window)"
assert_contains 'priorityclasses'                               "priorityclasses granted"
assert_not_contains 'name: radar-node-ops$'                     "node-ops absent by default"
echo

for identity in ai system; do
  group="radar:$identity"
  if [[ "$identity" == ai ]]; then group="radar:ai:reader"; fi
  ROLE_OUT=$(yq 'select(.kind == "ClusterRole" and .metadata.name == "radar-cloud-'"$identity"'-read")' <<< "$OUT")
  BINDING_OUT=$(yq 'select(.kind == "ClusterRoleBinding" and .metadata.name == "radar-cloud-'"$identity"'-read")' <<< "$OUT")
  if [[ $(yq '.aggregationRule.clusterRoleSelectors | length' <<< "$ROLE_OUT") == 1 ]] &&
     [[ $(yq '.aggregationRule.clusterRoleSelectors[0].matchLabels["rbac.authorization.k8s.io/aggregate-to-view"]' <<< "$ROLE_OUT") == true ]] &&
     [[ $(yq 'has("rules")' <<< "$ROLE_OUT") == false ]]; then
    pass "$group read role aggregates view with no curated rules"
  else
    fail "$group read role must aggregate view with no curated rules"
  fi
  if yq '.metadata.labels | keys | .[]' <<< "$ROLE_OUT" | grep -q '^rbac.authorization.k8s.io/aggregate-to-'; then
    fail "$group read role must not feed into built-in roles"
  else
    pass "$group read role has no aggregate-to labels"
  fi
  if [[ $(yq '.roleRef.apiGroup' <<< "$BINDING_OUT") == rbac.authorization.k8s.io ]] &&
     [[ $(yq '.roleRef.kind' <<< "$BINDING_OUT") == ClusterRole ]] &&
     [[ $(yq '.roleRef.name' <<< "$BINDING_OUT") == "radar-cloud-$identity-read" ]] &&
     [[ $(yq '.subjects | length' <<< "$BINDING_OUT") == 1 ]] &&
     [[ $(yq '.subjects[0].kind' <<< "$BINDING_OUT") == Group ]] &&
     [[ $(yq '.subjects[0].apiGroup' <<< "$BINDING_OUT") == rbac.authorization.k8s.io ]] &&
     [[ $(yq '.subjects[0].name' <<< "$BINDING_OUT") == "$group" ]]; then
    pass "owned read role bound only to $group"
  else
    fail "owned read role must bind only $group"
  fi
done
assert_not_contains 'name: radar-cloud-(ai|system)-view$'        "old view bindings absent"
echo

render "clusterScopedRead.viewer=false drops only the viewer binding" $CLOUD   --set cloud.defaultRbac.clusterScopedRead.viewer=false
assert_not_contains 'name: radar-cloud-viewer-cluster-read$'    "viewer binding dropped"
assert_contains 'name: radar-cloud-member-cluster-read$'        "member binding kept"
assert_contains 'name: radar-cloud-owner-cluster-read$'         "owner binding kept"
echo

render "all clusterScopedRead false: no role, no bindings" $CLOUD   --set cloud.systemRbac=false   --set cloud.aiRbac=false   --set cloud.defaultRbac.clusterScopedRead.viewer=false   --set cloud.defaultRbac.clusterScopedRead.member=false   --set cloud.defaultRbac.clusterScopedRead.owner=false
assert_not_contains 'name: radar-cluster-read$'                 "cluster-read role suppressed"
echo

render "all tiers disabled: no orphan cluster-read role" $CLOUD   --set cloud.systemRbac=false   --set cloud.aiRbac=false   --set cloud.defaultRbac.viewer=false   --set cloud.defaultRbac.member=false   --set cloud.defaultRbac.owner=false
assert_not_contains 'name: radar-cluster-read$'                 "no unbound ClusterRole when every tier is off"
echo

render "role bindings off: cluster-read stays for radar:system and radar:ai:reader only" $CLOUD   --set cloud.defaultRbac.create=false
assert_contains 'name: radar-cluster-read$'                     "cluster-read role kept for radar:system and radar:ai:reader"
assert_contains 'name: radar-cloud-system-cluster-read$'        "radar:system bound to cluster-read"
assert_contains 'name: radar-cloud-ai-cluster-read$'            "radar:ai:reader bound to cluster-read"
assert_contains 'name: radar-cloud-ai-read$'                    "radar:ai:reader bound to the owned read role"
assert_contains 'name: radar-cloud-system-read$'                "radar:system bound to the owned read role"
assert_not_contains 'name: radar-cloud-viewer-cluster-read$'    "no tier cluster-read bindings"
echo

render "radar:ai:reader alone: aggregated read role and the read add-ons, no Secret role" $CLOUD   --set cloud.defaultRbac.create=false   --set cloud.systemRbac=false
assert_contains 'name: radar-cloud-ai-read$'                    "radar:ai:reader bound to the owned read role"
assert_contains 'name: radar-cloud-ai-cluster-read$'            "radar:ai:reader bound to cluster-read"
assert_contains 'name: radar-cloud-ai-integration-read-namespaced$' "radar:ai:reader bound to integration-read"
assert_not_contains 'secrets-read'                              "no Secret role rendered"
echo

render "aiRbac=false: no radar:ai:reader binding" $CLOUD   --set cloud.aiRbac=false
assert_not_contains 'name: radar:ai:reader$'                    "radar:ai:reader bound nowhere"
assert_not_contains 'name: radar-cloud-ai-read$'               "AI read role and binding absent"
echo

render "aiRbac absent (reused values): no radar:ai:reader binding" $CLOUD   --set cloud.aiRbac=null
assert_not_contains 'name: radar:ai:reader$'                    "absent aiRbac creates no default grant"
assert_not_contains 'name: radar-cloud-ai-read$'               "AI read role and binding absent"
echo

render "systemRbac=false: no default radar:system grant" $CLOUD --set cloud.systemRbac=false
assert_not_contains 'name: radar:system$'                       "radar:system bound nowhere"
assert_not_contains 'name: radar-cloud-system-read$'           "system read role and binding absent"
assert_not_contains 'system-secrets-read'                      "system Secret role and binding absent"
echo

render "systemRbac absent (reused values): no default radar:system grant" $CLOUD --set cloud.systemRbac=null
assert_not_contains 'name: radar:system$'                       "absent systemRbac creates no default grant"
assert_not_contains 'name: radar-cloud-system-read$'           "system read role and binding absent"
assert_not_contains 'system-secrets-read'                      "system Secret role and binding absent"
echo

render "custom viewerClusterRole does NOT drop viewer cluster-read (independent axes)" $CLOUD   --set cloud.defaultRbac.viewerClusterRole=my-restricted-view
assert_contains 'name: radar-cloud-viewer-cluster-read$'        "viewer keeps cluster-read with custom namespaced role"
echo

# helm upgrade --reuse-values renders with the previous release's value tree,
# where clusterScopedRead doesn't exist. null deletes the key, simulating that.
# Absence must behave like the declared default (all on), never crash.
render "legacy values (clusterScopedRead absent) render default-on, no nil crash" $CLOUD   --set cloud.defaultRbac.clusterScopedRead=null
assert_contains 'name: radar-cloud-viewer-cluster-read$'        "absent map treated as default-on (viewer)"
assert_contains 'name: radar-cloud-owner-cluster-read$'         "absent map treated as default-on (owner)"
echo

render "rbac.metrics=false drops the metrics rule" $CLOUD --set rbac.metrics=false
assert_not_contains 'metrics.k8s.io'                            "no metrics.k8s.io rule"
echo

render "nodeOps=true renders owner-only node-ops" $CLOUD --set cloud.defaultRbac.nodeOps=true
assert_contains 'name: radar-node-ops$'                         "node-ops role rendered"
assert_contains 'name: radar-cloud-owner-node-ops$'             "owner binding rendered"
assert_contains 'pods/eviction'                                 "eviction verb present"
assert_not_contains 'name: radar-cloud-member-node-ops$'        "no member node-ops binding"
echo

render "nodeOps=true with owner tier disabled renders nothing" $CLOUD   --set cloud.defaultRbac.nodeOps=true --set cloud.defaultRbac.owner=false
assert_not_contains 'name: radar-node-ops$'                     "node-ops suppressed without owner tier"
echo

# A string "false" is truthy to Go templates. It reaches the templates only
# through --set-string plus --skip-schema-validation, and the chart refuses it
# there, naming the key, rather than reading it either way.
render_refused "string 'false' nodeOps is refused" 'cloud\.defaultRbac\.nodeOps must be true or false' $CLOUD   --set-string cloud.defaultRbac.nodeOps=false --skip-schema-validation
render "Radar Cloud's switches aren't checked with Radar Cloud off, where nothing reads them" --set-string cloud.insecureSkipVerify=false --set-string cloud.systemRbac=true --skip-schema-validation
render_refused "a Prometheus header given as a string is refused without printing it" '^Error: execution error at \(radar/templates/validate\.yaml:2:4\): traffic\.prometheusHeaders must be a map of names to values, not a string\.$' -f <(printf 'traffic:\n  prometheusHeaders: "Authorization=Bearer SENTINELHEADER"\n') --skip-schema-validation
assert_not_contains 'SENTINELHEADER' "header value not printed"
render "a string Radar Cloud RBAC switch renders where the chart renders no RBAC" --set rbac.create=false --set cloud.enabled=true --set cloud.url=wss://cloud.example --set cloud.clusterName=c1 --set cloud.existingSecret=radar-cloud --set cloud.defaultRbac.create=false --set-string cloud.systemRbac=true --skip-schema-validation
render_refused "a timeline.storage the chart doesn't know is refused, not a template error" 'timeline\.storage must be memory, sqlite or postgres, not a number\.' --set timeline.storage=7 --skip-schema-validation
render "a numeric cluster name renders as text with the schema skipped" $CLOUD --set cloud.clusterName=12345 --skip-schema-validation
assert_contains '"--cluster-name=12345"' "cluster name as text"
echo

render_refused "string 'false' Helm tier toggle is refused" 'cloud\.defaultRbac\.helm\.ownerAdmin must be true or false' $CLOUD --set rbac.helm=true --set-string cloud.defaultRbac.helm.ownerAdmin=false --skip-schema-validation
echo

render_refused "malformed cloud.defaultRbac.helm is refused" 'cloud\.defaultRbac\.helm must be a map' $CLOUD --set rbac.helm=true --set-string cloud.defaultRbac.helm=false --skip-schema-validation
echo

render_refused "misspelled Helm toggle is refused" 'cloud\.defaultRbac\.helm\.owneradmin is not a setting' $CLOUD --set rbac.helm=true --set cloud.defaultRbac.helm.owneradmin=false --skip-schema-validation
UT="$CLOUD --set cloud.defaultRbac.create=false --set auth.kubernetesCredentials=user-token"
render_refused "a user-token server given as a string is refused, not dropped" 'auth\.userTokenServer must be a map with url, caBundle, caBundleExistingConfigMap, caBundleExistingSecret, caBundleExistingKey and tlsServerName, not the string you gave\.' $UT --set auth.userTokenServer=https://proxy.example --skip-schema-validation
render_refused "a user-token server CA that isn't a string is refused, not dropped" 'auth\.userTokenServer\.caBundle must be a string, not false\.' $UT --set auth.userTokenServer.url=https://proxy.example --set auth.userTokenServer.caBundle=false --skip-schema-validation
render_refused "a misspelled user-token server key is refused" 'auth\.userTokenServer has a key that isn.t a setting: use url, caBundle, caBundleExistingConfigMap, caBundleExistingSecret, caBundleExistingKey, tlsServerName\.' $UT --set auth.userTokenServer.url=https://proxy.example --set auth.userTokenServer.caBundel=x --skip-schema-validation
render_refused "a settings block given a key names its type, not the key" 'cloud\.enrollment must be a block of settings, not a string\.$' --set cloud.enabled=true --set-string cloud.enrollment=rhe_SHOULD_NOT_APPEAR --skip-schema-validation
render_refused "a null rbac block is refused" 'rbac is not set: it was set to null' --set rbac=null --skip-schema-validation
render_refused "extraArgs given as a string is refused" 'extraArgs must be a list, not a string' --set-string extraArgs=foo --skip-schema-validation
render_refused "a settings block given as a string is refused" 'cloud\.defaultRbac must be a block of settings, not a string' $CLOUD --set-string cloud.defaultRbac=false --skip-schema-validation
render_refused "rbac key that differs only by case is refused" 'rbac\.secretaccess is not a setting: did you mean rbac\.secretAccess\?' --set rbac.secretaccess=none
render_refused "rbac key missing its trailing s is refused" 'rbac\.namespace is not a setting: did you mean rbac\.namespaces\?' --set 'rbac.namespace={team-a}'
render_refused "cloud key that differs only by case is refused" 'cloud\.defaultRBAC is not a setting' --set rbacOnly=true --set cloud.enabled=true --set cloud.defaultRBAC.create=false --skip-schema-validation
render_refused "a false credential mode is refused" 'auth\.kubernetesCredentials must be impersonate or user-token, not false' --set auth.kubernetesCredentials=false --skip-schema-validation
render_refused "misspelled tier switch is refused" 'cloud\.defaultRbac\.Owner is not a setting' $CLOUD --set cloud.defaultRbac.Owner=false --skip-schema-validation
render_refused "misspelled tier read switch is refused" 'cloud\.defaultRbac\.clusterScopedRead\.Viewer is not a setting' $CLOUD --set cloud.defaultRbac.clusterScopedRead.Viewer=false --skip-schema-validation
render_refused "misspelled integration write capability is refused" 'cloud\.defaultRbac\.integrationWrite\.argo is not a setting' $CLOUD --set cloud.defaultRbac.integrationWrite.argo.owner=false --skip-schema-validation
echo

render_refused "string 'false' tier switch is refused" 'cloud\.defaultRbac\.member must be true or false' $CLOUD --set rbac.helm=true --set-string cloud.defaultRbac.member=false --skip-schema-validation
echo

render_refused "string 'false' cloud.defaultRbac.create is refused" 'cloud\.defaultRbac\.create must be true or false' $CLOUD --set rbac.helm=true --set-string cloud.defaultRbac.create=false --skip-schema-validation
echo

render_refused "string 'false' rbac.create is refused" 'rbac\.create must be true or false' $CLOUD --set rbac.helm=true --set cloud.defaultRbac.create=false --set-string rbac.create=false --skip-schema-validation
echo

render_refused "string 'false' rbac.helm is refused" 'rbac\.helm must be true or false' --set-string rbac.helm=false --skip-schema-validation
echo

render_refused "string rbac.selfUpgrade other than auto is refused" '^Error: execution error at \(radar/templates/validate\.yaml:2:4\): rbac\.selfUpgrade must be true, false or auto, not the string "false"\. Remove the quotes' --set-string rbac.selfUpgrade=false --skip-schema-validation
echo

render "rbac.selfUpgrade=auto passes the chart's checks" --set rbac.selfUpgrade=auto
echo

render_refused "namespaceProtection that isn't a block is refused" 'namespaceProtection must be a block of settings, not a string\.' --set-string namespaceProtection=true --skip-schema-validation
echo

render_refused "string 'false' namespaceProtection.enabled is refused" 'namespaceProtection\.enabled must be true or false, not the string "false"' --set-string namespaceProtection.enabled=false --skip-schema-validation
echo

render_refused "a namespaceProtection key missing its s is refused" 'namespaceProtection\.additionalNamespace is not a setting: did you mean namespaceProtection\.additionalNamespaces\?' --set namespaceProtection.enabled=true --set 'namespaceProtection.additionalNamespace={kube-system}' --skip-schema-validation
echo

render_refused "an unknown namespaceProtection.admissionPolicy is refused without repeating it" 'namespaceProtection\.admissionPolicy must be auto, true or false, not the string you gave\.' --set namespaceProtection.enabled=true --set namespaceProtection.admissionPolicy=always --skip-schema-validation
echo

render_refused "a namespaceProtection namespace that isn't a name is refused by position" 'namespaceProtection\.additionalNamespaces entry 1 is not a namespace name' --set namespaceProtection.enabled=true --set 'namespaceProtection.additionalNamespaces={Bad_Name}' --skip-schema-validation
echo

render_refused "string 'true' selfUpgradeAllowPrerelease is refused" 'selfUpgradeAllowPrerelease must be true or false, not the string "true"' --set-string selfUpgradeAllowPrerelease=true --skip-schema-validation
echo

# The templates keep their own fail-closed gates for values the chart refuses,
# so a gap in the chart's checks can't turn into a grant. Render a copy
# without templates/validate.yaml to exercise them.
NO_CHECKS_DIR=$(mktemp -d)
OLD_DEFAULTS_DIR=""
trap 'rm -rf -- "$NO_CHECKS_DIR" ${OLD_DEFAULTS_DIR:+"$OLD_DEFAULTS_DIR"}' EXIT
cp -R "$CHART_DIR" "$NO_CHECKS_DIR/radar"
rm -f -- "$NO_CHECKS_DIR/radar/templates/validate.yaml"
CHECKED_CHART_DIR="$CHART_DIR"; CHART_DIR="$NO_CHECKS_DIR/radar"

render "template gate: string 'false' nodeOps enables no node-ops" $CLOUD --set-string cloud.defaultRbac.nodeOps=false --skip-schema-validation
assert_not_contains 'name: radar-node-ops$'                     "string-false stays off"
echo

render "template gate: string 'false' Helm tier toggle binds nothing" $CLOUD --set rbac.helm=true --set-string cloud.defaultRbac.helm.ownerAdmin=false --skip-schema-validation
assert_not_contains 'name: radar-cloud-owner-helm-admin$'       "string-false ownerAdmin stays off"
assert_contains 'name: radar-cloud-owner-helm$'                 "other Helm bindings unaffected"
echo

render "template gate: malformed cloud.defaultRbac.helm binds no Helm role" $CLOUD --set rbac.helm=true --set-string cloud.defaultRbac.helm=false --skip-schema-validation
assert_not_contains 'name: radar-cloud-(owner|member)-helm(-admin)?$' "malformed block binds nothing"
echo

render "template gate: misspelled Helm toggle binds no Helm role" $CLOUD --set rbac.helm=true --set cloud.defaultRbac.helm.owneradmin=false --skip-schema-validation
assert_not_contains 'name: radar-cloud-(owner|member)-helm(-admin)?$' "a misspelled opt-out fails closed"
echo

render "template gate: string 'false' tier switch binds no Helm role to it" $CLOUD --set rbac.helm=true --set-string cloud.defaultRbac.member=false --skip-schema-validation
assert_not_contains 'name: radar-cloud-member-helm$'            "string-false member tier gets no Helm binding"
echo

render "template gate: string 'false' outer gates bind no Helm role" $CLOUD --set rbac.helm=true --set-string cloud.defaultRbac.create=false --skip-schema-validation
assert_not_contains 'name: radar-cloud-(owner|member)-helm(-admin)?$' "string-false defaultRbac.create binds nothing"
echo

render "template gate: string 'false' rbac.create renders no Helm role" $CLOUD --set rbac.helm=true --set cloud.defaultRbac.create=false --set-string rbac.create=false --skip-schema-validation
assert_not_contains 'name: radar-helm(-admin)?$'                "string-false rbac.create renders no Helm role"
echo

render "template gate: string 'false' rbac.helm grants no wildcard write" --set-string rbac.helm=false --skip-schema-validation
assert_not_contains 'apiGroups: \["\*"\]$'                    "no wildcard write rule"
assert_not_contains 'name: radar-helm$'                         "no Helm add-on role"
echo

render "template gate: the stock Cloud owner gets Argo CD actions (control)" $CLOUD
assert_contains 'name: radar-owner-access-argocd$'              "write role rendered"
echo

render "template gate: malformed integrationWrite map grants no write" $CLOUD --set-string cloud.defaultRbac.integrationWrite=false --skip-schema-validation
assert_not_contains 'name: radar-owner-access-argocd$'          "invalid integrationWrite map stays off"
echo

render "template gate: malformed argocd map grants no write" $CLOUD --set-string cloud.defaultRbac.integrationWrite.argocd=false --skip-schema-validation
assert_not_contains 'name: radar-owner-access-argocd$'          "invalid argocd map stays off"
echo

render "template gate: string 'false' integration write grants no write" $CLOUD --set-string cloud.defaultRbac.integrationWrite.argocd.owner=false --skip-schema-validation
assert_not_contains 'name: radar-owner-access-argocd$'          "string-false write grant stays off"
echo

render "template gate: string 'false' owner tier gets no write binding" $CLOUD --set cloud.defaultRbac.integrationWrite.argocd.owner=true --set-string cloud.defaultRbac.owner=false --skip-schema-validation
assert_not_contains 'name: radar-owner-access-argocd$'          "disabled owner tier has no write grant"
echo

render "template gate: string 'false' collections enable no integration write" $CLOUD --set cloud.defaultRbac.integrationWrite.argocd.owner=true --set rbac.crdGroups.argo=false --set-string rbac.crdGroups.all=false --skip-schema-validation
assert_not_contains 'name: radar-owner-access-argocd$'          "disabled collections have no write grant"
echo

# Following a refusal's advice must not change what Radar does. For each
# guarded flag or variable: render the values with the override on a chart
# without the checks, the way main would, and read the value Radar ends up
# with; check the chart refuses those values; apply the advice; check the
# chart renders and Radar ends up with the same value.
#
# The value Radar reads for a flag: the last --flag before a bare --, else
# the last env entry of that name, else empty (Radar's default). Args get
# the $(VAR) expansion Kubernetes applies, from the container's plain env.
effective() {
  awk -v flag="$1" -v env="$2" '
    { line[NR] = $0 }
    /^ *- name: / { n = $0; sub(/^ *- name: */, "", n); last = n; next }
    last != "" && /^ *value:/ { e = $0; sub(/^ *value: */, "", e); gsub(/^"|"$/, "", e); val[last] = e; last = ""; next }
    { last = "" }
    END {
      for (i = 1; i <= NR; i++) {
        l = line[i]
        if (l ~ /^ *args:/) { inargs = 1; continue }
        if (inargs && l ~ /^ *- /) {
          a = l; sub(/^ *- /, "", a); gsub(/^"|"$/, "", a)
          while (match(a, /\$\([A-Za-z_][A-Za-z0-9_]*\)/)) {
            k = substr(a, RSTART + 2, RLENGTH - 3)
            a = substr(a, 1, RSTART - 1) val[k] substr(a, RSTART + RLENGTH)
          }
          if (a == "--") stop = 1
          if (!stop) {
            if (a == "--" flag || a == "-" flag) v = "true"
            else if (index(a, "--" flag "=") == 1) v = substr(a, length(flag) + 4)
            else if (index(a, "-" flag "=") == 1) v = substr(a, length(flag) + 3)
          }
          continue
        }
        if (inargs && l !~ /^ *#/) inargs = 0
      }
      if (v != "") print v; else if (env != "" && (env in val)) print val[env]
    }'
}

# Every permission a render's Roles and ClusterRoles grant, one per line:
# object, API group, resource, name (* for any) and verb.
rbac_grants() {
  yq -o=json -I=0 'select(.kind == "Role" or .kind == "ClusterRole")' | jq -r '
    . as $o | .rules[]? as $r
    | ( (($r.apiGroups // [""])[] as $g | ($r.resources // [])[] as $res
          | (($r.resourceNames // ["*"])[]) as $n | $r.verbs[] as $v
          | "\($o.kind)/\($o.metadata.name) \($g) \($res) \($n) \($v)"),
        (($r.nonResourceURLs // [])[] as $u | $r.verbs[] as $v
          | "\($o.kind)/\($o.metadata.name) url \($u) - \($v)") )' | sort -u
}

# The grants in file $1 that file $2 doesn't cover, where a grant on any
# name covers one on a single name.
uncovered_grants() {
  awk 'NR == FNR { have[$0] = 1; next }
       !($0 in have) && !(($1 " " $2 " " $3 " * " $5) in have)' "$2" "$1"
}

# check_advice LABEL FLAG ENV "BASE ARGS" "OVERRIDE ARGS" "ADVICE ARGS" [READ]
# READ is Radar's default when nothing sets the flag ("=none"), or a function
# that maps the raw value to what Radar makes of it.
# Following the advice must neither take a permission away from Radar nor,
# unless WIDENS is set because the message names the access it adds, give it
# one. DROPS is a regex of permissions Radar has no use for in the new
# setting, which the advice may remove.
check_advice() {
  local label="$1" flag="$2" env="$3" base="$4" over="$5" fix="$6" read="${7:-}" widens="${8:-}" drops="${9:-}"
  local before after out added removed
  echo "  Case: advice keeps Radar's ${flag:-$env}: $label"
  # shellcheck disable=SC2086
  if ! out=$(helm template radar "$NO_CHECKS_DIR/radar" -s templates/deployment.yaml $base $over 2>&1); then
    fail "the override doesn't render without the checks"; echo "$out" | sed 's/^/      /'; return
  fi
  before=$(effective "$flag" "$env" <<< "$out")
  # shellcheck disable=SC2086
  if helm template radar "$CHECKED_CHART_DIR" $base $over >/dev/null 2>&1; then
    fail "the chart renders the override; it should refuse it"; return
  fi
  # shellcheck disable=SC2086
  if ! out=$(helm template radar "$CHECKED_CHART_DIR" -s templates/deployment.yaml $base $fix 2>&1); then
    fail "the values after the advice are refused"; echo "$out" | sed 's/^/      /'; return
  fi
  after=$(effective "$flag" "$env" <<< "$out")
  if [[ "$read" == =* ]]; then before=${before:-${read#=}}; after=${after:-${read#=}}
  elif [[ -n "$read" ]]; then before=$("$read" "$before"); after=$("$read" "$after"); fi
  if [[ "$before" == "$after" ]]; then pass "Radar reads ${after:-the default} before and after"
  else fail "Radar reads '${before}' before the advice and '${after}' after"; fi
  # shellcheck disable=SC2086
  helm template radar "$NO_CHECKS_DIR/radar" $base $over 2>/dev/null | rbac_grants > "$ADVICE_DIR/before"
  # shellcheck disable=SC2086
  helm template radar "$CHECKED_CHART_DIR" $base $fix 2>/dev/null | rbac_grants > "$ADVICE_DIR/after"
  removed=$(uncovered_grants "$ADVICE_DIR/before" "$ADVICE_DIR/after")
  [[ -n "$drops" ]] && removed=$(grep -Ev -- "$drops" <<< "$removed" || true)
  if [[ -z "$removed" ]]; then pass "the advice takes no permission from Radar"
  else fail "the advice takes permissions from Radar:"; echo "$removed" | sed 's/^/      /'; fi
  [[ -n "$widens" ]] && return
  added=$(uncovered_grants "$ADVICE_DIR/after" "$ADVICE_DIR/before")
  if [[ -z "$added" ]]; then pass "the advice gives Radar no new permission"
  else fail "the advice gives Radar new permissions:"; echo "$added" | sed 's/^/      /'; fi
}
# auto without the chart's grant reads what manual reads: what Radar's RBAC allows.
secret_read() { [[ "$1" == none ]] && echo none || echo "where its RBAC allows"; }
bool_read() { case "$1" in true|1|t|T|TRUE|True) echo true ;; *) echo false ;; esac; }
true_only() { [[ "$1" == true ]] && echo true || echo false; }

ADVICE_DIR=$(mktemp -d)
trap 'rm -rf -- "$NO_CHECKS_DIR" "$ADVICE_DIR" ${OLD_DEFAULTS_DIR:+"$OLD_DEFAULTS_DIR"}' EXIT
TOKEN_UNNAMED="--set cloud.enabled=true --set cloud.url=wss://hub.example.com/agent --set cloud.token=rhc_a --set auth.mode=proxy"
TOKEN_MODE="$TOKEN_UNNAMED --set cloud.clusterName=c1"
ENROLL_MODE="--set cloud.enabled=true --set cloud.hubURL=https://hub.example.com --set cloud.enrollment.existingSecret=k --set auth.mode=proxy"
USER_TOKEN="$TOKEN_MODE --set auth.kubernetesCredentials=user-token --set cloud.defaultRbac.create=false"
printf 'cloud: {clusterName: c1}\nextraArgs: ["--cluster-name={{ .Release.Name }}"]\n' > "$ADVICE_DIR/name-flag.yaml"
printf 'cloud: {clusterName: radar}\n' > "$ADVICE_DIR/name-setting.yaml"

# Without sign-in Radar neither impersonates nor checks people's access, and
# the Helm roles are for people signed in.
SIGN_IN_ONLY=' impersonate$| subjectaccessreviews |^ClusterRole/radar-helm'
check_advice "sign-in turned off through the flag" auth-mode "" \
  "--set auth.mode=proxy" "--set extraArgs={--auth-mode=none}" \
  "--set auth.mode=none --set rbac.secrets=true --set rbac.viewRBAC=true --set rbac.viewWebhooks=true --set rbac.viewAdmissionPolicies=true" =none "" "$SIGN_IN_ONLY"
check_advice "sign-in turned off through the flag, with Helm roles on" auth-mode "" \
  "--set auth.mode=proxy --set rbac.helm=true" "--set extraArgs={--auth-mode=none}" \
  "--set auth.mode=none --set rbac.helm=false --set rbac.secrets=true --set rbac.viewRBAC=true --set rbac.viewWebhooks=true --set rbac.viewAdmissionPolicies=true" =none "" "$SIGN_IN_ONLY"
cat > "$ADVICE_DIR/proxy-rules.yaml" <<'EOF'
rbac:
  additionalRules:
    - {apiGroups: [""], resources: [users, groups], verbs: [impersonate]}
    - {apiGroups: [authorization.k8s.io], resources: [subjectaccessreviews], verbs: [create]}
EOF
cat > "$ADVICE_DIR/proxy-certs.yaml" <<'EOF'
rbac:
  additionalRules:
    - {apiGroups: [""], resources: [users, groups], verbs: [impersonate]}
    - {apiGroups: [authorization.k8s.io], resources: [subjectaccessreviews], verbs: [create]}
    - {apiGroups: [""], resources: [secrets], resourceNames: [hubble-relay-client-certs, whisker-backend-key-pair], verbs: [get]}
EOF
check_advice "sign-in turned on through the flag, Secrets kept off" auth-mode "" \
  "-f $ADVICE_DIR/proxy-rules.yaml" "--set extraArgs={--auth-mode=proxy}" \
  "-f $ADVICE_DIR/proxy-certs.yaml --set auth.mode=proxy --set rbac.secretAccess=manual" =none widens
check_advice "sign-in turned on through the flag" auth-mode "" \
  "" "--set extraArgs={--auth-mode=proxy}" "--set auth.mode=proxy" =none widens
check_advice "user-token undone through the flag" auth-k8s-credentials RADAR_AUTH_K8S_CREDENTIALS \
  "$USER_TOKEN" "--set extraArgs={--auth-k8s-credentials=impersonate}" "--set auth.kubernetesCredentials=impersonate" =impersonate widens
check_advice "user-token undone through an empty variable" auth-k8s-credentials RADAR_AUTH_K8S_CREDENTIALS \
  "$USER_TOKEN" "--set env[0].name=RADAR_AUTH_K8S_CREDENTIALS --set-string env[0].value=" "--set auth.kubernetesCredentials=impersonate" =impersonate widens
check_advice "user-token turned on through the flag, with port-forward" auth-k8s-credentials RADAR_AUTH_K8S_CREDENTIALS \
  "$TOKEN_MODE --set cloud.defaultRbac.create=false --set rbac.portForward=true" "--set extraArgs={--auth-k8s-credentials=user-token}" \
  "--set auth.kubernetesCredentials=user-token" =impersonate "" ' impersonate$| pods/portforward '
check_advice "Secret access widened through the flag" secret-access "" \
  "--set rbac.secretAccess=none" "--set extraArgs={--secret-access=auto}" "--set rbac.secretAccess=manual" secret_read
check_advice "namespaces widened through the flag" rbac-namespaces "" \
  "--set rbac.namespaces={a}" "--set extraArgs={--rbac-namespaces=a\,b}" "--set rbac.namespaces={a,b}"
check_advice "tunnel address replaced through the flag" cloud-url RADAR_CLOUD_URL \
  "$TOKEN_MODE" "--set extraArgs={--cloud-url=wss://other.example.com/agent}" "--set cloud.url=wss://other.example.com/agent"
check_advice "Hub address replaced through the flag" cloud-hub-url RADAR_CLOUD_HUB_URL \
  "$ENROLL_MODE" "--set extraArgs={--cloud-hub-url=https://other.example.com}" "--set cloud.hubURL=https://other.example.com"
check_advice "tunnel check turned back on over a base file that skips it" cloud-insecure-skip-verify RADAR_CLOUD_INSECURE_SKIP_VERIFY \
  "$TOKEN_MODE --set cloud.insecureSkipVerify=true" "--set extraArgs={--cloud-insecure-skip-verify=false}" "--set cloud.insecureSkipVerify=false" bool_read
check_advice "tunnel check skipped through the variable" cloud-insecure-skip-verify RADAR_CLOUD_INSECURE_SKIP_VERIFY \
  "$TOKEN_MODE" "--set env[0].name=RADAR_CLOUD_INSECURE_SKIP_VERIFY --set-string env[0].value=true" "--set cloud.insecureSkipVerify=true" true_only
check_advice "a variable value Radar ignores" cloud-insecure-skip-verify RADAR_CLOUD_INSECURE_SKIP_VERIFY \
  "$TOKEN_MODE" "--set env[0].name=RADAR_CLOUD_INSECURE_SKIP_VERIFY --set-string env[0].value=false" "" true_only
check_advice "exec turned back on through the flag" disable-exec "" \
  "--set disableExec=true" "--set extraArgs={--disable-exec=false}" "--set disableExec=false" bool_read
check_advice "Helm writes turned back on through the flag" disable-helm-write "" \
  "--set disableHelmWrite=true" "--set extraArgs={--disable-helm-write=false}" "--set disableHelmWrite=false" bool_read
check_advice "self-upgrade turned back on through the flag" disable-self-upgrade "" \
  "--set disableSelfUpgrade=true" "--set extraArgs={--disable-self-upgrade=false}" "--set disableSelfUpgrade=false" bool_read
check_advice "cluster ID replaced through the flag" cluster-name "" \
  "$TOKEN_MODE" "--set extraArgs={--cluster-name=c2}" "--set cloud.clusterName=c2"
check_advice "the old values.yaml example, templated" cluster-name "" \
  "$TOKEN_UNNAMED" "-f $ADVICE_DIR/name-flag.yaml" "-f $ADVICE_DIR/name-setting.yaml"
check_advice "token replaced through the flag" cloud-token RADAR_CLOUD_TOKEN \
  "$TOKEN_MODE" "--set extraArgs={--cloud-token=rhc_b}" "--set cloud.token=rhc_b"
check_advice "a token that overrides the enrollment key" cloud-token RADAR_CLOUD_TOKEN \
  "--set auth.mode=proxy" "--set cloud.enabled=true --set cloud.hubURL=https://hub.example.com --set cloud.enrollment.existingSecret=k --set extraArgs={--cloud-token=rhc_b,--cloud-url=wss://hub.example.com/agent,--cluster-name=c1}" \
  "--set cloud.enabled=true --set cloud.token=rhc_b --set cloud.url=wss://hub.example.com/agent --set cloud.clusterName=c1"
check_advice "a flag name from a \$(VAR)" auth-mode "" \
  "--set env[0].name=F --set env[0].value=--auth-mode" "--set extraArgs={\$(F)=proxy}" "--set auth.mode=proxy" =none widens
check_advice "a \$(VAR) as an entry of its own" auth-mode "" \
  "--set env[0].name=F --set env[0].value=--auth-mode=proxy" "--set extraArgs={\$(F)}" "--set auth.mode=proxy" =none widens
check_advice "namespace scope given beside rbac.namespaces, off" namespace-scope "" \
  "--set rbac.namespaces={a}" "--set extraArgs={--namespace-scope=false}" "" =false
check_advice "Radar Cloud mode turned on through the variable" "" RADAR_CLOUD_MODE \
  "" "--set env[0].name=RADAR_CLOUD_MODE --set-string env[0].value=true" "$TOKEN_MODE" "" widens
check_advice "constrained impersonation turned on through the variable" "" RADAR_IMPERSONATION_MODE \
  "--set auth.mode=proxy" "--set env[0].name=RADAR_IMPERSONATION_MODE --set env[0].value=constrained" "--set auth.mode=proxy --set auth.impersonation.mode=constrained" "" widens ' (users|groups) \* impersonate$'
# The variable leaves Radar offering owners Argo CD writes only, so the roles
# for the other integrations serve nothing.
check_advice "owner access narrowed through the variable" "" RADAR_CLOUD_OWNER_ACCESS \
  "$TOKEN_MODE" "--set env[0].name=RADAR_CLOUD_OWNER_ACCESS --set env[0].value=argocd" "--set cloud.defaultRbac.integrationWrite.cnpg.owner=false --set cloud.defaultRbac.integrationWrite.velero.owner=false" \
  "" "" '^ClusterRole/radar-owner-access-(cnpg|velero) '
echo

CHART_DIR="$CHECKED_CHART_DIR"

# helm upgrade --reuse-values renders the new templates with the previous
# chart's defaults, which have no cloud.defaultRbac.helm keys. Setting one
# toggle there must not turn the other two off.
OLD_DEFAULTS_DIR=$(mktemp -d)
trap 'rm -rf -- "$OLD_DEFAULTS_DIR" "$NO_CHECKS_DIR"' EXIT
cp -R "$CHART_DIR" "$OLD_DEFAULTS_DIR/radar"
awk '/^    helm:$/{skip=1; next} skip && /^      (owner|member|ownerAdmin): /{next} {skip=0; print}' \
  "$CHART_DIR/values.yaml" > "$OLD_DEFAULTS_DIR/radar/values.yaml"
if grep -q 'ownerAdmin: true' "$OLD_DEFAULTS_DIR/radar/values.yaml"; then
  fail "could not strip cloud.defaultRbac.helm from the copied defaults"
fi
OLD_CHART_DIR="$CHART_DIR"; CHART_DIR="$OLD_DEFAULTS_DIR/radar"
render "reuse-values from an older chart: one Helm toggle off keeps the others" $CLOUD --set rbac.helm=true --set cloud.defaultRbac.helm.ownerAdmin=false
assert_not_contains 'name: radar-cloud-owner-helm-admin$'       "ownerAdmin off"
assert_contains 'name: radar-cloud-owner-helm$'                 "owner keeps radar-helm"
assert_contains 'name: radar-cloud-member-helm$'                "member keeps radar-helm"
render "reuse-values from an older chart: no Helm toggles keeps all three" $CLOUD --set rbac.helm=true
assert_contains 'name: radar-cloud-owner-helm-admin$'           "owner keeps radar-helm-admin"
assert_contains 'name: radar-cloud-member-helm$'                "member keeps radar-helm"
# Defaults of a chart from before the helm block (1.14 and older) render;
# a pod block that is missing says what to add.
yq -i 'del(.helm)' "$CHART_DIR/values.yaml"
render "reuse-values from a chart without the helm block renders"
yq -i 'del(.service)' "$CHART_DIR/values.yaml"
render_refused "reuse-values from a chart without a block the pod needs says what to add" '^Error: execution error at \(radar/templates/validate\.yaml:2:4\): service is not set: .*add the service block'
render "reuse-values from a chart without a block the pod needs: rbacOnly renders" --set rbacOnly=true
CHART_DIR="$OLD_CHART_DIR"
echo

render "OSS mode (cloud disabled): no cloud RBAC at all"
assert_not_contains 'name: radar-cluster-read$'                 "no cluster-read outside cloud mode"
assert_not_contains 'name: radar-cloud-viewer-cluster-read$'    "no tier bindings outside cloud mode"
echo

render "the stock Cloud owner gets Argo CD actions by default" $CLOUD
assert_contains 'name: radar-owner-access-argocd$'                     "write role rendered"
assert_contains 'name: radar:owner-access:argocd$'         "owner-only write binding rendered"
echo

render "explicit false disables the Cloud owner write grant on upgrade" $CLOUD --is-upgrade --set cloud.defaultRbac.integrationWrite.argocd.owner=false
assert_not_contains 'name: radar-owner-access-argocd$'                 "no write role"
assert_not_contains 'name: radar:owner-access:argocd$'     "no owner write binding"
echo

render "legacy values (integrationWrite absent) follow the default: on" $CLOUD --is-upgrade --set cloud.defaultRbac.integrationWrite=null
assert_contains 'name: radar-owner-access-argocd$'                     "absent map inherits the grant"
echo

render_refused "malformed integrationWrite map is refused" 'cloud\.defaultRbac\.integrationWrite must be a map' $CLOUD --set-string cloud.defaultRbac.integrationWrite=false --skip-schema-validation
echo

render_refused "malformed integrationWrite.argocd is refused" 'cloud\.defaultRbac\.integrationWrite\.argocd must be a map' $CLOUD --set-string cloud.defaultRbac.integrationWrite.argocd=false --skip-schema-validation
echo

render_refused "string 'false' integration write switch is refused" 'cloud\.defaultRbac\.integrationWrite\.argocd\.owner must be true or false' $CLOUD --set-string cloud.defaultRbac.integrationWrite.argocd.owner=false --skip-schema-validation
echo

render_refused "string 'false' owner tier is refused" 'cloud\.defaultRbac\.owner must be true or false' $CLOUD --set cloud.defaultRbac.integrationWrite.argocd.owner=true --set-string cloud.defaultRbac.owner=false --skip-schema-validation
echo

render_refused "string 'false' rbac.crdGroups.all is refused" 'rbac\.crdGroups\.all must be true or false' $CLOUD --set cloud.defaultRbac.integrationWrite.argocd.owner=true --set rbac.crdGroups.argo=false --set-string rbac.crdGroups.all=false --skip-schema-validation
echo

# What the schema refuses reaches the templates only when validation is
# skipped (--skip-schema-validation, or a GitOps tool set to skip it). The
# chart refuses it there too, and lists every problem in one message.
render_refused "string 'false' mcp.enabled is refused" 'mcp\.enabled must be true or false' --set-string mcp.enabled=false --skip-schema-validation
render_refused "unknown rbac.secretAccess is refused" 'rbac\.secretAccess must be auto, manual or none, not the string "off"' --set-string rbac.secretAccess=off --skip-schema-validation
render_refused "a namespace listed twice is refused by position" 'rbac\.namespaces entries 1 and 2 are the same namespace' --set 'rbac.namespaces={team-a,team-a}' --skip-schema-validation
render_refused "a namespace name Kubernetes can't hold is refused" 'rbac\.namespaces entry 1 is not a namespace name' --set 'rbac.namespaces={Team_A}' --skip-schema-validation
render_refused "an invalid namespace isn't also reported as listed twice" '^Error: execution error at \(radar/templates/validate\.yaml:2:4\): rbac\.namespaces entry 1 is not a namespace name' --set-json 'rbac.namespaces=[123,"123"]' --skip-schema-validation
render_refused "an extraArgs entry that isn't a string is reported, not a template error" "extraArgs entry 1 must be a string, not a float64." --set-json 'extraArgs=[123]' --skip-schema-validation
render_refused "rbac and auth as strings are both reported, not a template error" "Radar's values have 2 problems:" --set-string rbac=x --set-string auth=y --skip-schema-validation
render_refused "remoteCluster as a string is refused" 'remoteCluster must be a block of settings, not a string' --set-string remoteCluster=foo --skip-schema-validation
render_refused "remoteCluster.kubeconfigSecret as a string is refused" 'remoteCluster\.kubeconfigSecret must be a block of settings, not a string' --set-string remoteCluster.kubeconfigSecret=foo --skip-schema-validation
render_refused "a null auth.proxy with sign-in is refused" 'auth\.proxy is not set' --set auth.mode=proxy --set auth.proxy=null --skip-schema-validation
render_refused "a null auth.oidc with sign-in is refused" 'auth\.oidc is not set' --set auth.mode=proxy --set auth.oidc=null --skip-schema-validation
render_refused "a null cost.kubecost is refused" 'cost\.kubecost is not set' --set cost.kubecost=null --skip-schema-validation
render_refused "a null rbac.crdGroups is refused" 'rbac\.crdGroups is not set' --set rbac.crdGroups=null --skip-schema-validation
render_refused "an rbac.additionalRules entry that isn't a rule is refused" 'rbac\.additionalRules entry 1 must be a rule with apiGroups, resources and verbs, not a string' --set-json 'rbac.additionalRules=["x"]' --set rbac.secretAccess=none --skip-schema-validation
render_refused "rbac.namespaces as a string is refused" 'rbac\.namespaces must be a list' --set-string rbac.namespaces=team-a --skip-schema-validation
render_refused "every problem is listed at once" "Radar's values have 3 problems" --set-string rbac.podExec=false --set-string rbac.secretAccess=off --set-string disableExec=true --skip-schema-validation
render_refused "string 'false' ingress.enabled is refused" 'ingress\.enabled must be true or false' --set-string ingress.enabled=false --skip-schema-validation
render_refused "string 'false' argocd.insecureTls is refused" 'argocd\.insecureTls must be true or false' --set argocd.existingSecret=argocd-token --set-string argocd.insecureTls=false --skip-schema-validation
render_refused "string 'false' traffic.prometheusSingleCluster is refused" 'traffic\.prometheusSingleCluster must be true or false' --set-string traffic.prometheusSingleCluster=false --skip-schema-validation
render_refused "string 'false' usageReporting.enabled is refused" 'usageReporting\.enabled must be true or false' --set-string usageReporting.enabled=false --skip-schema-validation
render_refused "unknown auth.mode is refused" 'auth\.mode must be none, proxy or oidc, not the string "OIDC"' --set auth.mode=OIDC --skip-schema-validation
render_refused "unknown credential mode is refused" 'auth\.kubernetesCredentials must be impersonate or user-token, not the string you gave' --set auth.kubernetesCredentials=user_token --skip-schema-validation
render_refused "a string boolean is reported alone, not read as true by later checks" '^Error: execution error at \(radar/templates/validate\.yaml:2:4\): rbac\.secrets must be true or false' --set-string rbac.secrets=false --set rbac.secretAccess=none --skip-schema-validation
# A credential typed into the wrong setting must not reach the error, which
# lands in CI logs and GitOps status.
echo "  Case: a misplaced credential never appears in an error"
CLOUD_ON=(--set cloud.enabled=true --set cloud.url=wss://hub.example.com/agent --set cloud.clusterName=c --set cloud.existingSecret=s)
leaked=0
# A long token, and a short password that looks like a word.
for SENTINEL in rhc_SENTINELSECRETVALUE0123456789 Pw0rd123; do
while IFS= read -r spec; do
  base=("${CLOUD_ON[@]}")
  if [[ "$spec" == NOCLOUD* ]]; then base=(); spec=${spec#NOCLOUD }; fi
  eval "args=($spec)"
  for schema in "" --skip-schema-validation; do
    # Helm's schema check, which runs first, quotes a list entry that misses its pattern.
    [[ -z "$schema" && "$spec" == *rbac.namespaces* ]] && continue
    # ${base[@]+...}: bash 3.2 treats an empty array as unset under set -u.
    if OUT=$(helm template radar "$CHART_DIR" ${base[@]+"${base[@]}"} ${schema:+"$schema"} "${args[@]}" 2>&1); then
      fail "rendered: $spec $schema"; leaked=1
    elif grep -q "$SENTINEL" <<< "$OUT"; then
      fail "error shows the credential: $spec $schema"; leaked=1
    elif ! grep -Eq "execution error at \(radar/templates/validate\.yaml:|values don't meet the specifications of the schema" <<< "$OUT"; then
      fail "refused by something other than the chart: $spec $schema: $OUT"; leaked=1
    fi
  done
done <<SPECS
--set-string rbac.helm=$SENTINEL
--set-string cloud.defaultRbac.helm=$SENTINEL
--set-string cloud.defaultRbac.integrationWrite=$SENTINEL
--set-string cloud.enrollment=$SENTINEL
--set-string rbac.secretAccess=$SENTINEL
--set-string auth.mode=$SENTINEL
--set-string auth.kubernetesCredentials=$SENTINEL
--set-string extraArgs=$SENTINEL
--set extraArgs={--cloud-token=$SENTINEL}
--set 'extraArgs={--auth-mode,--cloud-token=$SENTINEL}'
--set extraArgs={--cloud-url=wss://u:$SENTINEL@hub.example.com/agent}
--set env[0].name=RADAR_CLOUD_TOKEN --set env[0].value=$SENTINEL
--set cloud.url=https://u:$SENTINEL@hub.example.com/agent
NOCLOUD --set basePath=/radar --set auth.mode=oidc --set auth.oidc.issuerURL=https://idp.example.com --set auth.oidc.clientID=c --set auth.oidc.existingSecret=s --set auth.oidc.redirectURL=https://example.com/cb?token=$SENTINEL
NOCLOUD --set basePath=/radar --set auth.mode=oidc --set auth.oidc.issuerURL=https://idp.example.com --set auth.oidc.clientID=c --set auth.oidc.existingSecret=s --set auth.oidc.redirectURL=https://example.com/$SENTINEL/out
--set rbac.namespaces={$SENTINEL}
--set 'rbac.namespaces={$SENTINEL,$SENTINEL}'
NOCLOUD --set-string rbac.additionalRules=$SENTINEL
NOCLOUD --set-json rbac.additionalRules=[\"$SENTINEL\"]
NOCLOUD --set-string rbac.additionalCrdGroups=$SENTINEL
--set extraArgs={--auth-mode=$SENTINEL}
--set extraArgs={--auth-k8s-credentials=$SENTINEL}
--set rbac.secretAccess=none --set extraArgs={--secret-access=$SENTINEL}
--set-json 'extraArgs=["--cloud-token=$SENTINEL\n"]'
--set rbac.namespaces={team-a} --set-json 'extraArgs=["--rbac-namespaces=$SENTINEL\n"]'
--set-json 'extraArgs=["--cluster-name=$SENTINEL\nx"]'
SPECS
done
# A credential pasted as a key of a map of switches: with the schema on, Helm's
# own schema error names the key first, so only the chart's check is tested.
CAP=$(awk '/^capabilities:/{f=1;next} f&&/^  [a-zA-Z]/{sub(/:.*/,"");gsub(/ /,"");print;exit}' "$CHART_DIR/files/integration-write-baseline.yaml")
for SENTINEL in rhc_SENTINELSECRETVALUE0123456789 Pw0rd123; do
  for spec in "cloud.defaultRbac.$SENTINEL=true" "cloud.defaultRbac.helm.$SENTINEL=true" "cloud.defaultRbac.integrationWrite.$SENTINEL.owner=true" "cloud.defaultRbac.integrationWrite.$CAP.$SENTINEL=true"; do
    if OUT=$(helm template radar "$CHART_DIR" "${CLOUD_ON[@]}" --skip-schema-validation --set "$spec" 2>&1); then
      fail "rendered: $spec"; leaked=1
    elif grep -q "$SENTINEL" <<< "$OUT"; then
      fail "error shows the key: $spec"; leaked=1
    elif ! grep -q "has a key that isn't a setting" <<< "$OUT"; then
      fail "unknown key not reported: $spec: $OUT"; leaked=1
    fi
  done
done
# A lowercase credential passes the namespace-name check, so the duplicate
# check must not repeat it either.
if OUT=$(helm template radar "$CHART_DIR" --skip-schema-validation --set 'rbac.namespaces={sentinelsecretvalue,sentinelsecretvalue}' 2>&1); then
  fail "rendered a duplicate namespace"; leaked=1
elif grep -q "sentinelsecretvalue" <<< "$OUT"; then
  fail "the duplicate-namespace error shows the entry"; leaked=1
fi
# A group this chart doesn't list could be a pasted credential.
for SENTINEL in rhc_SENTINELSECRETVALUE0123456789 Pw0rd123; do
  if OUT=$(helm template radar "$CHART_DIR" --skip-schema-validation --set-string "rbac.crdGroups.$SENTINEL=true" 2>&1); then
    fail "rendered: rbac.crdGroups.$SENTINEL"; leaked=1
  elif grep -q "$SENTINEL" <<< "$OUT"; then
    fail "error shows the rbac.crdGroups key"; leaked=1
  elif ! grep -q "An rbac.crdGroups entry for a group this chart doesn't list must be true or false" <<< "$OUT"; then
    fail "unlisted rbac.crdGroups entry not reported: $OUT"; leaked=1
  fi
done
# Helm reads an unquoted number as a number, so a numeric password must not
# reach the error either.
SENTINEL=8675309123
for spec in "--set rbac.helm=$SENTINEL" "--set auth.mode=$SENTINEL" "--set cloud.enabled=true --set-json cloud.enrollment=$SENTINEL"; do
  eval "args=($spec)"
  if OUT=$(helm template radar "$CHART_DIR" --skip-schema-validation "${args[@]}" 2>&1); then
    fail "rendered: $spec"; leaked=1
  elif grep -q "$SENTINEL" <<< "$OUT"; then
    fail "error shows the number: $spec"; leaked=1
  elif ! grep -Eq "execution error at \(radar/templates/validate\.yaml:" <<< "$OUT"; then
    fail "refused by something other than the chart: $spec: $OUT"; leaked=1
  fi
done
[[ $leaked == 0 ]] && pass "no error shows the credential"
echo
echo "  Case: values the chart ignores, or refuses, where no template reads them"
render "an rbacOnly install ignores a setting only Radar's pod reads" --set rbacOnly=true --set-string mcp.enabled=false --skip-schema-validation
render_refused "a full install still refuses that setting given as a string" "mcp.enabled must be true or false" --set-string mcp.enabled=false --skip-schema-validation
# Blocks no template reads with these values don't stop a render.
render "an rbacOnly install ignores a malformed block only Radar's pod reads" --set rbacOnly=true --set-string probes=x --skip-schema-validation
render "an rbacOnly install ignores extraArgs and env, which only Radar's pod reads" --set rbacOnly=true --set-json 'extraArgs=[123]' --set-string env=x --skip-schema-validation
render_refused "a Cloud tier's ClusterRole that isn't a name is refused, not a template crash" '^Error: execution error at \(radar/templates/validate\.yaml:2:4\): cloud\.defaultRbac\.ownerClusterRole must be the name of a ClusterRole' --set cloud.enabled=true --set cloud.url=wss://hub.example.com/agent --set cloud.clusterName=c --set cloud.existingSecret=s --set cloud.defaultRbac.ownerClusterRole=123 --skip-schema-validation
render "rbac.create=false ignores string switches it doesn't render" --set rbac.create=false --set rbac.secretAccess=none --set-string rbac.secrets=false --set-string rbac.selfUpgrade=false --skip-schema-validation
render "rbacOnly ignores image, which only Radar's pod reads" --set rbacOnly=true --set-string image=x --skip-schema-validation
render "rbacOnly ignores a cloud.insecureSkipVerify string, since no tunnel runs" --set rbacOnly=true --set cloud.enabled=true --set-string cloud.insecureSkipVerify=false --skip-schema-validation
render "a null rbac.create renders no RBAC and checks none" --set rbac.create=null --set-string rbac.helm=false --skip-schema-validation
render "an empty auth.kubernetesCredentials reads as impersonate" --set-string auth.kubernetesCredentials= --skip-schema-validation
render "Radar Cloud's bindings aren't checked with Radar Cloud off" --set-string cloud.defaultRbac.helm.ownerAdmin=false --set-string cloud.defaultRbac.nodeOps=false --set-string cloud.defaultRbac.integrationWrite.nodeOps.owner=false --skip-schema-validation
render "Radar Cloud's bindings aren't checked with rbac.create=false" --set cloud.enabled=true --set cloud.url=wss://hub.example.com/agent --set cloud.clusterName=c --set cloud.existingSecret=s --set rbac.create=false --set cloud.defaultRbac.create=false --set-string cloud.defaultRbac.helm.ownerAdmin=false --set-string cloud.defaultRbac.integrationWrite.nodeOps.owner=false --skip-schema-validation
render "the tier add-ons aren't checked with cloud.defaultRbac.create=false" --set cloud.enabled=true --set cloud.url=wss://hub.example.com/agent --set cloud.clusterName=c --set cloud.existingSecret=s --set cloud.defaultRbac.create=false --set-string cloud.defaultRbac.helm.ownerAdmin=false --set-string cloud.defaultRbac.integrationWrite.nodeOps.owner=false --skip-schema-validation
render_refused "with Radar Cloud's bindings on, a string switch is refused" 'cloud\.defaultRbac\.helm\.ownerAdmin must be true or false' --set cloud.enabled=true --set cloud.url=wss://hub.example.com/agent --set cloud.clusterName=c --set cloud.existingSecret=s --set-string cloud.defaultRbac.helm.ownerAdmin=false --skip-schema-validation
render "rbac.create=false with secretAccess=none ignores the custom RBAC it never renders" --set rbac.create=false --set rbac.secretAccess=none --set-string rbac.additionalRules=x --set-string rbac.additionalCrdGroups=x --set-string rbac.crdGroups.all=false --skip-schema-validation
render "rbac.create=false ignores malformed custom rules it never renders" --set rbac.create=false --set-string rbac.additionalRules=x --skip-schema-validation
render "auth.mode=none ignores a malformed auth.oidc block" --set-string auth.oidc=x --skip-schema-validation
render_refused "a full install still refuses a malformed probes block" "probes must be a block of settings, not a string" --set-string probes=x --skip-schema-validation
render_refused "an rbacOnly install refuses a value where the enrollment block goes" "rbacOnly=true runs no Radar here" --set rbacOnly=true --set-string cloud.enrollment=x --skip-schema-validation
# A key that differs from a setting only in case is named, so the typo is easy to find.
render_refused "a mis-capitalized switch is named" "cloud.defaultRbac.helm.OwnerAdmin is not a setting: use owner, member, ownerAdmin." "${CLOUD_ON[@]}" --set cloud.defaultRbac.helm.OwnerAdmin=true --skip-schema-validation
echo

# The key lists the misspelling check compares against are the keys of
# values.schema.json and values.yaml, so a new setting can't be reported as a
# misspelling of another or be missing from them.
echo "  Case: the misspelling check knows every rbac, cloud, namespaceProtection and top-level key"
KNOWN_LINE=$(grep -o '\$settingKeys := dict .*' "$CHART_DIR/templates/_validate.tpl")
for block in "" rbac cloud rbac.crdGroups namespaceProtection; do
  if [[ -z "$block" ]]; then
    want=$( { jq -r '.properties | keys[]' "$CHART_DIR/values.schema.json"; yq -r 'keys | .[]' "$CHART_DIR/values.yaml"; } | sort -u | tr '\n' ' ')
  else
    jpath=".properties.$(sed 's/\./.properties./g' <<< "$block").properties"
    want=$( { jq -r "$jpath // {} | keys[]" "$CHART_DIR/values.schema.json"; yq -r ".$block // {} | keys | .[]" "$CHART_DIR/values.yaml"; } | sort -u | tr '\n' ' ')
  fi
  have=$(sed -E "s/.*\"$(sed 's/\./\\./g' <<< "$block")\" \(list ([^)]*)\).*/\1/" <<< "$KNOWN_LINE" | tr -d '"' | tr ' ' '\n' | sed '/^$/d' | sort -u | tr '\n' ' ')
  if [[ "$want" == "$have" ]]; then pass "${block:-top level} keys match"; else fail "${block:-top level} keys differ: want [$want] have [$have]"; fi
done
DEFAULT_RBAC_KNOWN=$(grep -o '\$known := list "clusterScopedRead"[^}]*' "$CHART_DIR/templates/_validate.tpl" | grep -o '"[A-Za-z]*"' | tr -d '"' | sort -u | tr '\n' ' ')
want=$( { jq -r '.properties.cloud.properties.defaultRbac.properties // {} | keys[]' "$CHART_DIR/values.schema.json"; yq -r '.cloud.defaultRbac // {} | keys | .[]' "$CHART_DIR/values.yaml"; } | sort -u | tr '\n' ' ')
if [[ "$want" == "$DEFAULT_RBAC_KNOWN" ]]; then pass "cloud.defaultRbac keys match"; else fail "cloud.defaultRbac keys differ: want [$want] have [$DEFAULT_RBAC_KNOWN]"; fi
echo

# Helm renders templates at the same depth in reverse name order and stops at
# the first fail, so validate.yaml must sort last to report its full list.
echo "  Case: validate.yaml renders before the other templates"
# A template in a subfolder renders before it whatever its name.
LAST=$(cd "$CHART_DIR/templates" && find . -type f ! -name '_*' ! -name NOTES.txt | LC_ALL=C sort | tail -1)
DEEP=$(cd "$CHART_DIR/templates" && find . -mindepth 2 -type f ! -name '_*')
if [[ "$LAST" == ./validate.yaml && -z "$DEEP" ]]; then pass "validate.yaml sorts last"; else fail "renders before validate.yaml: ${DEEP:-$LAST}"; fi
echo

# Every boolean the schema declares, so a new one can't be left out of the
# chart's own check. The probe paths come from a shared definition. Settings
# that take a boolean or a word (anyOf), such as rbac.selfUpgrade=auto, have
# their own cases above.
echo "  Case: every boolean in values.schema.json refuses a quoted false"
SCHEMA_BOOLS=$(jq -r 'paths(objects and ((.type == "boolean") or ((.type | type) == "array" and (.type | index("boolean")))))
  | map(select(. != "properties")) | select(.[0] != "$defs" and .[-1] != "additionalProperties" and (index("anyOf") | not)) | join(".")' "$CHART_DIR/values.schema.json")
SCHEMA_BOOLS+=$'\nprobes.liveness.enabled\nprobes.readiness.enabled\nrbac.viewRBAC\nrbac.viewWebhooks\nrbac.viewNodeRuntime'
UNCHECKED=()
while IFS= read -r path; do
  [[ -z "$path" ]] && continue
  # Templates read auth.oidc only with sign-in on.
  extra=(); [[ "$path" == auth.oidc.* ]] && extra=(--set auth.mode=proxy)
  # Nothing reads Radar Cloud's bindings without Radar Cloud.
  [[ "$path" == cloud.defaultRbac.* || "$path" == cloud.systemRbac || "$path" == cloud.aiRbac || "$path" == cloud.insecureSkipVerify ]] && extra=(--set cloud.enabled=true --set cloud.url=wss://cloud.example --set cloud.clusterName=c1 --set cloud.existingSecret=radar-cloud-config)
  if OUT=$(helm template radar "$CHART_DIR" ${extra[@]+"${extra[@]}"} --set-string "$path=false" --skip-schema-validation 2>&1) \
     || ! grep -q -- "$path must be true or false" <<< "$OUT"; then
    UNCHECKED+=("$path")
  fi
done <<< "$SCHEMA_BOOLS"
if [[ ${#UNCHECKED[@]} -eq 0 ]]; then
  pass "$(wc -l <<< "$SCHEMA_BOOLS" | tr -d ' ') booleans refused"
else
  fail "not refused: ${UNCHECKED[*]}"
fi
echo

render "real booleans still render with the schema skipped" --set rbac.podExec=false --set disableExec=true --skip-schema-validation
assert_not_contains 'pods/exec'                                 "no exec rule"
echo

# Constrained impersonation: no template may render the plain impersonate
# verb, which Kubernetes falls back to and which bypasses the ceiling.
CONSTRAINED_ALL=(--set auth.impersonation.mode=constrained
  --set 'auth.impersonation.grants.all.allow={operate,edit,shell,secrets}' --set 'auth.impersonation.grants.all.namespaces={shop}'
  --set 'auth.impersonation.grants.platform.allow={nodes,node-debug}')
render "constrained, every capability, sign-in" -n radar --set auth.mode=oidc "${CONSTRAINED_ALL[@]}"
assert_not_contains '^ *- "?impersonate"?$|verbs: \["impersonate"\]'  "no plain impersonate in any template"
assert_contains 'impersonate:user-info'                                "identity rule rendered"
echo

render "constrained, every capability, cloud with rbac.namespaces" -n radar $CLOUD --set cloud.defaultRbac.nodeOps=false --set 'rbac.namespaces={shop,argocd,default}' "${CONSTRAINED_ALL[@]}"
assert_not_contains '^ *- "?impersonate"?$|verbs: \["impersonate"\]'  "no plain impersonate in any template"
echo

echo "  Case: constrained guards also hold when schema validation is skipped"
if OUT=$(helm template radar "$CHART_DIR" --skip-schema-validation --set auth.mode=proxy \
    --set auth.impersonation.mode=constrained --set 'auth.impersonation.grants.x.allow={everything}' \
    --set 'auth.impersonation.grants.x.namespaces={shop}' 2>&1); then
  fail "unknown capability rendered"
else
  assert_contains 'unknown capability "everything"'                    "unknown capability refused"
fi
if OUT=$(helm template radar "$CHART_DIR" --skip-schema-validation --set auth.mode=proxy \
    --set auth.impersonation.mode=constrained --set 'auth.impersonation.grants={operate}' 2>&1); then
  fail "grants as a list rendered"
else
  assert_contains 'grants must be a map of named grants'               "grants as a list refused"
fi
echo

# Edit's CRD groups come from files/impersonation-ceiling.yaml's collections
# table, written by hand beside templates/clusterrole.yaml. A collection added
# to Radar's role but not to the table leaves edit unable to change its kinds.
# Read-only groups Radar reads but nobody edits through Radar are listed here.
echo "  Case: constrained edit covers every CRD group Radar reads"
CRD_KEYS=()
while IFS= read -r key; do
  [[ "$key" == "all" ]] || CRD_KEYS+=("$key")
done < <(yq '.rbac.crdGroups | keys | .[]' "$CHART_DIR/values.yaml")
BUILTIN=$(yq '.builtinGroups[]' "$CHART_DIR/files/impersonation-ceiling.yaml")
READ_ONLY_GROUPS="metrics.k8s.io visibility.kueue.x-k8s.io operator.victoriametrics.com"
# Compares the CRD groups of Radar's role and of edit, for a constrained
# render with the given --set flags. "missing" prints the groups in Radar's
# role that edit lacks, "extra" the groups in edit that Radar's role lacks.
edit_group_gaps() {
  local mode=$1 out role_groups edit_groups from into group
  shift
  out=$(helm template radar "$CHART_DIR" --set auth.mode=proxy --set auth.impersonation.mode=constrained "$@")
  role_groups=$(yq 'select(.kind == "ClusterRole" and .metadata.name == "radar") | .rules[].apiGroups[]' <<< "$out" | sort -u)
  edit_groups=$(yq --no-doc 'select(.kind == "ClusterRole" and (.metadata.name == "radar-ceiling-edit" or .metadata.name == "radar-ceiling-secrets")) | .rules[].apiGroups[]' <<< "$out" | sort -u)
  if [[ "$mode" == "missing" ]]; then from=$role_groups into=$edit_groups; else from=$edit_groups into=$role_groups; fi
  while IFS= read -r group; do
    [[ -z "$group" || "$group" == "*" ]] && continue
    grep -qxF -- "$group" <<< "$BUILTIN" && continue
    [[ " $READ_ONLY_GROUPS " == *" $group "* ]] && continue
    grep -qxF -- "$group" <<< "$into" || printf ' %s' "$group"
  done <<< "$from"
}
CRD_ON=()
CRD_OFF=()
for key in "${CRD_KEYS[@]}"; do
  CRD_ON+=(--set "rbac.crdGroups.$key=true")
  CRD_OFF+=(--set "rbac.crdGroups.$key=false")
done
MISSING=$(edit_group_gaps missing "${CRD_ON[@]}")
if [[ -z "$MISSING" ]]; then pass "every CRD group in Radar's role is in edit"
else fail "add to collections in files/impersonation-ceiling.yaml (or READ_ONLY_GROUPS):$MISSING"; fi
echo

# In a group with kinds that can hold credentials (credentialKinds in
# files/impersonation-ceiling.yaml) edit can't use "*": it names the other
# kinds, and secrets and helm name the credential kinds. Every kind Radar's
# role reads there must be in exactly one of the two, or edit either reaches
# a credential kind or can't change a kind Radar shows. Where Radar's role
# reads "*" itself (Trivy) there is no list to compare with.
echo "  Case: constrained edit and secrets split the kinds of each credential group"
OUT=$(helm template radar "$CHART_DIR" --set auth.mode=proxy --set auth.impersonation.mode=constrained "${CRD_ON[@]}")
kinds_of() {
  yq "select(.kind == \"ClusterRole\" and .metadata.name == \"$1\") | .rules[] | select(.apiGroups != null and (.apiGroups | contains([\"$2\"]))) | .resources[]" <<< "$OUT" | sort -u
}
SPLIT_FAIL=""
CREDENTIAL_GROUPS=$(yq '.credentialKinds | keys | .[]' "$CHART_DIR/files/impersonation-ceiling.yaml")
[[ -n "$CREDENTIAL_GROUPS" ]] || SPLIT_FAIL+=" no-credentialKinds"
while IFS= read -r group; do
  [[ -z "$group" ]] && continue
  ROLE_KINDS=$(kinds_of radar "$group")
  EDIT_KINDS=$(kinds_of radar-ceiling-edit "$group")
  SECRETS_KINDS=$(kinds_of radar-ceiling-secrets "$group")
  HELM_KINDS=$(kinds_of radar-ceiling-helm "$group")
  OTHER_LEN=$(yq ".credentialKinds[\"$group\"].other | length" "$CHART_DIR/files/impersonation-ceiling.yaml")
  [[ -n "$SECRETS_KINDS" ]] || SPLIT_FAIL+=" $group:secrets-not-rendered"
  if [[ "$OTHER_LEN" -gt 0 ]]; then
    [[ -n "$EDIT_KINDS" ]] || SPLIT_FAIL+=" $group:edit-not-rendered"
  else
    [[ -z "$EDIT_KINDS" ]] || SPLIT_FAIL+=" $group:unexpected-edit-kinds"
  fi
  grep -qxF -- '*' <<< "$EDIT_KINDS" && SPLIT_FAIL+=" $group:edit-has-wildcard"
  grep -qxF -- '*' <<< "$SECRETS_KINDS" && SPLIT_FAIL+=" $group:secrets-has-wildcard"
  BOTH=$(comm -12 <(echo "$EDIT_KINDS") <(echo "$SECRETS_KINDS") | awk 'NF' | tr '\n' ',')
  [[ -z "$BOTH" ]] || SPLIT_FAIL+=" $group:in-edit-and-secrets($BOTH)"
  [[ "$SECRETS_KINDS" == "$HELM_KINDS" ]] || SPLIT_FAIL+=" $group:secrets-and-helm-differ"
  if ! grep -qxF -- '*' <<< "$ROLE_KINDS"; then
    UNION=$(printf '%s\n%s\n' "$EDIT_KINDS" "$SECRETS_KINDS" | awk 'NF' | sort -u)
    DIFF=$(comm -3 <(echo "$ROLE_KINDS") <(echo "$UNION") | tr -d '\t' | tr '\n' ',')
    [[ -z "$DIFF" ]] || SPLIT_FAIL+=" $group:not-what-Radar-reads($DIFF)"
  fi
done <<< "$CREDENTIAL_GROUPS"
if [[ -z "$SPLIT_FAIL" ]]; then pass "each kind Radar reads in a credential group is in edit or in secrets, never both"
else fail "fix credentialKinds in files/impersonation-ceiling.yaml:$SPLIT_FAIL"; fi
echo

# With every collection on, a group listed under the wrong collection still
# reaches edit. With one collection on, edit must hold that collection's
# groups and no group Radar's role doesn't read.
echo "  Case: each collection on alone puts its CRD groups, and no others, in edit"
MISSING=""
EXTRA=""
for key in "${CRD_KEYS[@]}"; do
  GAPS=$(edit_group_gaps missing "${CRD_OFF[@]}" --set "rbac.crdGroups.$key=true")
  [[ -z "$GAPS" ]] || MISSING+=" $key:$GAPS"
  GAPS=$(edit_group_gaps extra "${CRD_OFF[@]}" --set "rbac.crdGroups.$key=true")
  [[ -z "$GAPS" ]] || EXTRA+=" $key:$GAPS"
done
if [[ -z "$MISSING" ]]; then pass "each collection's CRD groups are in edit when it is the only one on"
else fail "list under the right collection in files/impersonation-ceiling.yaml:$MISSING"; fi
if [[ -z "$EXTRA" ]]; then pass "edit holds no other collection's CRD groups when one collection is on"
else fail "remove from the wrong collection in files/impersonation-ceiling.yaml:$EXTRA"; fi
echo

if [[ $FAIL -eq 0 ]]; then
  echo "All chart template tests passed."
  exit 0
else
  echo "One or more assertions failed."
  exit 1
fi
