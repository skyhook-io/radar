package audit

import (
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	bp "github.com/skyhook-io/radar/pkg/audit"
)

func TestRunFromCacheDoesNotUseUngrantedNetworkPolicies(t *testing.T) {
	client := fake.NewClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "web"},
			Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}, Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "web"}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "app:1"}}},
			}},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: "b", Name: "api"},
			Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}}, Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "api"}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "app:1"}}},
			}},
		},
		&networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "web"},
			Spec:       networkingv1.NetworkPolicySpec{PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}},
		},
		&networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Namespace: "b", Name: "api"},
			Spec:       networkingv1.NetworkPolicySpec{PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}}},
		},
	)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	if err := k8s.InitTestDynamicResourceCache(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	cache := k8s.GetResourceCache()
	for _, tc := range []struct {
		name            string
		policyNS        []string
		wantEvaluated   bp.CheckCount
		wantMissing     bool
		wantCountRecord bool
	}{
		{name: "both namespaces granted", policyNS: []string{"a", "b"}, wantEvaluated: bp.CheckCount{Evaluated: 2, Passed: 2}, wantCountRecord: true},
		{name: "only one namespace granted", policyNS: []string{"a"}, wantEvaluated: bp.CheckCount{Evaluated: 1, Passed: 1}, wantCountRecord: true, wantMissing: true},
		{name: "no namespace granted", policyNS: []string{}, wantMissing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := &ReadScope{Namespaces: []string{"a", "b"}, NetworkPolicyNamespaces: tc.policyNS}
			results := RunFromCache(cache, []string{"a", "b"}, &RunOptions{Scope: scope})
			if slices.Contains(results.MissingInputs, "networkpolicies") != tc.wantMissing {
				t.Fatalf("missingInputs = %v, want networkpolicies missing=%v", results.MissingInputs, tc.wantMissing)
			}
			for _, finding := range results.Findings {
				if finding.CheckID == "networkPolicyMissing" {
					t.Fatalf("unreadable policies produced a finding: %+v", finding)
				}
			}
			got, ok := results.CheckCounts["networkPolicyMissing"]
			if ok != tc.wantCountRecord {
				t.Fatalf("networkPolicyMissing count present=%v, want %v (counts=%v)", ok, tc.wantCountRecord, results.CheckCounts)
			}
			if ok && got != tc.wantEvaluated {
				t.Fatalf("networkPolicyMissing counts = %+v, want %+v", got, tc.wantEvaluated)
			}
			if !ok && tc.wantCountRecord {
				t.Fatalf("networkPolicyMissing counts missing, want %+v", tc.wantEvaluated)
			}
		})
	}
}

func TestResolveReadScopeRecordsNetworkPolicyPermissions(t *testing.T) {
	scoped := ResolveReadScope(nil, []string{"b", "a"}, nil, func(group, resource, ns string) bool {
		return group == "" && resource == "networkpolicies" && ns == "a"
	}, []string{"a", "b", "c"})
	if scoped.NetworkPoliciesClusterWide {
		t.Fatal("namespace-only grant reported cluster-wide")
	}
	if !slices.Equal(scoped.NetworkPolicyNamespaces, []string{"a"}) {
		t.Fatalf("NetworkPolicyNamespaces = %v, want [a]", scoped.NetworkPolicyNamespaces)
	}

	clusterWide := ResolveReadScope(nil, nil, nil, func(group, resource, ns string) bool {
		return group == "" && resource == "networkpolicies" && ns == ""
	})
	if !clusterWide.NetworkPoliciesClusterWide {
		t.Fatal("cluster-wide NetworkPolicy grant not recorded")
	}

	denied := ResolveReadScope(nil, []string{"a"}, nil, func(group, resource, ns string) bool {
		return group == "" && resource == "networkpolicies" && ns == "b"
	}, []string{"b"})
	if denied.NetworkPoliciesClusterWide || denied.NetworkPolicyNamespaces == nil || len(denied.NetworkPolicyNamespaces) != 0 {
		t.Fatalf("denied scope = %+v, want non-nil empty NetworkPolicyNamespaces", denied)
	}
}
