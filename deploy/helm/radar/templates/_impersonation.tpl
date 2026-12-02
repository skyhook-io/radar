{{- /*
Constrained impersonation (auth.impersonation). The ceiling's rule data, with
the code each rule comes from, lives in files/impersonation-ceiling.yaml; these
helpers turn the values into rules and refuse settings that would undo it.
*/ -}}

{{- define "radar.constrainedImpersonation" -}}
{{- if eq (toString (dig "impersonation" "mode" "legacy" (.Values.auth | default dict))) "constrained" -}}
true
{{- else -}}
false
{{- end -}}
{{- end -}}

{{- /* Whether Radar impersonates people at all: the condition the legacy
       impersonate grant has always rendered under. */ -}}
{{- define "radar.impersonates" -}}
{{- if and (or (ne .Values.auth.mode "none") .Values.cloud.enabled) (include "radar.userTokenMode" . | eq "false") -}}
true
{{- else -}}
false
{{- end -}}
{{- end -}}

{{- /* "deployments.apps" -> {"group":"apps","resource":"deployments"}; "pods" -> core. */ -}}
{{- define "radar.ceilingType" -}}
{{- $parts := regexSplit "\\." (toString .) 2 -}}
{{- toJson (dict "resource" (first $parts) "group" (rest $parts | join "")) -}}
{{- end -}}

{{- /* Write verbs with get added: Radar reads an object before it changes or
       deletes it (MCP delete, reviewed-action previews), so a write without
       get fails at the read. */ -}}
{{- define "radar.withGet" -}}
{{- $verbs := . -}}
{{- if and (not (has "get" $verbs)) (without $verbs "list" "watch") -}}
{{- $verbs = prepend $verbs "get" -}}
{{- end -}}
{{- toJson $verbs -}}
{{- end -}}

{{- /* Data-file rule -> RBAC rule with each verb as impersonate-on:user-info:<verb>.
       A write rule (.write) also gets get on the same resources. */ -}}
{{- define "radar.ceilingRule" -}}
{{- $raw := .verbs -}}
{{- if and .write (not .nonResourceURLs) }}{{ $raw = include "radar.withGet" .verbs | fromJsonArray }}{{ end -}}
{{- $verbs := list -}}
{{- range $raw }}{{ $verbs = append $verbs (printf "impersonate-on:user-info:%s" .) }}{{ end -}}
{{- if .nonResourceURLs -}}
{{- toJson (dict "nonResourceURLs" .nonResourceURLs "verbs" $verbs) -}}
{{- else -}}
{{- $rule := dict "apiGroups" .groups "resources" .resources "verbs" $verbs -}}
{{- with .resourceNames }}{{ $_ := set $rule "resourceNames" . }}{{ end -}}
{{- toJson $rule -}}
{{- end -}}
{{- end -}}

{{- /* Data-file rules whose integration Radar collects (rbac.crdGroups), as ceiling rules. */ -}}
{{- define "radar.ceilingRules" -}}
{{- $root := .root -}}
{{- $write := .write -}}
{{- $out := list -}}
{{- range .rules -}}
{{- if or (not .collection) (eq (toString (index $root.Values.rbac.crdGroups .collection)) "true") -}}
{{- $out = append $out (include "radar.ceilingRule" (merge (dict "write" $write) .) | fromJson) -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{- /* A list of <resource>.<group> types -> one write rule per group with the given verbs. */ -}}
{{- define "radar.ceilingTypeRules" -}}
{{- $byGroup := dict -}}
{{- range .types -}}
{{- $t := include "radar.ceilingType" . | fromJson -}}
{{- $_ := set $byGroup $t.group (append (index $byGroup $t.group | default list) $t.resource) -}}
{{- end -}}
{{- $out := list -}}
{{- range $group := keys $byGroup | sortAlpha -}}
{{- $out = append $out (include "radar.ceilingRule" (dict "groups" (list $group) "resources" (index $byGroup $group | uniq) "verbs" $.verbs "write" true) | fromJson) -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{- /*
Everything constrained mode renders, as JSON: rules for the cluster-wide role,
the namespaced read role (bound like Radar's own role), and each namespaced
tier role with the namespaces it is bound in.
*/ -}}
{{- define "radar.impersonationCeiling" -}}
{{- $data := .Files.Get "files/impersonation-ceiling.yaml" | fromYaml -}}
{{- $imp := .Values.auth.impersonation -}}
{{- $tiers := $imp.tiers | default list -}}
{{- $actions := $imp.actions | default list -}}
{{- $excluded := $imp.resources.exclude | default list -}}
{{- $scoped := .Values.rbac.namespaces -}}

{{- $cluster := list -}}
{{- $cluster = append $cluster (dict "apiGroups" (list "authentication.k8s.io") "resources" (list "users" "groups") "verbs" (list "impersonate:user-info")) -}}
{{- $cluster = concat $cluster (include "radar.ceilingRules" (dict "root" . "rules" $data.always) | fromJsonArray) -}}
{{- $cluster = concat $cluster (include "radar.ceilingRules" (dict "root" . "rules" $data.read.cluster) | fromJsonArray) -}}
{{- if has "nodes" $tiers }}{{ $cluster = concat $cluster (include "radar.ceilingRules" (dict "root" . "rules" $data.tiers.nodes "write" true) | fromJsonArray) }}{{ end -}}
{{- if has "node-runtime" $tiers }}{{ $cluster = concat $cluster (include "radar.ceilingRules" (dict "root" . "rules" $data.tiers.nodeRuntime "write" true) | fromJsonArray) }}{{ end -}}
{{- if has "upgrade-metrics" $tiers }}{{ $cluster = concat $cluster (include "radar.ceilingRules" (dict "root" . "rules" $data.tiers.upgradeMetrics "write" true) | fromJsonArray) }}{{ end -}}
{{- range $imp.clusterScoped -}}
{{- $cluster = concat $cluster (include "radar.ceilingTypeRules" (dict "types" (list .resource) "verbs" .verbs) | fromJsonArray) -}}
{{- end -}}
{{- $cluster = concat $cluster ($imp.extraRules | default list) -}}

{{- $read := include "radar.ceilingRules" (dict "root" . "rules" $data.read.namespaced) | fromJsonArray -}}

{{- /* The write role: operate, edit, helm-* and probes share `namespaces`. */ -}}
{{- $catalogue := list -}}
{{- range $data.catalogue }}{{ if not (has . $excluded) }}{{ $catalogue = append $catalogue . }}{{ end }}{{ end -}}
{{- $write := list -}}
{{- if eq $imp.profile "operate" -}}
{{- range $data.tiers.operate -}}
{{- if or (not .collection) (eq (toString (index $.Values.rbac.crdGroups .collection)) "true") -}}
{{- $resources := list -}}
{{- $group := index .groups 0 -}}
{{- range .resources -}}
{{- $type := ternary (printf "%s.%s" (regexReplaceAll "/.*" . "") $group) (regexReplaceAll "/.*" . "") (ne $group "") -}}
{{- if not (has $type $excluded) }}{{ $resources = append $resources . }}{{ end -}}
{{- end -}}
{{- $verbs := list -}}
{{- range .verbs }}{{ if or (has . $actions) (has . (list "get" "list" "watch")) }}{{ $verbs = append $verbs . }}{{ end }}{{ end -}}
{{- if and $resources $verbs -}}
{{- $write = append $write (include "radar.ceilingRule" (dict "groups" .groups "resources" $resources "verbs" $verbs "write" true) | fromJson) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if and (has "edit" $tiers) $actions -}}
{{- $editVerbs := concat (list "get" "list" "watch") $actions -}}
{{- $write = concat $write (include "radar.ceilingTypeRules" (dict "types" $catalogue "verbs" $editVerbs) | fromJsonArray) -}}
{{- with $imp.crdGroups -}}
{{- $write = append $write (include "radar.ceilingRule" (dict "groups" . "resources" (list "*") "verbs" $editVerbs "write" true) | fromJson) -}}
{{- end -}}
{{- end -}}
{{- if has "helm-admin" $tiers -}}
{{- $write = append $write (include "radar.ceilingRule" (dict "groups" (list "*") "resources" (list "*") "verbs" (list "get" "list" "watch" "create" "update" "patch" "delete")) | fromJson) -}}
{{- else if has "helm-restricted" $tiers -}}
{{- $helmVerbs := concat (list "get" "list" "watch") $actions -}}
{{- if $imp.helmRestricted.resources -}}
{{- $write = concat $write (include "radar.ceilingTypeRules" (dict "types" $imp.helmRestricted.resources "verbs" $helmVerbs) | fromJsonArray) -}}
{{- else -}}
{{- $write = concat $write (include "radar.ceilingTypeRules" (dict "types" $catalogue "verbs" $helmVerbs) | fromJsonArray) -}}
{{- with $imp.crdGroups -}}
{{- $write = append $write (include "radar.ceilingRule" (dict "groups" . "resources" (list "*") "verbs" $helmVerbs "write" true) | fromJson) -}}
{{- end -}}
{{- end -}}
{{- $write = concat $write (include "radar.ceilingRules" (dict "root" . "rules" $data.tiers.helmStorage "write" true) | fromJsonArray) -}}
{{- end -}}
{{- if has "probes" $tiers }}{{ $write = concat $write (include "radar.ceilingRules" (dict "root" . "rules" $data.tiers.probes "write" true) | fromJsonArray) }}{{ end -}}

{{- $velero := list -}}
{{- $veleroNamespaces := list -}}
{{- if eq (toString .Values.rbac.crdGroups.velero) "true" -}}
{{- $velero = include "radar.ceilingRules" (dict "root" . "rules" $data.read.veleroDownload "write" true) | fromJsonArray -}}
{{- range $imp.velero.namespaces }}{{ if or (not $scoped) (has . $scoped) }}{{ $veleroNamespaces = append $veleroNamespaces . }}{{ end }}{{ end -}}
{{- end -}}

{{- $roles := list -}}
{{- $roles = append $roles (dict "suffix" "write" "rules" $write "namespaces" ($imp.namespaces | default list)) -}}
{{- $roles = append $roles (dict "suffix" "shell" "rules" (ternary (include "radar.ceilingRules" (dict "root" . "rules" $data.tiers.shell "write" true) | fromJsonArray) list (has "shell" $tiers)) "namespaces" ($imp.shell.namespaces | default list)) -}}
{{- $roles = append $roles (dict "suffix" "gitops" "rules" (ternary (include "radar.ceilingRules" (dict "root" . "rules" $data.tiers.gitops "write" true) | fromJsonArray) list (has "gitops" $tiers)) "namespaces" ($imp.gitops.namespaces | default list)) -}}
{{- $roles = append $roles (dict "suffix" "node-debug" "rules" (ternary (include "radar.ceilingRules" (dict "root" . "rules" $data.tiers.nodeDebug "write" true) | fromJsonArray) list (has "node-debug" $tiers)) "namespaces" (compact (list $imp.nodeDebug.namespace))) -}}
{{- $roles = append $roles (dict "suffix" "velero" "rules" $velero "namespaces" $veleroNamespaces) -}}
{{- toJson (dict "cluster" $cluster "read" $read "roles" $roles) -}}
{{- end -}}

{{- /* Refuse settings that would undo the ceiling, each with its reason. */ -}}
{{- define "radar.impersonationGuards" -}}
{{- if include "radar.constrainedImpersonation" . | eq "true" -}}
{{- $data := .Files.Get "files/impersonation-ceiling.yaml" | fromYaml -}}
{{- $imp := .Values.auth.impersonation -}}
{{- $tiers := $imp.tiers | default list -}}
{{- $p := "auth.impersonation.mode=constrained" -}}
{{- if include "radar.userTokenMode" . | eq "true" -}}
{{- fail (printf "%s cannot be used with auth.kubernetesCredentials=user-token: in user-token mode Radar calls Kubernetes with each person's own token and does not impersonate anyone. Choose one." $p) -}}
{{- end -}}
{{- if and (eq .Values.auth.mode "none") (not .Values.cloud.enabled) -}}
{{- fail (printf "%s needs auth.mode=proxy or oidc, or cloud.enabled=true: without sign-in Radar acts as its ServiceAccount and never impersonates anyone, so there is nothing to constrain." $p) -}}
{{- end -}}
{{- $tag := toString .Values.image.tag -}}
{{- if and (regexMatch "^v?[0-9]+\\.[0-9]+\\.[0-9]+(-[0-9A-Za-z.-]+)?$" $tag) (semverCompare "<1.23.0-0" $tag) -}}
{{- fail (printf "%s requires Radar 1.23.0 or later, but image.tag pins %s. Unset image.tag to use the chart's version, or pin 1.23.0 or later." $p $tag) -}}
{{- end -}}
{{- if not (has (toString $imp.profile) (list "read" "operate")) -}}
{{- fail (printf "auth.impersonation.profile must be read or operate, not %q." (toString $imp.profile)) -}}
{{- end -}}
{{- range $tiers -}}
{{- if not (has . (list "shell" "gitops" "edit" "nodes" "helm-restricted" "helm-admin" "probes" "node-debug" "node-runtime" "upgrade-metrics")) -}}
{{- fail (printf "auth.impersonation.tiers has unknown tier %q. Known tiers: shell, gitops, edit, nodes, helm-restricted, helm-admin, probes, node-debug, node-runtime, upgrade-metrics." (toString .)) -}}
{{- end -}}
{{- end -}}
{{- range $imp.actions | default list -}}
{{- if not (has . (list "patch" "update" "create" "delete")) -}}
{{- fail (printf "auth.impersonation.actions has %q. Allowed actions: patch, update, create, delete." (toString .)) -}}
{{- end -}}
{{- end -}}

{{- /* Ambient ServiceAccount grants reach past the ceiling: Radar's own identity is never checked against it. */ -}}
{{- if and .Values.rbac.create .Values.rbac.podExec (not .Values.disableExec) -}}
{{- fail (printf "%s cannot be used with rbac.podExec=true: it lets Radar's ServiceAccount open a terminal in any pod, outside the ceiling. Set rbac.podExec=false and use the shell tier for terminals." $p) -}}
{{- end -}}
{{- if and .Values.rbac.create .Values.rbac.portForward -}}
{{- fail (printf "%s cannot be used with rbac.portForward=true: it lets Radar's ServiceAccount port-forward to any pod, outside the ceiling. Set rbac.portForward=false; port-forward stays off in constrained mode." $p) -}}
{{- end -}}
{{- if .Values.rbac.selfUpgrade -}}
{{- fail (printf "%s cannot be used with rbac.selfUpgrade=true: it lets Radar's ServiceAccount change its own Deployment, and so its own permissions and image, outside the ceiling. Set rbac.selfUpgrade=false and upgrade with Helm." $p) -}}
{{- end -}}
{{- if and .Values.rbac.create .Values.rbac.viewNodeRuntime -}}
{{- fail (printf "%s cannot be used with rbac.viewNodeRuntime=true: nodes/proxy gives Radar's ServiceAccount the kubelet API on every node, outside the ceiling. Set rbac.viewNodeRuntime=false and use the node-runtime tier." $p) -}}
{{- end -}}
{{- if and .Values.rbac.create (eq (toString .Values.rbac.crdGroups.all) "true") -}}
{{- fail (printf "%s cannot be used with rbac.crdGroups.all=true: get on every resource also opens pod terminals over WebSocket for Radar's ServiceAccount, outside the ceiling. Set rbac.crdGroups.all=false and turn on the groups Radar should read." $p) -}}
{{- end -}}
{{- if .Values.rbac.create -}}
{{- range .Values.rbac.additionalCrdGroups | default list -}}
{{- if or (not (toString .)) (contains "*" (toString .)) -}}
{{- fail (printf "%s cannot be used with rbac.additionalCrdGroups entry %q: get on every resource of the core group or of every group opens pod terminals over WebSocket for Radar's ServiceAccount, outside the ceiling. List CRD groups by exact name." $p (toString .)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $source, $rules := dict "rbac.additionalRules" (.Values.rbac.additionalRules | default list) "auth.impersonation.extraRules" ($imp.extraRules | default list) -}}
{{- range $rules -}}
{{- range .verbs -}}
{{- $verb := toString . -}}
{{- if contains "*" $verb -}}
{{- fail (printf "%s has a rule with verb %q. Wildcard verbs include impersonation, which bypasses the ceiling under %s. List each verb." $source $verb $p) -}}
{{- end -}}
{{- if eq $verb "impersonate" -}}
{{- fail (printf "%s has a rule with verb \"impersonate\". Plain impersonation bypasses the ceiling, and Kubernetes falls back to it whenever the ceiling refuses, under %s. Remove it." $source $p) -}}
{{- end -}}
{{- if and (eq $source "rbac.additionalRules") (hasPrefix "impersonate" $verb) -}}
{{- fail (printf "rbac.additionalRules has a rule with verb %q. Under %s impersonation rules come from auth.impersonation; put ceiling rules in auth.impersonation.extraRules." $verb $p) -}}
{{- end -}}
{{- if and (eq $source "auth.impersonation.extraRules") (not (hasPrefix "impersonate-on:user-info:" $verb)) -}}
{{- fail (printf "auth.impersonation.extraRules has a rule with verb %q. Ceiling rules use impersonate-on:user-info:<verb>; any other verb would be granted to Radar's ServiceAccount itself, outside the ceiling. Use rbac.additionalRules for Radar's own access." $verb) -}}
{{- end -}}
{{- end -}}
{{- if eq $source "rbac.additionalRules" -}}
{{- $groups := .apiGroups | default list -}}
{{- $coreOrAll := or (has "" $groups) (has "*" $groups) -}}
{{- range .resources -}}
{{- $r := toString . -}}
{{- if and $coreOrAll (or (eq $r "*") (regexMatch "/(exec|attach|portforward|proxy)$" $r)) -}}
{{- fail (printf "rbac.additionalRules has a rule on %q: it gives Radar's ServiceAccount pod terminals, port-forward or proxy access outside the ceiling under %s. Use the shell, probes or node-runtime tiers." $r $p) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- range $imp.crdGroups | default list -}}
{{- $g := toString . -}}
{{- if or (not $g) (contains "*" $g) (has $g $data.builtinGroups) -}}
{{- fail (printf "auth.impersonation.crdGroups has %q. List CRD API groups by exact name; empty names, \"*\" and built-in groups (where RBAC, Secrets and ServiceAccounts live) are refused. Built-in types come from the catalogue." $g) -}}
{{- end -}}
{{- end -}}
{{- range $imp.clusterScoped | default list -}}
{{- $type := include "radar.ceilingType" .resource | fromJson -}}
{{- if or (not $type.resource) (contains "*" (toString .resource)) -}}
{{- fail (printf "auth.impersonation.clusterScoped has resource %q. Name one type as <resource>.<group>, without wildcards." (toString .resource)) -}}
{{- end -}}
{{- $base := regexReplaceAll "/.*" $type.resource "" -}}
{{- if has (ternary (printf "%s.%s" $base $type.group) $base (ne $type.group "")) (concat $data.namespacedTypes $data.catalogue) -}}
{{- fail (printf "auth.impersonation.clusterScoped has %s, which is a namespaced type: a cluster-wide entry would allow it in every namespace. Use the edit tier and auth.impersonation.namespaces." (toString .resource)) -}}
{{- end -}}
{{- if not .verbs -}}
{{- fail (printf "auth.impersonation.clusterScoped entry %s lists no verbs." (toString .resource)) -}}
{{- end -}}
{{- range .verbs -}}
{{- if not (has (toString .) (list "get" "list" "watch" "create" "update" "patch" "delete" "deletecollection")) -}}
{{- fail (printf "auth.impersonation.clusterScoped verb %q is not allowed. Use get, list, watch, create, update, patch, delete or deletecollection." (toString .)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $imp.helmRestricted.resources | default list -}}
{{- if or (contains "*" (toString .)) (contains "/" (toString .)) -}}
{{- fail (printf "auth.impersonation.helmRestricted.resources has %q. Name whole types as <resource>.<group>, without wildcards or subresources: get on pods/exec opens a terminal, and a wildcard includes it." (toString .)) -}}
{{- end -}}
{{- end -}}

{{- /* Writes always need a namespace list; nodes and node-runtime are cluster-wide by nature. */ -}}
{{- $needNs := list -}}
{{- if eq $imp.profile "operate" }}{{ $needNs = append $needNs "profile operate" }}{{ end -}}
{{- range list "edit" "helm-restricted" "helm-admin" "probes" }}{{ if has . $tiers }}{{ $needNs = append $needNs (printf "tier %s" .) }}{{ end }}{{ end -}}
{{- if and $needNs (empty $imp.namespaces) -}}
{{- fail (printf "auth.impersonation.namespaces is empty, but %s acts in it. List the namespaces where Radar may make changes; empty means none, never everywhere." (join ", " $needNs)) -}}
{{- end -}}
{{- if and (has "shell" $tiers) (empty $imp.shell.namespaces) -}}
{{- fail "auth.impersonation.shell.namespaces is empty, but the shell tier is on. List the namespaces where terminals may open." -}}
{{- end -}}
{{- if and (has "gitops" $tiers) (empty $imp.gitops.namespaces) -}}
{{- fail "auth.impersonation.gitops.namespaces is empty, but the gitops tier is on. List the namespaces holding your Argo CD Applications and Flux objects, e.g. argocd, flux-system." -}}
{{- end -}}
{{- if and (has "node-debug" $tiers) (not $imp.nodeDebug.namespace) -}}
{{- fail "auth.impersonation.nodeDebug.namespace is empty, but the node-debug tier is on. Radar creates node debug pods in default." -}}
{{- end -}}

{{- $lists := list (dict "key" "auth.impersonation.namespaces" "ns" ($imp.namespaces | default list)) (dict "key" "auth.impersonation.shell.namespaces" "ns" ($imp.shell.namespaces | default list)) (dict "key" "auth.impersonation.gitops.namespaces" "ns" ($imp.gitops.namespaces | default list)) -}}
{{- if has "node-debug" $tiers }}{{ $lists = append $lists (dict "key" "auth.impersonation.nodeDebug.namespace" "ns" (list $imp.nodeDebug.namespace)) }}{{ end -}}
{{- range $lists -}}
{{- $key := .key -}}
{{- range .ns -}}
{{- if eq . $.Release.Namespace -}}
{{- fail (printf "%s must not include Radar's own namespace %s: people who can change things there could use Radar's ServiceAccount and step outside the ceiling. Install Radar in a namespace of its own." $key .) -}}
{{- end -}}
{{- if and $.Values.rbac.namespaces (not (has . $.Values.rbac.namespaces)) -}}
{{- fail (printf "%s has %s, which is outside rbac.namespaces. Radar is limited to those namespaces; add it there too, or remove it here." $key .) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
