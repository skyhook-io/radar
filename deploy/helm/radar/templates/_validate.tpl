{{/*
Every refusal the chart makes about its values, collected so one render
reports all of them at once instead of one per attempt. validate.yaml includes
it, so it runs in every configuration, rbacOnly and rbac.create=false
included, and before the other templates (Helm renders same-depth templates in
reverse name order). Checks that only matter to the Radar pod run only when
the Deployment renders.

Schema validation runs before templates, so the combined message covers what
the schema lets through, or everything when the schema is skipped.
*/}}
{{- define "radar.validate" -}}
{{- $errs := include "radar.validationErrors" . | fromJsonArray -}}
{{- if eq (len $errs) 1 -}}
{{- fail (first $errs) -}}
{{- else if $errs -}}
{{- $lines := list (printf "Radar's values have %d problems:" (len $errs)) -}}
{{- range $i, $e := $errs -}}
{{- $lines = append $lines (printf "%d. %s" (add1 $i) $e) -}}
{{- end -}}
{{- fail (join "\n" $lines) -}}
{{- end -}}
{{- end -}}

{{/*
radar.shown describes a rejected value for an error message. Only words a
setting itself uses are quoted; anything else is named by its type, since a
value in the wrong place can be a credential, and errors end up in CI logs
and GitOps status.
*/}}
{{- define "radar.shown" -}}
{{- if kindIs "invalid" . -}}null
{{- else if and (kindIs "string" .) (has (lower .) (list "" "true" "false" "yes" "no" "on" "off" "none" "proxy" "oidc" "auto" "manual" "impersonate" "user-token" "legacy" "constrained")) -}}the string {{ printf "%q" . }}
{{- else if kindIs "string" . -}}the string you gave
{{- else if kindIs "bool" . -}}{{ toString . }}
{{- else if or (kindIs "int" .) (kindIs "int64" .) (kindIs "float64" .) -}}a number
{{- else -}}a {{ kindOf . }}
{{- end -}}
{{- end -}}

{{/*
radar.unknownKey names a key that isn't a setting. A key that differs from a
setting only in case, a plural or by stopping short is repeated, so the typo
is easy to find;
anything else, which can be a credential pasted into the wrong place, is
described without its text. Input: dict "parent" "key" "allowed".
*/}}
{{- define "radar.unknownKey" -}}
{{- $k := lower .key -}}
{{- $near := false -}}
{{- range $setting := .allowed -}}
{{- $s := lower $setting -}}
{{- if or (eq $k $s) (eq $k (printf "%ss" $s)) (and (ge (len $k) 3) (hasPrefix $k $s)) -}}
{{- $near = true -}}
{{- end -}}
{{- end -}}
{{- if $near -}}
{{ .parent }}.{{ .key }} is not a setting
{{- else -}}
{{ .parent }} has a key that isn't a setting
{{- end -}}
{{- end -}}

{{/*
Whether a value meant as true or false is something else. Returns a refusal,
or nothing. A null or absent value is left alone: absent keys keep the meaning
they had before the key existed, so a --reuse-values upgrade renders as before.
*/}}
{{- define "radar.boolError" -}}
{{- $v := .value -}}
{{- if and (not (kindIs "invalid" $v)) (not (kindIs "bool" $v)) -}}
{{- if kindIs "string" $v -}}
{{- printf "%s must be true or false, not %s: parts of this chart read any non-empty string as true. Remove the quotes, or use --set instead of --set-string." .path (include "radar.shown" $v) -}}
{{- else -}}
{{- printf "%s must be true or false, not %s." .path (include "radar.shown" $v) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
radar.urlParts splits an absolute URL into scheme, host, userinfo, path,
query and fragment, as JSON. ok is false for what is plainly not a URL:
spaces or control characters, no scheme or //, or a malformed % escape in
the path. It never fails the render, as urlParse does, with the URL in the
error. Radar checks its own addresses fully at startup.
*/}}
{{- /* A URL path with its escapes decoded, as Radar compares it. Call only
       with a path whose escapes are well formed. */ -}}
{{- define "radar.decodedPath" -}}
{{- (urlParse (printf "http://h%s" .)).path -}}
{{- end -}}

{{- define "radar.urlParts" -}}
{{- $raw := toString . -}}
{{- $pat := "^([A-Za-z][A-Za-z0-9+.-]*)://([^/?#]*)([^?#]*)(\\?[^#]*)?(#.*)?$" -}}
{{- $r := dict "ok" false -}}
{{- if and (not (regexMatch "[\\x00-\\x20\\x7f]" $raw)) (regexMatch $pat $raw) -}}
{{- $authority := regexReplaceAll $pat $raw "${2}" -}}
{{- $hostport := regexReplaceAll "^.*@" $authority "" -}}
{{- $host := ternary (regexReplaceAll "^\\[([^\\]]+)\\](:[^:]*)?$" $hostport "${1}") (regexReplaceAll ":[^:]*$" $hostport "") (hasPrefix "[" $hostport) -}}
{{- if and (hasPrefix "[" $hostport) (not (regexMatch "^\\[[^\\]]+\\](:[^:]*)?$" $hostport)) -}}
{{- $host = "" -}}
{{- end -}}
{{- $path := regexReplaceAll $pat $raw "${3}" -}}
{{- $badEscape := "%([^0-9A-Fa-f]|[0-9A-Fa-f]([^0-9A-Fa-f]|$)|$)" -}}
{{- $r = dict "ok" (and (ne $host "") (not (regexMatch $badEscape $path)) (not (regexMatch $badEscape (regexReplaceAll $pat $raw "${5}")))) "scheme" (lower (regexReplaceAll $pat $raw "${1}")) "host" (lower $host) "userinfo" (contains "@" $authority) "path" $path "query" (regexReplaceAll $pat $raw "${4}") "fragment" (regexReplaceAll $pat $raw "${5}") -}}
{{- end -}}
{{- toJson $r -}}
{{- end -}}

{{- define "radar.loopbackHost" -}}
{{- $h := lower (toString .) -}}
{{- if or (eq $h "localhost") (regexMatch "^127(\\.[0-9]{1,3}){3}$" $h) (eq $h "::1") -}}true{{- end -}}
{{- end -}}

{{- define "radar.validationErrors" -}}
{{- $errs := list -}}
{{- $v := .Values -}}

{{- $defaultRbac := dict -}}
{{- /* Read inside a block only once it is a map: a string there is reported
       below, not a template error. */ -}}
{{- $authBlock := ternary $v.auth dict (kindIs "map" $v.auth) -}}
{{- $rbacBlock := ternary $v.rbac dict (kindIs "map" $v.rbac) -}}
{{- /* Blocks no template reads with these values. Their shape doesn't stop a
       render, so values shared with another release, or kept from an older
       one, don't block an upgrade that never uses them. */ -}}
{{- $unread := list -}}
{{- if and (kindIs "bool" $v.rbacOnly) $v.rbacOnly -}}
{{- $unread = concat $unread (list "image" "auth.oidc" "auth.proxy" "mcp" "mcp.oauth" "substrate" "substrate.api" "probes" "probes.liveness" "probes.readiness" "timeline" "timeline.postgres" "ingress" "httpRoute" "persistence" "argocd" "traffic" "usageReporting" "helm" "service" "cost" "cost.kubecost" "debug" "remoteCluster" "remoteCluster.kubeconfigSecret" "extraArgs" "env") -}}
{{- end -}}
{{- if eq (toString (dig "mode" "" $authBlock)) "none" -}}
{{- $unread = concat $unread (list "auth.oidc" "auth.proxy") -}}
{{- end -}}
{{- if ne (toString (dig "storage" "" (ternary $v.timeline dict (kindIs "map" $v.timeline)))) "postgres" -}}
{{- $unread = append $unread "timeline.postgres" -}}
{{- end -}}
{{- $cloudBlock := ternary $v.cloud dict (kindIs "map" $v.cloud) -}}
{{- $cloudOn := eq (toString (dig "enabled" false $cloudBlock)) "true" -}}
{{- if not $cloudOn -}}
{{- $unread = append $unread "cloud.enrollment" -}}
{{- end -}}
{{- /* The templates render RBAC only where rbac.create is set and not false; a string is refused below. */ -}}
{{- $rbacCreate := dig "create" false $rbacBlock -}}
{{- $rbacRenders := not (or (not $rbacCreate) (eq (toString $rbacCreate) "false")) -}}
{{- if not $rbacRenders -}}
{{- $unread = concat $unread (list "rbac.crdGroups" "rbac.additionalRules" "rbac.additionalCrdGroups") -}}
{{- end -}}
{{- /* Radar Cloud's bindings render only with Radar Cloud and the chart's
       RBAC on, and the tier add-ons only where cloud.defaultRbac.create is. */ -}}
{{- $defaultRbacBlock := dig "defaultRbac" dict $cloudBlock -}}
{{- if or (not $cloudOn) (not $rbacRenders) -}}
{{- $unread = concat $unread (list "cloud.defaultRbac switches" "cloud.defaultRbac keys" "cloud.defaultRbac.helm" "cloud.defaultRbac.clusterScopedRead" "cloud.defaultRbac.integrationRead" "cloud.defaultRbac.integrationWrite") -}}
{{- else if and (kindIs "map" $defaultRbacBlock) (eq (toString (dig "create" true $defaultRbacBlock)) "false") -}}
{{- $unread = concat $unread (list "cloud.defaultRbac.helm" "cloud.defaultRbac.clusterScopedRead" "cloud.defaultRbac.integrationRead" "cloud.defaultRbac.integrationWrite") -}}
{{- end -}}
{{- /* Blocks of settings must be maps before anything reads inside them. */ -}}
{{- range $path := list "image" "rbac" "cloud" "cloud.defaultRbac" "cloud.enrollment" "auth" "auth.oidc" "auth.impersonation" "mcp" "mcp.oauth" "substrate" "substrate.api" "probes" "probes.liveness" "probes.readiness" "timeline" "timeline.postgres" "ingress" "httpRoute" "persistence" "serviceAccount" "argocd" "traffic" "usageReporting" "helm" "service" "cost" "cost.kubecost" "debug" "auth.proxy" "rbac.crdGroups" "remoteCluster" "remoteCluster.kubeconfigSecret" "networkPolicy" -}}
{{- $parts := splitList "." $path -}}
{{- $parent := $v -}}
{{- if gt (len $parts) 1 -}}
{{- $parent = index $v (first $parts) -}}
{{- end -}}
{{- if and (kindIs "map" $parent) (not (has $path $unread)) -}}
{{- $value := index $parent (last $parts) -}}
{{- /* Templates read these blocks without a default, so null would stop
       the render further on with a template error. */ -}}
{{- $required := or (has $path (list "rbac" "cloud" "cloud.defaultRbac" "auth" "serviceAccount")) (and (not $v.rbacOnly) (has $path (list "image" "persistence" "timeline" "ingress" "httpRoute" "argocd" "probes" "probes.liveness" "probes.readiness" "traffic" "mcp" "service" "cost" "cost.kubecost" "debug"))) (and (not $v.rbacOnly) (ne (toString (dig "mode" "" $authBlock)) "none") (has $path (list "auth.proxy" "auth.oidc"))) (and (dig "create" false $rbacBlock) (eq $path "rbac.crdGroups")) -}}
{{- if and $required (not (hasKey $parent (last $parts))) -}}
{{- /* values.yaml has every block. Helm drops a key set to null, so a
       missing block was set to null, or comes from values reused from an
       older chart. */ -}}
{{- $errs = append $errs (printf "%s is not set: it was set to null, or Helm reused values from an older chart that didn't have it. Remove the null, or add the %s block from this chart's values.yaml to your values." $path $path) -}}
{{- else if not (or (and (kindIs "invalid" $value) (not $required)) (kindIs "map" $value)) -}}
{{- /* Name the type only: a misplaced value can be a credential. */ -}}
{{- $errs = append $errs (printf "%s must be a block of settings, not %s." $path (ternary "null" (printf "a %s" (kindOf $value)) (kindIs "invalid" $value))) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* Helm's own error for ranging over a string prints it, and a header
       value can be a credential. */ -}}
{{- if and (kindIs "map" $v.traffic) (not (has "traffic" $unread)) -}}
{{- range $key := list "prometheusHeaders" "prometheusHeadersFromEnv" "prometheusClusterLabels" -}}
{{- $value := index $v.traffic $key -}}
{{- if not (or (kindIs "invalid" $value) (kindIs "map" $value)) -}}
{{- $errs = append $errs (printf "traffic.%s must be a map of names to values, not a %s." $key (kindOf $value)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $path := list "extraArgs" "env" "rbac.additionalRules" "rbac.additionalCrdGroups" -}}
{{- $parts := splitList "." $path -}}
{{- $parent := $v -}}
{{- if gt (len $parts) 1 -}}
{{- $parent = index $v (first $parts) -}}
{{- end -}}
{{- if and (kindIs "map" $parent) (not (has $path $unread)) -}}
{{- $value := index $parent (last $parts) -}}
{{- if not (or (kindIs "invalid" $value) (kindIs "slice" $value)) -}}
{{- $errs = append $errs (printf "%s must be a list, not a %s." $path (kindOf $value)) -}}
{{- else if eq $path "extraArgs" -}}
{{- range $i, $arg := $value -}}
{{- if not (kindIs "string" $arg) -}}
{{- $errs = append $errs (printf "extraArgs entry %d must be a string, not %s." (add1 $i) (ternary "null" (printf "a %s" (kindOf $arg)) (kindIs "invalid" $arg))) -}}
{{- end -}}
{{- end -}}
{{- else if eq $path "rbac.additionalRules" -}}
{{- range $i, $rule := $value -}}
{{- if not (kindIs "map" $rule) -}}
{{- $errs = append $errs (printf "rbac.additionalRules entry %d must be a rule with apiGroups, resources and verbs, not %s." (add1 $i) (ternary "null" (printf "a %s" (kindOf $rule)) (kindIs "invalid" $rule))) -}}
{{- else -}}
{{- range $field := list "apiGroups" "resources" "verbs" "resourceNames" "nonResourceURLs" -}}
{{- $f := index $rule $field -}}
{{- if not (or (kindIs "invalid" $f) (kindIs "slice" $f)) -}}
{{- $errs = append $errs (printf "rbac.additionalRules entry %d: %s must be a list, not a %s." (add1 $i) $field (kindOf $f)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* Templates pass basePath straight to string functions. */ -}}
{{- if and (not $v.rbacOnly) (not (or (kindIs "invalid" $v.basePath) (kindIs "string" $v.basePath))) -}}
{{- $errs = append $errs (printf "basePath must be a path such as /radar, not a %s." (kindOf $v.basePath)) -}}
{{- end -}}
{{- if not $errs -}}
{{- /* With sign-in or Radar Cloud the chart grants the view* reads anyway,
       so those switches change nothing there. */ -}}
{{- $readsGranted := or (ne (toString (dig "mode" "none" (ternary $v.auth dict (kindIs "map" $v.auth)))) "none") (eq (toString (dig "enabled" false (ternary $v.cloud dict (kindIs "map" $v.cloud)))) "true") -}}
{{- /* Every boolean in values.schema.json must be a real boolean: templates read any non-empty string as true. */ -}}
{{- $enrollBlock := dig "enrollment" dict $cloudBlock -}}
{{- $enrollBlock = ternary $enrollBlock dict (kindIs "map" $enrollBlock) -}}
{{- $groups := list
      (list "" $v (list "rbacOnly" "showSecretsInLogs" "disableExec" "disableHelmWrite" "disableSelfUpgrade" "hideCloudHints"))
      (list "ingress." $v.ingress (list "enabled"))
      (list "httpRoute." $v.httpRoute (list "enabled"))
      (list "networkPolicy." $v.networkPolicy (list "enabled"))
      (list "persistence." $v.persistence (list "enabled"))
      (list "serviceAccount." $v.serviceAccount (list "create"))
      (list "argocd." $v.argocd (list "insecureTls"))
      (list "traffic." $v.traffic (list "prometheusSingleCluster"))
      (list "usageReporting." $v.usageReporting (list "enabled"))
      (list "substrate.api." (dig "api" dict (ternary $v.substrate dict (kindIs "map" $v.substrate))) (list "enabled"))
      (list "probes.liveness." (dig "liveness" dict (ternary $v.probes dict (kindIs "map" $v.probes))) (list "enabled"))
      (list "probes.readiness." (dig "readiness" dict (ternary $v.probes dict (kindIs "map" $v.probes))) (list "enabled"))
      (list "rbac." $v.rbac (ternary (concat (list "create" "helm" "secrets" "traffic" "podExec" "podLogs" "portForward" "metrics" "selfUpgrade" "viewNodeRuntime") (ternary list (list "viewRBAC" "viewWebhooks" "viewAdmissionPolicies") $readsGranted)) (list "create") $rbacRenders))
      (list "cloud." $v.cloud (ternary (concat (list "enabled") (ternary list (list "insecureSkipVerify") (and (kindIs "bool" $v.rbacOnly) $v.rbacOnly)) (ternary (list "systemRbac" "aiRbac") list $rbacRenders)) (list "enabled") (eq (toString (dig "enabled" false (ternary $v.cloud dict (kindIs "map" $v.cloud)))) "true")))
      (list "cloud.defaultRbac." (dig "defaultRbac" dict (ternary $v.cloud dict (kindIs "map" $v.cloud))) (list "create" "owner" "member" "viewer" "nodeOps"))
      (list "cloud.enrollment.serviceAccountToken." (dig "serviceAccountToken" dict $enrollBlock) (list "enabled"))
      (list "mcp." $v.mcp (list "enabled" "execTools" "httpTools"))
      (list "mcp.oauth." (dig "oauth" dict (ternary $v.mcp dict (kindIs "map" $v.mcp))) (list "enabled"))
      (list "auth.oidc." (dig "oidc" dict (ternary $v.auth dict (kindIs "map" $v.auth))) (list "insecureSkipVerify" "backchannelLogout" "enablePKCE")) -}}
{{- range $g := $groups -}}
{{- if not (or (has (trimSuffix "." (index $g 0)) $unread) (has (printf "%s switches" (trimSuffix "." (index $g 0))) $unread)) -}}
{{- $m := index $g 1 -}}
{{- if kindIs "map" $m -}}
{{- range $key := index $g 2 -}}
{{- $path := printf "%s%s" (index $g 0) $key -}}
{{- /* The schema never typed these, and the templates read the string
       "true" as true, so stored values can hold it. */ -}}
{{- if and (has $path (list "rbac.viewRBAC" "rbac.viewWebhooks" "rbac.viewNodeRuntime")) (kindIs "string" (index $m $key)) (eq (index $m $key) "true") -}}
{{- else -}}
{{- with include "radar.boolError" (dict "path" $path "value" (index $m $key)) -}}
{{- $errs = append $errs . -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* The keys of values.schema.json and values.yaml, by block;
       test-chart.sh checks them. */ -}}
{{- $settingKeys := dict "" (list "showSecretsInLogs" "affinity" "allowedHosts" "argocd" "audit" "auth" "basePath" "cloud" "cost" "debug" "disableExec" "disableHelmWrite" "disableSelfUpgrade" "env" "extraArgs" "extraVolumeMounts" "extraVolumes" "fullnameOverride" "helm" "hideCloudHints" "httpRoute" "image" "imagePullSecrets" "ingress" "initContainers" "listPageSize" "mcp" "nameOverride" "networkPolicy" "nodeSelector" "persistence" "podAnnotations" "podLabels" "podSecurityContext" "probes" "rbac" "rbacOnly" "remoteCluster" "replicaCount" "resources" "securityContext" "service" "serviceAccount" "substrate" "timeline" "tolerations" "traffic" "trustedOrigins" "usageReporting") "rbac" (list "additionalCrdGroups" "additionalRules" "crdGroups" "create" "helm" "metrics" "namespaces" "podExec" "podLogs" "portForward" "secretAccess" "secrets" "selfUpgrade" "traffic" "viewAdmissionPolicies" "viewNodeRuntime" "viewRBAC" "viewWebhooks") "cloud" (list "aiRbac" "caBundle" "clusterName" "clusterNamePrefix" "clusterNameSuffix" "defaultRbac" "enabled" "enrollment" "existingSecret" "existingSecretKey" "hubURL" "insecureSkipVerify" "systemRbac" "token" "url") "rbac.crdGroups" (list "agentSandbox" "agentSubstrate" "all" "amdGpu" "antrea" "apiRegistration" "argo" "awsNetworkPolicy" "awx" "calico" "certManager" "chaosMesh" "cilium" "clickhouse" "cloudnativePg" "clusterApi" "contour" "cosi" "crossplane" "descheduler" "dra" "envoyAiGateway" "envoyGateway" "externalDns" "externalSecrets" "flagger" "flux" "fluxOperator" "gatekeeper" "gatewayApi" "gcpMonitoring" "grafana" "inferenceGateway" "istio" "jobset" "k3sHelm" "kagent" "kaiScheduler" "kaito" "kargo" "karpenter" "keda" "knative" "kserve" "kubeflow" "kuberay" "kubeshark" "kubevirt" "kueue" "kured" "kyverno" "loggingOperator" "longhorn" "lws" "mariadb" "metallb" "multus" "networkPolicyApi" "nginx" "nimOperator" "nodeFeatureDiscovery" "nvidia" "objectBucket" "openshift" "opentelemetry" "prometheus" "reflector" "reloader" "rook" "sealedSecrets" "secretsStoreCsi" "strimzi" "sveltos" "systemUpgrade" "tekton" "traefik" "trivy" "velero" "verticalPodAutoscaler" "volcano" "volumeSnapshots") -}}
{{- /* Maps whose every entry is a switch. A misspelled key would leave the
       switch it meant at its default, so keys are checked too; rbac.crdGroups
       also accepts groups this chart doesn't list. */ -}}
{{- $defaultRbac = dig "defaultRbac" dict (ternary $v.cloud dict (kindIs "map" $v.cloud)) | default dict -}}
{{- $tiers := list "owner" "member" "viewer" -}}
{{- if and (kindIs "map" $defaultRbac) (not (has "cloud.defaultRbac keys" $unread)) -}}
{{- $known := list "clusterScopedRead" "create" "helm" "integrationRead" "integrationWrite" "member" "memberClusterRole" "nodeOps" "owner" "ownerClusterRole" "viewer" "viewerClusterRole" -}}
{{- range $key := keys $defaultRbac | sortAlpha -}}
{{- if not (has $key $known) -}}
{{- $errs = append $errs (printf "%s: use %s." (include "radar.unknownKey" (dict "parent" "cloud.defaultRbac" "key" $key "allowed" $known)) (join ", " $known)) -}}
{{- end -}}
{{- end -}}
{{- /* A tier's binding names its ClusterRole, so it must be a name. */ -}}
{{- if and (eq (toString (dig "enabled" false (ternary $v.cloud dict (kindIs "map" $v.cloud)))) "true") (eq (toString (dig "create" false $defaultRbac)) "true") (ne (toString (dig "create" true (ternary $v.rbac dict (kindIs "map" $v.rbac)))) "false") -}}
{{- range $tier := $tiers -}}
{{- $role := get $defaultRbac (printf "%sClusterRole" $tier) -}}
{{- if and (eq (toString (get $defaultRbac $tier)) "true") (not (and (kindIs "string" $role) $role)) -}}
{{- $errs = append $errs (printf "cloud.defaultRbac.%sClusterRole must be the name of a ClusterRole, not %s." $tier (include "radar.shown" $role)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $switchMaps := list
      (list "rbac.crdGroups" (dig "crdGroups" nil (ternary $v.rbac dict (kindIs "map" $v.rbac))) list)
      (list "cloud.defaultRbac.clusterScopedRead" (dig "clusterScopedRead" nil $defaultRbac) $tiers)
      (list "cloud.defaultRbac.integrationRead" (dig "integrationRead" nil $defaultRbac) $tiers)
      (list "cloud.defaultRbac.helm" (dig "helm" nil $defaultRbac) (list "owner" "member" "ownerAdmin")) -}}
{{- range $s := $switchMaps -}}
{{- if not (has (index $s 0) $unread) -}}
{{- $m := index $s 1 -}}
{{- $allowed := index $s 2 -}}
{{- if and (not (kindIs "invalid" $m)) (not (kindIs "map" $m)) -}}
{{- $errs = append $errs (printf "%s must be a map of true or false switches, not %s." (index $s 0) (include "radar.shown" $m)) -}}
{{- else if $m -}}
{{- range $key := keys $m | sortAlpha -}}
{{- if and $allowed (not (has $key $allowed)) -}}
{{- $errs = append $errs (printf "%s: use %s." (include "radar.unknownKey" (dict "parent" (index $s 0) "key" $key "allowed" $allowed)) (join ", " $allowed)) -}}
{{- else -}}
{{- /* A group this chart doesn't list could be anything, a credential
       included, so it isn't repeated. */ -}}
{{- $path := printf "%s.%s" (index $s 0) $key -}}
{{- if and (eq (index $s 0) "rbac.crdGroups") (not (has $key (get $settingKeys "rbac.crdGroups"))) -}}
{{- $path = "An rbac.crdGroups entry for a group this chart doesn't list" -}}
{{- end -}}
{{- with include "radar.boolError" (dict "path" $path "value" (index $m $key)) -}}
{{- $errs = append $errs . -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $writes := ternary nil (dig "integrationWrite" nil $defaultRbac) (has "cloud.defaultRbac.integrationWrite" $unread) -}}
{{- if and (not (kindIs "invalid" $writes)) (not (kindIs "map" $writes)) -}}
{{- $errs = append $errs (printf "cloud.defaultRbac.integrationWrite must be a map, not %s." (include "radar.shown" $writes)) -}}
{{- else if $writes -}}
{{- $capabilities := (.Files.Get "files/integration-write-baseline.yaml" | fromYaml).capabilities | keys | sortAlpha -}}
{{- range $capability := keys $writes | sortAlpha -}}
{{- $switch := index $writes $capability -}}
{{- if not (has $capability $capabilities) -}}
{{- $errs = append $errs (printf "%s: use %s." (include "radar.unknownKey" (dict "parent" "cloud.defaultRbac.integrationWrite" "key" $capability "allowed" $capabilities)) (join ", " $capabilities)) -}}
{{- else if and (not (kindIs "invalid" $switch)) (not (kindIs "map" $switch)) -}}
{{- $errs = append $errs (printf "cloud.defaultRbac.integrationWrite.%s must be a map such as {owner: true}, not %s." $capability (include "radar.shown" $switch)) -}}
{{- else if $switch -}}
{{- range $key := keys $switch | sortAlpha -}}
{{- if ne $key "owner" -}}
{{- $errs = append $errs (printf "%s: use owner." (include "radar.unknownKey" (dict "parent" (printf "cloud.defaultRbac.integrationWrite.%s" $capability) "key" $key "allowed" (list "owner")))) -}}
{{- else -}}
{{- with include "radar.boolError" (dict "path" (printf "cloud.defaultRbac.integrationWrite.%s.%s" $capability $key) "value" (index $switch $key)) -}}
{{- $errs = append $errs . -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- /* An absent secretAccess means auto (radar.secretAccessRestricted). */ -}}
{{- $sa := dig "secretAccess" nil (ternary $v.rbac dict (kindIs "map" $v.rbac)) -}}
{{- if and (not (kindIs "invalid" $sa)) (not (has (toString $sa) (list "auto" "manual" "none"))) -}}
{{- $errs = append $errs (printf "rbac.secretAccess must be auto, manual or none, not %s." (include "radar.shown" $sa)) -}}
{{- end -}}
{{- $authMode := dig "mode" nil (ternary $v.auth dict (kindIs "map" $v.auth)) -}}
{{- if not (has (toString $authMode) (list "none" "proxy" "oidc")) -}}
{{- $errs = append $errs (printf "auth.mode must be none, proxy or oidc, not %s." (include "radar.shown" $authMode)) -}}
{{- end -}}
{{- if and (kindIs "map" $v.timeline) (not (has "timeline" $unread)) -}}
{{- $storage := dig "storage" nil $v.timeline -}}
{{- if not (has (toString $storage) (list "memory" "sqlite" "postgres")) -}}
{{- $errs = append $errs (printf "timeline.storage must be memory, sqlite or postgres, not %s." (include "radar.shown" $storage)) -}}
{{- end -}}
{{- end -}}
{{- $credentials := dig "kubernetesCredentials" nil (ternary $v.auth dict (kindIs "map" $v.auth)) -}}
{{- if and (not (kindIs "invalid" $credentials)) (not (has (toString $credentials) (list "" "impersonate" "user-token"))) -}}
{{- $errs = append $errs (printf "auth.kubernetesCredentials must be impersonate or user-token, not %s." (include "radar.shown" $credentials)) -}}
{{- end -}}
{{- /* Anything but constrained reads as legacy, so a typo would quietly
       keep unconstrained impersonation. */ -}}
{{- $impersonationMode := dig "impersonation" "mode" nil (ternary $v.auth dict (kindIs "map" $v.auth)) -}}
{{- if and (not (kindIs "invalid" $impersonationMode)) (not (has (toString $impersonationMode) (list "" "legacy" "constrained"))) -}}
{{- $errs = append $errs (printf "auth.impersonation.mode must be legacy or constrained, not %s." (include "radar.shown" $impersonationMode)) -}}
{{- end -}}

{{- /* rbac.namespaces: a list of distinct namespace names. */ -}}
{{- if and (hasKey $v.rbac "namespaces") (empty $v.rbac.namespaces) -}}
{{- $errs = append $errs "rbac.namespaces is empty, so it names no namespace for Radar. List at least one namespace, or remove rbac.namespaces to give Radar cluster-wide access." -}}
{{- else if $v.rbac.namespaces -}}
{{- if not (kindIs "slice" $v.rbac.namespaces) -}}
{{- $errs = append $errs (printf "rbac.namespaces must be a list of namespace names, not %s." (include "radar.shown" $v.rbac.namespaces)) -}}
{{- else -}}
{{- $seen := dict -}}
{{- range $i, $ns := $v.rbac.namespaces -}}
{{- if not (and (kindIs "string" $ns) (regexMatch "^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$" $ns)) -}}
{{- $errs = append $errs (printf "rbac.namespaces entry %d is not a namespace name: use lowercase letters, digits and dashes, up to 63 characters." (add1 $i)) -}}
{{- else if hasKey $seen $ns -}}
{{- /* Positions, not the name: a value in the wrong place can be a credential. */ -}}
{{- $errs = append $errs (printf "rbac.namespaces entries %d and %d are the same namespace, so its RoleBindings would collide. List each namespace once." (get $seen $ns) (add1 $i)) -}}
{{- else -}}
{{- $_ := set $seen $ns (add1 $i) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* A key that differs from a setting only by case or a trailing s, or
       that belongs to the other of rbac and cloud, is a mistake: the setting
       it meant would silently keep its default. Other unknown keys pass,
       since stored values can hold keys of older charts. The lists are the
       keys of $settingKeys. */ -}}
{{- $crdGroups := dict -}}
{{- if and (kindIs "map" $v.rbac) (not (has "rbac.crdGroups" $unread)) -}}
{{- $crdGroups = $v.rbac.crdGroups -}}
{{- end -}}
{{- range $block := list (list "" $v (list "")) (list "rbac" $v.rbac (list "rbac" "cloud")) (list "cloud" $v.cloud (list "cloud" "rbac")) (list "rbac.crdGroups" $crdGroups (list "rbac.crdGroups")) -}}
{{- $name := index $block 0 -}}
{{- if kindIs "map" (index $block 1) -}}
{{- range $key := keys (index $block 1) | sortAlpha -}}
{{- if not (has $key (get $settingKeys $name)) -}}
{{- $k := lower $key -}}
{{- $meant := "" -}}
{{- range $where := index $block 2 -}}
{{- range $setting := get $settingKeys $where -}}
{{- $s := lower $setting -}}
{{- /* enabled and create mean something else in each block. */ -}}
{{- $crosses := and (ne $where $name) (has $s (list "enabled" "create")) -}}
{{- if and (not $meant) (not $crosses) (or (eq $k $s) (eq (printf "%ss" $k) $s) (eq $k (printf "%ss" $s))) -}}
{{- $meant = ternary $setting (printf "%s.%s" $where $setting) (eq $where "") -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if $meant -}}
{{- $errs = append $errs (printf "%s is not a setting: did you mean %s?" (ternary $key (printf "%s.%s" $name $key) (eq $name "")) $meant) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* The checks below read these values as Go templates do, so they run
       only once every value above has the right type and shape. */ -}}
{{- if not $errs -}}
{{- if $v.rbac.namespaces -}}
{{- /* With a remote kubeconfig and no RBAC here, rbac.namespaces names the
       target cluster's namespaces, which its own install checks. */ -}}
{{- $remoteOnly := and (not $rbacRenders) (dig "kubeconfigSecret" "name" "" (ternary $v.remoteCluster dict (kindIs "map" $v.remoteCluster))) -}}
{{- if and (has $.Release.Namespace $v.rbac.namespaces) (or $v.cloud.enabled (ne $v.auth.mode "none")) (not $remoteOnly) -}}
{{- $errs = append $errs (printf "rbac.namespaces must not include Radar's own namespace %s when auth or Radar Cloud is on: people with access there could use Radar's ServiceAccount%s. Install Radar in a namespace of its own." $.Release.Namespace (ternary " and the Secrets Radar keeps there" (ternary " and step outside the impersonation ceiling" ", which can impersonate anyone" (include "radar.constrainedImpersonation" . | eq "true")) (eq (toString $v.auth.kubernetesCredentials) "user-token"))) -}}
{{- end -}}
{{- if and $v.cloud.enabled $rbacRenders (dig "create" false $defaultRbac) (dig "owner" false $defaultRbac) (eq (toString (dig "nodeOps" nil $defaultRbac)) "true") -}}
{{- $errs = append $errs "cloud.defaultRbac.nodeOps cannot be used with rbac.namespaces: node operations act on the whole cluster. Set nodeOps to false." -}}
{{- end -}}
{{- end -}}

{{- /* User-token mode. */ -}}
{{- $userToken := include "radar.userTokenMode" . | eq "true" -}}
{{- if and $userToken (not $v.cloud.enabled) -}}
{{- $errs = append $errs "auth.kubernetesCredentials=user-token requires cloud.enabled=true: the user's token reaches Radar only through the Radar Cloud tunnel" -}}
{{- end -}}
{{- $utTunnel := include "radar.urlParts" $v.cloud.url | fromJson -}}
{{- $utHub := include "radar.urlParts" $v.cloud.hubURL | fromJson -}}
{{- /* Radar allows a plaintext address only to a loopback host. */ -}}
{{- $plainTunnel := and (eq (toString $utTunnel.scheme) "ws") (not (include "radar.loopbackHost" $utTunnel.host)) -}}
{{- $plainHub := and (include "radar.cloudEnrollmentMode" . | eq "true") (eq (toString $utHub.scheme) "http") (not (include "radar.loopbackHost" $utHub.host)) -}}
{{- if and $userToken (or (eq (toString $v.cloud.insecureSkipVerify) "true") $plainTunnel $plainHub) -}}
{{- $errs = append $errs "auth.kubernetesCredentials=user-token needs a verified tunnel: people's tokens travel over it, so cloud.insecureSkipVerify must be false, cloud.url must be wss:// and cloud.hubURL https://. Give the control plane a certificate the cluster trusts." -}}
{{- end -}}
{{- if and $userToken (eq (toString (dig "create" false $defaultRbac)) "true") -}}
{{- $errs = append $errs "auth.kubernetesCredentials=user-token requires cloud.defaultRbac.create=false: the Hub-role bindings (radar:owner/member/viewer) would grant cluster access to any token whose IdP groups include one of those names. People's access comes from your own RBAC in this mode." -}}
{{- end -}}
{{- /* A pinned image older than the mode would ignore it and keep impersonating,
       while this chart drops the impersonate grant: every call would 403.
       Only release-style tags are checked; others can't be compared. */ -}}
{{- $tag := toString (dig "tag" "" (ternary $v.image dict (kindIs "map" $v.image))) -}}
{{- /* The release the tag starts with. Every check compares against the
       lowest prerelease of a release, so a suffix can't change the answer. */ -}}
{{- $version := "" -}}
{{- if regexMatch "^v?(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)($|[-+@])" $tag -}}
{{- $version = regexFind "^v?(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)" $tag -}}
{{- end -}}
{{- $releaseTag := ne $version "" -}}
{{- if and $userToken (not $v.rbacOnly) $releaseTag (semverCompare "<1.18.0-0" $version) -}}
{{- $errs = append $errs (printf "auth.kubernetesCredentials=user-token requires Radar 1.18.0 or later, but image.tag pins Radar %s. Unset image.tag to use the chart's version, or pin 1.18.0 or later." $version) -}}
{{- end -}}
{{- /* Where calls made with a person's token go. Radar refuses to start on
       any of these mistakes; the chart says so before the pod is created. */ -}}
{{- /* The schema checks these types, but not with schema validation skipped,
       and radar.userTokenServer reads anything else as unset: a CA or proxy
       setting would silently fall away. */ -}}
{{- $authMap := ternary $v.auth dict (kindIs "map" $v.auth) -}}
{{- $utsRaw := get $authMap "userTokenServer" -}}
{{- if and (hasKey $authMap "userTokenServer") (not (or (kindIs "invalid" $utsRaw) (kindIs "map" $utsRaw))) -}}
{{- $errs = append $errs (printf "auth.userTokenServer must be a map with url, caBundle, caBundleExistingConfigMap, caBundleExistingSecret, caBundleExistingSecretNamespace, caBundleExistingKey and tlsServerName, not %s." (include "radar.shown" $utsRaw)) -}}
{{- else if kindIs "map" $utsRaw -}}
{{- $utsKeys := list "url" "caBundle" "caBundleExistingConfigMap" "caBundleExistingSecret" "caBundleExistingSecretNamespace" "caBundleExistingKey" "tlsServerName" -}}
{{- range $key := keys $utsRaw | sortAlpha -}}
{{- $val := get $utsRaw $key -}}
{{- if not (has $key $utsKeys) -}}
{{- $errs = append $errs (printf "%s: use %s." (include "radar.unknownKey" (dict "parent" "auth.userTokenServer" "key" $key "allowed" $utsKeys)) (join ", " $utsKeys)) -}}
{{- else if not (or (kindIs "invalid" $val) (kindIs "string" $val)) -}}
{{- $errs = append $errs (printf "auth.userTokenServer.%s must be a string, not %s." $key (include "radar.shown" $val)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $uts := include "radar.userTokenServer" . | fromJson -}}
{{- if $uts.set -}}
{{- $utsParts := include "radar.urlParts" $uts.url | fromJson -}}
{{- if eq $uts.url "" -}}
{{- $errs = append $errs "auth.userTokenServer.url is blank. Set the https:// address of the proxy, or leave it empty (\"\") to send people's calls to the API server." -}}
{{- else if or (not $utsParts.ok) (ne (toString $utsParts.scheme) "https") $utsParts.userinfo $utsParts.query $utsParts.fragment -}}
{{- $errs = append $errs (printf "auth.userTokenServer.url must be an https:// address with no user, query or fragment, not %q: people's tokens travel over it." $uts.url) -}}
{{- end -}}
{{- if not $userToken -}}
{{- $errs = append $errs "auth.userTokenServer needs auth.kubernetesCredentials=user-token: only calls made with a person's own token go there." -}}
{{- end -}}
{{- if and $releaseTag (semverCompare "<1.25.0-0" $version) -}}
{{- $errs = append $errs (printf "auth.userTokenServer requires Radar 1.25.0 or later, but image.tag pins Radar %s, which would send people's calls to the API server instead. Unset image.tag to use the chart's version, or pin a later release." $version) -}}
{{- end -}}
{{- end -}}
{{- if and (not $uts.set) (or $uts.anyCA $uts.keySet $uts.nameSet $uts.secretNamespaceSet) -}}
{{- $errs = append $errs "auth.userTokenServer.caBundle, caBundleExistingConfigMap, caBundleExistingSecret, caBundleExistingSecretNamespace, caBundleExistingKey and tlsServerName need auth.userTokenServer.url." -}}
{{- end -}}
{{- /* One CA source, so none is mounted while another is silently ignored. */ -}}
{{- if gt (len (without (list $uts.caSet $uts.configMapSet $uts.secretSet) false)) 1 -}}
{{- $errs = append $errs "auth.userTokenServer: set only one of caBundle, caBundleExistingConfigMap and caBundleExistingSecret." -}}
{{- end -}}
{{- if and $uts.secretNamespaceSet (not $uts.secretSet) -}}
{{- $errs = append $errs "auth.userTokenServer.caBundleExistingSecretNamespace is the namespace of caBundleExistingSecret. Set that too, or remove it." -}}
{{- end -}}
{{- if and $uts.secretNamespaceSet (or (gt (len $uts.secretNamespace) 63) (not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$" $uts.secretNamespace))) -}}
{{- $errs = append $errs (printf "auth.userTokenServer.caBundleExistingSecretNamespace must be a namespace name, not %q." $uts.secretNamespace) -}}
{{- end -}}
{{- if $uts.secretRemote -}}
{{- if include "radar.secretAccessNone" . | eq "true" -}}
{{- $errs = append $errs "auth.userTokenServer.caBundleExistingSecretNamespace needs Radar to read that Secret with its own ServiceAccount, which rbac.secretAccess=none forbids. Install Radar in the Secret's namespace, or give the CA in caBundle." -}}
{{- end -}}
{{- if dig "kubeconfigSecret" "name" "" ($v.remoteCluster | default dict) -}}
{{- $errs = append $errs "auth.userTokenServer.caBundleExistingSecretNamespace can't be used with remoteCluster.kubeconfigSecret: Radar would look for the Secret in the remote cluster. Give the CA in caBundle, or a ConfigMap or Secret in Radar's namespace." -}}
{{- end -}}
{{- end -}}
{{- if and $uts.keySet (not (or $uts.configMapSet $uts.secretSet)) -}}
{{- $errs = append $errs "auth.userTokenServer.caBundleExistingKey names the key in caBundleExistingConfigMap or caBundleExistingSecret. Set one of those, or remove it." -}}
{{- end -}}
{{- range $field := list "configMap" "secret" -}}
{{- $given := get $uts (printf "%sSet" $field) -}}
{{- $nm := get $uts $field -}}
{{- if and $given (or (gt (len $nm) 253) (not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$" $nm))) -}}
{{- $errs = append $errs (printf "auth.userTokenServer.caBundleExisting%s must be the name of a %s, not %q." (ternary "ConfigMap" "Secret" (eq $field "configMap")) (ternary "ConfigMap in Radar's namespace" "Secret" (eq $field "configMap")) $nm) -}}
{{- end -}}
{{- end -}}
{{- if and $uts.keySet (or (gt (len $uts.key) 253) (not (regexMatch "^[-._a-zA-Z0-9]+$" $uts.key))) -}}
{{- $errs = append $errs (printf "auth.userTokenServer.caBundleExistingKey must be a key name (letters, digits, -, _ and .), not %q." $uts.key) -}}
{{- end -}}
{{- if and $uts.caSet (not (contains "-----BEGIN CERTIFICATE-----" $uts.caBundle)) -}}
{{- $errs = append $errs "auth.userTokenServer.caBundle holds no PEM certificate (-----BEGIN CERTIFICATE-----). Paste the CA that signed the proxy's certificate, or leave it empty to trust the system roots." -}}
{{- end -}}
{{- if and $uts.nameSet (or (eq $uts.tlsServerName "") (regexMatch "[\\s/:]" $uts.tlsServerName)) -}}
{{- $errs = append $errs (printf "auth.userTokenServer.tlsServerName must be a host name, not %q." $uts.tlsServerName) -}}
{{- end -}}

{{- /* Secret access. rbac.traffic is not refused: under none and manual the
       ClusterRole drops its Secret rule and keeps nothing else from it. */ -}}
{{- $secretsOff := include "radar.secretAccessRestricted" . | eq "true" -}}
{{- $secretsNone := include "radar.secretAccessNone" . | eq "true" -}}
{{- $secretAccess := toString $v.rbac.secretAccess -}}
{{- if $secretsOff -}}
{{- if eq (toString $v.rbac.secrets) "true" -}}
{{- $errs = append $errs (printf "rbac.secrets=true conflicts with rbac.secretAccess=%s: it grants Radar access to Secrets. Set rbac.secrets=false." $secretAccess) -}}
{{- end -}}
{{- /* rbac.crdGroups and the custom RBAC lists render only with rbac.create. */ -}}
{{- if and $rbacRenders (kindIs "map" $v.rbac.crdGroups) (kindIs "bool" $v.rbac.crdGroups.all) $v.rbac.crdGroups.all -}}
{{- $errs = append $errs (printf "rbac.crdGroups.all=true conflicts with rbac.secretAccess=%s: it grants reads on every resource, Secrets included. Set rbac.crdGroups.all=false and turn on the groups you need under rbac.crdGroups." $secretAccess) -}}
{{- end -}}
{{- /* With auth or Radar Cloud on, rbac.helm only grants people Helm roles,
       used under their own identity, so it stays allowed. */ -}}
{{- if and (include "radar.helmEnabled" . | eq "true") (eq $v.auth.mode "none") (not $v.cloud.enabled) -}}
{{- if $secretsNone -}}
{{- $errs = append $errs "rbac.helm=true conflicts with rbac.secretAccess=none: without authentication or Radar Cloud, Radar manages Helm releases with its own ServiceAccount, which needs Secrets. Set rbac.helm=false." -}}
{{- else -}}
{{- $errs = append $errs "rbac.helm=true conflicts with rbac.secretAccess=manual: without authentication or Radar Cloud it grants Radar's ServiceAccount write access to every resource in every namespace, Secrets included, and a write returns the Secret it changed. Set rbac.helm=false, and grant Radar's ServiceAccount Helm access yourself in the namespaces you choose." -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if $secretsNone -}}
{{- if eq (toString $v.rbac.selfUpgrade) "true" -}}
{{- $errs = append $errs "rbac.selfUpgrade=true conflicts with rbac.secretAccess=none: upgrading Radar from Radar Cloud reads the Helm release, which is stored in a Secret. Set rbac.selfUpgrade=false and upgrade Radar with Helm." -}}
{{- end -}}
{{- range $ruleIndex, $rule := (ternary $v.rbac.additionalRules list (and $rbacRenders (kindIs "slice" $v.rbac.additionalRules))) -}}
{{- $r := ternary $rule dict (kindIs "map" $rule) -}}
{{- $groups := ternary $r.apiGroups list (kindIs "slice" $r.apiGroups) -}}
{{- $resources := ternary $r.resources list (kindIs "slice" $r.resources) -}}
{{- $anyGroup := has "*" $groups -}}
{{- $anyResource := has "*" $resources -}}
{{- $coversSecrets := and (or (has "" $groups) $anyGroup) (or (has "secrets" $resources) $anyResource) -}}
{{- $coversVM := and (or (has "operator.victoriametrics.com" $groups) $anyGroup) (or $anyResource (has "vmagents" $resources) (has "vmclusters" $resources) (has "vmsingles" $resources)) -}}
{{- $coversBGP := and (or (has "metallb.io" $groups) $anyGroup) (or $anyResource (has "bgppeers" $resources)) -}}
{{- $coversKagent := and (or (has "api.kagent.dev" $groups) $anyGroup) (or $anyResource (has "remotemcpservers" $resources) (has "modelconfigs" $resources) (has "harnesses" $resources) (has "sandboxtemplates" $resources)) -}}
{{- $coversKargo := and (or (has "kargo.akuity.io" $groups) $anyGroup) (or $anyResource (has "projectconfigs" $resources) (has "clusterconfigs" $resources)) -}}
{{- $coversAgentgateway := and (or (has "agentgateway.dev" $groups) $anyGroup) (or $anyResource (has "agentgatewaybackends" $resources) (has "agentgatewaypolicies" $resources) (has "agentgatewayparameters" $resources)) -}}
{{- $coversGenerators := and (or (has "generators.external-secrets.io" $groups) $anyGroup) (or $anyResource (has "fakes" $resources) (has "generatorstates" $resources) (has "clustergenerators" $resources) (has "webhooks" $resources)) -}}
{{- $coversLoggingOutputs := and (or (has "logging.banzaicloud.io" $groups) $anyGroup) (or $anyResource (has "outputs" $resources) (has "clusteroutputs" $resources) (has "syslogngoutputs" $resources) (has "syslogngclusteroutputs" $resources)) -}}
{{- $coversClickHouse := and (or (has "clickhouse.altinity.com" $groups) $anyGroup) (or $anyResource (has "clickhouseinstallations" $resources) (has "clickhouseinstallationtemplates" $resources) (has "clickhouseoperatorconfigurations" $resources)) -}}
{{- $coversSveltos := or (and (or (has "config.projectsveltos.io" $groups) $anyGroup) (or $anyResource (has "clusterreports" $resources))) (and (or (has "lib.projectsveltos.io" $groups) $anyGroup) (or $anyResource (has "configurationbundles" $resources) (has "healthcheckreports" $resources) (has "eventreports" $resources))) -}}
{{- if or $coversSecrets $coversVM $coversBGP $coversKagent $coversKargo $coversAgentgateway $coversGenerators $coversLoggingOutputs $coversClickHouse $coversSveltos -}}
{{- $errs = append $errs (printf "rbac.additionalRules entry %d covers Secrets or objects that can hold credentials inline, which conflicts with rbac.secretAccess=none. Remove the rule, or narrow it so it covers none of core Secrets, VictoriaMetrics VMAgent/VMCluster/VMSingle, MetalLB BGPPeers, kagent RemoteMCPServers/ModelConfigs/Harnesses/SandboxTemplates, Kargo ProjectConfigs/ClusterConfigs, agentgateway AgentgatewayBackends/AgentgatewayPolicies/AgentgatewayParameters, External Secrets Fakes/GeneratorStates/ClusterGenerators/Webhooks, Logging operator outputs, ClickHouse installations/templates/operator configurations or Sveltos ClusterReports/ConfigurationBundles/HealthCheckReports/EventReports. To grant Radar Secret access yourself, use rbac.secretAccess=manual." (add1 $ruleIndex)) -}}
{{- end -}}
{{- end -}}
{{- range (ternary $v.rbac.additionalCrdGroups list (and $rbacRenders (kindIs "slice" $v.rbac.additionalCrdGroups))) -}}
{{- if has (toString .) (list "*" "" "operator.victoriametrics.com" "metallb.io" "api.kagent.dev" "kargo.akuity.io" "agentgateway.dev" "generators.external-secrets.io" "logging.banzaicloud.io" "clickhouse.altinity.com" "config.projectsveltos.io" "lib.projectsveltos.io") -}}
{{- $errs = append $errs (printf "rbac.additionalCrdGroups lists %q, which conflicts with rbac.secretAccess=none: that group includes Secrets or objects that can hold credentials inline. Remove it from rbac.additionalCrdGroups." (toString .)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if and $v.disableHelmWrite (include "radar.helmEnabled" . | eq "true") -}}
{{- $errs = append $errs (printf "rbac.helm=true conflicts with disableHelmWrite=true: rbac.helm grants what installing, upgrading, rolling back and uninstalling Helm releases through Radar needs. Set rbac.helm=false.%s" (ternary "" " With authentication and Radar Cloud off, also set rbac.secrets=true to keep Helm release status and history." $secretsOff)) -}}
{{- end -}}
{{- if and $v.disableSelfUpgrade (eq (toString $v.rbac.selfUpgrade) "true") -}}
{{- $errs = append $errs "rbac.selfUpgrade=true conflicts with disableSelfUpgrade=true: rbac.selfUpgrade grants what upgrading Radar from Radar Cloud needs. Set rbac.selfUpgrade=false and upgrade Radar with Helm." -}}
{{- end -}}

{{- /* rbacOnly and rbac.create. */ -}}
{{- /* A value in place of the enrollment block is most likely the key itself. */ -}}
{{- $enrollment := dig "enrollment" nil (ternary $v.cloud dict (kindIs "map" $v.cloud)) -}}
{{- $inlineKey := ternary (dig "key" "" (ternary $enrollment dict (kindIs "map" $enrollment))) $enrollment (kindIs "map" $enrollment) -}}
{{- if and $v.rbacOnly (or $v.cloud.token $inlineKey) -}}
{{- $errs = append $errs "rbacOnly=true runs no Radar here, so it needs no Radar Cloud token or enrollment key, and Helm would keep an inline one in this cluster's release record. Remove cloud.token and cloud.enrollment.key from this install. Give them only to the install where the Radar pod runs, ideally through existingSecret." -}}
{{- end -}}
{{- if not $v.rbac.create -}}
{{- if $v.rbacOnly -}}
{{- $errs = append $errs "rbacOnly=true installs only Radar's RBAC, but rbac.create=false renders none of it. Set rbac.create=true." -}}
{{- end -}}
{{- if and $v.cloud.enabled (eq (toString (dig "create" false $defaultRbac)) "true") (not $userToken) -}}
{{- $errs = append $errs "rbac.create=false renders no RBAC, but cloud.defaultRbac.create=true asks for the Radar Cloud role bindings. Bind the radar:owner, radar:member and radar:viewer groups yourself, then set cloud.defaultRbac.create=false. If the chart made those bindings before, bind the groups first: this upgrade removes the chart's, and people lose access until yours exist." -}}
{{- end -}}
{{- if eq (toString $v.rbac.selfUpgrade) "true" -}}
{{- $errs = append $errs "rbac.create=false renders no RBAC, but rbac.selfUpgrade=true asks for the Role that lets Radar upgrade itself. Set rbac.selfUpgrade=false. To keep upgrades from Radar Cloud, grant Radar's ServiceAccount get and patch on its own Deployment and list on Secrets in its namespace yourself; Radar detects that at startup." -}}
{{- end -}}
{{- end -}}

{{- /* The rest only matters to the Radar pod, which rbacOnly doesn't run. */ -}}
{{- if not $v.rbacOnly -}}
{{- $args := list -}}
{{- /* Only Radar's pod reads extraArgs and env. */ -}}
{{- $argList := ternary $v.extraArgs list (and (kindIs "slice" $v.extraArgs) (not (has "extraArgs" $unread))) -}}
{{- $envList := ternary $v.env list (and (kindIs "slice" $v.env) (not (has "env" $unread))) -}}
{{- range $argList -}}
{{- /* Evaluate first: extraArgs render through tpl, so a templated value must not slip past the checks. */ -}}
{{- $args = append $args (tpl (toString .) $) -}}
{{- end -}}
{{- $chartMode := toString $v.auth.mode -}}
{{- $mcpOAuth := dig "oauth" "enabled" false (ternary $v.mcp dict (kindIs "map" $v.mcp)) -}}
{{- if $mcpOAuth -}}
{{- if not $v.mcp.enabled -}}
{{- $errs = append $errs "mcp.oauth.enabled requires mcp.enabled=true" -}}
{{- end -}}
{{- if $v.cloud.enabled -}}
{{- $errs = append $errs "mcp.oauth.enabled is not supported with cloud.enabled=true" -}}
{{- end -}}
{{- if ne $v.auth.mode "oidc" -}}
{{- $errs = append $errs "mcp.oauth.enabled requires auth.mode=oidc" -}}
{{- end -}}
{{- if ne (int $v.replicaCount) 1 -}}
{{- $errs = append $errs "mcp.oauth.enabled requires replicaCount=1: OAuth clients and tokens are stored in memory and are not shared across pods" -}}
{{- end -}}
{{- end -}}
{{- if and (dig "enabled" false (ternary $v.persistence dict (kindIs "map" $v.persistence))) (eq (toString (dig "storage" "" (ternary $v.timeline dict (kindIs "map" $v.timeline)))) "sqlite") (gt (int $v.replicaCount) 1) -}}
{{- $errs = append $errs "replicaCount must be 1 when persistence.enabled=true and timeline.storage=sqlite: a single PVC cannot be safely shared across pods (RWO volumes won't attach to a second pod, RWX volumes risk SQLite corruption)" -}}
{{- end -}}
{{- if and (eq (toString (dig "storage" "" (ternary $v.timeline dict (kindIs "map" $v.timeline)))) "postgres") (not (dig "postgres" "existingSecret" "" (ternary $v.timeline dict (kindIs "map" $v.timeline)))) -}}
{{- $errs = append $errs "timeline.postgres.existingSecret is required when timeline.storage=postgres" -}}
{{- end -}}
{{- if $v.rbac.namespaces -}}
{{- if and $releaseTag (semverCompare "<1.19.1-0" $version) -}}
{{- $errs = append $errs (printf "rbac.namespaces requires Radar 1.19.1 or later, but image.tag pins Radar %s. Unset image.tag to use the chart's version, or pin 1.19.1 or later." $version) -}}
{{- end -}}
{{- end -}}
{{- /* Flags the chart decides, each as (setting, what it sets). An extraArgs
       entry or env variable that names one is refused whatever its value:
       the setting is the one place to change it. */ -}}
{{- $guarded := dict -}}
{{- $remoteKubeconfig := dig "kubeconfigSecret" dict (ternary $v.remoteCluster dict (kindIs "map" $v.remoteCluster)) | default dict -}}
{{- if dig "name" "" $remoteKubeconfig -}}
{{- if not $v.cloud.enabled -}}
{{- $errs = append $errs "remoteCluster.kubeconfigSecret requires cloud.enabled=true" -}}
{{- end -}}
{{- $_ := set $guarded "kubeconfig" (list "remoteCluster.kubeconfigSecret" "--kubeconfig") -}}
{{- $_ := set $guarded "kubeconfig-dir" (list "remoteCluster.kubeconfigSecret" "the only kubeconfig") -}}
{{- $_ := set $guarded "remote-cluster" (list "remoteCluster.kubeconfigSecret" "--remote-cluster") -}}
{{- if and $releaseTag (semverCompare "<1.23.2-0" $version) -}}
{{- $errs = append $errs (printf "remoteCluster.kubeconfigSecret requires a Radar release after 1.23.1, but image.tag pins Radar %s, which doesn't know --remote-cluster and would not start. Unset image.tag to use the chart's version, or pin a later release." $version) -}}
{{- end -}}
{{- end -}}
{{- if $v.rbac.namespaces -}}
{{- $_ := set $guarded "namespace-scope" (list "rbac.namespaces" "Radar's namespaces" "Remove it: Radar refuses to start with it on beside rbac.namespaces, which already keeps Radar to the namespaces it lists.") -}}
{{- $_ := set $guarded "rbac-namespaces" (list "rbac.namespaces" "Radar's namespaces" (printf "Remove it. If Radar reads it now, also set rbac.namespaces to the namespaces it lists, in the same upgrade%s." (ternary ", which also changes the namespaces the chart binds Radar's RBAC in" "" $rbacRenders))) -}}
{{- end -}}
{{- if $v.disableHelmWrite -}}
{{- $_ := set $guarded "disable-helm-write" (list "disableHelmWrite=true" "--disable-helm-write") -}}
{{- end -}}
{{- if $v.disableExec -}}
{{- $_ := set $guarded "disable-exec" (list "disableExec=true" "--disable-exec") -}}
{{- end -}}
{{- if $v.disableSelfUpgrade -}}
{{- if and $releaseTag (semverCompare "<1.23.0-0" $version) -}}
{{- $errs = append $errs (printf "disableSelfUpgrade=true requires Radar 1.23.0 or later, but image.tag pins Radar %s, which doesn't know --disable-self-upgrade and would not start. Unset image.tag to use the chart's version, or pin 1.23.0 or later." $version) -}}
{{- end -}}
{{- $_ := set $guarded "disable-self-upgrade" (list "disableSelfUpgrade=true" "--disable-self-upgrade") -}}
{{- end -}}
{{- if $secretsOff -}}
{{- if and $releaseTag (semverCompare "<1.23.0-0" $version) -}}
{{- $errs = append $errs (printf "rbac.secretAccess=%s requires Radar 1.23.0 or later, but image.tag pins Radar %s, which doesn't know --secret-access=%s and would not start. Unset image.tag to use the chart's version, or pin 1.23.0 or later." $secretAccess $version $secretAccess) -}}
{{- end -}}
{{- $_ := set $guarded "secret-access" (list (printf "rbac.secretAccess=%s" $secretAccess) (printf "--secret-access=%s" $secretAccess) (ternary "Remove it. If Radar reads it now, also set rbac.secretAccess in the same upgrade: none if the flag gives none, otherwise manual, which keeps Radar reading Secrets only where its RBAC already allows. auto would also have the chart grant Radar Secret read." "Remove it. If Radar reads it now, also set rbac.secretAccess to the value it gives, in the same upgrade." $rbacRenders)) -}}
{{- end -}}
{{- /* The credential mode decides which RBAC the chart renders. */ -}}
{{- /* What the chart grants or drops along with the mode the advice moves
       to, besides the impersonation a user-token release has no use for. */ -}}
{{- $chartCredentials := toString (dig "kubernetesCredentials" "" (ternary $v.auth dict (kindIs "map" $v.auth))) -}}
{{- $credNote := "" -}}
{{- if not $rbacRenders -}}
{{- else if eq $chartCredentials "user-token" -}}
{{- $credNote = " If that is impersonate, the chart also lets Radar's ServiceAccount impersonate any user and group, which that mode uses." -}}
{{- else if eq (toString $v.rbac.portForward) "true" -}}
{{- $credNote = " If that is user-token, the chart also stops granting the port-forward rbac.portForward gives, which Radar uses to reach Hubble and Goldmane when it can't connect to them directly." -}}
{{- end -}}
{{- $_ := set $guarded "auth-k8s-credentials" (list "auth.kubernetesCredentials" "Radar's credential mode and the RBAC that goes with it" "move" $credNote) -}}
{{- $_ := set $guarded "auth-k8s-user-token-server" (list "auth.userTokenServer.url" "where Radar sends people's tokens" "move") -}}
{{- $_ := set $guarded "auth-k8s-user-token-ca-file" (list "auth.userTokenServer.caBundle" "the CA Radar trusts for auth.userTokenServer.url" "Remove it. If Radar reads it now, set auth.userTokenServer.caBundleExistingConfigMap or caBundleExistingSecret to where that file comes from, or caBundle to the certificates in it, in the same upgrade.") -}}
{{- $_ := set $guarded "auth-k8s-user-token-ca-secret" (list "auth.userTokenServer.caBundleExistingSecret and caBundleExistingSecretNamespace" "the Secret Radar reads the CA for auth.userTokenServer.url from" "move") -}}
{{- $_ := set $guarded "auth-k8s-user-token-ca-secret-key" (list "auth.userTokenServer.caBundleExistingKey" "the key Radar reads the CA for auth.userTokenServer.url from" "move") -}}
{{- $_ := set $guarded "auth-k8s-user-token-tls-server-name" (list "auth.userTokenServer.tlsServerName" "the name Radar checks the certificate of auth.userTokenServer.url against" "move") -}}
{{- /* Radar sends its connection credential to whichever address it reads,
       and connects even without cloud.enabled, which the chart's sign-in and
       RBAC follow. Radar ignores the other mode's address and key file: with
       a token it reads no Hub address or key, and with a key no agent
       address. A token or the verification flag does nothing without an
       address, so those matter only with Radar Cloud on. */ -}}
{{- $enrolls := include "radar.cloudEnrollmentMode" . | eq "true" -}}
{{- $enrollMap := ternary $v.cloud.enrollment dict (kindIs "map" $v.cloud.enrollment) -}}
{{- $serviceAccountToken := (include "radar.cloudServiceAccountToken" . | fromJson).enabled -}}
{{- $tokenMode := and $v.cloud.enabled (not $enrolls) -}}
{{- if not $enrolls -}}
{{- $_ := set $guarded "cloud-url" (list "cloud.url" "where Radar sends its Radar Cloud token" "move") -}}
{{- end -}}
{{- if not $tokenMode -}}
{{- $_ := set $guarded "cloud-hub-url" (list "cloud.hubURL" "where Radar sends its enrollment key" "move") -}}
{{- $_ := set $guarded "cloud-enrollment-key-file" (list "cloud.enrollment" "Radar's enrollment key" "Remove it. If Radar reads it now, also put that key in the Secret cloud.enrollment.existingSecret names, in the same upgrade.") -}}
{{- end -}}
{{- /* Radar refuses to start with the token file and any other way to join. */ -}}
{{- $_ := set $guarded "cloud-enrollment-service-account-token-file" (list "cloud.enrollment.serviceAccountToken.enabled" "whether Radar joins with its ServiceAccount token" "Remove it. To join with the ServiceAccount token, set cloud.enrollment.serviceAccountToken.enabled=true instead, in the same upgrade.") -}}
{{- if $v.cloud.enabled -}}
{{- $_ := set $guarded "cloud-token" (list "cloud.token or cloud.existingSecret" "Radar's Radar Cloud token" (ternary "Remove it: with an enrollment key, Radar gets its token by enrolling. If Radar connects with this token now, set cloud.token, cloud.url and cloud.clusterName and remove cloud.enrollment instead, in the same upgrade." (ternary "Remove it. If Radar reads it now, also put that token under cloud.existingSecretKey in the Secret cloud.existingSecret names, in the same upgrade." "Remove it. If Radar reads it now, also set cloud.token to that token, in the same upgrade." (not (empty $v.cloud.existingSecret))) $enrolls)) -}}
{{- $_ := set $guarded "cloud-insecure-skip-verify" (list "cloud.insecureSkipVerify" "whether Radar checks the tunnel's certificate") -}}
{{- end -}}
{{- /* In token mode --cluster-name is the ID Radar presents to Radar Cloud. */ -}}
{{- if $tokenMode -}}
{{- $_ := set $guarded "cluster-name" (list "cloud.clusterName" "the ID Radar Cloud knows this cluster by" "move") -}}
{{- end -}}
{{- range $i, $arg := $args -}}
{{- /* Kubernetes fills in a $(VAR), so one in a flag's name, or as an entry
       of its own, could become any flag, including these. */ -}}
{{- if regexMatch "^-+[A-Za-z0-9-]*\\$\\(" $arg -}}
{{- $errs = append $errs (printf "extraArgs entry %d takes its flag name from a $(VAR), which the chart can't check. Write the flag name out; its value can still come from a $(VAR)." (add1 $i)) -}}
{{- else if and (hasPrefix "$(" $arg) (gt $i 0) (regexMatch "^--?[A-Za-z][A-Za-z0-9-]*$" (toString (index $args (sub $i 1)))) (or (lt $i 2) (not (regexMatch "^--?[A-Za-z][A-Za-z0-9-]*$" (toString (index $args (sub $i 2)))))) -}}
{{- /* The value of the flag before it, as in --prometheus-url $(URL).
       Not after "--", or where that flag could itself be a value. */ -}}
{{- else if hasPrefix "$(" $arg -}}
{{- $errs = append $errs (printf "extraArgs entry %d is a $(VAR) on its own, which Kubernetes could expand into any flag, including ones the chart decides. Give it with its flag, as --flag=$(VAR)." (add1 $i)) -}}
{{- end -}}
{{- $flag := regexReplaceAll "=$" (regexFind "^--?[A-Za-z0-9-]+(=|$)" $arg) "" -}}
{{- $name := regexReplaceAll "^--?" $flag "" -}}
{{- if eq $name "auth-mode" -}}
{{- $given := "" -}}
{{- if contains "=" $arg -}}
{{- $given = regexReplaceAll "^[^=]*=" $arg "" -}}
{{- else if lt (add1 $i) (len $args) -}}
{{- $given = index $args (add1 $i) -}}
{{- end -}}
{{- if $v.cloud.enabled -}}
{{- /* Radar Cloud signs people in: Radar then uses proxy sign-in whatever
       the flag says, or refuses to start with oidc. */ -}}
{{- $errs = append $errs (printf "extraArgs %s conflicts with auth.mode, which sets how people sign in. With cloud.enabled=true, Radar Cloud signs people in and Radar uses proxy sign-in, so the flag changes nothing or stops Radar from starting. Remove it from extraArgs." $flag) -}}
{{- else if or $rbacRenders (ne $chartMode "none") -}}
{{- /* The chart's RBAC follows auth.mode, and with sign-in on the chart
       passes --auth-mode itself. */ -}}
{{- $note := "" -}}
{{- if not $rbacRenders -}}
{{- else if and (eq $chartMode "none") (or (has $given (list "proxy" "oidc")) (contains "$(" $given)) -}}
{{- /* Sign-in through auth.mode grants the ServiceAccount impersonation,
       which a release signing people in through the flag granted itself,
       if at all. */ -}}
{{- $note = printf " Turning sign-in on through auth.mode also lets Radar's ServiceAccount %simpersonate any user and group; auth.impersonation.mode=constrained limits what it can do as them." (ternary "" "read RBAC, webhooks and admission policies, and " (and (eq (toString $v.rbac.viewRBAC) "true") (eq (toString $v.rbac.viewWebhooks) "true") (eq (toString $v.rbac.viewAdmissionPolicies) "true"))) -}}
{{- if and (not $secretsOff) (not $v.rbac.secrets) (not (include "radar.helmEnabled" $ | eq "true")) -}}
{{- /* Sign-in turns on the ServiceAccount's Secret read under auto, which
       the release didn't have. manual keeps it off, but also drops the
       client certificates rbac.traffic grants under auto. */ -}}
{{- $note = printf "%s It also lets it read Secrets %s; set rbac.secretAccess=manual to keep that off.%s" $note (ternary "in the namespaces rbac.namespaces lists" "in every namespace" (not (empty $v.rbac.namespaces))) (ternary " With manual the chart stops granting the Hubble and Goldmane client certificates rbac.traffic gives Radar now; to keep them, add get on the Secrets hubble-relay-client-certs and whisker-backend-key-pair to rbac.additionalRules." "" (eq (toString $v.rbac.traffic) "true")) -}}
{{- end -}}
{{- else if and (ne $chartMode "none") (eq $given "none") -}}
{{- if include "radar.helmEnabled" $ | eq "true" -}}
{{- /* Without sign-in rbac.helm grants the ServiceAccount write on every
       resource, which anyone who reaches Radar would use. */ -}}
{{- $note = printf " With auth.mode=none, rbac.helm would give Radar's ServiceAccount write access to every resource %s, for anyone who can reach Radar; set rbac.helm=false to keep that off." (ternary "in the namespaces rbac.namespaces lists" "in the cluster" (not (empty $v.rbac.namespaces))) -}}
{{- end -}}
{{- if and (not $secretsOff) (not $v.rbac.secrets) -}}
{{- /* Under auto, sign-in is what grants the Secret read. */ -}}
{{- $note = printf "%s Turning sign-in off through auth.mode also drops the ServiceAccount's Secret read; set rbac.secrets=true to keep it." $note -}}
{{- end -}}
{{- end -}}
{{- if and $rbacRenders (ne $chartMode "none") (eq $given "none") (not (and (eq (toString $v.rbac.viewRBAC) "true") (eq (toString $v.rbac.viewWebhooks) "true") (eq (toString $v.rbac.viewAdmissionPolicies) "true"))) -}}
{{- /* Sign-in grants these reads; without it they follow the view* switches. */ -}}
{{- $note = printf "%s Without sign-in the ServiceAccount also loses its reads of RBAC, webhooks and admission policies; set rbac.viewRBAC, rbac.viewWebhooks and rbac.viewAdmissionPolicies to true to keep them, which shows them to anyone who reaches Radar." $note -}}
{{- end -}}
{{- $errs = append $errs (printf "extraArgs %s conflicts with auth.mode, which sets how people sign in%s. Set auth.mode to the mode Radar should use and remove the flag in the same upgrade: if Radar reads the flag now, removing it alone changes how people sign in.%s" $flag (ternary ", and the chart's RBAC follows it" "" $rbacRenders) $note) -}}
{{- end -}}
{{- else if and (eq $name "remote-cluster") (not $v.cloud.enabled) (not (regexMatch "=(0|f|F|false|False|FALSE)$" $arg)) -}}
{{- $errs = append $errs (printf "extraArgs %s requires cloud.enabled=true" $flag) -}}
{{- else if and $name (hasKey $guarded $name) -}}
{{- $entry := get $guarded $name -}}
{{- /* Name the flag as written, without its value: that can be a
       credential, or carry one. */ -}}
{{- $fix := "Remove it. If Radar reads a different value from it now, change that setting to match, in the same upgrade." -}}
{{- if and (gt (len $entry) 2) (ne (index $entry 2) "move") -}}
{{- $fix = index $entry 2 -}}
{{- else if gt (len $entry) 2 -}}
{{- $fix = printf "Set %s to the value Radar gets from the flag, as Helm renders it, and remove the flag in the same upgrade: if Radar reads the flag now, removing it alone changes %s." (index $entry 0) (index $entry 1) -}}
{{- end -}}
{{- if gt (len $entry) 3 -}}
{{- $fix = printf "%s%s" $fix (index $entry 3) -}}
{{- end -}}
{{- $errs = append $errs (printf "extraArgs %s conflicts with %s, which sets %s. %s%s" $flag (index $entry 0) (index $entry 1) $fix (ternary " That setting needs cloud.enabled=true, which also turns on Radar Cloud's sign-in and RBAC." "" (and (not $v.cloud.enabled) (hasPrefix "cloud." (index $entry 0))))) -}}
{{- end -}}
{{- end -}}
{{- if and $v.cloud.enabled (not (has $chartMode (list "none" "proxy"))) -}}
{{- $errs = append $errs (printf "auth.mode=%s can't be used with cloud.enabled=true: Radar Cloud signs people in, and Radar refuses to start with another sign-in. Set auth.mode to proxy, or turn Radar Cloud off." $chartMode) -}}
{{- end -}}
{{- /* The same for env, where Radar reads a variable as its flag's default.
       A flag the chart passes itself beats the variable. */ -}}
{{- $chartFlags := list -}}
{{- if $tokenMode -}}
{{- $chartFlags = list "cloud-url" -}}
{{- else if $enrolls -}}
{{- $chartFlags = list "cloud-hub-url" (ternary "cloud-enrollment-service-account-token-file" "cloud-enrollment-key-file" $serviceAccountToken) -}}
{{- end -}}
{{- /* Variables the chart sets itself, which a later entry of the same name
       would replace, even with an empty value. */ -}}
{{- $chartEnv := list -}}
{{- if and $tokenMode (or $v.cloud.token $v.cloud.existingSecret) -}}
{{- $chartEnv = append $chartEnv "RADAR_CLOUD_TOKEN" -}}
{{- end -}}
{{- if include "radar.userTokenMode" . | eq "true" -}}
{{- $chartEnv = append $chartEnv "RADAR_AUTH_K8S_CREDENTIALS" -}}
{{- end -}}
{{- if $uts.set -}}
{{- $chartEnv = append $chartEnv "RADAR_AUTH_K8S_USER_TOKEN_SERVER" -}}
{{- if $uts.secretRemote -}}
{{- $chartEnv = append $chartEnv "RADAR_AUTH_K8S_USER_TOKEN_CA_SECRET" -}}
{{- if $uts.keySet -}}
{{- $chartEnv = append $chartEnv "RADAR_AUTH_K8S_USER_TOKEN_CA_SECRET_KEY" -}}
{{- end -}}
{{- else if $uts.anyCA -}}
{{- $chartEnv = append $chartEnv "RADAR_AUTH_K8S_USER_TOKEN_CA_FILE" -}}
{{- end -}}
{{- if $uts.nameSet -}}
{{- $chartEnv = append $chartEnv "RADAR_AUTH_K8S_USER_TOKEN_TLS_SERVER_NAME" -}}
{{- end -}}
{{- end -}}
{{- if and $tokenMode (kindIs "bool" $v.cloud.insecureSkipVerify) $v.cloud.insecureSkipVerify -}}
{{- $chartFlags = append $chartFlags "cloud-insecure-skip-verify" -}}
{{- end -}}
{{- $envFlag := dict
      "RADAR_AUTH_K8S_CREDENTIALS" "auth-k8s-credentials"
      "RADAR_AUTH_K8S_USER_TOKEN_SERVER" "auth-k8s-user-token-server"
      "RADAR_AUTH_K8S_USER_TOKEN_CA_FILE" "auth-k8s-user-token-ca-file"
      "RADAR_AUTH_K8S_USER_TOKEN_CA_SECRET" "auth-k8s-user-token-ca-secret"
      "RADAR_AUTH_K8S_USER_TOKEN_CA_SECRET_KEY" "auth-k8s-user-token-ca-secret-key"
      "RADAR_AUTH_K8S_USER_TOKEN_TLS_SERVER_NAME" "auth-k8s-user-token-tls-server-name"
      "RADAR_CLOUD_URL" "cloud-url"
      "RADAR_CLOUD_HUB_URL" "cloud-hub-url"
      "RADAR_CLOUD_TOKEN" "cloud-token"
      "RADAR_CLOUD_ENROLLMENT_KEY_FILE" "cloud-enrollment-key-file"
      "RADAR_CLOUD_ENROLLMENT_SERVICE_ACCOUNT_TOKEN_FILE" "cloud-enrollment-service-account-token-file"
      "RADAR_CLOUD_INSECURE_SKIP_VERIFY" "cloud-insecure-skip-verify" -}}
{{- range $envList -}}
{{- if kindIs "map" . -}}
{{- $name := toString .name -}}
{{- $flag := get $envFlag $name -}}
{{- if and $flag (or (not (hasKey $guarded $flag)) (has $flag $chartFlags)) -}}
{{- else if and $flag (not .valueFrom) (eq (toString (.value | default "")) "") (not (has $name $chartEnv)) -}}
{{- /* An empty default is no default. */ -}}
{{- else if $flag -}}
{{- $entry := get $guarded $flag -}}
{{- $fix := "Remove it. If Radar reads a different value from it now, change that setting to match, in the same upgrade." -}}
{{- $empty := and (not .valueFrom) (eq (toString (.value | default "")) "") -}}
{{- if and $empty (eq $flag "auth-k8s-credentials") -}}
{{- /* The empty value replaces the chart's, so Radar falls back to its
       default, impersonate. */ -}}
{{- $fix = printf "Remove it. If Radar should keep impersonating people, also set auth.kubernetesCredentials=impersonate, in the same upgrade.%s" (ternary " The chart then also lets Radar's ServiceAccount impersonate any user and group, which that mode uses." "" (and $rbacRenders (eq $chartCredentials "user-token"))) -}}
{{- else if $empty -}}
{{- $fix = "Remove it: the empty value replaces the one the chart sets." -}}
{{- else if and (gt (len $entry) 2) (ne (index $entry 2) "move") -}}
{{- $fix = index $entry 2 -}}
{{- else if gt (len $entry) 2 -}}
{{- $fix = printf "Set %s to the variable's value and remove the variable in the same upgrade: if Radar reads it now, removing it alone changes %s." (index $entry 0) (index $entry 1) -}}
{{- end -}}
{{- if and (gt (len $entry) 3) (not $empty) -}}
{{- $fix = printf "%s%s" $fix (index $entry 3) -}}
{{- end -}}
{{- $errs = append $errs (printf "env %s conflicts with %s, which sets %s. %s%s" $name (index $entry 0) (index $entry 1) $fix (ternary " That setting needs cloud.enabled=true, which also turns on Radar Cloud's sign-in and RBAC." "" (and (not $v.cloud.enabled) (hasPrefix "cloud." (index $entry 0))))) -}}
{{- else if eq $name "RADAR_CLOUD_MODE" -}}
{{- $errs = append $errs (printf "env sets RADAR_CLOUD_MODE, which the chart sets from cloud.enabled along with the RBAC Radar Cloud needs. Remove it, and set cloud.enabled to the value it gives, in the same upgrade.%s" (ternary " With cloud.enabled=true it can turn Radar Cloud mode off while Radar still gets the chart's Radar Cloud settings, which no chart setting reproduces: choose whether this release uses Radar Cloud." "" (eq (toString $v.cloud.enabled) "true"))) -}}
{{- else if eq $name "RADAR_IMPERSONATION_MODE" -}}
{{- $errs = append $errs "env sets RADAR_IMPERSONATION_MODE, which the chart sets from auth.impersonation.mode along with the RBAC that mode needs. Remove it, and set auth.impersonation.mode to the value it gives, in the same upgrade." -}}
{{- else if has $name (list "RADAR_CLOUD_OWNER_ACCESS" "RADAR_CLOUD_OWNER_ACCESS_SETUP") -}}
{{- $errs = append $errs (printf "env %s conflicts with cloud.defaultRbac.integrationWrite, which sets what Radar Cloud owners can change in integrations, along with the RBAC for it. Remove it. If Radar reads a different value from it now, change that setting to match, in the same upgrade." $name) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- /* ServiceAccount token enrollment replaces every other way to join, so
       a mix is refused instead of one silently winning. */ -}}
{{- if $serviceAccountToken -}}
{{- if not $v.cloud.enabled -}}
{{- $errs = append $errs "cloud.enrollment.serviceAccountToken.enabled needs cloud.enabled=true: set it, or turn serviceAccountToken off" -}}
{{- end -}}
{{- if or $v.cloud.token $v.cloud.existingSecret $v.cloud.url -}}
{{- $errs = append $errs "cloud.enrollment.serviceAccountToken.enabled cannot be combined with a cluster token: unset cloud.token, cloud.existingSecret and cloud.url, or turn serviceAccountToken off" -}}
{{- end -}}
{{- if or $enrollMap.key $enrollMap.existingSecret -}}
{{- $errs = append $errs "cloud.enrollment.serviceAccountToken.enabled cannot be combined with an enrollment key: unset cloud.enrollment.key and cloud.enrollment.existingSecret, or turn serviceAccountToken off" -}}
{{- end -}}
{{- if dig "kubeconfigSecret" "name" "" (ternary $v.remoteCluster dict (kindIs "map" $v.remoteCluster)) -}}
{{- $errs = append $errs "cloud.enrollment.serviceAccountToken.enabled cannot be used with remoteCluster.kubeconfigSecret: the ServiceAccount token proves which cluster Radar runs in, not the cluster it reads. Install Radar in the cluster it should show, or join with an enrollment key instead" -}}
{{- end -}}
{{- if not $v.cloud.hubURL -}}
{{- $errs = append $errs "cloud.enrollment.serviceAccountToken.enabled needs cloud.hubURL: set it to the Hub's address, like https://hub.example.com" -}}
{{- end -}}
{{- /* Kubernetes expands $(VAR) in Radar's args but not in the projected
       token's audience, which the chart builds from this value. */ -}}
{{- if contains "$(" (toString $v.cloud.hubURL) -}}
{{- $errs = append $errs "cloud.hubURL can't contain $(VAR) with cloud.enrollment.serviceAccountToken.enabled: the token's audience is built from the address as written, so the Hub would refuse it. Write the Hub's address out in full" -}}
{{- end -}}
{{- $nameKeys := list -}}
{{- range $k := list "clusterName" "clusterNamePrefix" "clusterNameSuffix" -}}
{{- if dig $k "" $v.cloud -}}
{{- $nameKeys = append $nameKeys (printf "cloud.%s" $k) -}}
{{- end -}}
{{- end -}}
{{- if $nameKeys -}}
{{- $errs = append $errs (printf "%s cannot be used with cloud.enrollment.serviceAccountToken.enabled: the Hub names this cluster after its Cluster API cluster. Unset %s" (join ", " $nameKeys) (ternary "it" "them" (eq (len $nameKeys) 1))) -}}
{{- end -}}
{{- if and $releaseTag (semverCompare "<1.25.1-0" $version) -}}
{{- $errs = append $errs (printf "cloud.enrollment.serviceAccountToken.enabled needs Radar 1.25.1 or later, but image.tag pins Radar %s. Unset image.tag to use the chart's version, or pin 1.25.1 or later." $version) -}}
{{- end -}}
{{- end -}}
{{- $enroll := include "radar.cloudEnrollmentMode" . | eq "true" -}}
{{- if $enroll -}}
{{- $e := $v.cloud.enrollment -}}
{{- /* The same rules Radar applies to --cloud-hub-url at startup, so a bad
       address fails here instead of crash looping the pod. */ -}}
{{- $hub := include "radar.urlParts" $v.cloud.hubURL | fromJson -}}
{{- $hubHost := $hub.host -}}
{{- /* Kubernetes expands $(VAR) in args before Radar starts, so such an
       address is left to Radar's own check. */ -}}
{{- if contains "$(" (toString $v.cloud.hubURL) -}}
{{- else if or (not $hub.ok) (not (has $hub.scheme (list "http" "https"))) (not $hubHost) -}}
{{- $errs = append $errs "cloud.hubURL must be the Hub's address, like https://hub.example.com" -}}
{{- else -}}
{{- if $hub.userinfo -}}
{{- $errs = append $errs "cloud.hubURL must not include credentials" -}}
{{- end -}}
{{- /* A Hub can be served under a path, such as https://example.com/hub. */ -}}
{{- $hubPath := regexReplaceAll "/+$" $hub.path "" -}}
{{- if or (not (regexMatch "^(/[A-Za-z0-9._~-]+)*$" $hubPath)) (regexMatch "(^|/)\\.{1,2}(/|$)" $hubPath) -}}
{{- $errs = append $errs "cloud.hubURL has a path Radar can't use: each part may contain only letters, digits, \".\", \"_\", \"~\" and \"-\"" -}}
{{- else if hasSuffix "/api" $hubPath -}}
{{- $errs = append $errs "cloud.hubURL must not end in /api: use the Hub's address, like https://hub.example.com" -}}
{{- end -}}
{{- if or $hub.query $hub.fragment -}}
{{- $errs = append $errs "cloud.hubURL must not include a query string or fragment" -}}
{{- end -}}
{{- if and (eq $hub.scheme "http") (not (include "radar.loopbackHost" $hubHost)) -}}
{{- $errs = append $errs "cloud.hubURL must use https:// unless the host is localhost or a loopback address" -}}
{{- end -}}
{{- end -}}
{{- if and $e.key $e.existingSecret -}}
{{- $errs = append $errs "cloud.enrollment.key and cloud.enrollment.existingSecret are mutually exclusive: set only one (prefer existingSecret so the key stays out of the Helm release)" -}}
{{- end -}}
{{- if and $e.key (not (hasPrefix "rhe_" (toString $e.key))) -}}
{{- $errs = append $errs "cloud.enrollment.key must be a Radar Hub enrollment key, which starts with rhe_. An owner creates one in Radar Hub under Settings > Enrollment keys. On a self-hosted Hub, the install key from the Hub's config works too." -}}
{{- end -}}
{{- if ne (int $v.replicaCount) 1 -}}
{{- $errs = append $errs "replicaCount must be 1 when Radar joins with cloud.enrollment: the Hub keeps one connection per cluster, so any other replica would only wait for it" -}}
{{- end -}}
{{- if $v.cloud.insecureSkipVerify -}}
{{- $errs = append $errs "cloud.insecureSkipVerify cannot be used with cloud.enrollment: the enrollment key or ServiceAccount token would be sent to an unverified server. Give the Hub's CA with cloud.caBundle instead" -}}
{{- end -}}
{{- /* Older images don't know the enrollment flags and refuse to start. */ -}}
{{- if and $releaseTag (semverCompare "<1.18.2-0" $version) -}}
{{- $errs = append $errs (printf "cloud.enrollment requires Radar 1.18.2 or later, but image.tag pins Radar %s. Unset image.tag to use the chart's version, or pin 1.18.2 or later." $version) -}}
{{- end -}}
{{- else if $v.cloud.enabled -}}
{{- if not $v.cloud.url -}}
{{- $errs = append $errs "cloud.url is required when cloud.enabled=true" -}}
{{- else -}}
{{- $tunnel := include "radar.urlParts" $v.cloud.url | fromJson -}}
{{- if contains "$(" (toString $v.cloud.url) -}}
{{- else if or (not $tunnel.ok) (not (has $tunnel.scheme (list "ws" "wss"))) (not $tunnel.host) -}}
{{- $errs = append $errs "cloud.url must be the Radar Cloud tunnel address, like wss://hub.example.com/agent" -}}
{{- else -}}
{{- end -}}
{{- end -}}
{{- if not $v.cloud.clusterName -}}
{{- $errs = append $errs "cloud.clusterName is required when cloud.enabled=true" -}}
{{- end -}}
{{- if not (or $v.cloud.token $v.cloud.existingSecret) -}}
{{- $errs = append $errs "cloud.token or cloud.existingSecret must be set when cloud.enabled=true, or cloud.hubURL with cloud.enrollment.key or cloud.enrollment.existingSecret to join with an enrollment key" -}}
{{- end -}}
{{- end -}}
{{- $basePath := include "radar.basePath" . -}}
{{- if and $basePath $v.cloud.enabled -}}
{{- /* Radar Cloud reaches Radar at the root path, and the binary refuses a
       prefix in Cloud mode. Installs that set basePath by default (NKP's
       catalog) can't unset it, only override it, so name the override. */ -}}
{{- $errs = append $errs "basePath sets a URL prefix, which isn't supported with cloud.enabled=true. To connect this Radar to Radar Cloud, set basePath: \"\" (an empty string), or turn Radar Cloud off with cloud.enabled: false." -}}
{{- end -}}
{{- /* URLs registered at the IdP have to carry the prefix: Radar's OIDC routes
       move under it, and an unprefixed URI is not routed here, so login fails
       after the callback rather than at install time. Match whole path
       segments, the rule the server applies when routing. Only the callback:
       the sign-out address goes to the IdP. */ -}}
{{- if and $basePath (eq (toString $v.auth.mode) "oidc") (not (has "auth.oidc" $unread)) (kindIs "map" (dig "oidc" nil $v.auth)) -}}
{{- $val := toString (get $v.auth.oidc "redirectURL") -}}
{{- $parts := include "radar.urlParts" $val | fromJson -}}
{{- $p := ternary (regexReplaceAll "[?#].*$" $val "") ($parts.path | default "") (hasPrefix "/" $val) -}}
{{- if or (not $val) (contains "$(" $val) -}}
{{- else if and (not (hasPrefix "/" $val)) (not $parts.ok) -}}
{{- /* The URL isn't repeated: its path or query can carry a token. */ -}}
{{- $errs = append $errs "auth.oidc.redirectURL is not a valid URL: give a full https:// URL or a path." -}}
{{- else if and (hasPrefix "/" $val) (regexMatch "[\\x00-\\x1f\\x7f]|%([^0-9A-Fa-f]|[0-9A-Fa-f]([^0-9A-Fa-f]|$)|$)" $p) -}}
{{- /* A path Radar can't parse; it says so at startup. */ -}}
{{- else if not (or (eq (include "radar.decodedPath" $p) $basePath) (hasPrefix (printf "%s/" $basePath) (include "radar.decodedPath" $p))) -}}
{{- $errs = append $errs "auth.oidc.redirectURL must be under basePath — Radar serves /auth/* below the prefix, so the IdP would send the browser to a path that is not routed to Radar" -}}
{{- end -}}
{{- end -}}
{{- $httpRoute := $v.httpRoute | default dict -}}
{{- if and (dig "enabled" false (ternary $v.ingress dict (kindIs "map" $v.ingress))) (dig "enabled" false $httpRoute) -}}
{{- $errs = append $errs "Enable only ONE of ingress.enabled or httpRoute.enabled, not both." -}}
{{- end -}}
{{- if and (dig "enabled" false $httpRoute) (not (dig "parentRefs" nil $httpRoute)) -}}
{{- $errs = append $errs "httpRoute.enabled=true requires at least one httpRoute.parentRefs entry (the Gateway to attach to)." -}}
{{- end -}}
{{- if and $v.cloud.enabled (or $v.audit (dig "ociSources" nil (ternary $v.helm dict (kindIs "map" $v.helm)))) -}}
{{- $errs = append $errs "audit and helm.ociSources are supported only in OSS installations; configure Cloud through Radar Cloud instead" -}}
{{- end -}}
{{- $argoMap := ternary $v.argocd dict (kindIs "map" $v.argocd) -}}
{{- $argoToken := trim (toString (dig "token" "" $argoMap)) -}}
{{- $argoExistingSecret := trim (toString (dig "existingSecret" "" $argoMap)) -}}
{{- $argoURL := trim (toString (dig "url" "" $argoMap)) -}}
{{- if and $argoToken $argoExistingSecret -}}
{{- $errs = append $errs "argocd.token and argocd.existingSecret are mutually exclusive: set only one (prefer existingSecret so the token stays out of the Helm release)" -}}
{{- end -}}
{{- if and (or $argoToken $argoExistingSecret) (not $argoURL) -}}
{{- $errs = append $errs "argocd.token and argocd.existingSecret require argocd.url: set argocd.url to your trusted Argo CD server URL (for example https://argocd.example.com) — Radar never sends credentials to auto-discovered Services." -}}
{{- end -}}
{{- $kubecostMap := dig "kubecost" dict (ternary $v.cost dict (kindIs "map" $v.cost)) -}}
{{- $kubecostMap = ternary $kubecostMap dict (kindIs "map" $kubecostMap) -}}
{{- $kubecostExistingSecret := trim (toString (dig "existingSecret" "" $kubecostMap)) -}}
{{- $kubecostURL := trim (toString (dig "url" "" $kubecostMap)) -}}
{{- if and $kubecostExistingSecret (not $kubecostURL) -}}
{{- $errs = append $errs "cost.kubecost.existingSecret requires cost.kubecost.url: set cost.kubecost.url to your trusted Kubecost Aggregator URL (for example https://kubecost.example.com/model) — Radar never sends API keys to auto-discovered Services." -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- toJson $errs -}}
{{- end -}}
