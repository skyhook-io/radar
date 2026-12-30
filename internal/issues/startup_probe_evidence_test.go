package issues

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestDeploymentStartupProbeDiagnosisRespectsExactPodAndReplicaSetRBAC(t *testing.T) {
	cases := []struct {
		name             string
		deadlineExceeded bool
		wantReason       string
		wantDegradedRWO  bool
	}{
		{"availability row (0/1 available)", false, "0/1 available", false},
		{"Rollout stuck row", true, "Rollout stuck", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer k8s.ResetTestState()
			now := time.Now()
			created := metav1.NewTime(now.Add(-12 * time.Minute))
			replicas := int32(1)
			deadline := int32(600)
			notStarted := false
			depUID := types.UID("dep-uid")
			rsUID := types.UID("rs-uid")

			container := corev1.Container{
				Name:  "server",
				Image: "busybox:1.36",
				StartupProbe: &corev1.Probe{
					ProbeHandler:     corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"cat", "/tmp/ready"}}},
					PeriodSeconds:    10,
					FailureThreshold: 180,
				},
				ReadinessProbe: &corev1.Probe{
					ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"cat", "/tmp/ready"}}},
				},
				VolumeMounts: []corev1.VolumeMount{{Name: "cache", MountPath: "/models"}},
			}
			vols := []corev1.Volume{{
				Name:         "cache",
				VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "model-cache"}},
			}}
			conds := []appsv1.DeploymentCondition{
				{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse, LastTransitionTime: created},
			}
			if tc.deadlineExceeded {
				conds = append(conds, appsv1.DeploymentCondition{
					Type:               appsv1.DeploymentProgressing,
					Status:             corev1.ConditionFalse,
					Reason:             "ProgressDeadlineExceeded",
					Message:            `ReplicaSet "slow-model-abc" has timed out progressing.`,
					LastTransitionTime: metav1.NewTime(now.Add(-2 * time.Minute)),
				})
			}

			objs := []runtime.Object{
				&appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{
						Name: "slow-model", Namespace: "ml", UID: depUID, Generation: 1, CreationTimestamp: created,
						Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"},
					},
					Spec: appsv1.DeploymentSpec{
						Replicas:                &replicas,
						ProgressDeadlineSeconds: &deadline,
						Strategy:                appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType},
						Template:                corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{container}, Volumes: vols}},
					},
					Status: appsv1.DeploymentStatus{
						ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, UnavailableReplicas: 1,
						Conditions: conds,
					},
				},
				&appsv1.ReplicaSet{
					ObjectMeta: metav1.ObjectMeta{
						Name: "slow-model-abc", Namespace: "ml", UID: rsUID,
						Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"},
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion: "apps/v1", Kind: "Deployment", Name: "slow-model", UID: depUID, Controller: new(true),
						}},
					},
				},
				&corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name: "slow-model-abc-0", Namespace: "ml", UID: "pod-uid", CreationTimestamp: created,
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "slow-model-abc", UID: rsUID, Controller: new(true),
						}},
					},
					Spec: corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{container}, Volumes: vols},
					Status: corev1.PodStatus{
						Phase: corev1.PodRunning,
						Conditions: []corev1.PodCondition{
							{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: created},
						},
						ContainerStatuses: []corev1.ContainerStatus{{
							Name: "server", Ready: false, Started: &notStarted,
							State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-11 * time.Minute))}},
						}},
					},
				},
				&corev1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{Name: "model-cache", Namespace: "ml"},
					Spec:       corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, VolumeName: "pv-cache"},
					Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound, AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}},
				},
			}
			if err := k8s.InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
				t.Fatal(err)
			}

			var matched []k8s.Detection
			for _, det := range k8s.DetectProblems(k8s.GetResourceCache(), "ml") {
				if det.Kind == "Deployment" && det.Name == "slow-model" && det.Reason == tc.wantReason {
					matched = append(matched, det)
				}
			}
			if len(matched) != 1 {
				t.Fatalf("got %d %q rows, want 1", len(matched), tc.wantReason)
			}
			if len(matched[0].RequiredReads) != 2 {
				t.Fatalf("RequiredReads = %+v, want 2 exact reads", matched[0].RequiredReads)
			}
			for _, read := range matched[0].RequiredReads {
				if !read.Exact {
					t.Fatalf("read %+v must set Exact: true", read)
				}
			}
			row := fromProblem(matched[0], now, SourceProblem)

			// Verify each required permission independently degrades to the
			// Deployment-only row without leaking Pod or startupProbe details.
			deniedCases := []struct {
				name  string
				allow func(EvidenceRead) bool
			}{
				{"missing pods list", func(r EvidenceRead) bool {
					return r.Exact && r.Group == "apps" && r.Resource == "replicasets" && r.Namespace == "ml" && r.Verb == "get"
				}},
				{"missing replicasets get", func(r EvidenceRead) bool {
					return r.Exact && r.Group == "" && r.Resource == "pods" && r.Namespace == "ml" && r.Verb == "list"
				}},
			}
			for _, dc := range deniedCases {
				t.Run(dc.name, func(t *testing.T) {
					degraded, visible := ForEvidence(row, dc.allow, false)
					if !visible {
						t.Fatalf("%s: Deployment row disappeared", dc.name)
					}
					if degraded.Cause != "" || strings.Contains(degraded.Action, "startup") || strings.Contains(degraded.Message, "slow-model-abc-0") {
						t.Fatalf("%s leaked pod/startup details: cause=%q action=%q msg=%q", dc.name, degraded.Cause, degraded.Action, degraded.Message)
					}
					if degraded.OnsetUnknown {
						t.Fatalf("%s lost onset on degraded row: %+v", dc.name, degraded)
					}
					if tc.wantDegradedRWO && !strings.Contains(degraded.Message, "ReadWriteOnce") {
						t.Fatalf("%s must restore RWO detail in degraded form: %q", dc.name, degraded.Message)
					}
				})
			}

			// Authorized caller (both exact reads granted) gets the startupProbe diagnosis.
			authorized := func(r EvidenceRead) bool {
				return r.Exact && ((r.Group == "" && r.Resource == "pods" && r.Namespace == "ml" && r.Verb == "list") ||
					(r.Group == "apps" && r.Resource == "replicasets" && r.Namespace == "ml" && r.Verb == "get"))
			}
			full, visible := ForEvidence(row, authorized, false)
			if !visible {
				t.Fatal("authorized caller must see Deployment row")
			}
			if !strings.Contains(full.Cause, "slow-model-abc-0") || !strings.Contains(full.Cause, "startupProbe") ||
				(tc.wantDegradedRWO && strings.Contains(full.Message, "ReadWriteOnce")) {
				t.Fatalf("authorized caller did not get startupProbe diagnosis: cause=%q msg=%q", full.Cause, full.Message)
			}
		})
	}
}
