package resourcecontext

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/topology"
)

// ---------------------------------------------------------------------------
// Test scaffolding
// ---------------------------------------------------------------------------

// allowAllChecker permits every CanRead check. Used by the happy-path
// goldens that don't exercise RBAC denial.
type allowAllChecker struct{}

func (allowAllChecker) CanRead(_ context.Context, _, _, _ string) bool { return true }

// denyChecker denies a specific (group, kind, namespace) tuple and permits
// everything else. Tests the "omitted: rbac_denied" path without requiring
// the full server stack.
type denyChecker struct {
	group     string
	kind      string
	namespace string
}

func (d denyChecker) CanRead(_ context.Context, group, kind, namespace string) bool {
	return !(group == d.group && kind == d.kind && namespace == d.namespace)
}

// mockPolicyReports implements PolicyReportLookup.
type mockPolicyReports map[string][]KyvernoFinding

func (m mockPolicyReports) FindingsFor(group, kind, namespace, name string) []KyvernoFinding {
	return m[kind+"/"+namespace+"/"+name]
}

type mockServiceBackends []*corev1.Pod

func (m mockServiceBackends) PodsForServiceSelector(namespace string, selector labels.Selector) ([]*corev1.Pod, error) {
	out := make([]*corev1.Pod, 0, len(m))
	for _, pod := range m {
		if pod.Namespace == namespace && selector.Matches(labels.Set(pod.Labels)) {
			out = append(out, pod)
		}
	}
	return out, nil
}

type mockResourceProvider struct {
	ingresses    []*networkingv1.Ingress
	pods         []*corev1.Pod
	deploys      []*appsv1.Deployment
	replicaSets  []*appsv1.ReplicaSet
	daemonSets   []*appsv1.DaemonSet
	statefulSets []*appsv1.StatefulSet
	jobs         []*batchv1.Job
	cronJobs     []*batchv1.CronJob
	hpas         []*autoscalingv2.HorizontalPodAutoscaler
	pvcs         []*corev1.PersistentVolumeClaim
	pvs          []*corev1.PersistentVolume
}

func (m mockResourceProvider) Pods() ([]*corev1.Pod, error)               { return m.pods, nil }
func (m mockResourceProvider) Services() ([]*corev1.Service, error)       { return nil, nil }
func (m mockResourceProvider) Deployments() ([]*appsv1.Deployment, error) { return m.deploys, nil }
func (m mockResourceProvider) DaemonSets() ([]*appsv1.DaemonSet, error)   { return m.daemonSets, nil }
func (m mockResourceProvider) StatefulSets() ([]*appsv1.StatefulSet, error) {
	return m.statefulSets, nil
}
func (m mockResourceProvider) ReplicaSets() ([]*appsv1.ReplicaSet, error)  { return m.replicaSets, nil }
func (m mockResourceProvider) Jobs() ([]*batchv1.Job, error)               { return m.jobs, nil }
func (m mockResourceProvider) CronJobs() ([]*batchv1.CronJob, error)       { return m.cronJobs, nil }
func (m mockResourceProvider) Ingresses() ([]*networkingv1.Ingress, error) { return m.ingresses, nil }
func (m mockResourceProvider) ConfigMaps() ([]*corev1.ConfigMap, error)    { return nil, nil }
func (m mockResourceProvider) Secrets() ([]*corev1.Secret, error)          { return nil, nil }
func (m mockResourceProvider) PersistentVolumeClaims() ([]*corev1.PersistentVolumeClaim, error) {
	return m.pvcs, nil
}
func (m mockResourceProvider) PersistentVolumes() ([]*corev1.PersistentVolume, error) {
	return m.pvs, nil
}
func (m mockResourceProvider) HorizontalPodAutoscalers() ([]*autoscalingv2.HorizontalPodAutoscaler, error) {
	return m.hpas, nil
}
func (m mockResourceProvider) PodDisruptionBudgets() ([]*policyv1.PodDisruptionBudget, error) {
	return nil, nil
}
func (m mockResourceProvider) NetworkPolicies() ([]*networkingv1.NetworkPolicy, error) {
	return nil, nil
}
func (m mockResourceProvider) Nodes() ([]*corev1.Node, error) { return nil, nil }
func (m mockResourceProvider) GetResourceStatus(kind, namespace, name string) *topology.ResourceStatus {
	return nil
}

// ---------------------------------------------------------------------------
// Golden-file tests
// ---------------------------------------------------------------------------

func TestBuild_Pod_FullEnrichment(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web-abc",
			Namespace: "prod",
			Labels: map[string]string{
				"app.kubernetes.io/name": "web",
			},
			Annotations: map[string]string{
				"argocd.argoproj.io/tracking-id": "argocd_storefront:apps/Deployment:prod/web",
			},
			OwnerReferences: []metav1.OwnerReference{
				{Kind: "ReplicaSet", APIVersion: "apps/v1", Name: "web-7d", Controller: ptrBool(true)},
			},
		},
		Spec: corev1.PodSpec{
			NodeName:           "node-1",
			ServiceAccountName: "web-sa",
			Volumes: []corev1.Volume{
				{
					Name: "config",
					VolumeSource: corev1.VolumeSource{
						ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{Name: "web-config"},
						},
					},
				},
				{
					Name: "creds",
					VolumeSource: corev1.VolumeSource{
						Secret: &corev1.SecretVolumeSource{SecretName: "web-creds"},
					},
				},
				{
					Name: "data",
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "web-data"},
					},
				},
			},
			Containers: []corev1.Container{
				{
					Name: "web",
					EnvFrom: []corev1.EnvFromSource{
						{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "shared-env"}}},
					},
					Env: []corev1.EnvVar{
						{
							Name: "API_KEY",
							ValueFrom: &corev1.EnvVarSource{
								SecretKeyRef: &corev1.SecretKeySelector{
									LocalObjectReference: corev1.LocalObjectReference{Name: "api-key-secret"},
									Key:                  "key",
								},
							},
						},
					},
				},
			},
		},
	}

	topo := &topology.Topology{
		Nodes: []topology.Node{
			{ID: "pod/prod/web-abc", Kind: topology.KindPod, Name: "web-abc"},
			{ID: "service/prod/web", Kind: topology.KindService, Name: "web"},
			{ID: "networkpolicy/prod/default-deny", Kind: topology.KindNetworkPolicy, Name: "default-deny"},
			{ID: "poddisruptionbudget/prod/web-pdb", Kind: topology.KindPDB, Name: "web-pdb"},
			{ID: "horizontalpodautoscaler/prod/web-hpa", Kind: topology.KindHPA, Name: "web-hpa"},
		},
		Edges: []topology.Edge{
			{Source: "service/prod/web", Target: "pod/prod/web-abc", Type: topology.EdgeRoutesTo},
			{Source: "networkpolicy/prod/default-deny", Target: "pod/prod/web-abc", Type: topology.EdgeProtects},
			{Source: "poddisruptionbudget/prod/web-pdb", Target: "pod/prod/web-abc", Type: topology.EdgeProtects},
			{Source: "horizontalpodautoscaler/prod/web-hpa", Target: "pod/prod/web-abc", Type: topology.EdgeUses},
		},
	}

	opts := Options{
		Tier:          TierBasic,
		AccessChecker: allowAllChecker{},
		IssueSummary: &IssueSummary{
			Count: 1, HighestSeverity: "critical", TopReason: "ImagePullBackOff",
			BySource: map[string]int{"problem": 1},
		},
	}

	rc := fixtureContext(context.Background(), pod, topo, opts)
	if rc == nil {
		t.Fatal("Build returned nil")
	}

	if len(rc.ManagedBy) != 0 {
		t.Fatalf("metadata without ownership produced managedBy: %+v", rc.ManagedBy)
	}

	// Exposes: the Service routes to the pod.
	if got, want := len(rc.Exposes), 1; got != want {
		t.Fatalf("Exposes len: got %d want %d (%+v)", got, want, rc.Exposes)
	}
	if rc.Exposes[0].Kind != "Service" || rc.Exposes[0].Name != "web" {
		t.Errorf("Exposes[0]: got %+v want Service/prod/web", rc.Exposes[0])
	}

	// SelectedBy: NP + PDB, sorted by kind (NetworkPolicy < PodDisruptionBudget).
	if got, want := len(rc.SelectedBy), 2; got != want {
		t.Fatalf("SelectedBy len: got %d want %d (%+v)", got, want, rc.SelectedBy)
	}
	if rc.SelectedBy[0].Kind != "NetworkPolicy" || rc.SelectedBy[1].Kind != "PodDisruptionBudget" {
		t.Errorf("SelectedBy order: got %s,%s want NetworkPolicy,PodDisruptionBudget",
			rc.SelectedBy[0].Kind, rc.SelectedBy[1].Kind)
	}

	// ScaledBy: HPA.
	if got, want := len(rc.ScaledBy), 1; got != want {
		t.Fatalf("ScaledBy len: got %d want %d", got, want)
	}
	if rc.ScaledBy[0].Kind != "HorizontalPodAutoscaler" {
		t.Errorf("ScaledBy[0].Kind: got %q", rc.ScaledBy[0].Kind)
	}

	// RunsOn: Node.
	if rc.RunsOn == nil || rc.RunsOn.Name != "node-1" {
		t.Errorf("RunsOn: got %+v want Node/node-1", rc.RunsOn)
	}
	if rc.Owner == nil || rc.Owner.Kind != "ReplicaSet" || rc.Owner.Name != "web-7d" || rc.Owner.Group != "apps" {
		t.Errorf("Owner: got %+v want apps/ReplicaSet prod/web-7d", rc.Owner)
	}

	// Uses: 2 ConfigMaps (web-config + shared-env), 2 Secrets (web-creds + api-key-secret), 1 PVC, ServiceAccount.
	if rc.Uses == nil {
		t.Fatal("Uses: got nil")
	}
	if got, want := len(rc.Uses.ConfigMaps), 2; got != want {
		t.Errorf("Uses.ConfigMaps len: got %d want %d (%+v)", got, want, rc.Uses.ConfigMaps)
	}
	if got, want := len(rc.Uses.Secrets), 2; got != want {
		t.Errorf("Uses.Secrets len: got %d want %d (%+v)", got, want, rc.Uses.Secrets)
	}
	if got, want := len(rc.Uses.PVCs), 1; got != want {
		t.Errorf("Uses.PVCs len: got %d want %d", got, want)
	}
	if rc.Uses.ServiceAccount == nil || rc.Uses.ServiceAccount.Name != "web-sa" {
		t.Errorf("Uses.ServiceAccount: got %+v", rc.Uses.ServiceAccount)
	}

	// Pre-computed summaries are passed through.
	if rc.IssueSummary == nil || rc.IssueSummary.Count != 1 {
		t.Errorf("IssueSummary not passed through: %+v", rc.IssueSummary)
	}
	if rc.AuditSummary != nil {
		t.Errorf("AuditSummary: want nil, got %+v", rc.AuditSummary)
	}
}

func TestBuild_Deployment_OwnerRefHelmRelease(t *testing.T) {
	// Flux HelmRelease labels take precedence over owner references —
	// owner is "ReplicaSet web-7d" but Flux labels point at HelmRelease.
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web",
			Namespace: "prod",
			Labels: map[string]string{
				"helm.toolkit.fluxcd.io/name":      "web",
				"helm.toolkit.fluxcd.io/namespace": "flux-system",
			},
		},
	}

	rc := fixtureContext(context.Background(), dep, nil, Options{
		Tier:          TierBasic,
		AccessChecker: allowAllChecker{},
	})
	if rc == nil {
		t.Fatal("Build returned nil")
	}
	if len(rc.ManagedBy) != 0 {
		t.Fatalf("metadata without ownership produced managedBy: %+v", rc.ManagedBy)
	}

}

func TestBuild_Deployment_WorkloadSummaryAndTemplateUses(t *testing.T) {
	replicas := int32(3)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					ServiceAccountName: "api-sa",
					Volumes: []corev1.Volume{{
						Name: "settings",
						VolumeSource: corev1.VolumeSource{
							ConfigMap: &corev1.ConfigMapVolumeSource{
								LocalObjectReference: corev1.LocalObjectReference{Name: "api-settings"},
							},
						},
					}},
					Containers: []corev1.Container{{
						Name: "api",
						Env: []corev1.EnvVar{{
							Name: "TOKEN",
							ValueFrom: &corev1.EnvVarSource{
								SecretKeyRef: &corev1.SecretKeySelector{
									LocalObjectReference: corev1.LocalObjectReference{Name: "api-token"},
									Key:                  "token",
								},
							},
						}},
					}},
				},
			},
		},
		Status: appsv1.DeploymentStatus{
			ReadyReplicas:       2,
			AvailableReplicas:   2,
			UpdatedReplicas:     3,
			UnavailableReplicas: 1,
		},
	}

	rc := fixtureContext(context.Background(), dep, nil, Options{Tier: TierBasic, AccessChecker: allowAllChecker{}})
	if rc.WorkloadSummary == nil || rc.WorkloadSummary.Replicas == nil {
		t.Fatalf("WorkloadSummary.Replicas: got nil; rc=%+v", rc)
	}
	rep := rc.WorkloadSummary.Replicas
	if rep.Desired != 3 || rep.Ready != 2 || rep.Available != 2 || rep.Updated != 3 || rep.Unavailable != 1 {
		t.Errorf("Replicas: got %+v", rep)
	}
	if rc.Uses == nil {
		t.Fatal("Uses: got nil")
	}
	if got, want := len(rc.Uses.ConfigMaps), 1; got != want {
		t.Errorf("Uses.ConfigMaps len: got %d want %d (%+v)", got, want, rc.Uses.ConfigMaps)
	}
	if got, want := len(rc.Uses.Secrets), 1; got != want {
		t.Errorf("Uses.Secrets len: got %d want %d (%+v)", got, want, rc.Uses.Secrets)
	}
	if rc.Uses.ServiceAccount == nil || rc.Uses.ServiceAccount.Name != "api-sa" {
		t.Errorf("Uses.ServiceAccount: got %+v", rc.Uses.ServiceAccount)
	}
}

func TestBuild_Deployment_RolloutRisk(t *testing.T) {
	replicas := int32(3)
	maxSurge := intstr.FromInt32(0)
	maxUnavailable := intstr.FromString("100%")
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Strategy: appsv1.DeploymentStrategy{
				Type: appsv1.RollingUpdateDeploymentStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDeployment{
					MaxSurge:       &maxSurge,
					MaxUnavailable: &maxUnavailable,
				},
			},
		},
	}

	rc := fixtureContext(context.Background(), dep, nil, Options{Tier: TierBasic, AccessChecker: allowAllChecker{}})
	if rc.WorkloadSummary == nil || rc.WorkloadSummary.RolloutRisk == nil {
		t.Fatalf("WorkloadSummary.RolloutRisk: got nil; rc=%+v", rc)
	}
	risk := rc.WorkloadSummary.RolloutRisk
	if risk.Reason != "all_replicas_unavailable_without_surge" || risk.Replicas != 3 {
		t.Errorf("identity facts: got %+v", risk)
	}
	if risk.MaxSurge != "0" || risk.MaxUnavailable != "100%" || risk.ResolvedMaxSurge != 0 || risk.ResolvedMaxUnavailable != 3 {
		t.Errorf("strategy facts: got %+v", risk)
	}
	if !strings.Contains(risk.Message, "can drop to zero available pods") || !strings.Contains(risk.Action, "maxSurge") {
		t.Errorf("guidance: got %+v", risk)
	}
}

func TestBuild_Deployment_OmitsSafeRolloutRisk(t *testing.T) {
	replicas := int32(3)
	maxSurge := intstr.FromString("25%")
	maxUnavailable := intstr.FromString("100%")
	dep := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{
		Replicas: &replicas,
		Strategy: appsv1.DeploymentStrategy{
			Type: appsv1.RollingUpdateDeploymentStrategyType,
			RollingUpdate: &appsv1.RollingUpdateDeployment{
				MaxSurge:       &maxSurge,
				MaxUnavailable: &maxUnavailable,
			},
		},
	}}

	rc := fixtureContext(context.Background(), dep, nil, Options{Tier: TierBasic})
	if rc.WorkloadSummary == nil {
		t.Fatal("WorkloadSummary: got nil")
	}
	if rc.WorkloadSummary.RolloutRisk != nil {
		t.Fatalf("RolloutRisk: got %+v, want nil", rc.WorkloadSummary.RolloutRisk)
	}
	wire, err := json.Marshal(rc)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(wire), "rolloutRisk") {
		t.Fatalf("safe deployment emitted rolloutRisk: %s", wire)
	}
}

func TestBuild_Pod_PodSummary(t *testing.T) {
	pod := readyPod("api-1", "prod", map[string]string{"app": "api"}, true)
	pod.Status.Phase = corev1.PodRunning
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{
		{
			Name:         "api",
			Ready:        false,
			RestartCount: 2,
			State: corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
			},
			LastTerminationState: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{Reason: "Error"},
			},
		},
		{
			Name:  "sidecar",
			Ready: true,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		},
	}

	rc := fixtureContext(context.Background(), pod, nil, Options{Tier: TierBasic, AccessChecker: allowAllChecker{}})
	if rc.PodSummary == nil {
		t.Fatal("PodSummary: got nil")
	}
	if rc.PodSummary.Phase != "Running" || !rc.PodSummary.Ready || rc.PodSummary.RestartCount != 2 {
		t.Errorf("PodSummary: got %+v", rc.PodSummary)
	}
	if got, want := len(rc.PodSummary.Containers), 2; got != want {
		t.Fatalf("Containers len: got %d want %d", got, want)
	}
	c := rc.PodSummary.Containers[0]
	if c.State != "waiting" || c.Reason != "CrashLoopBackOff" || c.LastTerminationReason != "Error" {
		t.Errorf("Container[0]: got %+v", c)
	}
}

func TestBuild_Service_ExposedByIngress(t *testing.T) {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{"app": "api"},
		},
	}
	topo := &topology.Topology{
		Nodes: []topology.Node{
			{ID: "service/prod/api", Kind: topology.KindService, Name: "api"},
			{ID: "ingress/prod/api-ingress", Kind: topology.KindIngress, Name: "api-ingress"},
		},
		Edges: []topology.Edge{
			{Source: "ingress/prod/api-ingress", Target: "service/prod/api", Type: topology.EdgeRoutesTo},
		},
	}
	rc := fixtureContext(context.Background(), svc, topo, Options{
		Tier:          TierBasic,
		AccessChecker: allowAllChecker{},
		ServiceBackends: mockServiceBackends{
			readyPod("api-1", "prod", map[string]string{"app": "api"}, true),
			readyPod("api-2", "prod", map[string]string{"app": "api"}, false),
			readyPod("other", "prod", map[string]string{"app": "other"}, true),
		},
	})

	if got, want := len(rc.Exposes), 1; got != want {
		t.Fatalf("Exposes len: got %d want %d", got, want)
	}
	if rc.Exposes[0].Kind != "Ingress" || rc.Exposes[0].Name != "api-ingress" {
		t.Errorf("Exposes[0]: got %+v", rc.Exposes[0])
	}
	// Service has no Uses block — make sure we don't synthesize an empty one.
	if rc.Uses != nil {
		t.Errorf("Uses should be nil for Service: got %+v", rc.Uses)
	}
	if rc.ServiceSummary == nil || rc.ServiceSummary.SelectedPods == nil {
		t.Fatalf("ServiceSummary.SelectedPods: got nil; rc=%+v", rc)
	}
	if got, want := rc.ServiceSummary.SelectedPods.Total, 2; got != want {
		t.Errorf("SelectedPods.Total: got %d want %d", got, want)
	}
	if got, want := rc.ServiceSummary.SelectedPods.Ready, 1; got != want {
		t.Errorf("SelectedPods.Ready: got %d want %d", got, want)
	}
	if got, want := rc.ServiceSummary.SelectedPods.NotReady, 1; got != want {
		t.Errorf("SelectedPods.NotReady: got %d want %d", got, want)
	}
	if len(rc.ServiceSummary.Warnings) != 0 {
		t.Errorf("ServiceSummary.Warnings: got %+v want none", rc.ServiceSummary.Warnings)
	}
}

func TestBuild_Service_NoReadyPodsWarning(t *testing.T) {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{"app": "api"},
		},
	}
	rc := fixtureContext(context.Background(), svc, nil, Options{
		Tier:          TierBasic,
		AccessChecker: allowAllChecker{},
		ServiceBackends: mockServiceBackends{
			readyPod("api-1", "prod", map[string]string{"app": "api"}, false),
		},
	})
	if rc.ServiceSummary == nil {
		t.Fatal("ServiceSummary: got nil")
	}
	if got := rc.ServiceSummary.Warnings; len(got) != 1 || got[0] != ServiceWarningNoReadyPods {
		t.Fatalf("Warnings: got %+v want [%s]", got, ServiceWarningNoReadyPods)
	}
}

func TestBuild_IngressSummary_BackendsTLSAndWarnings(t *testing.T) {
	className := "nginx"
	ing := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod"},
		Spec: networkingv1.IngressSpec{
			IngressClassName: &className,
			DefaultBackend: &networkingv1.IngressBackend{
				Service: &networkingv1.IngressServiceBackend{Name: "fallback"},
			},
			Rules: []networkingv1.IngressRule{{
				Host: "example.com",
				IngressRuleValue: networkingv1.IngressRuleValue{
					HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{
						Backend: networkingv1.IngressBackend{
							Service: &networkingv1.IngressServiceBackend{Name: "web"},
						},
					}}},
				},
			}},
			TLS: []networkingv1.IngressTLS{{SecretName: "web-tls"}},
		},
		Status: networkingv1.IngressStatus{LoadBalancer: networkingv1.IngressLoadBalancerStatus{
			Ingress: []networkingv1.IngressLoadBalancerIngress{{Hostname: "lb.example.com"}},
		}},
	}

	rc := fixtureContext(context.Background(), ing, nil, Options{Tier: TierBasic, AccessChecker: allowAllChecker{}})
	if rc.IngressSummary == nil {
		t.Fatal("IngressSummary: got nil")
	}
	if rc.IngressSummary.Class != "nginx" {
		t.Errorf("Class: got %q", rc.IngressSummary.Class)
	}
	if got, want := len(rc.IngressSummary.BackendServices), 2; got != want {
		t.Fatalf("BackendServices len: got %d want %d (%+v)", got, want, rc.IngressSummary.BackendServices)
	}
	if got, want := len(rc.IngressSummary.TLSSecrets), 1; got != want {
		t.Fatalf("TLSSecrets len: got %d want %d", got, want)
	}
	if len(rc.IngressSummary.Warnings) != 0 {
		t.Errorf("Warnings: got %+v want none", rc.IngressSummary.Warnings)
	}
}

func TestBuild_NodeSummary(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Spec: corev1.NodeSpec{
			Unschedulable: true,
			Taints: []corev1.Taint{{
				Key:    "dedicated",
				Value:  "batch",
				Effect: corev1.TaintEffectNoSchedule,
			}},
		},
		Status: corev1.NodeStatus{
			Capacity: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("4"),
				corev1.ResourceMemory: resource.MustParse("16Gi"),
				corev1.ResourcePods:   resource.MustParse("110"),
			},
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("3900m"),
				corev1.ResourceMemory: resource.MustParse("14Gi"),
			},
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: corev1.ConditionFalse},
				{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionTrue},
			},
		},
	}

	rc := fixtureContext(context.Background(), node, nil, Options{Tier: TierBasic, AccessChecker: allowAllChecker{}})
	if rc.NodeSummary == nil {
		t.Fatal("NodeSummary: got nil")
	}
	if rc.NodeSummary.ReadyStatus != "False" || !rc.NodeSummary.Unschedulable {
		t.Errorf("NodeSummary: got %+v", rc.NodeSummary)
	}
	if rc.NodeSummary.Capacity["cpu"] != "4" || rc.NodeSummary.Allocatable["memory"] != "14Gi" {
		t.Errorf("Capacity/Allocatable: got %+v / %+v", rc.NodeSummary.Capacity, rc.NodeSummary.Allocatable)
	}
	if got, want := len(rc.NodeSummary.Taints), 1; got != want {
		t.Fatalf("Taints len: got %d want %d", got, want)
	}
	if got := rc.NodeSummary.Warnings; len(got) != 3 {
		t.Errorf("Warnings: got %+v want unschedulable/not_ready/memory_pressure", got)
	}
}

func TestBuild_NodeRemovalSummary(t *testing.T) {
	now := time.Now()
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "removing", DeletionTimestamp: &metav1.Time{Time: now.Add(-time.Minute)}},
		Spec:       corev1.NodeSpec{Unschedulable: true},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionUnknown, LastTransitionTime: metav1.NewTime(now.Add(-time.Second))}}},
	}
	summary := buildNodeSummary(node)
	if summary.ReadyStatus != "Unknown" || !summary.Lifecycle.Removing || len(summary.Warnings) != 0 {
		t.Fatalf("expected removal must retain raw readiness without failure warnings: %+v", summary)
	}
	node.Status.Conditions[0].LastTransitionTime = metav1.NewTime(now.Add(-5 * time.Minute))
	summary = buildNodeSummary(node)
	if !summary.Lifecycle.ReadinessFailed || len(summary.Warnings) != 1 || summary.Warnings[0] != NodeWarningNotReady {
		t.Fatalf("preexisting failure must remain visible: %+v", summary)
	}
	node.Status.Conditions[0].LastTransitionTime = metav1.NewTime(now.Add(-time.Second))
	node.Status.Conditions = append(node.Status.Conditions, corev1.NodeCondition{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionTrue})
	summary = buildNodeSummary(node)
	if len(summary.Warnings) != 1 || summary.Warnings[0] != NodeWarningMemoryPressure {
		t.Fatalf("removal must not suppress pressure warnings: %+v", summary)
	}
}

func TestBuild_PVCSummary(t *testing.T) {
	storageClass := "standard"
	volumeMode := corev1.PersistentVolumeFilesystem
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "data",
			Namespace: "prod",
			Annotations: map[string]string{
				"volume.kubernetes.io/storage-provisioner": "pd.csi.storage.gke.io",
				"volume.kubernetes.io/selected-node":       "node-1",
				"pv.kubernetes.io/bind-completed":          "yes",
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			StorageClassName: &storageClass,
			VolumeName:       "pv-data",
			VolumeMode:       &volumeMode,
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")},
			},
		},
		Status: corev1.PersistentVolumeClaimStatus{
			Phase:    corev1.ClaimPending,
			Capacity: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("8Gi")},
		},
	}

	rc := fixtureContext(context.Background(), pvc, nil, Options{Tier: TierBasic, AccessChecker: allowAllChecker{}})
	if rc.PVCSummary == nil {
		t.Fatal("PVCSummary: got nil")
	}
	if rc.PVCSummary.Phase != "Pending" || rc.PVCSummary.RequestedStorage != "10Gi" || rc.PVCSummary.CapacityStorage != "8Gi" {
		t.Errorf("PVCSummary: got %+v", rc.PVCSummary)
	}
	if got := rc.PVCSummary.Warnings; len(got) != 1 || got[0] != PVCWarningPending {
		t.Errorf("Warnings: got %+v", got)
	}
}

func TestBuild_JobAndCronJobSummary(t *testing.T) {
	completions := int32(5)
	parallelism := int32(2)
	backoff := int32(3)
	perIndex := int32(1)
	suspend := true
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "migrate", Namespace: "prod"},
		Spec: batchv1.JobSpec{
			Completions:  &completions,
			Parallelism:  &parallelism,
			BackoffLimit: &backoff,
			Suspend:      &suspend,

			BackoffLimitPerIndex: &perIndex,
		},
		Status: batchv1.JobStatus{Active: 1, Succeeded: 2, Failed: 1},
	}
	rc := fixtureContext(context.Background(), job, nil, Options{Tier: TierBasic, AccessChecker: allowAllChecker{}})
	if rc.JobSummary == nil {
		t.Fatal("JobSummary: got nil")
	}
	if rc.JobSummary.Completions != 5 || rc.JobSummary.Parallelism != 2 || rc.JobSummary.BackoffLimit == nil || *rc.JobSummary.BackoffLimit != 3 || rc.JobSummary.BackoffLimitPerIndex == nil || *rc.JobSummary.BackoffLimitPerIndex != 1 || !rc.JobSummary.Suspended {
		t.Errorf("JobSummary: got %+v", rc.JobSummary)
	}

	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "prod"},
		Spec:       batchv1.CronJobSpec{Schedule: "0 0 * * *", Suspend: &suspend},
		Status: batchv1.CronJobStatus{
			Active: []corev1.ObjectReference{{
				APIVersion: "batch/v1",
				Kind:       "Job",
				Name:       "nightly-1",
			}},
		},
	}
	rc = fixtureContext(context.Background(), cj, nil, Options{Tier: TierBasic, AccessChecker: allowAllChecker{}})
	if rc.CronJobSummary == nil {
		t.Fatal("CronJobSummary: got nil")
	}
	if rc.CronJobSummary.Schedule != "0 0 * * *" || !rc.CronJobSummary.Suspended {
		t.Errorf("CronJobSummary: got %+v", rc.CronJobSummary)
	}
	if got, want := len(rc.CronJobSummary.ActiveJobs), 1; got != want {
		t.Fatalf("ActiveJobs len: got %d want %d", got, want)
	}
}

func TestBuild_NetworkPolicy_OutgoingEdgeNotSurfaced(t *testing.T) {
	// NetworkPolicy on the "policy side" emits an outgoing EdgeProtects to
	// the workload it selects. The topology relationships projection does
	// NOT surface that direction (see relationships.go's intentional skip).
	// Build inherits this — the NP should have nothing in SelectedBy.
	np := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "default-deny", Namespace: "prod"},
	}
	topo := &topology.Topology{
		Nodes: []topology.Node{
			{ID: "networkpolicy/prod/default-deny", Kind: topology.KindNetworkPolicy, Name: "default-deny"},
			{ID: "deployment/prod/web", Kind: topology.KindDeployment, Name: "web"},
		},
		Edges: []topology.Edge{
			{Source: "networkpolicy/prod/default-deny", Target: "deployment/prod/web", Type: topology.EdgeProtects},
		},
	}
	rc := fixtureContext(context.Background(), np, topo, Options{
		Tier:          TierBasic,
		AccessChecker: allowAllChecker{},
	})
	if rc == nil {
		t.Fatal("Build returned nil")
	}
	if len(rc.SelectedBy) != 0 {
		t.Errorf("SelectedBy: expected empty (outgoing EdgeProtects not surfaced), got %+v", rc.SelectedBy)
	}
}

func TestBuild_ConfigMap_OwnerOnly(t *testing.T) {
	// A ConfigMap owned by a Deployment via EdgeManages — owner-chain
	// ManagedBy is sourced from topology.SynthesizeManagedBy walking the
	// owner graph (T23 canonical projection). No Pod spec, no GitOps
	// labels — just the topology owner edge.
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web-config",
			Namespace: "prod",
			OwnerReferences: []metav1.OwnerReference{
				{Kind: "Deployment", APIVersion: "apps/v1", Name: "web", Controller: ptrBool(true)},
			},
		},
	}
	topo := &topology.Topology{
		Nodes: []topology.Node{
			{ID: "configmap/prod/web-config", Kind: topology.KindConfigMap, Name: "web-config"},
			{ID: "deployment/prod/web", Kind: topology.KindDeployment, Name: "web"},
		},
		Edges: []topology.Edge{
			{Source: "deployment/prod/web", Target: "configmap/prod/web-config", Type: topology.EdgeManages},
		},
	}
	rc := fixtureContext(context.Background(), cm, topo, Options{
		Tier:          TierBasic,
		AccessChecker: allowAllChecker{},
	})
	if len(rc.ManagedBy) != 0 {
		t.Fatalf("graph without ownership produced managedBy: %+v", rc.ManagedBy)
	}

}

// A Secret the Pod's own spec names is listed by name and marked denied when
// the caller may not read Secrets there; the list is complete, so the field
// isn't marked withheld.
func TestBuild_RBACDeniedDeclaredSecretIsNamed(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "prod"},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{{
				Name: "creds",
				VolumeSource: corev1.VolumeSource{
					Secret: &corev1.SecretVolumeSource{SecretName: "web-creds"},
				},
			}},
		},
	}
	rc := fixtureContext(context.Background(), pod, nil, Options{
		Tier:          TierBasic,
		AccessChecker: denyChecker{group: "", kind: "Secret", namespace: "prod"},
	})
	if rc.Uses == nil || len(rc.Uses.Secrets) != 1 || rc.Uses.Secrets[0].Name != "web-creds" || rc.Uses.Secrets[0].State != topology.ResourceStateDenied {
		t.Errorf("denied Secret should be named and marked denied; got %+v", rc.Uses)
	}
	if marksField(rc.Omitted, "uses.secrets") {
		t.Errorf("a complete list was marked: %+v", rc.Omitted)
	}
}

func TestBuild_RBACDenied_AppReferences(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "frontend", Namespace: "prod"},
	}
	rc := fixtureContext(context.Background(), dep, nil, Options{
		Tier:          TierBasic,
		AccessChecker: denyChecker{group: "", kind: "Service", namespace: "shared"},
		AppReferences: &AppReferences{ServiceEnv: []ServiceEnvReference{{
			Status: "port_mismatch",
			Service: ContextRef{
				Kind:      "Service",
				Namespace: "shared",
				Name:      "product-catalog",
			},
			ReferencedPort: 8082,
			ServicePorts:   []string{"8080"},
		}}},
	})
	if rc.AppReferences != nil {
		t.Fatalf("AppReferences should be omitted after Service RBAC deny; got %+v", rc.AppReferences)
	}
	gotOmitted := false
	for _, o := range rc.Omitted {
		if o.Field == "appReferences.serviceEnv" && o.Reason == OmittedRBACDenied {
			gotOmitted = true
			break
		}
	}
	if !gotOmitted {
		t.Fatalf("expected omitted [appReferences.serviceEnv, rbac_denied]; got %+v", rc.Omitted)
	}
}

func TestBuild_RBACDenied_ServiceReferencePreservesDuplicateEnv(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "frontend", Namespace: "prod"},
	}
	rc := fixtureContext(context.Background(), dep, nil, Options{
		Tier:          TierBasic,
		AccessChecker: denyChecker{group: "", kind: "Service", namespace: "shared"},
		AppReferences: &AppReferences{
			ServiceEnv: []ServiceEnvReference{{
				Status:  "port_mismatch",
				Service: ContextRef{Kind: "Service", Namespace: "shared", Name: "product-catalog"},
			}},
			DuplicateEnv: []DuplicateEnvVarReference{{
				Container:         "app",
				Env:               "PRODUCT_CATALOG_URL",
				Count:             2,
				LastDeclaredValue: "http://localhost:8080",
			}},
		},
	})
	if rc.AppReferences == nil || len(rc.AppReferences.DuplicateEnv) != 1 {
		t.Fatalf("duplicate env facts should survive Service RBAC deny; got %+v", rc.AppReferences)
	}
	if len(rc.AppReferences.ServiceEnv) != 0 {
		t.Fatalf("Service env references should be removed after deny; got %+v", rc.AppReferences.ServiceEnv)
	}
	gotOmitted := false
	for _, o := range rc.Omitted {
		if o.Field == "appReferences.serviceEnv" && o.Reason == OmittedRBACDenied {
			gotOmitted = true
			break
		}
	}
	if !gotOmitted {
		t.Fatalf("expected omitted [appReferences.serviceEnv, rbac_denied]; got %+v", rc.Omitted)
	}
}

func TestBuild_RBACDenied_HistoryAppReferences(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "catalog", Namespace: "prod"}}
	t.Run("removed Service", func(t *testing.T) {
		rc := fixtureContext(context.Background(), pod, nil, Options{
			Tier:          TierBasic,
			AccessChecker: denyChecker{kind: "Service", namespace: "shared"},
			AppReferences: &AppReferences{RemovedServiceEnv: []RemovedServiceEnvReference{{
				Service: ContextRef{Kind: "Service", Namespace: "shared", Name: "cart"},
			}}},
		})
		if rc.AppReferences != nil {
			t.Fatalf("denied removed-Service fact should be omitted: %+v", rc.AppReferences)
		}
		if !hasOmitted(rc.Omitted, "appReferences.removedServiceEnv") {
			t.Fatalf("missing removed-Service omission marker: %+v", rc.Omitted)
		}
	})
	t.Run("stale Secret", func(t *testing.T) {
		rc := fixtureContext(context.Background(), pod, nil, Options{
			Tier:          TierBasic,
			AccessChecker: denyChecker{kind: "Secret", namespace: "prod"},
			AppReferences: &AppReferences{StaleSecretEnv: []StaleSecretEnvReference{{
				Secret: ContextRef{Kind: "Secret", Namespace: "prod", Name: "db-conn"},
			}}},
		})
		if rc.AppReferences != nil {
			t.Fatalf("denied stale-Secret fact should be omitted: %+v", rc.AppReferences)
		}
		if !hasOmitted(rc.Omitted, "appReferences.staleSecretEnv") {
			t.Fatalf("missing stale-Secret omission marker: %+v", rc.Omitted)
		}
	})
}

// marksField reports whether items mark field for any reason.
func marksField(items []OmittedField, field string) bool {
	return slices.ContainsFunc(items, func(item OmittedField) bool { return item.Field == field })
}

func hasOmitted(items []OmittedField, field string) bool {
	for _, item := range items {
		if item.Field == field && item.Reason == OmittedRBACDenied {
			return true
		}
	}
	return false
}

func TestBuild_NilObj(t *testing.T) {
	if rc := fixtureContext(context.Background(), nil, nil, Options{}); rc != nil {
		t.Errorf("fixtureContext(nil) = %+v, want nil", rc)
	}
}

func TestBuild_HPA_Identity(t *testing.T) {
	hpa := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Name: "web-hpa", Namespace: "prod", Generation: 1},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: "web"},
			MaxReplicas:    10,
		},
		Status: autoscalingv2.HorizontalPodAutoscalerStatus{
			ObservedGeneration: ptrInt64(1),
			CurrentReplicas:    10,
			DesiredReplicas:    10,
			Conditions: []autoscalingv2.HorizontalPodAutoscalerCondition{
				{Type: autoscalingv2.ScalingLimited, Status: corev1.ConditionTrue, Reason: "TooManyReplicas", Message: "the desired replica count is more than the maximum replica count"},
			},
		},
	}
	rc := fixtureContext(context.Background(), hpa, nil, Options{Tier: TierBasic, AccessChecker: allowAllChecker{}})
	if rc == nil {
		t.Fatal("Build returned nil for HPA")
	}
	if rc.Tier != TierBasic {
		t.Errorf("Tier: got %q want %q", rc.Tier, TierBasic)
	}
	if rc.HPASummary == nil {
		t.Fatal("Build returned no HPA summary")
	}
	if rc.HPASummary.State != "limited_max" {
		t.Fatalf("HPA state = %q, want limited_max", rc.HPASummary.State)
	}
	if rc.HPASummary.Target == nil || rc.HPASummary.Target.Kind != "Deployment" || rc.HPASummary.Target.Group != "apps" {
		t.Fatalf("target = %+v", rc.HPASummary.Target)
	}
}

func TestBuild_PolicyReports_BasicTierCountsOnly(t *testing.T) {
	// Basic tier emits counts only (fail/warn/pass). Top[] is reserved
	// for diagnostic tier — keeps the basic-tier wire footprint minimal.
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "prod"}}
	reports := mockPolicyReports{
		"Pod/prod/p": {
			{Policy: "require-labels", Rule: "check-app", Result: "fail", Message: "missing label"},
			{Policy: "require-labels", Rule: "check-env", Result: "warn"},
			{Policy: "no-host-network", Rule: "main", Result: "pass"},
		},
	}
	rc := fixtureContext(context.Background(), pod, nil, Options{
		Tier:          TierBasic,
		AccessChecker: allowAllChecker{},
		PolicyReports: reports,
	})
	if rc.PolicySummary == nil || rc.PolicySummary.Kyverno == nil {
		t.Fatalf("PolicySummary.Kyverno: got nil; rc=%+v", rc)
	}
	k := rc.PolicySummary.Kyverno
	if k.Fail != 1 || k.Warn != 1 || k.Pass != 1 {
		t.Errorf("Kyverno counts: got fail=%d warn=%d pass=%d", k.Fail, k.Warn, k.Pass)
	}
	if len(k.Top) != 0 {
		t.Errorf("basic tier must NOT emit Top[]; got %d entries: %+v", len(k.Top), k.Top)
	}
}

func TestBuild_PolicyReports_DiagnosticTierIncludesTop(t *testing.T) {
	// Diagnostic tier adds the Top[] findings (capped at 3, ordered
	// fail > warn > error > pass). Used by the deep agent investigation
	// path — basic tier is for everyday triage.
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "prod"}}
	reports := mockPolicyReports{
		"Pod/prod/p": {
			{Policy: "require-labels", Rule: "check-app", Result: "fail", Message: "missing label"},
			{Policy: "require-labels", Rule: "check-env", Result: "warn"},
			{Policy: "no-host-network", Rule: "main", Result: "pass"},
		},
	}
	rc := fixtureContext(context.Background(), pod, nil, Options{
		Tier:          TierDiagnostic,
		AccessChecker: allowAllChecker{},
		PolicyReports: reports,
	})
	if rc.PolicySummary == nil || rc.PolicySummary.Kyverno == nil {
		t.Fatalf("PolicySummary.Kyverno: got nil; rc=%+v", rc)
	}
	k := rc.PolicySummary.Kyverno
	if k.Fail != 1 || k.Warn != 1 || k.Pass != 1 {
		t.Errorf("Kyverno counts: got fail=%d warn=%d pass=%d", k.Fail, k.Warn, k.Pass)
	}
	if len(k.Top) == 0 {
		t.Fatal("diagnostic tier must emit Top[] findings")
	}
	if k.Top[0].Result != "fail" {
		t.Errorf("Top[0] should be the failing finding; got %+v", k.Top)
	}
}

func TestBuild_PDB_OutputJSONShape(t *testing.T) {
	// Pin the wire shape one full populated Build produces, so a future
	// reorder of fields (or accidental omitempty change) is caught.
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "p", Namespace: "prod",
			OwnerReferences: []metav1.OwnerReference{
				{Kind: "ReplicaSet", APIVersion: "apps/v1", Name: "rs", Controller: ptrBool(true)},
			},
		},
		Spec: corev1.PodSpec{NodeName: "n1"},
	}
	// Topology with the owner edge so SynthesizeManagedBy can walk the
	// chain and emit a ReplicaSet ManagedBy ref for wire-shape coverage.
	topo := &topology.Topology{
		Nodes: []topology.Node{
			{ID: "pod/prod/p", Kind: topology.KindPod, Name: "p"},
			{ID: "replicaset/prod/rs", Kind: topology.KindReplicaSet, Name: "rs"},
		},
		Edges: []topology.Edge{
			{Source: "replicaset/prod/rs", Target: "pod/prod/p", Type: topology.EdgeManages},
		},
	}
	rc := fixtureContext(context.Background(), pod, topo, Options{
		Tier:          TierBasic,
		AccessChecker: allowAllChecker{},
	})
	b, err := json.MarshalIndent(rc, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// Spot-check: tier basic, owner ref managedBy, runsOn node.
	want := `"owner"`
	if !contains(string(b), want) {
		t.Errorf("JSON missing %s\n%s", want, b)
	}
	if !contains(string(b), `"tier": "basic"`) {
		t.Errorf("JSON missing tier=basic\n%s", b)
	}
	if !contains(string(b), `"runsOn"`) {
		t.Errorf("JSON missing runsOn\n%s", b)
	}
}

func TestBuild_Unstructured_StatusSummary(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "example.com/v1",
		"kind":       "Widget",
		"metadata": map[string]interface{}{
			"name":      "w1",
			"namespace": "prod",
		},
		"status": map[string]interface{}{
			"phase": "Reconciling",
			"conditions": []interface{}{
				map[string]interface{}{
					"type":               "Ready",
					"status":             "False",
					"reason":             "DependencyMissing",
					"message":            "waiting for dependency",
					"observedGeneration": int64(7),
					"lastTransitionTime": "2026-05-21T10:00:00Z",
				},
			},
		},
	}}

	rc := fixtureContext(context.Background(), obj, nil, Options{Tier: TierBasic, AccessChecker: allowAllChecker{}})
	if rc.StatusSummary == nil {
		t.Fatal("StatusSummary: got nil")
	}
	if rc.StatusSummary.Phase != "Reconciling" {
		t.Errorf("Phase: got %q", rc.StatusSummary.Phase)
	}
	if got, want := len(rc.StatusSummary.Conditions), 1; got != want {
		t.Fatalf("Conditions len: got %d want %d", got, want)
	}
	cond := rc.StatusSummary.Conditions[0]
	if cond.Type != "Ready" || cond.Status != "False" || cond.Reason != "DependencyMissing" || cond.ObservedGeneration != 7 {
		t.Errorf("Condition: got %+v", cond)
	}
}

func TestBuild_StatusConditionsTruncation(t *testing.T) {
	for _, tc := range []struct {
		name          string
		count         int
		invalidPrefix bool
		wantCount     int
		truncated     bool
	}{
		{"below cap", 11, false, 11, false},
		{"at cap", 12, false, 12, false},
		{"over cap", 13, false, 12, true},
		{"cap precedes filtering", 13, true, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conditions := make([]any, tc.count)
			for i := range conditions {
				conditions[i] = map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(i + 1)}
				if tc.invalidPrefix && i < 12 {
					conditions[i] = map[string]any{}
				}
			}
			obj := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"conditions": conditions}}}
			rc := fixtureContext(context.Background(), obj, nil, Options{Tier: TierBasic})
			got := rc.StatusSummary
			if got == nil || len(got.Conditions) != tc.wantCount || got.ConditionsTruncated != tc.truncated {
				t.Fatalf("summary = %+v", got)
			}
			for i, condition := range got.Conditions {
				if condition.ObservedGeneration != int64(i+1) {
					t.Fatal("source order changed")
				}
			}
			wire, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(wire), `"conditionsTruncated"`) != tc.truncated {
				t.Fatalf("truncation marker presence: %s", wire)
			}
		})
	}
}

func TestBuild_ConfigMapReferencedBy(t *testing.T) {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "app-config", Namespace: "prod"},
		Data:       map[string]string{"config.yaml": "enabled: true"},
	}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Volumes: []corev1.Volume{{
						Name: "config",
						VolumeSource: corev1.VolumeSource{
							ConfigMap: &corev1.ConfigMapVolumeSource{
								LocalObjectReference: corev1.LocalObjectReference{Name: "app-config"},
							},
						},
					}},
					Containers: []corev1.Container{{
						Name: "api",
						EnvFrom: []corev1.EnvFromSource{{
							ConfigMapRef: &corev1.ConfigMapEnvSource{
								LocalObjectReference: corev1.LocalObjectReference{Name: "app-config"},
							},
						}},
					}},
				},
			},
		},
	}
	other := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "prod"},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name: "other",
						EnvFrom: []corev1.EnvFromSource{{
							ConfigMapRef: &corev1.ConfigMapEnvSource{
								LocalObjectReference: corev1.LocalObjectReference{Name: "other-config"},
							},
						}},
					}},
				},
			},
		},
	}

	rc := fixtureContext(context.Background(), cm, nil, Options{
		Tier:          TierBasic,
		AccessChecker: allowAllChecker{},
		Provider:      mockResourceProvider{deploys: []*appsv1.Deployment{other, dep}},
	})
	if rc.ReferencedBy == nil {
		t.Fatal("ReferencedBy: got nil")
	}
	if got, want := rc.ReferencedBy.Total, 1; got != want {
		t.Fatalf("ReferencedBy.Total: got %d want %d", got, want)
	}
	if got, want := len(rc.ReferencedBy.Items), 1; got != want {
		t.Fatalf("ReferencedBy.Items len: got %d want %d", got, want)
	}
	ref := rc.ReferencedBy.Items[0]
	if ref.Kind != "Deployment" || ref.Group != "apps" || ref.Namespace != "prod" || ref.Name != "api" {
		t.Fatalf("ReferencedBy item: got %+v", ref)
	}
	wantPaths := []string{
		"spec.template.spec.containers[].envFrom[].configMapRef.name",
		"spec.template.spec.volumes[].configMap.name",
	}
	if got := ref.Paths; !stringSlicesEqual(got, wantPaths) {
		t.Fatalf("ReferencedBy paths: got %+v want %+v", got, wantPaths)
	}
}

func TestBuild_SecretReferencedByCapsIncludingOwnedPods(t *testing.T) {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "db-creds", Namespace: "prod"}}
	deploys := make([]*appsv1.Deployment, 0, maxReferencedByItems+1)
	for i := 0; i < maxReferencedByItems+1; i++ {
		deploys = append(deploys, &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "api-" + string(rune('a'+i)), Namespace: "prod"},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name: "api",
							Env: []corev1.EnvVar{{
								Name: "PASSWORD",
								ValueFrom: &corev1.EnvVarSource{
									SecretKeyRef: &corev1.SecretKeySelector{
										LocalObjectReference: corev1.LocalObjectReference{Name: "db-creds"},
										Key:                  "password",
									},
								},
							}},
						}},
					},
				},
			},
		})
	}
	ownedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "api-owned",
			Namespace:       "prod",
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "api-rs", Controller: ptrBool(true)}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "api",
				EnvFrom: []corev1.EnvFromSource{{
					SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "db-creds"}},
				}},
			}},
		},
	}

	rc := fixtureContext(context.Background(), secret, nil, Options{
		Tier:          TierBasic,
		AccessChecker: allowAllChecker{},
		Provider:      mockResourceProvider{deploys: deploys, pods: []*corev1.Pod{ownedPod}},
	})
	if rc.ReferencedBy == nil {
		t.Fatal("ReferencedBy: got nil")
	}
	if got, want := rc.ReferencedBy.Total, maxReferencedByItems+2; got != want {
		t.Fatalf("ReferencedBy.Total: got %d want %d", got, want)
	}
	if got, want := len(rc.ReferencedBy.Items), maxReferencedByItems; got != want {
		t.Fatalf("ReferencedBy.Items len: got %d want %d", got, want)
	}
	if !rc.ReferencedBy.Truncated {
		t.Fatal("ReferencedBy.Truncated: got false want true")
	}
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func ptrBool(b bool) *bool { return &b }

func ptrInt64(v int64) *int64 { return &v }

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func readyPod(name, namespace string, podLabels map[string]string, ready bool) *corev1.Pod {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    podLabels,
		},
		Status: corev1.PodStatus{
			Conditions: []corev1.PodCondition{{
				Type:   corev1.PodReady,
				Status: status,
			}},
		},
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && indexOf(s, sub) >= 0
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// Compile-time pin: keep PDB and Networking imports referenced for future tests.
var (
	_ = policyv1.PodDisruptionBudget{}
)

func TestBuild_ContainerCompletionSplit_GatedByAccess(t *testing.T) {
	cj := &batchv1.CronJob{
		TypeMeta:   metav1.TypeMeta{Kind: "CronJob", APIVersion: "batch/v1"},
		ObjectMeta: metav1.ObjectMeta{Name: "audit-log-archiver", Namespace: "prod"},
		Spec:       batchv1.CronJobSpec{Schedule: "* * * * *"},
	}
	obs := &ContainerCompletionSplit{
		Pod: "audit-log-archiver-1-pod", Job: "audit-log-archiver-1",
		ExitedContainer: "archiver", RunningContainers: []string{"fluent-bit-sidecar"},
	}

	t.Run("attached when Pod and Job are readable", func(t *testing.T) {
		rc := fixtureContext(context.Background(), cj, nil, Options{
			Tier: TierBasic, AccessChecker: allowAllChecker{}, ContainerCompletionSplit: obs,
		})
		if rc.CronJobSummary == nil || rc.CronJobSummary.ContainerCompletionSplit == nil {
			t.Fatalf("want ContainerCompletionSplit attached, got %+v", rc.CronJobSummary)
		}
	})

	for _, denied := range []denyChecker{
		{group: "", kind: "Pod", namespace: "prod"},
		{group: "batch", kind: "Job", namespace: "prod"},
	} {
		t.Run("omitted when "+denied.kind+" read is denied", func(t *testing.T) {
			rc := fixtureContext(context.Background(), cj, nil, Options{
				Tier: TierBasic, AccessChecker: denied, ContainerCompletionSplit: obs,
			})
			if rc.CronJobSummary != nil && rc.CronJobSummary.ContainerCompletionSplit != nil {
				t.Fatalf("want ContainerCompletionSplit omitted when %s read denied", denied.kind)
			}
			found := false
			for _, o := range rc.Omitted {
				if o.Field == "cronJobSummary.containerCompletionSplit" && o.Reason == OmittedRBACDenied {
					found = true
				}
			}
			if !found {
				t.Errorf("want omitted [cronJobSummary.containerCompletionSplit, rbac_denied]; got %+v", rc.Omitted)
			}
		})
	}

	job := &batchv1.Job{
		TypeMeta:   metav1.TypeMeta{Kind: "Job", APIVersion: "batch/v1"},
		ObjectMeta: metav1.ObjectMeta{Name: "audit-log-archiver-1", Namespace: "prod"},
	}
	t.Run("attached to Job summary", func(t *testing.T) {
		rc := fixtureContext(context.Background(), job, nil, Options{
			Tier: TierBasic, AccessChecker: allowAllChecker{}, ContainerCompletionSplit: obs,
		})
		if rc.JobSummary == nil || rc.JobSummary.ContainerCompletionSplit == nil {
			t.Fatalf("want ContainerCompletionSplit attached, got %+v", rc.JobSummary)
		}
	})

	for _, denied := range []denyChecker{
		{group: "", kind: "Pod", namespace: "prod"},
		{group: "batch", kind: "Job", namespace: "prod"},
	} {
		t.Run("Job summary omitted when "+denied.kind+" read is denied", func(t *testing.T) {
			rc := fixtureContext(context.Background(), job, nil, Options{
				Tier: TierBasic, AccessChecker: denied, ContainerCompletionSplit: obs,
			})
			if rc.JobSummary != nil && rc.JobSummary.ContainerCompletionSplit != nil {
				t.Fatalf("want ContainerCompletionSplit omitted when %s read denied", denied.kind)
			}
			found := false
			for _, o := range rc.Omitted {
				if o.Field == "jobSummary.containerCompletionSplit" && o.Reason == OmittedRBACDenied {
					found = true
				}
			}
			if !found {
				t.Errorf("want omitted [jobSummary.containerCompletionSplit, rbac_denied]; got %+v", rc.Omitted)
			}
		})
	}

	t.Run("unrelated kind is not gated", func(t *testing.T) {
		tracker := newOmittedTracker()
		deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "prod"}}
		if got := gateContainerCompletionSplit(context.Background(), allowAllChecker{}, deployment, obs, "unused", tracker); got != nil {
			t.Fatalf("want nil for Deployment, got %+v", got)
		}
	})
}

func TestBuild_SchedulingSummaryGatesEveryRelatedReference(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kueue.x-k8s.io/v1beta2",
		"kind":       "Workload",
		"metadata": map[string]any{
			"name":      "trainer",
			"namespace": "prod",
		},
	}}
	active := true
	count := int64(2)
	summary := &SchedulingSummary{Observations: []SchedulingObservation{{
		Source:   SchedulingSourceKueue,
		Domain:   SchedulingDomainAdmission,
		Subject:  ContextRef{Kind: "Workload", Group: "kueue.x-k8s.io", Namespace: "prod", Name: "trainer"},
		Decision: SchedulingDecisionUnsatisfied,
		PrimaryCondition: &ConditionSummary{
			Type: "Admitted", Status: "False", Reason: "UnsatisfiedAdmissionChecks",
		},
		Queues: []SchedulingQueue{
			{Name: "gpu", Roles: []SchedulingQueueRole{SchedulingQueueSubmission}, Ref: &ContextRef{Kind: "LocalQueue", Group: "kueue.x-k8s.io", Namespace: "prod", Name: "gpu"}},
			{Name: "gpu-team", Roles: []SchedulingQueueRole{SchedulingQueueEntitlement}, Ref: &ContextRef{Kind: "ClusterQueue", Group: "kueue.x-k8s.io", Name: "gpu-team"}},
		},
		Gates: []SchedulingGate{{
			Kind:        SchedulingGateAdmissionCheck,
			Name:        "capacity",
			Ref:         &ContextRef{Kind: "AdmissionCheck", Group: "kueue.x-k8s.io", Name: "capacity"},
			NativeState: "Rejected", Decision: SchedulingDecisionUnsatisfied,
		}},
		Disruptions: []ConditionSummary{{Type: "Evicted", Status: "True", Reason: "Preempted"}},
		Kueue: &KueueScheduling{
			Phase: KueuePhaseQuotaReserved, Active: &active,
			PodSetAssignments: []KueuePodSetAssignment{{
				Name: "workers", Count: &count,
				Resources: []KueueResourceAssignment{{
					Name:      "nvidia.com/gpu",
					Flavor:    "a10",
					FlavorRef: &ContextRef{Kind: "ResourceFlavor", Group: "kueue.x-k8s.io", Name: "a10"},
					Usage:     "2",
				}},
			}},
			ConcurrentAdmission: &KueueConcurrentAdmission{ParentName: "parent", ParentRef: &ContextRef{
				Kind: "Workload", Group: "kueue.x-k8s.io", Namespace: "control", Name: "parent",
			}},
		},
	}}}

	tests := []struct {
		name           string
		denied         denyChecker
		field          string
		assertFiltered func(SchedulingObservation) bool
	}{
		{
			name: "LocalQueue", denied: denyChecker{group: "kueue.x-k8s.io", kind: "LocalQueue", namespace: "prod"},
			field: "scheduling.observations.queues.ref", assertFiltered: func(got SchedulingObservation) bool {
				return len(got.Queues) == 2 && got.Queues[0].Name == "gpu" && got.Queues[0].Ref == nil &&
					len(got.Queues[0].Roles) == 1 && got.Queues[0].Roles[0] == SchedulingQueueSubmission &&
					got.Queues[1].Ref != nil
			},
		},
		{
			name: "ClusterQueue", denied: denyChecker{group: "kueue.x-k8s.io", kind: "ClusterQueue"},
			field: "scheduling.observations.queues.ref", assertFiltered: func(got SchedulingObservation) bool {
				return len(got.Queues) == 2 && got.Queues[0].Ref != nil && got.Queues[1].Name == "gpu-team" &&
					got.Queues[1].Ref == nil && len(got.Queues[1].Roles) == 1 &&
					got.Queues[1].Roles[0] == SchedulingQueueEntitlement
			},
		},
		{
			name: "Parent Workload", denied: denyChecker{group: "kueue.x-k8s.io", kind: "Workload", namespace: "control"},
			field: "scheduling.observations.kueue.concurrentAdmission.parentRef", assertFiltered: func(got SchedulingObservation) bool {
				return got.Kueue != nil && got.Kueue.ConcurrentAdmission != nil &&
					got.Kueue.ConcurrentAdmission.ParentName == "parent" && got.Kueue.ConcurrentAdmission.ParentRef == nil
			},
		},
		{
			name: "AdmissionCheck", denied: denyChecker{group: "kueue.x-k8s.io", kind: "AdmissionCheck"},
			field: "scheduling.observations.gates.ref", assertFiltered: func(got SchedulingObservation) bool {
				return len(got.Gates) == 1 && got.Gates[0].Name == "capacity" && got.Gates[0].Ref == nil &&
					got.Gates[0].NativeState == "Rejected"
			},
		},
		{
			name: "ResourceFlavor", denied: denyChecker{group: "kueue.x-k8s.io", kind: "ResourceFlavor"},
			field: "scheduling.observations.kueue.podSetAssignments.resources.flavorRef", assertFiltered: func(got SchedulingObservation) bool {
				if got.Kueue == nil || len(got.Kueue.PodSetAssignments) != 1 || len(got.Kueue.PodSetAssignments[0].Resources) != 1 {
					return false
				}
				resource := got.Kueue.PodSetAssignments[0].Resources[0]
				return resource.Flavor == "a10" && resource.FlavorRef == nil &&
					resource.Name == "nvidia.com/gpu" && resource.Usage == "2"
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rc := fixtureContext(context.Background(), obj, nil, Options{
				Tier: TierBasic, AccessChecker: test.denied, Scheduling: summary,
			})
			if rc.Scheduling == nil || len(rc.Scheduling.Observations) != 1 {
				t.Fatalf("missing scheduling observation: %+v", rc.Scheduling)
			}
			got := rc.Scheduling.Observations[0]
			if !test.assertFiltered(got) {
				t.Fatalf("denied reference remained visible: %+v", rc.Scheduling)
			}
			if got.Source != SchedulingSourceKueue || got.Domain != SchedulingDomainAdmission ||
				got.Subject != summary.Observations[0].Subject || got.Decision != SchedulingDecisionUnsatisfied ||
				got.Kueue == nil || got.Kueue.Phase != KueuePhaseQuotaReserved {
				t.Fatalf("RBAC filtering changed scheduling facts: %+v", got)
			}
			if !hasOmitted(rc.Omitted, test.field) {
				t.Fatalf("missing omitted marker %q: %+v", test.field, rc.Omitted)
			}
		})
	}

	input := summary.Observations[0]
	if len(input.Queues) != 2 || input.Queues[0].Ref == nil || len(input.Gates) != 1 || input.Gates[0].Ref == nil ||
		input.Kueue.ConcurrentAdmission == nil || input.Kueue.ConcurrentAdmission.ParentRef == nil ||
		input.Kueue.PodSetAssignments[0].Resources[0].FlavorRef == nil {
		t.Fatalf("Build mutated caller-owned scheduling summary: %+v", summary)
	}
}

func TestBuild_SchedulingSummaryDropsUnreadableObservationSubject(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata":   map[string]any{"name": "trainer-pod", "namespace": "prod"},
	}}
	summary := &SchedulingSummary{Observations: []SchedulingObservation{{
		Source:   SchedulingSourceKueue,
		Domain:   SchedulingDomainAdmission,
		Subject:  ContextRef{Kind: "Workload", Group: "kueue.x-k8s.io", Namespace: "prod", Name: "trainer"},
		Decision: SchedulingDecisionUnsatisfied,
		Queues: []SchedulingQueue{{
			Name:  "gpu",
			Roles: []SchedulingQueueRole{SchedulingQueueSubmission},
		}},
	}}}

	rc := fixtureContext(context.Background(), obj, nil, Options{
		Tier:          TierBasic,
		AccessChecker: denyChecker{group: "kueue.x-k8s.io", kind: "Workload", namespace: "prod"},
		Scheduling:    summary,
	})
	if rc.Scheduling != nil {
		t.Fatalf("want scheduling omitted when its only subject is unreadable, got %+v", rc.Scheduling)
	}
	if !hasOmitted(rc.Omitted, "scheduling.observations.subject") {
		t.Fatalf("missing subject omission marker: %+v", rc.Omitted)
	}
	if len(summary.Observations) != 1 || summary.Observations[0].Subject.Name != "trainer" {
		t.Fatalf("Build mutated caller-owned scheduling summary: %+v", summary)
	}
}

func TestBuild_EmptySchedulingSummaryIsOmitted(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata":   map[string]any{"name": "trainer-pod", "namespace": "prod"},
	}}
	rc := fixtureContext(context.Background(), obj, nil, Options{Tier: TierBasic, Scheduling: &SchedulingSummary{}})
	if rc.Scheduling != nil {
		t.Fatalf("want empty scheduling summary omitted, got %+v", rc.Scheduling)
	}
}

func TestBuild_SchedulingSummaryDeepCopiesNestedData(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kueue.x-k8s.io/v1beta2",
		"kind":       "Workload",
		"metadata":   map[string]any{"name": "trainer", "namespace": "prod"},
	}}
	active := true
	count := int64(2)
	retryCount := int64(3)
	requeueAfter := int64(30)
	requeueCount := int64(4)
	summary := &SchedulingSummary{Observations: []SchedulingObservation{{
		Source: SchedulingSourceKueue, Domain: SchedulingDomainAdmission,
		Subject:          ContextRef{Kind: "Workload", Group: "kueue.x-k8s.io", Namespace: "prod", Name: "trainer"},
		Decision:         SchedulingDecisionUnsatisfied,
		PrimaryCondition: &ConditionSummary{Type: "Admitted", Status: "False", Reason: "Waiting", ObservedGeneration: 7},
		Queues: []SchedulingQueue{{
			Name:  "gpu",
			Roles: []SchedulingQueueRole{SchedulingQueueSubmission},
			Ref:   &ContextRef{Kind: "LocalQueue", Group: "kueue.x-k8s.io", Namespace: "prod", Name: "gpu"},
		}},
		Gates: []SchedulingGate{{
			Kind:        SchedulingGateAdmissionCheck,
			Name:        "capacity",
			Ref:         &ContextRef{Kind: "AdmissionCheck", Group: "kueue.x-k8s.io", Name: "capacity"},
			NativeState: "Retry", Decision: SchedulingDecisionUnsatisfied,
			RetryCount: &retryCount, RequeueAfterSeconds: &requeueAfter,
		}},
		Disruptions: []ConditionSummary{{Type: "Evicted", Status: "True", Reason: "Preempted"}},
		Kueue: &KueueScheduling{
			Phase: KueuePhaseQuotaReserved, Active: &active,
			PodsReady: &ConditionSummary{Type: "PodsReady", Status: "False", Reason: "Waiting"},
			WaitingForReplacementPods: &ConditionSummary{
				Type: "WaitingForReplacementPods", Status: "True", Reason: "PodsFailed",
			},
			PodSetAssignments: []KueuePodSetAssignment{{
				Name: "workers", Count: &count,
				Resources: []KueueResourceAssignment{{
					Name: "nvidia.com/gpu", Usage: "2", Flavor: "a10",
					FlavorRef: &ContextRef{Kind: "ResourceFlavor", Group: "kueue.x-k8s.io", Name: "a10"},
				}},
			}},
			RequeueState: &KueueRequeueState{Count: &requeueCount, RequeueAt: "2026-08-30T10:04:00Z"},
			ConcurrentAdmission: &KueueConcurrentAdmission{ParentName: "parent", ParentRef: &ContextRef{
				Kind: "Workload", Group: "kueue.x-k8s.io", Namespace: "prod", Name: "parent",
			}},
			Admission: &KueueAdmissionState{
				State:      KueueAdmissionRequeueBackoff,
				Inactive:   &KueueAdmissionFact{Code: KueueAdmissionDeactivationPending, Source: KueueFactSourceCondition, Name: "DeactivationTarget"},
				Blocker:    &KueueAdmissionFact{Code: KueueAdmissionRequeueBackoff, Source: KueueFactSourceCondition, Name: "Requeued", Reason: "PodsReadyTimeout"},
				Disruption: &KueueAdmissionFact{Code: KueueAdmissionPodsReadyTimeout, Source: KueueFactSourceCondition, Name: "Evicted", Reason: "PodsReadyTimeout"},
			},
		},
	}}}

	got := fixtureContext(context.Background(), obj, nil, Options{Tier: TierBasic, Scheduling: summary}).Scheduling
	if got == nil || len(got.Observations) != 1 {
		t.Fatalf("missing scheduling copy: %+v", got)
	}
	observation := &got.Observations[0]
	observation.Subject.Name = "changed"
	observation.PrimaryCondition.Reason = "changed"
	observation.Queues[0].Ref.Name = "changed"
	observation.Queues[0].Roles[0] = SchedulingQueueEntitlement
	observation.Gates[0].Ref.Name = "changed"
	*observation.Gates[0].RetryCount = 99
	*observation.Gates[0].RequeueAfterSeconds = 99
	observation.Disruptions[0].Reason = "changed"
	*observation.Kueue.Active = false
	observation.Kueue.PodsReady.Reason = "changed"
	observation.Kueue.WaitingForReplacementPods.Reason = "changed"
	*observation.Kueue.PodSetAssignments[0].Count = 99
	observation.Kueue.PodSetAssignments[0].Resources[0].Name = "changed"
	observation.Kueue.PodSetAssignments[0].Resources[0].FlavorRef.Name = "changed"
	*observation.Kueue.RequeueState.Count = 99
	observation.Kueue.ConcurrentAdmission.ParentRef.Name = "changed"
	observation.Kueue.Admission.State = "changed"
	observation.Kueue.Admission.Inactive.Reason = "changed"
	observation.Kueue.Admission.Blocker.Reason = "changed"
	observation.Kueue.Admission.Disruption.Reason = "changed"

	want := summary.Observations[0]
	if want.Subject.Name != "trainer" || want.PrimaryCondition.Reason != "Waiting" || want.PrimaryCondition.ObservedGeneration != 7 ||
		want.Queues[0].Ref.Name != "gpu" || want.Queues[0].Roles[0] != SchedulingQueueSubmission || want.Gates[0].Ref.Name != "capacity" ||
		*want.Gates[0].RetryCount != 3 || *want.Gates[0].RequeueAfterSeconds != 30 ||
		want.Disruptions[0].Reason != "Preempted" || !*want.Kueue.Active ||
		want.Kueue.PodsReady.Reason != "Waiting" || want.Kueue.WaitingForReplacementPods.Reason != "PodsFailed" ||
		*want.Kueue.PodSetAssignments[0].Count != 2 ||
		want.Kueue.PodSetAssignments[0].Resources[0].Name != "nvidia.com/gpu" ||
		want.Kueue.PodSetAssignments[0].Resources[0].FlavorRef.Name != "a10" ||
		*want.Kueue.RequeueState.Count != 4 || want.Kueue.ConcurrentAdmission.ParentRef.Name != "parent" ||
		want.Kueue.Admission.State != KueueAdmissionRequeueBackoff || want.Kueue.Admission.Inactive.Reason != "" ||
		want.Kueue.Admission.Blocker.Reason != "PodsReadyTimeout" || want.Kueue.Admission.Disruption.Reason != "PodsReadyTimeout" {
		t.Fatalf("filtered copy aliases caller-owned scheduling data: %+v", summary)
	}
}

// ---------------------------------------------------------------------------
// ScaledBy: HPA diagnosis attached to the workload
// ---------------------------------------------------------------------------

func scaledByFixture(scalerKind topology.NodeKind, scalerID string) (*appsv1.Deployment, *topology.Topology, *autoscalingv2.HorizontalPodAutoscaler) {
	deploy := &appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"},
	}
	minReplicas := int32(1)
	hpa := &autoscalingv2.HorizontalPodAutoscaler{
		TypeMeta:   metav1.TypeMeta{APIVersion: "autoscaling/v2", Kind: "HorizontalPodAutoscaler"},
		ObjectMeta: metav1.ObjectMeta{Name: "api-hpa", Namespace: "prod", Generation: 3},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			MinReplicas: &minReplicas,
			MaxReplicas: 5,
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "api",
			},
		},
		Status: autoscalingv2.HorizontalPodAutoscalerStatus{
			ObservedGeneration: func() *int64 { g := int64(3); return &g }(),
			CurrentReplicas:    5,
			DesiredReplicas:    5,
			Conditions: []autoscalingv2.HorizontalPodAutoscalerCondition{
				{Type: autoscalingv2.AbleToScale, Status: corev1.ConditionTrue, Reason: "ReadyForNewScale"},
				{Type: autoscalingv2.ScalingActive, Status: corev1.ConditionTrue, Reason: "ValidMetricFound"},
				{Type: autoscalingv2.ScalingLimited, Status: corev1.ConditionTrue, Reason: "TooManyReplicas",
					Message: "the desired replica count is more than the maximum replica count"},
			},
		},
	}
	topo := &topology.Topology{
		Nodes: []topology.Node{
			{ID: "deployment/prod/api", Kind: topology.KindDeployment, Name: "api"},
		},
		Edges: nil,
	}
	if scalerID != "" {
		topo.Nodes = append(topo.Nodes, topology.Node{ID: scalerID, Kind: scalerKind, Name: strings.Split(scalerID, "/")[2]})
		topo.Edges = append(topo.Edges, topology.Edge{Source: scalerID, Target: "deployment/prod/api", Type: topology.EdgeUses})
	}
	return deploy, topo, hpa
}

func TestBuild_Deployment_ScaledByHPA_AttachesSummary(t *testing.T) {
	deploy, topo, hpa := scaledByFixture(topology.KindHPA, "horizontalpodautoscaler/prod/api-hpa")
	rc := fixtureContext(context.Background(), deploy, topo, Options{
		Tier:          TierBasic,
		AccessChecker: allowAllChecker{},
		Provider:      mockResourceProvider{hpas: []*autoscalingv2.HorizontalPodAutoscaler{hpa}},
	})
	if rc == nil || len(rc.ScaledBy) != 1 {
		t.Fatalf("ScaledBy: got %+v want one entry", rc)
	}
	entry := rc.ScaledBy[0]
	if entry.Kind != "HorizontalPodAutoscaler" || entry.Group != "autoscaling" || entry.Namespace != "prod" || entry.Name != "api-hpa" {
		t.Fatalf("ScaledBy[0] ref: got %+v", entry.ContextRef)
	}
	if entry.HPASummary == nil {
		t.Fatal("ScaledBy[0].HPASummary: got nil, want the HPA's diagnosis")
	}
	if entry.HPASummary.State != "limited_max" {
		t.Errorf("HPASummary.State: got %q want limited_max (%+v)", entry.HPASummary.State, entry.HPASummary)
	}
	if entry.HPASummary.Bounds == nil || entry.HPASummary.Bounds.Max != 5 || entry.HPASummary.Bounds.Current != 5 {
		t.Errorf("HPASummary.Bounds: got %+v", entry.HPASummary.Bounds)
	}
	if entry.HPASummary.Target == nil || entry.HPASummary.Target.Name != "api" || entry.HPASummary.Target.Group != "apps" {
		t.Errorf("HPASummary.Target: got %+v want apps/Deployment api", entry.HPASummary.Target)
	}
	if rc.HPASummary != nil {
		t.Errorf("top-level HPASummary belongs to HPA subjects only; got %+v", rc.HPASummary)
	}

	b, err := json.Marshal(rc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"scaledBy":[{"kind":"HorizontalPodAutoscaler","group":"autoscaling","namespace":"prod","name":"api-hpa","hpaSummary":{`) {
		t.Errorf("scaledBy entry should serialize as the flat ref plus hpaSummary; got %s", b)
	}
}

func TestBuild_Deployment_ScaledByHPA_DeniedHPAIsOmittedWithoutLeak(t *testing.T) {
	deploy, topo, hpa := scaledByFixture(topology.KindHPA, "horizontalpodautoscaler/prod/api-hpa")
	rc := fixtureContext(context.Background(), deploy, topo, Options{
		Tier:          TierBasic,
		AccessChecker: denyChecker{group: "autoscaling", kind: "HorizontalPodAutoscaler", namespace: "prod"},
		Provider:      mockResourceProvider{hpas: []*autoscalingv2.HorizontalPodAutoscaler{hpa}},
	})
	if len(rc.ScaledBy) != 0 {
		t.Fatalf("ScaledBy: got %+v want none for a denied HPA", rc.ScaledBy)
	}
	var omittedScaledBy bool
	for _, o := range rc.Omitted {
		if o.Field == "scaledBy" && o.Reason == OmittedRBACDenied {
			omittedScaledBy = true
		}
	}
	if !omittedScaledBy {
		t.Errorf("Omitted: got %+v want scaledBy rbac_denied", rc.Omitted)
	}
	b, err := json.Marshal(rc)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"hpaSummary", "limited_max", "api-hpa", "TooManyReplicas"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("denied HPA leaked %q into the context: %s", leak, b)
		}
	}
}

func TestBuild_Deployment_NoScaler_HasNoScaledBy(t *testing.T) {
	deploy, topo, hpa := scaledByFixture(topology.KindHPA, "")
	rc := fixtureContext(context.Background(), deploy, topo, Options{
		Tier:          TierBasic,
		AccessChecker: allowAllChecker{},
		Provider:      mockResourceProvider{hpas: []*autoscalingv2.HorizontalPodAutoscaler{hpa}},
	})
	if rc.ScaledBy != nil {
		t.Fatalf("ScaledBy: got %+v want nil", rc.ScaledBy)
	}
	b, err := json.Marshal(rc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "scaledBy") || strings.Contains(string(b), "hpaSummary") {
		t.Errorf("unscaled workload must not carry scaledBy: %s", b)
	}
}

func TestBuild_Deployment_ScaledByKEDA_CarriesRefOnly(t *testing.T) {
	deploy, topo, hpa := scaledByFixture(topology.KindScaledObject, "scaledobject/prod/api-scaler")
	topo.Nodes[1].Data = map[string]any{"apiVersion": "keda.sh/v1alpha1"}
	rc := fixtureContext(context.Background(), deploy, topo, Options{
		Tier:          TierBasic,
		AccessChecker: allowAllChecker{},
		Provider:      mockResourceProvider{hpas: []*autoscalingv2.HorizontalPodAutoscaler{hpa}},
	})
	if len(rc.ScaledBy) != 1 {
		t.Fatalf("ScaledBy: got %+v want one entry", rc.ScaledBy)
	}
	entry := rc.ScaledBy[0]
	if entry.Kind != "ScaledObject" || entry.Name != "api-scaler" {
		t.Fatalf("ScaledBy[0] ref: got %+v", entry.ContextRef)
	}
	if entry.HPASummary != nil {
		t.Errorf("KEDA scaler must not carry an HPA summary: %+v", entry.HPASummary)
	}
	b, err := json.Marshal(rc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"scaledBy":[{"kind":"ScaledObject","group":"keda.sh","namespace":"prod","name":"api-scaler"}]`) {
		t.Errorf("KEDA scaledBy entry should retain its observed API group: %s", b)
	}
}

func TestBuild_Deployment_ScaledByKEDAManagedHPA_NamesTheScaledObject(t *testing.T) {
	deploy, topo, hpa := scaledByFixture(topology.KindHPA, "horizontalpodautoscaler/prod/keda-hpa-api")
	hpa.Name = "keda-hpa-api"
	hpa.OwnerReferences = []metav1.OwnerReference{{APIVersion: "keda.sh/v1alpha1", Kind: "ScaledObject", Name: "api"}}
	rc := fixtureContext(context.Background(), deploy, topo, Options{
		Tier: TierBasic, AccessChecker: allowAllChecker{},
		Provider: mockResourceProvider{hpas: []*autoscalingv2.HorizontalPodAutoscaler{hpa}},
	})
	if len(rc.ScaledBy) != 1 || rc.ScaledBy[0].ManagedBy == nil {
		t.Fatalf("ScaledBy: got %+v want a managedBy pointer", rc.ScaledBy)
	}
	if got := *rc.ScaledBy[0].ManagedBy; got != (ContextRef{Kind: "ScaledObject", Group: "keda.sh", Namespace: "prod", Name: "api"}) {
		t.Errorf("ManagedBy: got %+v", got)
	}

	hpa.OwnerReferences = nil
	hpa.Labels = map[string]string{"scaledobject.keda.sh/name": "api"}
	rc = fixtureContext(context.Background(), deploy, topo, Options{
		Tier: TierBasic, AccessChecker: allowAllChecker{},
		Provider: mockResourceProvider{hpas: []*autoscalingv2.HorizontalPodAutoscaler{hpa}},
	})
	if rc.ScaledBy[0].ManagedBy == nil || rc.ScaledBy[0].ManagedBy.Name != "api" {
		t.Errorf("label-only attribution: got %+v", rc.ScaledBy[0].ManagedBy)
	}

	rc = fixtureContext(context.Background(), deploy, topo, Options{
		Tier: TierBasic, AccessChecker: denyChecker{group: "keda.sh", kind: "ScaledObject", namespace: "prod"},
		Provider: mockResourceProvider{hpas: []*autoscalingv2.HorizontalPodAutoscaler{hpa}},
	})
	if rc.ScaledBy[0].ManagedBy != nil {
		t.Errorf("denied ScaledObject must not be named: %+v", rc.ScaledBy[0].ManagedBy)
	}
	var omittedManagedBy bool
	for _, o := range rc.Omitted {
		if o.Field == "scaledBy.managedBy" && o.Reason == OmittedRBACDenied {
			omittedManagedBy = true
		}
	}
	if !omittedManagedBy {
		t.Errorf("Omitted: got %+v want scaledBy.managedBy rbac_denied", rc.Omitted)
	}
	if rc.ScaledBy[0].HPASummary == nil {
		t.Errorf("the HPA's own diagnosis still belongs on the ref: %+v", rc.ScaledBy[0])
	}
}

func TestBuild_PassesThroughExecutionSummary(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "jobset.x-k8s.io/v1alpha2",
		"kind":       "JobSet",
		"metadata": map[string]any{
			"name":      "train",
			"namespace": "ml",
		},
	}}
	execution := &ExecutionSummary{
		Controller: "jobset",
		Phase:      ExecutionPending,
		JobSet:     &JobSetExecution{DeclaredRoles: 2, DeclaredJobs: 5},
	}
	rc := fixtureContext(context.Background(), obj, nil, Options{Tier: TierBasic, Execution: execution})
	if rc.Execution != execution {
		t.Fatalf("execution = %+v, want pass-through %+v", rc.Execution, execution)
	}
}

func TestBuildDependencyReferencesAreAuthorized(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
		"metadata": map[string]any{"name": "tls", "namespace": "team"},
	}}
	rel := &topology.Relationships{
		Dependencies: []topology.ResourceRef{{Kind: "Issuer", Group: "cert-manager.io", Namespace: "team", Name: "ca"}},
		Dependents:   []topology.ResourceRef{{Kind: "CertificateRequest", Group: "cert-manager.io", Namespace: "team", Name: "request"}},
	}
	allowed := fixtureContext(context.Background(), obj, nil, Options{Relationships: rel})
	if len(allowed.Dependencies) != 1 || allowed.Dependencies[0].Group != "cert-manager.io" || len(allowed.Dependents) != 1 {
		t.Fatalf("authorized dependency context = %+v", allowed)
	}
	denied := fixtureContext(context.Background(), obj, nil, Options{Relationships: rel, AccessChecker: denyChecker{group: "cert-manager.io", kind: "Issuer", namespace: "team"}})
	if len(denied.Dependencies) != 0 || len(denied.Dependents) != 1 {
		t.Fatalf("denied dependency context = %+v", denied)
	}
	for _, omitted := range denied.Omitted {
		if omitted.Field == "dependencies" && omitted.Reason == OmittedRBACDenied {
			return
		}
	}
	t.Fatalf("denied dependency did not disclose omission: %+v", denied.Omitted)
}

func TestBuildRuleReferencesAreAuthorized(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "platform.acme.io/v1", "kind": "InternalApp",
		"metadata": map[string]any{"name": "checkout", "namespace": "shop"},
	}}
	rel := &topology.Relationships{
		References: []topology.ResourceRef{{Kind: "Service", Namespace: "shop", Name: "checkout-svc", Label: "backend"}},
		Referrers:  []topology.ResourceRef{{Kind: "Pipeline", Group: "platform.acme.io", Namespace: "shop", Name: "release"}},
	}
	rc := fixtureContext(context.Background(), obj, nil, Options{Relationships: rel})
	if len(rc.RuleReferences) != 1 || rc.RuleReferences[0].Name != "checkout-svc" || rc.RuleReferences[0].Label != "backend" || len(rc.RuleReferrers) != 1 || len(rc.Dependencies) != 0 {
		t.Fatalf("rule reference context = %+v", rc)
	}
	denied := fixtureContext(context.Background(), obj, nil, Options{Relationships: rel, AccessChecker: denyChecker{kind: "Service", namespace: "shop"}})
	if len(denied.RuleReferences) != 0 || len(denied.RuleReferrers) != 1 {
		t.Fatalf("denied rule reference context = %+v", denied)
	}
	if !slices.ContainsFunc(denied.Omitted, func(o OmittedField) bool { return o.Field == "ruleReferences" && o.Reason == OmittedRBACDenied }) {
		t.Fatalf("denied reference did not disclose omission: %+v", denied.Omitted)
	}
}

func TestProjectionDirectionalRoutingContext(t *testing.T) {
	obj := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "demo"}}
	upstream := topology.ResourceRef{Kind: "Ingress", Group: "networking.k8s.io", Namespace: "demo", Name: "public"}
	backend := topology.ResourceRef{Kind: "Deployment", Group: "apps", Namespace: "demo", Name: "web"}
	pod := topology.ResourceRef{Kind: "Pod", Namespace: "demo", Name: "web-pod"}
	rel := &topology.Relationships{Ingresses: []topology.ResourceRef{upstream}, Backends: []topology.ResourceRef{backend}, Pods: []topology.ResourceRef{pod}}
	rc := fixtureContext(context.Background(), obj, nil, Options{Relationships: rel})
	if len(rc.ExposedBy) != 1 || rc.ExposedBy[0].Kind != "Ingress" || len(rc.Backends) != 2 || len(rc.Exposes) != 3 {
		t.Fatalf("directional routing context = %+v", rc)
	}
	denied := fixtureContext(context.Background(), obj, nil, Options{Relationships: rel, AccessChecker: denyChecker{group: "apps", kind: "Deployment", namespace: "demo"}})
	if len(denied.ExposedBy) != 1 || len(denied.Backends) != 1 || len(denied.Exposes) != 2 {
		t.Fatalf("routing refs ignored permissions: %+v", denied)
	}
	fields := map[string]bool{}
	for _, omitted := range denied.Omitted {
		fields[omitted.Field] = true
	}
	if !fields["backends"] || !fields["exposes"] {
		t.Fatalf("missing routing omissions: %+v", denied.Omitted)
	}
	for _, obj := range []runtime.Object{&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "demo"}}, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker"}}} {
		rc := fixtureContext(context.Background(), obj, nil, Options{Relationships: &topology.Relationships{Pods: []topology.ResourceRef{pod}}})
		if len(rc.Backends) != 0 {
			t.Fatalf("containment Pods became backends: %+v", rc.Backends)
		}
	}
}

func TestProjectionContextMonitoringAndPolicyPermissions(t *testing.T) {
	obj := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "demo"}}
	ref := topology.ResourceRef{Kind: "Widget", Group: "example.io", Namespace: "demo", Name: "subject"}
	rel := &topology.Relationships{Monitors: []topology.ResourceRef{ref}, MonitorTargets: []topology.ResourceRef{ref}, Protects: []topology.ResourceRef{ref}, HealthChecks: []topology.ResourceRef{ref}, StagedPolicies: []topology.ResourceRef{ref}, RoutedFrom: []topology.ResourceRef{ref}}
	rc := fixtureContext(context.Background(), obj, nil, Options{Relationships: rel})
	if len(rc.Monitors) != 1 || len(rc.MonitorTargets) != 1 || len(rc.Protects) != 1 || len(rc.HealthChecks) != 1 || len(rc.StagedPolicies) != 1 || len(rc.ExposedBy) != 1 || len(rc.SelectedBy) != 0 {
		t.Fatalf("context projection = %+v", rc)
	}
	denied := fixtureContext(context.Background(), obj, nil, Options{Relationships: rel, AccessChecker: denyChecker{group: "example.io", kind: "Widget", namespace: "demo"}})
	if len(denied.Monitors)+len(denied.MonitorTargets)+len(denied.Protects)+len(denied.HealthChecks)+len(denied.StagedPolicies)+len(denied.ExposedBy) != 0 {
		t.Fatalf("new context refs ignored permissions: %+v", denied)
	}
}

func TestBuild_PodSpecConsumersRequireCoreTargetGroup(t *testing.T) {
	var spec corev1.PodSpec
	if err := json.Unmarshal([]byte(`{
 "containers":[{"name":"app","envFrom":[{"configMapRef":{"name":"env-config"}},{"secretRef":{"name":"env-secret"}}],"env":[{"name":"C","valueFrom":{"configMapKeyRef":{"name":"key-config","key":"key"}}},{"name":"S","valueFrom":{"secretKeyRef":{"name":"key-secret","key":"key"}}}]}],
 "initContainers":[{"name":"init","envFrom":[{"configMapRef":{"name":"init-config"}},{"secretRef":{"name":"init-secret"}}]}],
 "ephemeralContainers":[{"name":"debug","envFrom":[{"configMapRef":{"name":"debug-config"}},{"secretRef":{"name":"debug-secret"}}]}],
 "imagePullSecrets":[{"name":"pull"}],
 "volumes":[
 {"name":"config","configMap":{"name":"volume-config"}},
 {"name":"secret","secret":{"secretName":"volume-secret"}},
 {"name":"projected","projected":{"sources":[{"configMap":{"name":"projected-config"}},{"secret":{"name":"projected-secret"}}]}},
 {"name":"csi","csi":{"driver":"example.com","nodePublishSecretRef":{"name":"csi"}}},
 {"name":"flex","flexVolume":{"driver":"example.com","secretRef":{"name":"flex"}}},
 {"name":"azure","azureFile":{"secretName":"azure","shareName":"data"}},
 {"name":"ceph","cephfs":{"secretRef":{"name":"ceph"}}},
 {"name":"rbd","rbd":{"secretRef":{"name":"rbd"}}},
 {"name":"cinder","cinder":{"secretRef":{"name":"cinder"}}},
 {"name":"scale","scaleIO":{"secretRef":{"name":"scale"}}},
 {"name":"iscsi","iscsi":{"secretRef":{"name":"iscsi"}}},
 {"name":"storage","storageos":{"secretRef":{"name":"storage"}}}
 ]}`), &spec); err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "consumer", Namespace: "team"}, Spec: spec}
	provider := mockResourceProvider{pods: []*corev1.Pod{pod}}
	refs := []struct{ Kind, Name, Path string }{
		{"ConfigMap", "env-config", "containers[].envFrom[].configMapRef.name"},
		{"Secret", "env-secret", "containers[].envFrom[].secretRef.name"},
		{"ConfigMap", "key-config", "containers[].env[].valueFrom.configMapKeyRef.name"},
		{"Secret", "key-secret", "containers[].env[].valueFrom.secretKeyRef.name"},
		{"ConfigMap", "init-config", "initContainers[].envFrom[].configMapRef.name"},
		{"Secret", "init-secret", "initContainers[].envFrom[].secretRef.name"},
		{"ConfigMap", "debug-config", "ephemeralContainers[].envFrom[].configMapRef.name"},
		{"Secret", "debug-secret", "ephemeralContainers[].envFrom[].secretRef.name"},
		{"ConfigMap", "volume-config", "volumes[].configMap.name"},
		{"Secret", "volume-secret", "volumes[].secret.secretName"},
		{"ConfigMap", "projected-config", "volumes[].projected.sources[].configMap.name"},
		{"Secret", "projected-secret", "volumes[].projected.sources[].secret.name"},
		{"Secret", "pull", "imagePullSecrets[].name"},
		{"Secret", "csi", "volumes[].csi.nodePublishSecretRef.name"},
		{"Secret", "flex", "volumes[].flexVolume.secretRef.name"},
		{"Secret", "azure", "volumes[].azureFile.secretName"},
		{"Secret", "ceph", "volumes[].cephfs.secretRef.name"},
		{"Secret", "rbd", "volumes[].rbd.secretRef.name"},
		{"Secret", "cinder", "volumes[].cinder.secretRef.name"},
		{"Secret", "scale", "volumes[].scaleIO.secretRef.name"},
		{"Secret", "iscsi", "volumes[].iscsi.secretRef.name"},
		{"Secret", "storage", "volumes[].storageos.secretRef.name"},
	}
	for _, ref := range refs {
		t.Run(ref.Kind+"/"+ref.Name, func(t *testing.T) {
			for _, version := range []string{"v1", "foreign.example/v1"} {
				obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": version, "kind": ref.Kind, "metadata": map[string]any{"name": ref.Name, "namespace": "team"}}}
				rc := fixtureContext(context.Background(), obj, nil, Options{Tier: TierBasic, Provider: provider})
				if version != "v1" {
					if rc.ReferencedBy != nil {
						t.Fatalf("foreign target acquired core consumers: %+v", rc.ReferencedBy)
					}
					continue
				}
				if rc.ReferencedBy == nil || rc.ReferencedBy.Total != 1 || !reflect.DeepEqual(rc.ReferencedBy.Items[0].Paths, []string{"spec." + ref.Path}) {
					t.Fatalf("core target lost consumer provenance: %+v", rc.ReferencedBy)
				}
			}
		})
	}
}

func TestBuild_UsesDeclaredPodReferencesAcrossAllContainerAndVolumeSources(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "live", Namespace: "team"}, Spec: corev1.PodSpec{
		ServiceAccountName: "runner",
		ImagePullSecrets:   []corev1.LocalObjectReference{{Name: "registry"}},
		EphemeralContainers: []corev1.EphemeralContainer{{EphemeralContainerCommon: corev1.EphemeralContainerCommon{
			Name: "debug", EnvFrom: []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "debug-config"}}}},
		}}},
		Volumes: []corev1.Volume{
			{Name: "driver", VolumeSource: corev1.VolumeSource{CSI: &corev1.CSIVolumeSource{Driver: "example.csi", NodePublishSecretRef: &corev1.LocalObjectReference{Name: "driver-credential"}}}},
			{Name: "disk", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}},
		},
	}}
	rc := fixtureContext(context.Background(), pod, nil, Options{AccessChecker: allowAllChecker{}})
	if rc.Uses == nil || len(rc.Uses.ConfigMaps) != 1 || rc.Uses.ConfigMaps[0].Name != "debug-config" || len(rc.Uses.Secrets) != 2 || len(rc.Uses.PVCs) != 1 || (rc.Uses.ServiceAccount == nil || rc.Uses.ServiceAccount.Name != "runner") {
		t.Fatalf("declared Pod dependencies = %+v", rc.Uses)
	}
	denied := fixtureContext(context.Background(), pod, nil, Options{AccessChecker: denyChecker{kind: "Secret", namespace: "team"}})
	if denied.Uses == nil || len(denied.Uses.Secrets) != 2 || slices.ContainsFunc(denied.Uses.Secrets, func(r ContextRef) bool { return r.State != topology.ResourceStateDenied }) || marksField(denied.Omitted, "uses.secrets") {
		t.Fatalf("denied credential identities = %+v omitted=%+v", denied.Uses, denied.Omitted)
	}
}

func TestBuild_ReverseReferencesRetainAdmittedPodsAndReplicaSetTemplates(t *testing.T) {
	controller := true
	makeSpec := func(name string) corev1.PodSpec {
		return corev1.PodSpec{ServiceAccountName: "runner", Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}}}, ImagePullSecrets: []corev1.LocalObjectReference{{Name: name}}}
	}
	provider := mockResourceProvider{
		deploys:     []*appsv1.Deployment{{ObjectMeta: metav1.ObjectMeta{Name: "current-template", Namespace: "team"}, Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: makeSpec("new-registry")}}}},
		replicaSets: []*appsv1.ReplicaSet{{ObjectMeta: metav1.ObjectMeta{Name: "old-template", Namespace: "team"}, Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: makeSpec("old-registry")}}}},
		pods:        []*corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "admitted", Namespace: "team", OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "old-template", Controller: &controller}}}, Spec: makeSpec("admitted-registry")}},
	}
	for _, test := range []struct {
		obj       runtime.Object
		wantKinds []string
	}{
		{&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "admitted-registry", Namespace: "team"}}, []string{"Pod"}},
		{&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "old-registry", Namespace: "team"}}, []string{"ReplicaSet"}},
		{&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "team"}}, []string{"Deployment", "Pod", "ReplicaSet"}},
		{&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "runner", Namespace: "team"}}, []string{"Deployment", "Pod", "ReplicaSet"}},
	} {
		rc := fixtureContext(context.Background(), test.obj, nil, Options{Provider: provider, AccessChecker: allowAllChecker{}})
		if rc.ReferencedBy == nil || rc.ReferencedBy.Total != len(test.wantKinds) {
			t.Fatalf("%T reverse references = %+v", test.obj, rc.ReferencedBy)
		}
		for i, want := range test.wantKinds {
			if rc.ReferencedBy.Items[i].Kind != want || len(rc.ReferencedBy.Items[i].Paths) == 0 {
				t.Fatalf("%T reference[%d] = %+v, want %s with paths", test.obj, i, rc.ReferencedBy.Items[i], want)
			}
		}
	}
	denied := fixtureContext(context.Background(), &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "runner", Namespace: "team"}}, nil, Options{Provider: provider, AccessChecker: denyChecker{kind: "Pod", namespace: "team"}})
	if denied.ReferencedBy == nil || denied.ReferencedBy.Total != 2 || len(denied.ReferencedBy.Items) != 2 || !hasOmitted(denied.Omitted, "referencedBy") {
		t.Fatalf("visible-only identity consumer count = %+v omitted=%+v", denied.ReferencedBy, denied.Omitted)
	}
	for _, target := range []struct{ kind, name string }{{"PersistentVolumeClaim", "data"}, {"ServiceAccount", "runner"}} {
		custom := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "example.io/v1", "kind": target.kind, "metadata": map[string]any{"name": target.name, "namespace": "team"}}}
		if rc := fixtureContext(context.Background(), custom, nil, Options{Provider: provider}); rc.ReferencedBy != nil {
			t.Fatalf("foreign %s borrowed core declarations: %+v", target.kind, rc.ReferencedBy)
		}
	}

}

// A ReplicaSet scaled to zero, a Deployment's retained revision, still lists
// what its own template uses, but isn't counted among what uses a Secret.
func TestBuild_RetiredRevisionListsItsOwnUses(t *testing.T) {
	zero := int32(0)
	old := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: "team"}, Spec: appsv1.ReplicaSetSpec{Replicas: &zero, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
		ServiceAccountName: "runner",
		ImagePullSecrets:   []corev1.LocalObjectReference{{Name: "old-registry"}},
	}}}}
	rc := fixtureContext(context.Background(), old, nil, Options{AccessChecker: allowAllChecker{}})
	if rc.Uses == nil || len(rc.Uses.Secrets) != 1 || rc.Uses.Secrets[0].Name != "old-registry" || rc.Uses.ServiceAccount == nil || rc.Uses.ServiceAccount.Name != "runner" {
		t.Fatalf("retired revision uses = %+v", rc.Uses)
	}
	provider := mockResourceProvider{replicaSets: []*appsv1.ReplicaSet{old}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "old-registry", Namespace: "team"}}
	if rc := fixtureContext(context.Background(), secret, nil, Options{Provider: provider, AccessChecker: allowAllChecker{}}); rc.ReferencedBy != nil {
		t.Fatalf("a retired revision counted as using the Secret: %+v", rc.ReferencedBy)
	}
}

func TestBuild_ReferencedByCapPreservesTemplateAndPodKinds(t *testing.T) {
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "prod"}}
	spec := corev1.PodSpec{Containers: []corev1.Container{{Name: "app", EnvFrom: []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "settings"}}}}}}}
	provider := mockResourceProvider{
		deploys:      []*appsv1.Deployment{{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "prod"}, Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: spec}}}},
		replicaSets:  []*appsv1.ReplicaSet{{ObjectMeta: metav1.ObjectMeta{Name: "old", Namespace: "prod"}, Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: spec}}}},
		statefulSets: []*appsv1.StatefulSet{{ObjectMeta: metav1.ObjectMeta{Name: "stateful", Namespace: "prod"}, Spec: appsv1.StatefulSetSpec{Template: corev1.PodTemplateSpec{Spec: spec}}}},
	}
	for i := 0; i < maxReferencedByItems+5; i++ {
		provider.pods = append(provider.pods, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("pod-%02d", i), Namespace: "prod"}, Spec: spec})
	}
	rc := fixtureContext(context.Background(), cm, nil, Options{Tier: TierBasic, Provider: provider})
	if rc.ReferencedBy == nil || rc.ReferencedBy.Total != len(provider.pods)+3 || !rc.ReferencedBy.Truncated || len(rc.ReferencedBy.Items) != maxReferencedByItems {
		t.Fatalf("capped refs: %+v", rc.ReferencedBy)
	}
	kinds := map[string]bool{}
	for _, ref := range rc.ReferencedBy.Items {
		path := "spec.template.spec.containers[].envFrom[].configMapRef.name"
		if ref.Kind == "Pod" {
			path = "spec.containers[].envFrom[].configMapRef.name"
		}
		if !slices.Equal(ref.Paths, []string{path}) {
			t.Fatalf("sampled %s lost its declaration path: %v", ref.Kind, ref.Paths)
		}
		kinds[ref.Kind] = true
	}
	for _, kind := range []string{"Deployment", "Pod", "ReplicaSet", "StatefulSet"} {
		if !kinds[kind] {
			t.Fatalf("missing %s evidence: %+v", kind, rc.ReferencedBy.Items)
		}
	}
	rc = fixtureContext(context.Background(), cm, nil, Options{Tier: TierBasic, Provider: provider, AccessChecker: denyChecker{kind: "Pod", namespace: "prod"}})
	if rc.ReferencedBy == nil || rc.ReferencedBy.Total != 3 || len(rc.ReferencedBy.Items) != 3 || rc.ReferencedBy.Truncated {
		t.Fatalf("denied Pod population affected sampling: %+v", rc.ReferencedBy)
	}
}

func TestBuild_NodeAssignedPods(t *testing.T) {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker"}}
	pod := func(namespace, name, nodeName string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}, Spec: corev1.PodSpec{NodeName: nodeName}, Status: corev1.PodStatus{Phase: phase}}
	}
	owned := pod("b", "controlled", "worker", corev1.PodRunning)
	owned.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web", Controller: ptrBool(true)}}
	provider := mockResourceProvider{pods: []*corev1.Pod{nil, owned, pod("a", "pending", "worker", corev1.PodPending), pod("a", "other", "other", corev1.PodRunning), pod("a", "unscheduled", "", corev1.PodPending), pod("a", "done", "worker", corev1.PodSucceeded), pod("a", "failed", "worker", corev1.PodFailed)}}
	rc := fixtureContext(context.Background(), node, nil, Options{Tier: TierBasic, Provider: provider})
	if rc.ReferencedBy == nil || rc.ReferencedBy.Total != 2 || rc.ReferencedBy.Truncated {
		t.Fatalf("assigned pods: %+v", rc.ReferencedBy)
	}
	for i, want := range []string{"pending", "controlled"} {
		ref := rc.ReferencedBy.Items[i]
		if ref.Kind != "Pod" || ref.Group != "" || ref.Name != want || len(ref.Paths) != 1 || ref.Paths[0] != "spec.nodeName" {
			t.Fatalf("pod reference: %+v", ref)
		}
	}
	rc = fixtureContext(context.Background(), node, nil, Options{Tier: TierBasic, Provider: provider, AccessChecker: denyChecker{kind: "Pod", namespace: "b"}})
	if rc.ReferencedBy == nil || rc.ReferencedBy.Total != 1 || len(rc.ReferencedBy.Items) != 1 || !hasOmitted(rc.Omitted, "referencedBy") {
		t.Fatalf("gated context: %+v", rc)
	}
	custom := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "custom.example/v1", "kind": "Node", "metadata": map[string]interface{}{"name": "worker"}}}
	if got := fixtureContext(context.Background(), custom, nil, Options{Tier: TierBasic, Provider: provider}).ReferencedBy; got != nil {
		t.Fatalf("custom Node matched core placement: %+v", got)
	}
}

func TestBuild_NodeAssignedPodsBounded(t *testing.T) {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker"}}
	pods := make([]*corev1.Pod, maxReferencedByItems+3)
	for i := range pods {
		pods[i] = &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "visible", Name: fmt.Sprintf("pod-%02d", len(pods)-i)}, Spec: corev1.PodSpec{NodeName: "worker"}}
	}
	rc := fixtureContext(context.Background(), node, nil, Options{Tier: TierBasic, Provider: mockResourceProvider{pods: pods}})
	if rc.ReferencedBy == nil || rc.ReferencedBy.Total != len(pods) || len(rc.ReferencedBy.Items) != maxReferencedByItems || !rc.ReferencedBy.Truncated {
		t.Fatalf("bounded context: %+v", rc.ReferencedBy)
	}
	if rc.ReferencedBy.Items[0].Name != "pod-01" {
		t.Fatalf("unstable order: %+v", rc.ReferencedBy.Items)
	}
}

func TestBuildCrossNamespaceGraphDependenciesAreAuthorized(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
		"metadata": map[string]any{"name": "app", "namespace": "team"},
	}}
	topo := &topology.Topology{
		Nodes: []topology.Node{
			{ID: "helmrelease/team/app", Kind: topology.KindHelmRelease, Name: "app", Data: map[string]any{"namespace": "team", "apiVersion": "helm.toolkit.fluxcd.io/v2"}},
			{ID: "helmchart/shared/chart/source.toolkit.fluxcd.io", Kind: "HelmChart", Name: "chart", Data: map[string]any{"namespace": "shared", "apiVersion": "source.toolkit.fluxcd.io/v1"}},
			{ID: "helmrepository/shared/repo/source.toolkit.fluxcd.io", Kind: "HelmRepository", Name: "repo", Data: map[string]any{"namespace": "shared", "apiVersion": "source.toolkit.fluxcd.io/v1"}},
		},
		Edges: []topology.Edge{
			{ID: "chart", Source: "helmchart/shared/chart/source.toolkit.fluxcd.io", Target: "helmrelease/team/app", Type: topology.EdgeConfigures},
			{ID: "source", Source: "helmrepository/shared/repo/source.toolkit.fluxcd.io", Target: "helmchart/shared/chart/source.toolkit.fluxcd.io", Type: topology.EdgeConfigures},
		},
	}
	allowed := fixtureContext(context.Background(), obj, topo, Options{})
	if len(allowed.Dependencies) != 1 || allowed.Dependencies[0].Namespace != "shared" || allowed.Dependencies[0].Group != "source.toolkit.fluxcd.io" {
		t.Fatalf("cross-namespace dependency lost: %+v", allowed)
	}
	chart := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "HelmChart", "metadata": map[string]any{"namespace": "shared", "name": "chart"}}}
	chartContext := fixtureContext(context.Background(), chart, topo, Options{})
	if chartContext.Owner != nil || len(chartContext.Dependencies) != 1 || chartContext.Dependencies[0].Kind != "HelmRepository" || chartContext.Dependencies[0].Namespace != "shared" {
		t.Fatalf("generated chart source context lost or presented as owner: %+v", chartContext)
	}

	denied := fixtureContext(context.Background(), obj, topo, Options{AccessChecker: denyChecker{group: "source.toolkit.fluxcd.io", kind: "HelmChart", namespace: "shared"}})
	if len(denied.Dependencies) != 0 {
		t.Fatalf("denied target leaked: %+v", denied)
	}
	for _, entry := range denied.Omitted {
		if entry.Field == "dependencies" && entry.Reason == OmittedRBACDenied {
			return
		}
	}
	t.Fatalf("denied target lacks omission: %+v", denied)
}

func TestFluxConfigurationEdgesPreserveResourceContext(t *testing.T) {
	topo := &topology.Topology{}
	for _, ref := range []struct{ group, kind, ns, name string }{
		{"kustomize.toolkit.fluxcd.io", "Kustomization", "team", "config"},
		{"kustomize.toolkit.fluxcd.io", "Kustomization", "other", "shared-consumer"},
		{"helm.toolkit.fluxcd.io", "HelmRelease", "team", "app"},
		{"source.toolkit.fluxcd.io", "HelmChart", "shared", "chart"},
		{"source.toolkit.fluxcd.io", "HelmRepository", "shared", "repo"},
		{"source.toolkit.fluxcd.io", "GitRepository", "shared", "git"},
	} {
		topo.Nodes = append(topo.Nodes, topology.Node{ID: strings.ToLower(ref.kind) + "/" + ref.ns + "/" + ref.name + "/" + ref.group, Kind: topology.NodeKind(ref.kind), Name: ref.name, Data: map[string]any{"namespace": ref.ns, "apiVersion": ref.group + "/v1"}})
	}
	for _, pair := range [][2]int{{0, 5}, {1, 5}, {2, 3}, {2, 4}, {3, 4}} {
		topo.Edges = append(topo.Edges, topology.Edge{Source: topo.Nodes[pair[0]].ID, Target: topo.Nodes[pair[1]].ID, Type: topology.EdgeUses})
	}
	upstream := *topo
	upstream.Edges = make([]topology.Edge, len(topo.Edges))
	for i, edge := range topo.Edges {
		upstream.Edges[i] = topology.Edge{Source: edge.Target, Target: edge.Source, Type: topology.EdgeConfigures}
	}
	for _, node := range topo.Nodes {
		obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": node.Data["apiVersion"], "kind": string(node.Kind), "metadata": map[string]any{"namespace": node.Data["namespace"], "name": node.Name}}}
		before := fixtureContext(context.Background(), obj, topo, Options{})
		after := fixtureContext(context.Background(), obj, &upstream, Options{})
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("%s context changed:\nbefore=%+v\nafter=%+v", node.ID, before, after)
		}
	}
}

// groupingServiceBackends also implements ServiceBackendGrouper, recording the
// Pods it was asked to group.
type groupingServiceBackends struct {
	mockServiceBackends
	grouping ServiceBackendGrouping
	grouped  *[]string
}

func (g groupingServiceBackends) GroupServiceBackends(_ *corev1.Service, pods []*corev1.Pod) ServiceBackendGrouping {
	for _, p := range pods {
		*g.grouped = append(*g.grouped, p.Name)
	}
	return g.grouping
}

func TestBuild_Service_WorkloadBreakdown(t *testing.T) {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "frontend", Namespace: "prod"},
		Spec:       corev1.ServiceSpec{Selector: map[string]string{"tier": "web"}},
	}
	web := map[string]string{"tier": "web"}
	workloads := []ServiceBackendWorkload{
		{ContextRef: ContextRef{Kind: "Deployment", Group: "apps", Namespace: "prod", Name: "frontend"}, Pods: 1, Ready: 1},
		{ContextRef: ContextRef{Kind: "Deployment", Group: "apps", Namespace: "prod", Name: "search"}, Pods: 1, Ready: 1},
	}
	message := "Service frontend routes to 2 different applications (frontend, search); search's pods don't declare port 5000"
	build := func(ac RefAccessChecker, grouping ServiceBackendGrouping) (*ResourceContext, []string) {
		var grouped []string
		rc := fixtureContext(context.Background(), svc, nil, Options{
			Tier:          TierBasic,
			AccessChecker: ac,
			ServiceBackends: groupingServiceBackends{
				mockServiceBackends: mockServiceBackends{
					readyPod("frontend-1", "prod", web, true),
					readyPod("search-1", "prod", web, true),
				},
				grouping: grouping,
				grouped:  &grouped,
			},
		})
		return rc, grouped
	}

	rc, grouped := build(allowAllChecker{}, ServiceBackendGrouping{Workloads: workloads, MixedBackends: message})
	if len(grouped) != 2 {
		t.Fatalf("grouped pods = %v, want both visible pods", grouped)
	}
	s := rc.ServiceSummary
	if len(s.Workloads) != 2 || s.Workloads[1].Name != "search" || s.MixedBackends != message {
		t.Fatalf("ServiceSummary = %+v", s)
	}
	if len(s.Warnings) != 1 || s.Warnings[0] != ServiceWarningMixedBackends {
		t.Fatalf("Warnings = %+v, want [%s]", s.Warnings, ServiceWarningMixedBackends)
	}

	// A canary: two workloads, no warning.
	rc, _ = build(allowAllChecker{}, ServiceBackendGrouping{Workloads: workloads})
	if len(rc.ServiceSummary.Workloads) != 2 || len(rc.ServiceSummary.Warnings) != 0 || rc.ServiceSummary.MixedBackends != "" {
		t.Fatalf("canary ServiceSummary = %+v", rc.ServiceSummary)
	}

	// One workload: nothing to break down.
	rc, _ = build(allowAllChecker{}, ServiceBackendGrouping{Workloads: workloads[:1]})
	if rc.ServiceSummary.Workloads != nil {
		t.Fatalf("single-workload ServiceSummary = %+v", rc.ServiceSummary)
	}

	// Pod access doesn't extend to the Deployments behind them.
	rc, _ = build(denyChecker{group: "apps", kind: "Deployment", namespace: "prod"}, ServiceBackendGrouping{Workloads: workloads, MixedBackends: message})
	if rc.ServiceSummary.Workloads != nil || len(rc.ServiceSummary.Warnings) != 0 || rc.ServiceSummary.MixedBackends != "" {
		t.Fatalf("denied ServiceSummary = %+v", rc.ServiceSummary)
	}
	denied := false
	for _, o := range rc.Omitted {
		if o.Field == "serviceSummary.workloads" && o.Reason == OmittedRBACDenied {
			denied = true
		}
	}
	if !denied {
		t.Fatalf("omitted = %+v, want serviceSummary.workloads rbac_denied", rc.Omitted)
	}

	// Pods the caller can't read are never grouped.
	_, grouped = build(denyChecker{group: "", kind: "Pod", namespace: "prod"}, ServiceBackendGrouping{Workloads: workloads})
	if len(grouped) != 0 {
		t.Fatalf("grouped hidden pods: %v", grouped)
	}
}

// A Pod's Node is named from its spec when the relation answer, complete,
// found no such Node: a Pod left on a deleted Node is when the name matters.
// One the caller may not read is still named, marked; only an answer that
// couldn't read the Pod itself leaves runsOn to its omission.
func TestBuild_Pod_RunsOnAbsentNodeAndDenials(t *testing.T) {
	pod := readyPod("api-1", "prod", map[string]string{"app": "api"}, true)
	pod.Spec.NodeName = "gone"
	omittedRunsOn := func(rc *ResourceContext) OmittedReason {
		for _, o := range rc.Omitted {
			if o.Field == "runsOn" {
				return o.Reason
			}
		}
		return ""
	}
	for _, tc := range []struct {
		name    string
		node    *topology.ResourceRef
		fields  map[string]relations.Coverage
		checker RefAccessChecker
		runsOn  string
		state   string
		reason  OmittedReason
	}{
		{"absent node", nil, nil, allowAllChecker{}, "gone", "", ""},
		{"denied by the access check", nil, nil, denyChecker{kind: "Node"}, "gone", topology.ResourceStateDenied, ""},
		{"unchecked by the access check", nil, nil, nodeDecider{ownership.Undecided}, "gone", topology.ResourceStateAccessUnverified, ""},
		{"withheld by the answer", &topology.ResourceRef{Kind: "Node", Name: "gone", State: topology.ResourceStateDenied}, nil, allowAllChecker{}, "gone", topology.ResourceStateDenied, ""},
		{"unverified by the answer", &topology.ResourceRef{Kind: "Node", Name: "gone", State: topology.ResourceStateAccessUnverified}, nil, allowAllChecker{}, "gone", topology.ResourceStateAccessUnverified, ""},
		{"the Pod couldn't be read", nil, map[string]relations.Coverage{"Node": {NotChecked: []ownership.Gap{{Kind: resourceid.GroupKind{Kind: "Pod"}, Reason: readreason.ReadError}}}}, allowAllChecker{}, "", "", OmittedUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			extras := &topology.RelationshipExtras{Fields: tc.fields}
			rc := Build(context.Background(), pod, Options{Tier: TierBasic, AccessChecker: tc.checker, Relationships: &topology.Relationships{Node: tc.node}, RelationshipExtras: extras})
			got, state := "", ""
			if rc.RunsOn != nil {
				got, state = rc.RunsOn.Name, rc.RunsOn.State
			}
			if got != tc.runsOn || state != tc.state || omittedRunsOn(rc) != tc.reason {
				t.Fatalf("runsOn %q (%q) omitted %q, want %q (%q) omitted %q", got, state, omittedRunsOn(rc), tc.runsOn, tc.state, tc.reason)
			}
		})
	}

}

// nodeDecider decides every Node as decision and allows the rest.
type nodeDecider struct{ decision ownership.Decision }

func (d nodeDecider) CanRead(ctx context.Context, group, kind, namespace string) bool {
	return d.DecideRead(ctx, group, kind, namespace) == ownership.Allowed
}
func (d nodeDecider) DecideRead(_ context.Context, _, kind, _ string) ownership.Decision {
	if kind == "Node" {
		return d.decision
	}
	return ownership.Allowed
}

// A scaler's manager is named by the scaler's own metadata, so the context
// checks it like every reference it emits: listed when the caller may read
// it, otherwise left out and the field marked.
func TestBuild_ScalerManagerIsCheckedLikeEveryReference(t *testing.T) {
	deploy, topo, hpa := scaledByFixture(topology.KindHPA, "horizontalpodautoscaler/prod/api-hpa")
	scaler := resourceid.NewRef("autoscaling", "HorizontalPodAutoscaler", "prod", "api-hpa")
	manager := resourceid.NewRef("keda.sh", "ScaledObject", "prod", "api")
	for _, tc := range []struct {
		decision ownership.Decision
		listed   bool
		reason   OmittedReason
	}{
		{ownership.Allowed, true, ""},
		{ownership.Denied, false, OmittedRBACDenied},
		{ownership.Undecided, false, OmittedUnavailable},
	} {
		rel := topology.GetRelationshipsWithObject(topology.KindForGVK("Deployment", "apps"), "prod", "api", deploy, topo, mockResourceProvider{hpas: []*autoscalingv2.HorizontalPodAutoscaler{hpa}}, nil, nil)
		extras := &topology.RelationshipExtras{ScalerManagers: map[resourceid.Ref]resourceid.Ref{scaler: manager}}
		rc := Build(context.Background(), deploy, Options{Tier: TierBasic, Relationships: rel, RelationshipExtras: extras, AccessChecker: kindDecider{kind: "ScaledObject", decision: tc.decision}, Provider: mockResourceProvider{hpas: []*autoscalingv2.HorizontalPodAutoscaler{hpa}}})
		if len(rc.ScaledBy) != 1 {
			t.Fatalf("%v: scaledBy = %+v", tc.decision, rc.ScaledBy)
		}
		if listed := rc.ScaledBy[0].ManagedBy != nil; listed != tc.listed {
			t.Errorf("%v: managedBy = %+v", tc.decision, rc.ScaledBy[0].ManagedBy)
		}
		marked := OmittedReason("")
		for _, o := range rc.Omitted {
			if o.Field == "scaledBy.managedBy" {
				marked = o.Reason
			}
		}
		if marked != tc.reason {
			t.Errorf("%v: scaledBy.managedBy omitted %q, want %q", tc.decision, marked, tc.reason)
		}
	}
}

// kindDecider decides kind as decision and allows the rest.
type kindDecider struct {
	kind     string
	decision ownership.Decision
}

func (d kindDecider) CanRead(ctx context.Context, group, kind, namespace string) bool {
	return d.DecideRead(ctx, group, kind, namespace) == ownership.Allowed
}
func (d kindDecider) DecideRead(_ context.Context, _, kind, _ string) ownership.Decision {
	if kind == d.kind {
		return d.decision
	}
	return ownership.Allowed
}

// kagent writes a discovery error's URL, query token included, into a
// RemoteMCPServer's condition message; the status summary MCP get_resource
// and the REST AI context return carries it redacted. Another group's
// message is left as written.
func TestBuild_StatusSummaryRedactsKagentConditionURLs(t *testing.T) {
	const message = `Failed to connect to MCP server: failed to connect MCP client: calling "initialize": sending "initialize": rejected by transport: Post "http://user:***@no-such-mcp.radar-kagent-spike.svc.cluster.local:9999/mcp?token=FAKEQUERY": dial tcp: lookup no-such-mcp.radar-kagent-spike.svc.cluster.local: no such host`
	server := func(apiVersion string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": apiVersion,
			"kind":       "RemoteMCPServer",
			"metadata":   map[string]interface{}{"name": "spike-literal-header", "namespace": "kagent"},
			"status": map[string]interface{}{"conditions": []interface{}{
				map[string]interface{}{"type": "Accepted", "status": "False", "reason": "DiscoveryFailed", "message": message},
			}},
		}}
	}
	rc := fixtureContext(context.Background(), server("api.kagent.dev/v1alpha3"), nil, Options{Tier: TierBasic, AccessChecker: allowAllChecker{}})
	if rc.StatusSummary == nil || len(rc.StatusSummary.Conditions) != 1 {
		t.Fatalf("StatusSummary: %+v", rc.StatusSummary)
	}
	got := rc.StatusSummary.Conditions[0].Message
	if strings.Contains(got, "FAKEQUERY") || strings.Contains(got, "user:") || !strings.Contains(got, "no-such-mcp.radar-kagent-spike.svc.cluster.local:9999/mcp?[REDACTED]") {
		t.Errorf("kagent message = %q", got)
	}
	other := fixtureContext(context.Background(), server("example.com/v1"), nil, Options{Tier: TierBasic, AccessChecker: allowAllChecker{}})
	if got := other.StatusSummary.Conditions[0].Message; !strings.Contains(got, "user:***@") {
		t.Errorf("another group's message changed: %q", got)
	}
}

func TestJobSummaryBackoffLimit(t *testing.T) {
	limit := func(v int32) *int32 { return &v }
	for _, tc := range []struct {
		name string
		spec batchv1.JobSpec
		want string
	}{
		{"default", batchv1.JobSpec{}, `{"completions":1,"parallelism":1,"backoffLimit":6}`},
		{"explicit zero", batchv1.JobSpec{BackoffLimit: limit(0)}, `{"completions":1,"parallelism":1,"backoffLimit":0}`},
		{"zero with a per-index limit", batchv1.JobSpec{BackoffLimit: limit(0), BackoffLimitPerIndex: limit(2)}, `{"completions":1,"parallelism":1,"backoffLimit":0,"backoffLimitPerIndex":2}`},
		{"per-index limit, defaults not applied", batchv1.JobSpec{BackoffLimitPerIndex: limit(1)}, `{"completions":1,"parallelism":1,"backoffLimitPerIndex":1}`},
		{"per-index limit only", batchv1.JobSpec{BackoffLimit: limit(math.MaxInt32), BackoffLimitPerIndex: limit(0)}, `{"completions":1,"parallelism":1,"backoffLimitPerIndex":0}`},
	} {
		got, err := json.Marshal(buildJobSummary(&batchv1.Job{Spec: tc.spec}))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

type idleServiceBackends struct{ mockServiceBackends }

func (idleServiceBackends) ServiceBackedByIdleDaemonSet(*corev1.Service) bool { return true }

type restingCanaryBackends struct{ mockServiceBackends }

func (restingCanaryBackends) ServiceOfRestingFlaggerCanary(*corev1.Service) bool { return true }

func TestBuild_Service_FlaggerCanaryAtRest(t *testing.T) {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "api-canary", Namespace: "prod"},
		Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "api"}},
	}
	for _, tc := range []struct {
		name    string
		checker RefAccessChecker
		pods    mockServiceBackends
		atRest  bool
	}{
		{"explains the empty Service", allowAllChecker{}, nil, true},
		{"pods the caller can't read", denyChecker{kind: "Pod", namespace: "prod"}, mockServiceBackends{readyPod("api-1", "prod", map[string]string{"app": "api"}, true)}, false},
	} {
		s := fixtureContext(context.Background(), svc, nil, Options{Tier: TierBasic, AccessChecker: tc.checker, ServiceBackends: restingCanaryBackends{tc.pods}}).ServiceSummary
		if s.FlaggerCanaryAtRest != tc.atRest || slices.Contains(s.Warnings, ServiceWarningNoSelectedPods) == tc.atRest || s.SelectedPods == nil || s.SelectedPods.Total != 0 {
			t.Errorf("%s: ServiceSummary = %+v, want at rest %v", tc.name, s, tc.atRest)
		}
	}
}

func TestBuild_Service_DaemonSetWithNoMatchingNodes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		checker RefAccessChecker
		pods    mockServiceBackends
		idle    bool
	}{
		{"explains the empty Service", allowAllChecker{}, nil, true},
		{"pods the caller can't read", denyChecker{kind: "Pod", namespace: "prod"}, mockServiceBackends{readyPod("api-1", "prod", map[string]string{"app": "api"}, true)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"},
				Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "api"}},
			}
			s := fixtureContext(context.Background(), svc, nil, Options{Tier: TierBasic, AccessChecker: tc.checker, ServiceBackends: idleServiceBackends{tc.pods}}).ServiceSummary
			if s.SelectedPods == nil || s.SelectedPods.Total != 0 {
				t.Fatalf("SelectedPods = %+v, want the zero count kept", s.SelectedPods)
			}
			if s.DaemonSetHasNoMatchingNodes != tc.idle || slices.Contains(s.Warnings, ServiceWarningNoSelectedPods) == tc.idle {
				t.Fatalf("ServiceSummary = %+v, want idle %v", s, tc.idle)
			}
		})
	}
}
