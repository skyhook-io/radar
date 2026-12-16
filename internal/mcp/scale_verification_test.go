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
	count := int32(3)
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", UID: "uid-web", ResourceVersion: "13", Generation: 2},
		Spec:       appsv1.DeploymentSpec{Replicas: &count, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}},
		Status:     appsv1.DeploymentStatus{ObservedGeneration: 2, Replicas: 3, UpdatedReplicas: 3, AvailableReplicas: 3, ReadyReplicas: 3},
	}
	if err := k8s.InitTestResourceCache(fake.NewSimpleClientset(fixtureNamespaces(deploy)...)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	obj := deploymentObj("web", 2, 2, 3, 3, 3, 3)
	if err := unstructured.SetNestedField(obj.Object, int64(3), "status", "readyReplicas"); err != nil {
		t.Fatal(err)
	}
	w := waitForInput{Kind: "Deployment", Group: "apps", Name: "web", Namespace: "shop", UID: "uid-web", Condition: "rollout"}
	wait, _, err := waitFor(t.Context(), waitDynamic(obj), w)
	if err != nil {
		t.Fatal(err)
	}
	g := getResourceInput{Kind: "Deployment", Group: "apps", Name: "web", Namespace: "shop", Include: "identity", Context: "none"}
	read, _, err := handleGetResource(t.Context(), nil, g)
	if err != nil {
		t.Fatal(err)
	}
	// Without CRD discovery the issues tool reports incomplete coverage.
	i := issuesInput{Namespace: "shop"}
	partial, _, err := handleIssuesTool(t.Context(), nil, i)
	if err != nil {
		t.Fatal(err)
	}
	if err := k8s.InitTestDynamicResourceCache(waitDynamic(), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	discovered := make(chan struct{})
	dc := k8s.GetDynamicResourceCache()
	dc.OnCRDDiscoveryComplete(func() { close(discovered) })
	dc.DiscoverAllCRDs()
	select {
	case <-discovered:
	case <-time.After(5 * time.Second):
		t.Fatal("empty CRD discovery did not complete")
	}
	issues, _, err := handleIssuesTool(t.Context(), nil, i)
	if err != nil {
		t.Fatal(err)
	}

	v := scaleverify.Check{Namespace: "shop", Name: "web", Kind: "Deployment", Group: "apps", UID: "uid-web", Replicas: 3, Since: time.Now().UTC()}
	for _, row := range []struct {
		tool  string
		input any
		text  string
	}{
		{"wait_for", w, extractText(t, wait)}, {"get_resource", g, extractText(t, read)}, {"issues", i, extractText(t, partial)},
	} {
		args, err := json.Marshal(row.input)
		if err != nil {
			t.Fatal(err)
		}
		v.Observe(row.tool, string(args), row.text, row.tool, true)
	}
	refs := []investigation.EvidenceItem{{Status: investigation.Linked, Ref: "wait_for"}, {Status: investigation.Linked, Ref: "get_resource"}, {Status: investigation.Linked, Ref: "issues", Role: investigation.RoleSymptom}}
	if v.Assess(refs).Supported {
		t.Fatal("incomplete issue coverage supported recovery")
	}
	args, err := json.Marshal(i)
	if err != nil {
		t.Fatal(err)
	}
	v.Observe("issues", string(args), extractText(t, issues), "complete", true)
	refs[2].Ref = "complete"
	got := v.Assess(refs)
	if !got.Supported {
		t.Fatalf("missing scale evidence: %s\n%s\n%s\n%s", got.Inconclusive.Summary, extractText(t, wait), extractText(t, read), extractText(t, issues))
	}
}
