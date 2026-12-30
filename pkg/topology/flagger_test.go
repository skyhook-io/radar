package topology

import (
	"encoding/json"
	"fmt"
	"github.com/skyhook-io/radar/pkg/health"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"maps"
	"os"
	"testing"
)

func TestFlaggerCanariesAreDrawnBesideTheirTarget(t *testing.T) {
	canaries := schema.GroupVersionResource{Group: "flagger.app", Version: "v1beta1", Resource: "canaries"}
	canary := func(name, target string, owners ...metav1.OwnerReference) *unstructured.Unstructured {
		obj := genericIdentityObject(canaries, "Canary", "test", name, owners...)
		obj.Object["spec"] = map[string]any{"targetRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": target}}
		obj.Object["status"] = map[string]any{"phase": "WaitingPromotion"}
		return obj
	}
	dynamic := &genericIdentityDynamic{
		watched: []schema.GroupVersionResource{canaries},
		kinds:   map[schema.GroupVersionResource]string{canaries: "Canary"},
		resources: map[schema.GroupVersionResource][]*unstructured.Unstructured{canaries: {
			canary("podinfo", "podinfo"),
			canary("gone", "deleted"),
			canary("owned", "backend", metav1.OwnerReference{APIVersion: "apps/v1", Kind: "Deployment", Name: "operator"}),
		}},
		listCalls: map[schema.GroupVersionResource]int{},
	}
	nodes := []Node{
		{ID: "deployment/test/podinfo", Kind: KindDeployment, Name: "podinfo", Data: map[string]any{"namespace": "test"}},
		{ID: "deployment/test/backend", Kind: KindDeployment, Name: "backend", Data: map[string]any{"namespace": "test"}},
		{ID: "deployment/test/operator", Kind: KindDeployment, Name: "operator", Data: map[string]any{"namespace": "test"}},
	}

	nodes, edges, _ := (&Builder{dynamic: dynamic}).enrollGenericCRDNodes(nodes, nil, DefaultBuildOptions(), nil)

	for _, id := range []string{"canary/test/podinfo/flagger.app", "canary/test/gone/flagger.app", "canary/test/owned/flagger.app"} {
		node := nodeByID(nodes, id)
		if node == nil {
			t.Fatalf("missing %s: %+v", id, nodes)
		}
		if awaiting, _ := node.Data["awaiting"].(map[string]any); awaiting["label"] != "Waiting for promotion" {
			t.Errorf("%s awaiting = %v", id, node.Data["awaiting"])
		}
	}
	want := map[[2]string]bool{
		{"canary/test/podinfo/flagger.app", "deployment/test/podinfo"}: true,
		{"canary/test/owned/flagger.app", "deployment/test/backend"}:   true,
		{"deployment/test/operator", "canary/test/owned/flagger.app"}:  true,
	}
	got := map[[2]string]bool{}
	for _, edge := range edges {
		if edge.Type == EdgeManages {
			got[[2]string{edge.Source, edge.Target}] = true
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("manages edges = %v, want %v", got, want)
	}
}

func TestFlaggerCanariesAtAGateOrWithADrawnTargetSkipTheGenericCRDCap(t *testing.T) {
	canaries := schema.GroupVersionResource{Group: "flagger.app", Version: "v1beta1", Resource: "canaries"}
	var objects []*unstructured.Unstructured
	var workloads []Node
	for i := range 60 {
		name := fmt.Sprintf("app-%02d", i)
		obj := genericIdentityObject(canaries, "Canary", "test", name)
		obj.Object["spec"] = map[string]any{"targetRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": name}}
		objects = append(objects, obj)
		workloads = append(workloads, Node{ID: "deployment/test/" + name, Kind: KindDeployment, Name: name, Data: map[string]any{"namespace": "test"}})
	}
	objects[59].Object["status"] = map[string]any{"phase": "WaitingPromotion"}
	for i := range 5 {
		objects = append(objects, genericIdentityObject(canaries, "Canary", "test", fmt.Sprintf("untargeted-%d", i)))
	}
	waitingUntargeted := genericIdentityObject(canaries, "Canary", "test", "waiting-untargeted")
	waitingUntargeted.Object["status"] = map[string]any{"phase": "Waiting"}
	objects = append(objects, waitingUntargeted)
	dynamic := &genericIdentityDynamic{
		watched:   []schema.GroupVersionResource{canaries},
		kinds:     map[schema.GroupVersionResource]string{canaries: "Canary"},
		resources: map[schema.GroupVersionResource][]*unstructured.Unstructured{canaries: objects},
		listCalls: map[schema.GroupVersionResource]int{},
	}

	nodes, _, _ := (&Builder{dynamic: dynamic}).enrollGenericCRDNodes(workloads, nil, DefaultBuildOptions(), nil)

	if drawn := len(nodes) - len(workloads); drawn != 61 {
		t.Fatalf("drew %d Canaries, want the 60 with a target and the waiting one without, the others capped", drawn)
	}
	for _, id := range []string{"canary/test/app-59/flagger.app", "canary/test/waiting-untargeted/flagger.app"} {
		if node := nodeByID(nodes, id); node == nil || node.Data["awaiting"] == nil {
			t.Fatalf("%s past the cap shows no gate", id)
		}
	}
}

func TestFlaggerTopologyHealthContract(t *testing.T) {
	raw, err := os.ReadFile("../health/testdata/flagger.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name   string
		Object unstructured.Unstructured
		Level  health.Level
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			if got := extractGenericStatus(&tc.Object); got != healthLevelToStatus(tc.Level) {
				t.Fatalf("got %s, want %s", got, tc.Level)
			}
		})
	}
}
