package topology

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPodRelationshipsNameTheDeploymentAboveTheirReplicaSet(t *testing.T) {
	ctrl := true
	owner := func(apiVersion, kind, name string) []metav1.OwnerReference {
		return []metav1.OwnerReference{{APIVersion: apiVersion, Kind: kind, Name: name, Controller: &ctrl}}
	}
	provider := &mockProvider{
		deployments: []*appsv1.Deployment{{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team"}}},
		replicaSets: []*appsv1.ReplicaSet{{ObjectMeta: metav1.ObjectMeta{Name: "web-abc", Namespace: "team", OwnerReferences: owner("apps/v1", "Deployment", "web")}}},
		pods:        []*corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "web-abc-1", Namespace: "team", OwnerReferences: owner("apps/v1", "ReplicaSet", "web-abc")}}},
	}
	opts := DefaultBuildOptions()
	opts.IncludeReplicaSets = true
	topo, err := NewBuilder(provider).Build(opts)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	rel := GetRelationshipsWithObject("Pod", "team", "web-abc-1", nil, topo, nil, nil, IndexByResource(topo))
	if rel == nil || rel.Deployment == nil || rel.Deployment.Name != "web" {
		t.Fatalf("Pod relationships = %+v, want Deployment web above its ReplicaSet", rel)
	}
	dep := GetRelationshipsWithObject("Deployment", "team", "web", nil, topo, nil, nil, IndexByResource(topo))
	if dep == nil || len(dep.Pods) != 1 || dep.Pods[0].Name != "web-abc-1" {
		t.Errorf("Deployment pods = %+v", dep)
	}
}

// With ReplicaSets collapsed (the main Topology page), a ReplicaSet no
// Deployment or Rollout owns is still drawn and its pods attach to it; a
// Deployment's ReplicaSet still collapses into the Deployment.
func TestStandaloneReplicaSetIsDrawnWhenReplicaSetsCollapse(t *testing.T) {
	ctrl := true
	owner := func(apiVersion, kind, name string) []metav1.OwnerReference {
		return []metav1.OwnerReference{{APIVersion: apiVersion, Kind: kind, Name: name, Controller: &ctrl}}
	}
	provider := &mockProvider{
		deployments: []*appsv1.Deployment{{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team"}}},
		replicaSets: []*appsv1.ReplicaSet{
			{ObjectMeta: metav1.ObjectMeta{Name: "web-abc", Namespace: "team", OwnerReferences: owner("apps/v1", "Deployment", "web")}},
			{ObjectMeta: metav1.ObjectMeta{Name: "app-1-rs", Namespace: "team"}},
		},
		pods: []*corev1.Pod{
			{ObjectMeta: metav1.ObjectMeta{Name: "web-abc-1", Namespace: "team", OwnerReferences: owner("apps/v1", "ReplicaSet", "web-abc")}},
			{ObjectMeta: metav1.ObjectMeta{Name: "app-1-rs-x", Namespace: "team", OwnerReferences: owner("apps/v1", "ReplicaSet", "app-1-rs")}},
		},
	}
	topo, err := NewBuilder(provider).Build(DefaultBuildOptions())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	nodes := map[string]Node{}
	for _, n := range topo.Nodes {
		nodes[n.ID] = n
	}
	if _, ok := nodes["replicaset/team/web-abc"]; ok {
		t.Error("a Deployment's ReplicaSet was drawn with ReplicaSets collapsed")
	}
	rs, ok := nodes["replicaset/team/app-1-rs"]
	if !ok || rs.Data["standalone"] != true {
		t.Fatalf("standalone ReplicaSet node = %+v, %v", rs, ok)
	}
	parents := map[string]string{}
	for _, e := range topo.Edges {
		if e.Type == EdgeManages && strings.HasPrefix(e.Target, "pod/") {
			parents[e.Target] = e.Source
		}
	}
	if parents["pod/team/app-1-rs-x"] != "replicaset/team/app-1-rs" || parents["pod/team/web-abc-1"] != "deployment/team/web" {
		t.Errorf("pod parents = %v", parents)
	}
}

// A standalone ReplicaSet scaled to zero is still the workload: it stays,
// and its terminating pods stay attached. A Deployment's zero-replica
// revision is still dropped.
func TestStandaloneReplicaSetAtZeroReplicasStays(t *testing.T) {
	ctrl := true
	zero := int32(0)
	owner := func(apiVersion, kind, name string) []metav1.OwnerReference {
		return []metav1.OwnerReference{{APIVersion: apiVersion, Kind: kind, Name: name, Controller: &ctrl}}
	}
	provider := &mockProvider{
		deployments: []*appsv1.Deployment{{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team"}}},
		replicaSets: []*appsv1.ReplicaSet{
			{ObjectMeta: metav1.ObjectMeta{Name: "web-old", Namespace: "team", OwnerReferences: owner("apps/v1", "Deployment", "web")}, Spec: appsv1.ReplicaSetSpec{Replicas: &zero}},
			{ObjectMeta: metav1.ObjectMeta{Name: "app-1-rs", Namespace: "team"}, Spec: appsv1.ReplicaSetSpec{Replicas: &zero}},
		},
		pods: []*corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "app-1-rs-x", Namespace: "team", OwnerReferences: owner("apps/v1", "ReplicaSet", "app-1-rs")}}},
	}
	opts := DefaultBuildOptions()
	opts.IncludeReplicaSets = true
	topo, err := NewBuilder(provider).Build(opts)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	ids := map[string]bool{}
	for _, n := range topo.Nodes {
		ids[n.ID] = true
	}
	if !ids["replicaset/team/app-1-rs"] || ids["replicaset/team/web-old"] {
		t.Fatalf("nodes %v", ids)
	}
	attached := false
	for _, e := range topo.Edges {
		attached = attached || (e.Source == "replicaset/team/app-1-rs" && e.Target == "pod/team/app-1-rs-x")
	}
	if !attached {
		t.Error("the terminating pod isn't attached to its ReplicaSet")
	}
}
