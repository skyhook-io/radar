package mcp

import (
	"encoding/json"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/investigation"
	"github.com/skyhook-io/radar/pkg/investigation/scaleverify"
)

// Exercise the actual tool serializers. A change in a field name or omission
// rule must not silently turn every supported local check into inconclusive.
func TestScaleVerificationToolResults(t *testing.T) {
	t.Run("serving", func(t *testing.T) { checkScaleToolResults(t, 1) })
	t.Run("scaled to zero", func(t *testing.T) { checkScaleToolResults(t, 0) })
}

func checkScaleToolResults(t *testing.T, count int32) {
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", UID: "uid-web", ResourceVersion: "13", Generation: 2},
		Spec:       appsv1.DeploymentSpec{Replicas: &count, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}},
		Status:     appsv1.DeploymentStatus{ObservedGeneration: 2, Replicas: count, UpdatedReplicas: count, AvailableReplicas: count, ReadyReplicas: count},
	}
	objects := fixtureNamespaces(deploy)
	if err := k8s.InitTestResourceCache(fake.NewSimpleClientset(objects...)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	n := int64(count)
	obj := deploymentObj("web", 2, 2, n, n, n, n)
	if err := unstructured.SetNestedField(obj.Object, n, "status", "readyReplicas"); err != nil {
		t.Fatal(err)
	}
	w := waitForInput{Kind: "Deployment", Group: "apps", Name: "web", Namespace: "shop", UID: "uid-web", Condition: "rollout"}
	wait, _, err := waitFor(t.Context(), waitDynamic(obj), w)
	if err != nil {
		t.Fatal(err)
	}
	g := getResourceInput{Kind: "Deployment", Group: "apps", Name: "web", Namespace: "shop", Include: "identity"}
	read, _, err := handleGetResource(t.Context(), nil, g)
	if err != nil {
		t.Fatal(err)
	}
	v := scaleverify.Check{Namespace: "shop", Name: "web", Kind: "Deployment", Group: "apps", UID: "uid-web", Replicas: count, Since: time.Unix(1779999900, 0)}
	observe := func(tool string, input any, output, ref string) {
		t.Helper()
		args, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		v.Observe(tool, string(args), output, ref, true)
	}
	observe("wait_for", w, extractText(t, wait), "wait")
	observe("get_resource", g, extractText(t, read), "read")
	for _, mode := range []string{"", "none"} {
		g.Include, g.Context = "", mode
		contextRead, _, err := handleGetResource(t.Context(), nil, g)
		if err != nil {
			t.Fatal(err)
		}
		observe("get_resource", g, extractText(t, contextRead), "context-"+mode)
	}
	observe("get_events", map[string]string{"namespace": "shop"}, "New pods scheduled", "events")
	got := v.Assess([]investigation.EvidenceItem{
		{Status: investigation.Linked, Ref: "wait"},
		{Status: investigation.Linked, Ref: "read"},
		{Status: investigation.Linked, Ref: "events", Role: investigation.RoleSymptom, Claim: "Scheduling events show the pending pods were assigned."},
	})
	if !got.Supported {
		t.Fatalf("tool results failed verification: %+v", got)
	}
}
