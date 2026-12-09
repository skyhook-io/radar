package health

import "testing"

func TestClassifyKind(t *testing.T) {
	tests := []struct {
		group string
		kind  string
		want  KindClass
	}{
		// Supported workloads
		{"apps", "Deployment", KindClassWorkload},
		{"apps", "StatefulSet", KindClassWorkload},
		{"apps", "DaemonSet", KindClassWorkload},
		{"apps", "ReplicaSet", KindClassWorkload},
		{"batch", "Job", KindClassWorkload},
		{"batch", "CronJob", KindClassWorkload},
		{"", "Pod", KindClassWorkload},
		{"", "PersistentVolumeClaim", KindClassWorkload},
		{"argoproj.io", "Rollout", KindClassWorkload},
		{"flagger.app", "Canary", KindClassWorkload},
		{"opentelemetry.io", "OpenTelemetryCollector", KindClassWorkload},
		{"agents.x-k8s.io", "Sandbox", KindClassWorkload},
		{"extensions.agents.x-k8s.io", "SandboxClaim", KindClassWorkload},

		// Built-in non-workloads
		{"", "ConfigMap", KindClassNonWorkload},
		{"", "Secret", KindClassNonWorkload},
		{"", "Service", KindClassNonWorkload},
		{"", "ServiceAccount", KindClassNonWorkload},
		{"", "Namespace", KindClassNonWorkload},
		{"rbac.authorization.k8s.io", "ClusterRole", KindClassNonWorkload},
		{"networking.k8s.io", "NetworkPolicy", KindClassNonWorkload},
		{"policy", "PodDisruptionBudget", KindClassNonWorkload},
		{"apiextensions.k8s.io", "CustomResourceDefinition", KindClassNonWorkload},

		// Removed PodSecurityPolicy must be dropped (ungraded, not non_workload)
		{"policy", "PodSecurityPolicy", KindClassUngraded},

		// CRDs / ungraded kinds
		{"monitoring.coreos.com", "ServiceMonitor", KindClassUngraded},
		{"cert-manager.io", "Certificate", KindClassUngraded},
		{"gateway.networking.k8s.io", "HTTPRoute", KindClassUngraded},
		{"", "", KindClassUngraded},
	}

	for _, tc := range tests {
		if got := ClassifyKind(tc.group, tc.kind); got != tc.want {
			t.Errorf("ClassifyKind(%q, %q) = %q, want %q", tc.group, tc.kind, got, tc.want)
		}
	}
}
