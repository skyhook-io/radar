{{- /*
The Helm add-on bindings for Radar Cloud tiers, as a JSON list of
[tier, role] pairs. cloud-rbac-helm.yaml renders them, and NOTES.txt checks
whether the owner helm-admin binding exists. See cloud-rbac-helm.yaml for the rules.
*/}}
{{- define "radar.cloudHelmBindings" -}}
{{- $gates := true }}
{{- range $gate := list .Values.cloud.enabled .Values.cloud.defaultRbac.create .Values.rbac.create }}
{{- $gates = and $gates (kindIs "bool" $gate) $gate }}
{{- end }}
{{- $bindings := list }}
{{- if and $gates (include "radar.helmEnabled" . | eq "true") (not .Values.disableHelmWrite) }}
{{- $rbac := .Values.cloud.defaultRbac }}
{{- $toggles := $rbac.helm }}
{{- $on := dict "owner" true "member" true "ownerAdmin" true }}
{{- if not (kindIs "invalid" $toggles) }}
{{- $unknown := false }}
{{- if kindIs "map" $toggles }}
{{- range $key := keys $toggles }}
{{- if not (hasKey $on $key) }}
{{- $unknown = true }}
{{- end }}
{{- end }}
{{- end }}
{{- range $key := keys $on }}
{{- $value := false }}
{{- if and (kindIs "map" $toggles) (not $unknown) }}
{{- $value = index $toggles $key }}
{{- end }}
{{- $_ := set $on $key (or (kindIs "invalid" $value) (and (kindIs "bool" $value) $value)) }}
{{- end }}
{{- end }}
{{- if and (kindIs "bool" $rbac.owner) $rbac.owner }}
{{- if $on.owner }}
{{- $bindings = append $bindings (list "owner" "helm") }}
{{- end }}
{{- if and $on.owner $on.ownerAdmin }}
{{- $bindings = append $bindings (list "owner" "helm-admin") }}
{{- end }}
{{- end }}
{{- if and (kindIs "bool" $rbac.member) $rbac.member $on.member }}
{{- $bindings = append $bindings (list "member" "helm") }}
{{- end }}
{{- end }}
{{- toJson $bindings -}}
{{- end -}}
