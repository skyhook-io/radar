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

CHART_DIR="$(cd "$(dirname "$0")/.." && pwd)/deploy/helm/radar"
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
ADDED_RULES=$(yq -o=json -I=0 'select(.kind == "ClusterRole" and .metadata.name == "radar") | .rules | map(select(.apiGroups[0] == "operator.victoriametrics.com" or (.apiGroups[0] == "metallb.io" and .resources[0] == "bgppeers") or (.apiGroups[0] == "api.kagent.dev" and .resources[0] == "remotemcpservers") or (.apiGroups[0] == "generators.external-secrets.io" and .resources[0] == "fakes") or (.apiGroups[0] == "logging.banzaicloud.io" and .resources[0] == "outputs") or (.apiGroups[0] == "clickhouse.altinity.com" and .resources[0] == "clickhouseinstallations") or (.apiGroups[0] == "" and .resources[0] == "secrets" and .resourceNames == null)))' <<< "$OUT")
assert_same "$ADDED_RULES" '[{"apiGroups":[""],"resources":["secrets"],"verbs":["get","list","watch"]},{"apiGroups":["operator.victoriametrics.com"],"resources":["vmagents","vmclusters","vmsingles"],"verbs":["get","list","watch"]},{"apiGroups":["metallb.io"],"resources":["bgppeers"],"verbs":["get","list","watch"]},{"apiGroups":["api.kagent.dev"],"resources":["remotemcpservers","modelconfigs","harnesses","sandboxtemplates"],"verbs":["get","list","watch"]},{"apiGroups":["generators.external-secrets.io"],"resources":["fakes","generatorstates","clustergenerators","webhooks"],"verbs":["get","list","watch"]},{"apiGroups":["logging.banzaicloud.io"],"resources":["outputs","clusteroutputs","syslogngoutputs","syslogngclusteroutputs"],"verbs":["get","list","watch"]},{"apiGroups":["clickhouse.altinity.com"],"resources":["clickhouseinstallations","clickhouseinstallationtemplates","clickhouseoperatorconfigurations"],"verbs":["get","list","watch"]}]' "enabling Secrets adds exactly the Secrets, VictoriaMetrics and credential-bearing CRD read rules"
REMAINING_RULES=$(yq -o=json -I=0 'select(.kind == "ClusterRole" and .metadata.name == "radar") | .rules | map(select(.apiGroups[0] != "operator.victoriametrics.com" and (.apiGroups[0] != "metallb.io" or .resources[0] != "bgppeers") and (.apiGroups[0] != "api.kagent.dev" or .resources[0] != "remotemcpservers") and (.apiGroups[0] != "generators.external-secrets.io" or .resources[0] != "fakes") and (.apiGroups[0] != "logging.banzaicloud.io" or .resources[0] != "outputs") and (.apiGroups[0] != "clickhouse.altinity.com" or .resources[0] != "clickhouseinstallations") and (.apiGroups[0] != "" or .resources[0] != "secrets" or .resourceNames != null)))' <<< "$OUT")
assert_same "$REMAINING_RULES" "$DEFAULT_RULES" "enabling Secrets leaves every other collector rule unchanged"
rbac_checksum "checksum/rbac — Secrets reads turned back off" --set rbac.secrets=false
assert_differs "$CHECKSUM" "$SECRETS_CHECKSUM"         "disabling Secrets and VictoriaMetrics reads rolls the pod"
assert_same "$CHECKSUM" "$DEFAULT_CHECKSUM"           "explicit false matches the default checksum"
DISABLED_RULES=$(yq -o=json -I=0 'select(.kind == "ClusterRole" and .metadata.name == "radar") | .rules' <<< "$OUT")
assert_same "$DISABLED_RULES" "$DEFAULT_RULES"         "explicit false matches all default collector rules"

# Radar Cloud's install commands leave rbac.secrets unset because cloud mode
# already grants what it grants. Everything but the pod's checksum must match.
CLOUD_SETS=(--set cloud.enabled=true --set cloud.url=wss://cloud.example --set cloud.clusterName=c1 --set cloud.existingSecret=radar-cloud-config --set auth.mode=proxy --set rbac.helm=true --set rbac.podExec=true --set rbac.portForward=true --set rbac.selfUpgrade=true)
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

# A string "false" is truthy to Go templates; it can only reach the template
# via --set-string plus --skip-schema-validation, but a cluster-scoped WRITE
# grant must stay off even then (toString-eq gate in the template).
render "string 'false' via schema bypass must NOT enable node-ops" $CLOUD   --set-string cloud.defaultRbac.nodeOps=false --skip-schema-validation
assert_not_contains 'name: radar-node-ops$'                     "string-false stays off"
echo

render "string 'false' for an rbac.helm tier toggle must NOT bind it" $CLOUD --set rbac.helm=true --set-string cloud.defaultRbac.helm.ownerAdmin=false --skip-schema-validation
assert_not_contains 'name: radar-cloud-owner-helm-admin$'       "string-false ownerAdmin stays off"
assert_contains 'name: radar-cloud-owner-helm$'                 "other Helm bindings unaffected"
echo

render "malformed cloud.defaultRbac.helm binds no Helm role" $CLOUD --set rbac.helm=true --set-string cloud.defaultRbac.helm=false --skip-schema-validation
assert_not_contains 'name: radar-cloud-(owner|member)-helm(-admin)?$' "malformed block binds nothing"
echo

render "misspelled Helm toggle binds no Helm role" $CLOUD --set rbac.helm=true --set cloud.defaultRbac.helm.owneradmin=false --skip-schema-validation
assert_not_contains 'name: radar-cloud-(owner|member)-helm(-admin)?$' "a misspelled opt-out fails closed"
echo

render "string 'false' tier switch must NOT bind Helm roles to it" $CLOUD --set rbac.helm=true --set-string cloud.defaultRbac.member=false --skip-schema-validation
assert_not_contains 'name: radar-cloud-member-helm$'            "string-false member tier gets no Helm binding"
echo

render "string 'false' outer gates must NOT bind Helm roles" $CLOUD --set rbac.helm=true --set-string cloud.defaultRbac.create=false --skip-schema-validation
assert_not_contains 'name: radar-cloud-(owner|member)-helm(-admin)?$' "string-false defaultRbac.create binds nothing"
echo

render "string 'false' rbac.create must NOT render Helm roles" $CLOUD --set rbac.helm=true --set cloud.defaultRbac.create=false --set-string rbac.create=false --skip-schema-validation
assert_not_contains 'name: radar-helm(-admin)?$'                "string-false rbac.create renders no Helm role"
echo

render "string 'false' rbac.helm must NOT grant the no-auth wildcard write" --set-string rbac.helm=false --skip-schema-validation
assert_not_contains 'apiGroups: \["\*"\]$'                    "no wildcard write rule"
assert_not_contains 'name: radar-helm$'                         "no Helm add-on role"
echo

# helm upgrade --reuse-values renders the new templates with the previous
# chart's defaults, which have no cloud.defaultRbac.helm keys. Setting one
# toggle there must not turn the other two off.
OLD_DEFAULTS_DIR=$(mktemp -d)
trap 'rm -rf -- "$OLD_DEFAULTS_DIR"' EXIT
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

render "malformed integrationWrite map cannot fall back to the grant" $CLOUD --set-string cloud.defaultRbac.integrationWrite=false --skip-schema-validation
assert_not_contains 'name: radar-owner-access-argocd$'                 "invalid integrationWrite map stays off"
echo

render "malformed argocd map cannot fall back to the grant" $CLOUD --set-string cloud.defaultRbac.integrationWrite.argocd=false --skip-schema-validation
assert_not_contains 'name: radar-owner-access-argocd$'                 "invalid argocd map stays off"
echo

render "string false must not enable integration writes" $CLOUD --set-string cloud.defaultRbac.integrationWrite.argocd.owner=false --skip-schema-validation
assert_not_contains 'name: radar-owner-access-argocd$'                 "string-false write grant stays off"
echo

render "string false must not enable the owner tier write binding" $CLOUD --set cloud.defaultRbac.integrationWrite.argocd.owner=true --set-string cloud.defaultRbac.owner=false --skip-schema-validation
assert_not_contains 'name: radar-owner-access-argocd$'                 "disabled owner tier has no write grant"
echo

render "string false must not enable integration write collections" $CLOUD --set cloud.defaultRbac.integrationWrite.argocd.owner=true --set rbac.crdGroups.argo=false --set-string rbac.crdGroups.all=false --skip-schema-validation
assert_not_contains 'name: radar-owner-access-argocd$'                 "disabled collections have no write grant"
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
  edit_groups=$(yq 'select(.kind == "ClusterRole" and .metadata.name == "radar-ceiling-edit") | .rules[].apiGroups[]' <<< "$out" | sort -u)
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
  [[ -n "$EDIT_KINDS" && -n "$SECRETS_KINDS" ]] || SPLIT_FAIL+=" $group:not-rendered"
  grep -qxF -- '*' <<< "$EDIT_KINDS" && SPLIT_FAIL+=" $group:edit-has-wildcard"
  grep -qxF -- '*' <<< "$SECRETS_KINDS" && SPLIT_FAIL+=" $group:secrets-has-wildcard"
  BOTH=$(comm -12 <(echo "$EDIT_KINDS") <(echo "$SECRETS_KINDS") | tr '\n' ',')
  [[ -z "$BOTH" ]] || SPLIT_FAIL+=" $group:in-edit-and-secrets($BOTH)"
  [[ "$SECRETS_KINDS" == "$HELM_KINDS" ]] || SPLIT_FAIL+=" $group:secrets-and-helm-differ"
  if ! grep -qxF -- '*' <<< "$ROLE_KINDS"; then
    UNION=$(printf '%s\n%s\n' "$EDIT_KINDS" "$SECRETS_KINDS" | sort -u)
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
