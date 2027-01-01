package audit

import (
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestServicesEmptyOnPurposeAreNotFindings(t *testing.T) {
	defer k8s.ResetTestState()
	zero, yes := int32(0), true
	template := func(app string) corev1.PodTemplateSpec {
		return corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": app}}}
	}
	selector := func(app string) *metav1.LabelSelector {
		return &metav1.LabelSelector{MatchLabels: map[string]string{"app": app}}
	}
	service := func(name, app string) *corev1.Service {
		return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop"}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": app}}}
	}
	canary := service("web-canary", "web")
	canary.OwnerReferences = []metav1.OwnerReference{{APIVersion: "flagger.app/v1beta1", Kind: "Canary", Name: "web", UID: "c", Controller: &yes}}
	if err := k8s.InitTestResourceCache(fake.NewClientset(canary, service("gpu", "gpu"), service("parked", "parked"),
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop"}, Spec: appsv1.DeploymentSpec{Replicas: &zero, Selector: selector("web"), Template: template("web")}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "parked", Namespace: "shop"}, Spec: appsv1.DeploymentSpec{Replicas: &zero, Selector: selector("parked"), Template: template("parked")}},
		&appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "gpu", Namespace: "shop"}, Spec: appsv1.DaemonSetSpec{Template: template("gpu")}},
	)); err != nil {
		t.Fatal(err)
	}
	if err := k8s.InitTestWatchedResources([]k8s.APIResource{{Group: "flagger.app", Version: "v1beta1", Kind: "Canary", Name: "canaries", Namespaced: true, Verbs: []string{"list", "watch"}}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "flagger.app/v1beta1", "kind": "Canary",
			"metadata": map[string]any{"name": "web", "namespace": "shop", "uid": "c"},
			"spec":     map[string]any{"targetRef": map[string]any{"kind": "Deployment", "name": "web"}},
			"status":   map[string]any{"phase": "Succeeded", "canaryWeight": int64(0)},
		}}); err != nil {
		t.Fatal(err)
	}
	var flagged []string
	for _, f := range RunFromCache(k8s.GetResourceCache(), []string{"shop"}, nil).Findings {
		if f.CheckID == "serviceNoMatchingPods" {
			flagged = append(flagged, f.Name)
		}
	}
	if !slices.Equal(flagged, []string{"parked"}) {
		t.Errorf("flagged %v, want only the Service somebody scaled down by hand", flagged)
	}
}
