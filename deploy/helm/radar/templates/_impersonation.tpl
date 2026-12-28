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
the namespaced read role (bound like Radar's own role), one role per
capability, and the bindings the grants ask for.
*/ -}}
{{- define "radar.impersonationCeiling" -}}
{{- $data := .Files.Get "files/impersonation-ceiling.yaml" | fromYaml -}}
{{- $imp := .Values.auth.impersonation -}}
{{- $caps := $data.capabilities -}}

{{- $cluster := list -}}
{{- $cluster = append $cluster (dict "apiGroups" (list "authentication.k8s.io") "resources" (list "users" "groups") "verbs" (list "impersonate:user-info")) -}}
{{- $cluster = concat $cluster (include "radar.ceilingRules" (dict "root" . "rules" $data.always) | fromJsonArray) -}}
{{- $cluster = concat $cluster (include "radar.ceilingRules" (dict "root" . "rules" $data.read.cluster) | fromJsonArray) -}}
{{- range $imp.clusterScoped -}}
{{- $cluster = concat $cluster (include "radar.ceilingTypeRules" (dict "types" (list .resource) "verbs" .verbs) | fromJsonArray) -}}
{{- end -}}
{{- $cluster = concat $cluster ($imp.extraRules | default list) -}}

{{- $read := include "radar.ceilingRules" (dict "root" . "rules" $data.read.namespaced) | fromJsonArray -}}

{{- $operate := include "radar.ceilingRules" (dict "root" . "rules" $caps.operate "write" true) | fromJsonArray -}}
{{- $editVerbs := list "get" "list" "watch" "create" "update" "patch" "delete" -}}
{{- $edit := concat $operate (include "radar.ceilingTypeRules" (dict "types" $data.catalogue "verbs" $editVerbs) | fromJsonArray) -}}
{{- /* A group with kinds that can hold credentials (credentialKinds) gets no
       "*": edit names its other kinds, secrets reads the credential kinds,
       and helm, bound where edit and secrets meet, writes them. */ -}}
{{- $groups := list -}}
{{- $credentialGroups := list -}}
{{- range $collection, $collectionGroups := $data.collections -}}
{{- $collectionOn := eq (toString (index $.Values.rbac.crdGroups $collection)) "true" -}}
{{- if $collectionOn -}}
{{- range $collectionGroups -}}
{{- if hasKey $data.credentialKinds . }}{{ $credentialGroups = append $credentialGroups . -}}
{{- else if not (has . $data.builtinGroups) }}{{ $groups = append $groups . }}{{ end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $secrets := include "radar.ceilingRules" (dict "root" . "rules" $caps.secrets) | fromJsonArray -}}
{{- $helm := include "radar.ceilingRules" (dict "root" . "rules" $caps.helm "write" true) | fromJsonArray -}}
{{- range $group := $credentialGroups | uniq | sortAlpha -}}
{{- $kinds := index $data.credentialKinds $group -}}
{{- if $kinds.other -}}
{{- $edit = append $edit (include "radar.ceilingRule" (dict "groups" (list $group) "resources" $kinds.other "verbs" $editVerbs) | fromJson) -}}
{{- end -}}
{{- $secrets = append $secrets (include "radar.ceilingRule" (dict "groups" (list $group) "resources" $kinds.credential "verbs" (list "get" "list")) | fromJson) -}}
{{- $helm = append $helm (include "radar.ceilingRule" (dict "groups" (list $group) "resources" $kinds.credential "verbs" (list "create" "update" "patch" "delete") "write" true) | fromJson) -}}
{{- end -}}
{{- with $groups | uniq | sortAlpha -}}
{{- $edit = append $edit (include "radar.ceilingRule" (dict "groups" . "resources" (list "*") "verbs" $editVerbs) | fromJson) -}}
{{- end -}}

{{- $roles := dict
  "operate" $operate
  "edit" $edit
  "shell" (include "radar.ceilingRules" (dict "root" . "rules" $caps.shell "write" true) | fromJsonArray)
  "secrets" $secrets
  "helm" $helm
  "nodes" (include "radar.ceilingRules" (dict "root" . "rules" $caps.nodes "write" true) | fromJsonArray)
  "node-debug" (include "radar.ceilingRules" (dict "root" . "rules" $caps.nodeDebug "write" true) | fromJsonArray) -}}

{{- /* namespace -> capabilities, merged across grants. Edit holds operate's
       rules, so a namespace with edit gets no operate binding; helm is bound
       where edit and secrets meet. */ -}}
{{- $byNs := dict -}}
{{- $nodes := false -}}
{{- $nodeDebug := false -}}
{{- range $name, $grant := $imp.grants | default dict -}}
{{- if has "nodes" $grant.allow }}{{ $nodes = true }}{{ end -}}
{{- if has "node-debug" $grant.allow }}{{ $nodeDebug = true }}{{ end -}}
{{- range $ns := $grant.namespaces | default list -}}
{{- $_ := set $byNs $ns (concat (index $byNs $ns | default list) (without $grant.allow "nodes" "node-debug")) -}}
{{- end -}}
{{- end -}}
{{- $bindings := list -}}
{{- range $ns := keys $byNs | sortAlpha -}}
{{- $have := index $byNs $ns | uniq -}}
{{- if has "edit" $have }}{{ $have = without $have "operate" }}{{ end -}}
{{- if and (has "edit" $have) (has "secrets" $have) }}{{ $have = append $have "helm" }}{{ end -}}
{{- range $cap := list "operate" "edit" "shell" "secrets" "helm" -}}
{{- if has $cap $have }}{{ $bindings = append $bindings (dict "namespace" $ns "role" $cap) }}{{ end -}}
{{- end -}}
{{- end -}}
{{- if and $nodeDebug (or (not .Values.rbac.namespaces) (has "default" .Values.rbac.namespaces)) -}}
{{- $bindings = append $bindings (dict "namespace" "default" "role" "node-debug") -}}
{{- end -}}
{{- toJson (dict "cluster" $cluster "read" $read "roles" $roles "bindings" $bindings "nodes" $nodes) -}}
{{- end -}}

{{- /* Refuse settings that would undo the ceiling, each with its reason. */ -}}
{{- define "radar.impersonationGuards" -}}
{{- if include "radar.constrainedImpersonation" . | eq "true" -}}
{{- $data := .Files.Get "files/impersonation-ceiling.yaml" | fromYaml -}}
{{- $imp := .Values.auth.impersonation -}}
{{- $p := "auth.impersonation.mode=constrained" -}}
{{- if include "radar.userTokenMode" . | eq "true" -}}
{{- fail (printf "%s cannot be used with auth.kubernetesCredentials=user-token: in user-token mode Radar calls Kubernetes with each person's own token and does not impersonate anyone. Choose one." $p) -}}
{{- end -}}
{{- if and (eq .Values.auth.mode "none") (not .Values.cloud.enabled) -}}
{{- fail (printf "%s needs auth.mode=proxy or oidc, or cloud.enabled=true: without sign-in Radar acts as its ServiceAccount and never impersonates anyone, so there is nothing to constrain." $p) -}}
{{- end -}}
{{- $tag := regexReplaceAll "[+@].*$" (toString .Values.image.tag) "" -}}
{{- if and (regexMatch "^v?[0-9]+\\.[0-9]+\\.[0-9]+(-[0-9A-Za-z.-]+)?$" $tag) (semverCompare "<1.24.0-0" $tag) -}}
{{- fail (printf "%s requires Radar 1.24.0 or later, but image.tag pins %s. Unset image.tag to use the chart's version, or pin 1.24.0 or later." $p $tag) -}}
{{- end -}}
{{- if not (kindIs "map" ($imp.grants | default dict)) -}}
{{- fail "auth.impersonation.grants must be a map of named grants, e.g. grants: {prod: {allow: [operate], namespaces: [shop]}}." -}}
{{- end -}}
{{- if and (not .Values.rbac.create) (or $imp.grants $imp.extraRules $imp.clusterScoped) -}}
{{- fail "auth.impersonation.grants, extraRules and clusterScoped have no effect with rbac.create=false: the chart creates no RBAC, so it can't create the ceiling. Remove them and create the ceiling yourself: render it with rbac.create=true and your grants (helm template ... --show-only templates/clusterrole-impersonation.yaml), apply it your way, and render it again on every Radar upgrade." -}}
{{- end -}}
{{- range $name, $grant := $imp.grants | default dict -}}
{{- $allow := $grant.allow | default list -}}
{{- $namespaces := $grant.namespaces | default list -}}
{{- if not $allow -}}
{{- fail (printf "auth.impersonation.grants.%s allows nothing. List capabilities in allow: operate, edit, shell, secrets, nodes or node-debug." $name) -}}
{{- end -}}
{{- range $allow -}}
{{- if eq (toString .) "read" -}}
{{- fail (printf "auth.impersonation.grants.%s allows read, which is always on and can't be narrowed. Remove it from allow." $name) -}}
{{- end -}}
{{- if not (has (toString .) (list "operate" "edit" "shell" "secrets" "nodes" "node-debug")) -}}
{{- fail (printf "auth.impersonation.grants.%s allows unknown capability %q. Use operate, edit, shell, secrets, nodes or node-debug." $name (toString .)) -}}
{{- end -}}
{{- end -}}
{{- if and (has "nodes" $allow) $namespaces -}}
{{- fail (printf "auth.impersonation.grants.%s allows nodes with namespaces, but nodes is cluster-wide: drain evicts pods in every namespace. Move nodes to a grant of its own with no namespaces." $name) -}}
{{- end -}}
{{- if and (has "node-debug" $allow) $namespaces -}}
{{- fail (printf "auth.impersonation.grants.%s allows node-debug with namespaces, but node-debug is cluster-wide: its pods reach any node, and Radar always creates them in default. Move node-debug to a grant of its own with no namespaces." $name) -}}
{{- end -}}
{{- if and (without $allow "nodes" "node-debug") (not $namespaces) -}}
{{- fail (printf "auth.impersonation.grants.%s allows %s but lists no namespaces. List the namespaces where Radar may do it; no namespaces means nowhere, never everywhere." $name (without $allow "nodes" "node-debug" | join ", ")) -}}
{{- end -}}
{{- range $namespaces -}}
{{- if eq . $.Release.Namespace -}}
{{- fail (printf "auth.impersonation.grants.%s must not include Radar's own namespace %s: people who can change things there could use Radar's ServiceAccount and step outside the ceiling. Install Radar in a namespace of its own." $name .) -}}
{{- end -}}
{{- if and $.Values.rbac.namespaces (not (has . $.Values.rbac.namespaces)) -}}
{{- fail (printf "auth.impersonation.grants.%s has namespace %s, which is outside rbac.namespaces. Radar is limited to those namespaces; add it there too, or remove it here." $name .) -}}
{{- end -}}
{{- end -}}
{{- if and $.Values.disableExec (or (has "shell" $allow) (has "node-debug" $allow)) -}}
{{- fail (printf "auth.impersonation.grants.%s allows %s, but disableExec=true turns off pod exec for everyone. Remove it from the grant, or set disableExec=false." $name (has "shell" $allow | ternary "shell" "node-debug")) -}}
{{- end -}}
{{- if and (has "node-debug" $allow) (eq $.Release.Namespace "default") -}}
{{- fail (printf "auth.impersonation.grants.%s allows node-debug, which creates node debug pods in default, Radar's own namespace: people who can create pods there could use Radar's ServiceAccount. Install Radar in a namespace of its own." $name) -}}
{{- end -}}
{{- if and (has "node-debug" $allow) $.Values.rbac.namespaces (not (has "default" $.Values.rbac.namespaces)) -}}
{{- fail (printf "auth.impersonation.grants.%s allows node-debug, which creates node debug pods in default, but rbac.namespaces doesn't include default. Add default to rbac.namespaces, or remove node-debug from the grant." $name) -}}
{{- end -}}
{{- end -}}

{{- /* Ambient ServiceAccount grants reach past the ceiling: Radar's own identity is never checked against it. */ -}}
{{- if and .Values.rbac.create .Values.rbac.podExec (not .Values.disableExec) -}}
{{- fail (printf "%s cannot be used with rbac.podExec=true: it lets Radar's ServiceAccount open a terminal in any pod, outside the ceiling. Set rbac.podExec=false and grant shell for terminals." $p) -}}
{{- end -}}
{{- if and .Values.rbac.create .Values.rbac.portForward -}}
{{- fail (printf "%s cannot be used with rbac.portForward=true: it lets Radar's ServiceAccount port-forward to any pod, outside the ceiling. Set rbac.portForward=false; port-forward stays off in constrained mode." $p) -}}
{{- end -}}
{{- if .Values.rbac.selfUpgrade -}}
{{- fail (printf "%s cannot be used with rbac.selfUpgrade=true: it lets Radar's ServiceAccount change its own Deployment, and so its own permissions and image, outside the ceiling. Set rbac.selfUpgrade=false and upgrade with Helm." $p) -}}
{{- end -}}
{{- if and .Values.rbac.create .Values.rbac.viewNodeRuntime -}}
{{- fail (printf "%s cannot be used with rbac.viewNodeRuntime=true: nodes/proxy gives Radar's ServiceAccount the kubelet API on every node, outside the ceiling. Set rbac.viewNodeRuntime=false: in constrained mode Radar doesn't collect kubelet metrics and configuration." $p) -}}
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
{{- $groups := .apiGroups | default list -}}
{{- $coreOrAll := or (has "" $groups) (has "*" $groups) -}}
{{- range .resources -}}
{{- $r := toString . -}}
{{- if and $coreOrAll (or (eq $r "*") (regexMatch "/(exec|attach|portforward|proxy)$" $r)) -}}
{{- fail (printf "%s has a rule on %q: it gives Radar pod terminals, port-forward or proxy access outside the ceiling under %s. Grant shell, or operate (which includes probes)." $source $r $p) -}}
{{- end -}}
{{- end -}}
{{- $rbacWrite := and (or (has "rbac.authorization.k8s.io" $groups) (has "*" $groups)) (or (has "create" .verbs) (has "update" .verbs) (has "patch" .verbs) (has "bind" .verbs) (has "escalate" .verbs) (has "impersonate-on:user-info:create" .verbs) (has "impersonate-on:user-info:update" .verbs) (has "impersonate-on:user-info:patch" .verbs) (has "impersonate-on:user-info:bind" .verbs) (has "impersonate-on:user-info:escalate" .verbs)) -}}
{{- if $rbacWrite -}}
{{- fail (printf "%s has a rule that writes, binds or escalates RBAC: Radar could grant its own ServiceAccount plain impersonation and step outside the ceiling under %s. Remove it." $source $p) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- range $imp.clusterScoped | default list -}}
{{- $type := include "radar.ceilingType" .resource | fromJson -}}
{{- if or (not $type.resource) (contains "*" (toString .resource)) -}}
{{- fail (printf "auth.impersonation.clusterScoped has resource %q. Name one type as <resource>.<group>, without wildcards." (toString .resource)) -}}
{{- end -}}
{{- if or (has $type.group (list "rbac.authorization.k8s.io" "admissionregistration.k8s.io" "apiextensions.k8s.io" "apiregistration.k8s.io" "certificates.k8s.io")) (hasSuffix "/proxy" $type.resource) -}}
{{- fail (printf "auth.impersonation.clusterScoped has %s: RBAC, webhooks, CRDs, API services, certificates and proxy access would let Radar step outside the ceiling." (toString .resource)) -}}
{{- end -}}
{{- $base := regexReplaceAll "/.*" $type.resource "" -}}
{{- if has (ternary (printf "%s.%s" $base $type.group) $base (ne $type.group "")) (concat $data.namespacedTypes $data.catalogue) -}}
{{- fail (printf "auth.impersonation.clusterScoped has %s, which is a namespaced type: a cluster-wide entry would allow it in every namespace. Grant edit in the namespaces where it should be allowed." (toString .resource)) -}}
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
{{- end -}}
{{- end -}}
