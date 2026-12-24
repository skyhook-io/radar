package k8s

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func TestClassifyTimelineHealthPod(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		pod  *corev1.Pod
		want timeline.HealthState
	}{
		{
			name: "succeeded pod is neutral (completed — intentional, sky span)",
			pod:  &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodSucceeded}},
			want: timeline.HealthNeutral,
		},
		{
			// The reported bug: a Job pod completing — phase still Running, container
			// Terminated exit 0, Ready flipped False — must NOT read as degraded.
			name: "completing pod (terminated exit 0, ready false) is healthy",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					Phase: corev1.PodRunning,
					ContainerStatuses: []corev1.ContainerStatus{{
						Name:  "main",
						Ready: false,
						State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed", ExitCode: 0}},
					}},
				},
			},
			want: timeline.HealthHealthy,
		},
		{
			name: "failed pod is unhealthy",
			pod:  &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed}},
			want: timeline.HealthUnhealthy,
		},
		{
			// Unschedulable is flagged immediately (no young-Pending grace) so the
			// timeline doesn't miss what the scheduling detector already surfaces.
			name: "unschedulable pending pod is degraded",
			pod: &corev1.Pod{Status: corev1.PodStatus{
				Phase:      corev1.PodPending,
				Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable}},
			}},
			want: timeline.HealthDegraded,
		},
		{
			name: "stuck-terminating pod is degraded",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &metav1.Time{Time: now.Add(-11 * time.Minute)}},
				Status: corev1.PodStatus{
					Phase:             corev1.PodRunning,
					ContainerStatuses: []corev1.ContainerStatus{{Name: "main", Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}},
				},
			},
			want: timeline.HealthDegraded,
		},
		{
			name: "running and ready is healthy",
			pod: &corev1.Pod{Status: corev1.PodStatus{
				Phase:             corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{Name: "main", Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}},
			}},
			want: timeline.HealthHealthy,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyTimelineHealth("Pod", tc.pod, now); got != tc.want {
				t.Errorf("classifyTimelineHealth = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClassifyTimelineHealthWorkloads(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		kind string
		obj  any
		want timeline.HealthState
	}{
		{
			name: "deployment scaled to zero is neutral (intentional — sky span)",
			kind: "Deployment",
			obj:  &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: ptr32(0)}},
			want: timeline.HealthNeutral,
		},
		{
			name: "daemonset matching no nodes (0/0) is neutral (intentional — sky span)",
			kind: "DaemonSet",
			obj:  &appsv1.DaemonSet{Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 0, NumberReady: 0}},
			want: timeline.HealthNeutral,
		},
		{
			name: "deployment fully ready is healthy",
			kind: "Deployment",
			obj:  &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: ptr32(2)}, Status: appsv1.DeploymentStatus{ReadyReplicas: 2, AvailableReplicas: 2}},
			want: timeline.HealthHealthy,
		},
		{
			name: "deployment partially ready is degraded",
			kind: "Deployment",
			obj:  &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: ptr32(2)}, Status: appsv1.DeploymentStatus{ReadyReplicas: 1, AvailableReplicas: 1}},
			want: timeline.HealthDegraded,
		},
		{
			name: "deployment none ready is unhealthy",
			kind: "Deployment",
			obj:  &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: ptr32(2)}, Status: appsv1.DeploymentStatus{ReadyReplicas: 0}},
			want: timeline.HealthUnhealthy,
		},
		{
			name: "failed job is unhealthy (batch kinds now classified)",
			kind: "Job",
			obj:  &batchv1.Job{Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}}},
			want: timeline.HealthUnhealthy,
		},
		{
			name: "lost pvc is unhealthy",
			kind: "PersistentVolumeClaim",
			obj:  &corev1.PersistentVolumeClaim{Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimLost}},
			want: timeline.HealthUnhealthy,
		},
		{
			name: "unknown kind is unknown",
			kind: "ConfigMap",
			obj:  &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "x"}},
			want: timeline.HealthUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyTimelineHealth(tc.kind, tc.obj, now); got != tc.want {
				t.Errorf("classifyTimelineHealth(%s) = %q, want %q", tc.kind, got, tc.want)
			}
		})
	}
}

func TestClassifyTimelineChangeHealthPod(t *testing.T) {
	now := time.Now()
	readyAt := func(v corev1.ConditionStatus, at time.Time) []corev1.PodCondition {
		return []corev1.PodCondition{{Type: corev1.PodReady, Status: v, LastTransitionTime: metav1.NewTime(at)}}
	}
	ready := func(v corev1.ConditionStatus) []corev1.PodCondition { return readyAt(v, now) }
	runningAt := func(at time.Time) corev1.ContainerState {
		return corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(at)}}
	}
	running := runningAt(now.Add(-time.Hour))
	pod := func(conds []corev1.PodCondition, state corev1.ContainerState, restarts int32) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(now.Add(-time.Hour))},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "postgres", ReadinessProbe: &corev1.Probe{}}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning, Conditions: conds,
				ContainerStatuses: []corev1.ContainerStatus{{Name: "postgres", State: state, RestartCount: restarts}},
			},
		}
	}
	errored := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1}}
	completed := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed", ExitCode: 0}}
	policy := func(p *corev1.Pod, rp corev1.RestartPolicy) *corev1.Pod { p.Spec.RestartPolicy = rp; return p }
	restarted := func(p *corev1.Pod) *corev1.Pod {
		p.Status.ContainerStatuses[0].LastTerminationState = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, StartedAt: metav1.NewTime(now.Add(-time.Hour))}}
		return p
	}
	cases := []struct {
		name     string
		old, new *corev1.Pod
		want     timeline.HealthState
	}{
		{"container exited with an error", pod(ready(corev1.ConditionTrue), running, 0), pod(ready(corev1.ConditionFalse), errored, 1), timeline.HealthUnhealthy},
		{"lost readiness while running", pod(ready(corev1.ConditionTrue), running, 0), pod(ready(corev1.ConditionFalse), running, 0), timeline.HealthDegraded},
		{"clean completion is not a failure", pod(ready(corev1.ConditionTrue), running, 0), pod(ready(corev1.ConditionFalse), completed, 0), timeline.HealthHealthy},
		{"regained readiness", pod(ready(corev1.ConditionFalse), running, 0), pod(ready(corev1.ConditionTrue), running, 0), timeline.HealthHealthy},
		{"added while not ready yet keeps the startup grace", nil, pod(readyAt(corev1.ConditionFalse, now.Add(-40*time.Second)), runningAt(now.Add(-30*time.Second)), 0), timeline.HealthHealthy},
		{"starting and still not ready keeps the startup grace", pod(readyAt(corev1.ConditionFalse, now.Add(-40*time.Second)), runningAt(now.Add(-30*time.Second)), 0), pod(readyAt(corev1.ConditionFalse, now.Add(-40*time.Second)), runningAt(now.Add(-30*time.Second)), 0), timeline.HealthHealthy},
		{"a later change while readiness is still lost stays degraded", pod(readyAt(corev1.ConditionFalse, now.Add(-2*time.Minute)), running, 0), pod(readyAt(corev1.ConditionFalse, now.Add(-2*time.Minute)), running, 0), timeline.HealthDegraded},
		{"added after readiness was lost is degraded", nil, pod(readyAt(corev1.ConditionFalse, now.Add(-2*time.Minute)), running, 0), timeline.HealthDegraded},
		{"a clean exit completes a Job Pod", pod(ready(corev1.ConditionTrue), running, 0), policy(pod(ready(corev1.ConditionFalse), completed, 0), corev1.RestartPolicyOnFailure), timeline.HealthHealthy},
		{"a clean exit in a restarting Pod is not completion", pod(ready(corev1.ConditionTrue), running, 0), policy(pod(ready(corev1.ConditionFalse), completed, 0), corev1.RestartPolicyAlways), timeline.HealthDegraded},
		{"restarted after losing readiness and still not ready stays degraded", policy(restarted(pod(readyAt(corev1.ConditionFalse, now.Add(-time.Minute)), runningAt(now.Add(-30*time.Second)), 1)), corev1.RestartPolicyAlways), policy(restarted(pod(readyAt(corev1.ConditionFalse, now.Add(-time.Minute)), runningAt(now.Add(-30*time.Second)), 1)), corev1.RestartPolicyAlways), timeline.HealthDegraded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var old any
			if tc.old != nil {
				old = tc.old
			}
			if got := classifyTimelineChangeHealth("Pod", old, tc.new, now); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClassifyTimelineHealthSveltos(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	summary := func(syncMode string, status map[string]any, anns map[string]string) *unstructured.Unstructured {
		meta := map[string]any{"name": "p-sveltos-spoke-a", "namespace": "fleet"}
		if len(anns) > 0 {
			a := make(map[string]any, len(anns))
			for k, v := range anns {
				a[k] = v
			}
			meta["annotations"] = a
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata":   meta,
			"spec": map[string]any{
				"clusterName":      "spoke-a",
				"clusterNamespace": "fleet",
				"clusterType":      "Sveltos",
				"clusterProfileSpec": map[string]any{
					"syncMode": syncMode,
				},
			},
			"status": status,
		}}
	}

	profile := func(kind string, syncMode string, status map[string]any, anns map[string]string) *unstructured.Unstructured {
		meta := map[string]any{"name": "edge"}
		if kind == "Profile" {
			meta["namespace"] = "fleet"
		}
		if len(anns) > 0 {
			a := make(map[string]any, len(anns))
			for k, v := range anns {
				a[k] = v
			}
			meta["annotations"] = a
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       kind,
			"metadata":   meta,
			"spec":       map[string]any{"syncMode": syncMode},
			"status":     status,
		}}
	}

	sveltosCluster := func(spec, status map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet"},
			"spec":       spec,
			"status":     status,
		}}
	}

	clusterReport := func(apiVersion, action string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": apiVersion,
			"kind":       "ClusterReport",
			"metadata":   map[string]any{"name": "edge--sveltos--spoke-a", "namespace": "fleet"},
			"status": map[string]any{
				"resourceReports": []any{
					map[string]any{
						"action":   action,
						"resource": map[string]any{"kind": "ConfigMap", "namespace": "default", "name": "cfg"},
					},
				},
			},
		}}
	}

	cases := []struct {
		name string
		kind string
		obj  any
		want timeline.HealthState
	}{
		{
			name: "ClusterSummary provisioned is healthy",
			kind: "ClusterSummary",
			obj: summary("Continuous", map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Provisioned"}},
			}, nil),
			want: timeline.HealthHealthy,
		},
		{
			name: "ClusterSummary feature failed is unhealthy",
			kind: "ClusterSummary",
			obj: summary("Continuous", map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "chart missing"}},
			}, nil),
			want: timeline.HealthUnhealthy,
		},
		{
			name: "ClusterSummary Helm conflict is unhealthy",
			kind: "ClusterSummary",
			obj: summary("Continuous", map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Provisioned"}},
				"helmReleaseSummaries": []any{
					map[string]any{"releaseNamespace": "app", "releaseName": "web", "status": "Conflict", "conflictMessage": "owned by other"},
				},
			}, nil),
			want: timeline.HealthUnhealthy,
		},
		{
			name: "ClusterSummary DryRun Helm would-conflict is degraded",
			kind: "ClusterSummary",
			obj: summary("DryRun", map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "mode is DryRun. Nothing is reconciled"}},
				"helmReleaseSummaries": []any{
					map[string]any{"releaseNamespace": "app", "releaseName": "web", "status": "Conflict"},
				},
			}, nil),
			want: timeline.HealthDegraded,
		},
		{
			name: "ClusterSummary blocked is degraded",
			kind: "ClusterSummary",
			obj: summary("Continuous", map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Blocked"}},
			}, nil),
			want: timeline.HealthDegraded,
		},
		{
			name: "ClusterSummary unreconciled drift is degraded",
			kind: "ClusterSummary",
			obj: summary("ContinuousWithDriftDetection", map[string]any{
				"featureSummaries": []any{map[string]any{
					"featureID":       "Resources",
					"status":          "Provisioning",
					"lastAppliedTime": "2026-12-08T11:50:00Z",
					"driftHistory":    map[string]any{"lastDetectedTime": "2026-12-08T11:55:00Z"},
				}},
			}, nil),
			want: timeline.HealthDegraded,
		},
		{
			name: "ClusterSummary reconciled drift is healthy",
			kind: "ClusterSummary",
			obj: summary("ContinuousWithDriftDetection", map[string]any{
				"featureSummaries": []any{map[string]any{
					"featureID":       "Resources",
					"status":          "Provisioned",
					"lastAppliedTime": "2026-12-08T11:56:00Z",
					"driftHistory":    map[string]any{"lastDetectedTime": "2026-12-08T11:55:00Z"},
				}},
			}, nil),
			want: timeline.HealthHealthy,
		},
		{
			name: "ClusterSummary DryRun benign is neutral",
			kind: "ClusterSummary",
			obj: summary("DryRun", map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "mode is DryRun. Nothing is reconciled"}},
			}, nil),
			want: timeline.HealthNeutral,
		},
		{
			name: "ClusterSummary paused is neutral",
			kind: "ClusterSummary",
			obj: summary("Continuous", map[string]any{
				"reconciliationSuspended": true,
				"featureSummaries":        []any{map[string]any{"featureID": "Helm", "status": "Provisioned"}},
			}, map[string]string{sveltos.PauseAnnotation: "true"}),
			want: timeline.HealthNeutral,
		},
		{
			name: "ClusterProfile with failedClusters is unhealthy",
			kind: "ClusterProfile",
			obj: profile("ClusterProfile", "Continuous", map[string]any{
				"matchingClusters": []any{map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"}},
				"failedClusters": []any{map[string]any{
					"clusterRef":     map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
					"failureMessage": "cannot create ClusterSummary",
				}},
			}, nil),
			want: timeline.HealthUnhealthy,
		},
		{
			name: "ClusterProfile paused is neutral",
			kind: "ClusterProfile",
			obj:  profile("ClusterProfile", "Continuous", map[string]any{}, map[string]string{sveltos.PauseAnnotation: ""}),
			want: timeline.HealthNeutral,
		},
		{
			name: "ClusterProfile matched but undelivered is unknown",
			kind: "ClusterProfile",
			obj: profile("ClusterProfile", "Continuous", map[string]any{
				"matchingClusters": []any{map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"}},
			}, nil),
			want: timeline.HealthUnknown,
		},
		{
			name: "Profile matching clusters without ClusterSummary evidence is unknown",
			kind: "Profile",
			obj: profile("Profile", "Continuous", map[string]any{
				"matchingClusters": []any{map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"}},
			}, nil),
			want: timeline.HealthUnknown,
		},
		{
			name: "ClusterReport with conflict is degraded",
			kind: "ClusterReport",
			obj:  clusterReport(sveltos.ConfigGroup+"/v1beta1", "Conflict"),
			want: timeline.HealthDegraded,
		},
		{
			name: "ClusterReport without conflict is neutral",
			kind: "ClusterReport",
			obj:  clusterReport(sveltos.ConfigGroup+"/v1beta1", "Update"),
			want: timeline.HealthNeutral,
		},
		{
			name: "openreports.io ClusterReport stays unknown",
			kind: "ClusterReport",
			obj:  clusterReport("openreports.io/v1alpha1", "Conflict"),
			want: timeline.HealthUnknown,
		},
		{
			name: "SveltosCluster connected is healthy",
			kind: "SveltosCluster",
			obj:  sveltosCluster(map[string]any{}, map[string]any{"ready": true, "connectionStatus": "Healthy"}),
			want: timeline.HealthHealthy,
		},
		{
			name: "SveltosCluster connection down is unhealthy",
			kind: "SveltosCluster",
			obj:  sveltosCluster(map[string]any{}, map[string]any{"ready": false, "connectionStatus": "Down", "failureMessage": "dial timeout"}),
			want: timeline.HealthUnhealthy,
		},
		{
			name: "SveltosCluster paused is neutral",
			kind: "SveltosCluster",
			obj:  sveltosCluster(map[string]any{"paused": true}, map[string]any{"ready": true, "connectionStatus": "Healthy"}),
			want: timeline.HealthNeutral,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyTimelineHealth(tc.kind, tc.obj, now); got != tc.want {
				t.Errorf("classifyTimelineHealth(%s) = %q, want %q", tc.kind, got, tc.want)
			}
		})
	}
}
