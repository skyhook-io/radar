package health

import "strings"

type KindClass string

const (
	KindClassWorkload    KindClass = "workload"
	KindClassNonWorkload KindClass = "nonWorkload"
	KindClassUngraded    KindClass = "ungraded"
)

type groupKindKey struct {
	group string
	kind  string
}

var workloadKinds = map[groupKindKey]bool{
	{group: "apps", kind: "deployment"}:                         true,
	{group: "apps", kind: "statefulset"}:                        true,
	{group: "apps", kind: "daemonset"}:                          true,
	{group: "apps", kind: "replicaset"}:                         true,
	{group: "batch", kind: "job"}:                               true,
	{group: "batch", kind: "cronjob"}:                           true,
	{group: "", kind: "pod"}:                                    true,
	{group: "", kind: "persistentvolumeclaim"}:                  true,
	{group: "argoproj.io", kind: "rollout"}:                     true,
	{group: "flagger.app", kind: "canary"}:                      true,
	{group: "opentelemetry.io", kind: "opentelemetrycollector"}: true,
	{group: "agents.x-k8s.io", kind: "sandbox"}:                 true,
	{group: "extensions.agents.x-k8s.io", kind: "sandboxclaim"}: true,
}

var nonWorkloadKinds = map[groupKindKey]bool{
	{group: "", kind: "namespace"}:                                                    true,
	{group: "", kind: "configmap"}:                                                    true,
	{group: "", kind: "secret"}:                                                       true,
	{group: "", kind: "service"}:                                                      true,
	{group: "", kind: "serviceaccount"}:                                               true,
	{group: "", kind: "endpoints"}:                                                    true,
	{group: "", kind: "limitrange"}:                                                   true,
	{group: "", kind: "resourcequota"}:                                                true,
	{group: "", kind: "persistentvolume"}:                                             true,
	{group: "", kind: "event"}:                                                        true,
	{group: "events.k8s.io", kind: "event"}:                                           true,
	{group: "rbac.authorization.k8s.io", kind: "role"}:                                true,
	{group: "rbac.authorization.k8s.io", kind: "rolebinding"}:                         true,
	{group: "rbac.authorization.k8s.io", kind: "clusterrole"}:                         true,
	{group: "rbac.authorization.k8s.io", kind: "clusterrolebinding"}:                  true,
	{group: "networking.k8s.io", kind: "ingress"}:                                     true,
	{group: "networking.k8s.io", kind: "ingressclass"}:                                true,
	{group: "networking.k8s.io", kind: "networkpolicy"}:                               true,
	{group: "discovery.k8s.io", kind: "endpointslice"}:                                true,
	{group: "policy", kind: "poddisruptionbudget"}:                                    true,
	{group: "autoscaling", kind: "horizontalpodautoscaler"}:                           true,
	{group: "storage.k8s.io", kind: "storageclass"}:                                   true,
	{group: "storage.k8s.io", kind: "csidriver"}:                                      true,
	{group: "storage.k8s.io", kind: "csinode"}:                                        true,
	{group: "storage.k8s.io", kind: "volumeattachment"}:                               true,
	{group: "scheduling.k8s.io", kind: "priorityclass"}:                               true,
	{group: "coordination.k8s.io", kind: "lease"}:                                     true,
	{group: "admissionregistration.k8s.io", kind: "validatingwebhookconfiguration"}:   true,
	{group: "admissionregistration.k8s.io", kind: "mutatingwebhookconfiguration"}:     true,
	{group: "admissionregistration.k8s.io", kind: "validatingadmissionpolicy"}:        true,
	{group: "admissionregistration.k8s.io", kind: "validatingadmissionpolicybinding"}: true,
	{group: "apiextensions.k8s.io", kind: "customresourcedefinition"}:                 true,
	{group: "apiregistration.k8s.io", kind: "apiservice"}:                             true,
	{group: "certificates.k8s.io", kind: "certificatesigningrequest"}:                 true,
	{group: "node.k8s.io", kind: "runtimeclass"}:                                      true,
	{group: "flowcontrol.apiserver.k8s.io", kind: "flowschema"}:                       true,
	{group: "flowcontrol.apiserver.k8s.io", kind: "prioritylevelconfiguration"}:       true,
}

func ClassifyKind(group, kind string) KindClass {
	key := groupKindKey{
		group: strings.ToLower(strings.TrimSpace(group)),
		kind:  strings.ToLower(strings.TrimSpace(kind)),
	}
	if key.kind == "" {
		return KindClassUngraded
	}
	if workloadKinds[key] {
		return KindClassWorkload
	}
	if nonWorkloadKinds[key] {
		return KindClassNonWorkload
	}
	return KindClassUngraded
}
