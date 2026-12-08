package k8s

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/pkg/k8score"
)

func TestResourceCacheReadablePodsByNode(t *testing.T) {
	pod := func(ns, name, node string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec:       corev1.PodSpec{NodeName: node},
		}
	}
	client := fake.NewClientset(
		pod("alpha", "a1", "node-1"),
		pod("beta", "b1", "node-1"),
		pod("secret", "s1", "node-1"),
		pod("alpha", "other-node", "node-2"),
		pod("alpha", "unscheduled", ""),
	)

	podNames := func(pods []*corev1.Pod) []string {
		out := make([]string, 0, len(pods))
		for _, p := range pods {
			out = append(out, p.Namespace+"/"+p.Name)
		}
		slices.Sort(out)
		return out
	}

	t.Run("cluster-wide cache filters by nodeName and allowedNamespaces", func(t *testing.T) {
		ResetResourceCache()
		t.Cleanup(ResetResourceCache)
		if err := InitTestResourceCache(client); err != nil {
			t.Fatal(err)
		}
		cache := GetResourceCache()

		all, ok := cache.ReadablePodsByNode("node-1", nil)
		if !ok || !slices.Equal(podNames(all), []string{"alpha/a1", "beta/b1", "secret/s1"}) {
			t.Fatalf("all = %v, %v; want alpha/a1, beta/b1, secret/s1", podNames(all), ok)
		}

		filtered, ok := cache.ReadablePodsByNode("node-1", []string{"alpha", "beta"})
		if !ok || !slices.Equal(podNames(filtered), []string{"alpha/a1", "beta/b1"}) {
			t.Fatalf("filtered = %v, %v; want alpha/a1, beta/b1 (no secret/s1)", podNames(filtered), ok)
		}

		denied, ok := cache.ReadablePodsByNode("node-1", []string{})
		if !ok || len(denied) != 0 {
			t.Fatalf("empty allowed namespaces = %v, %v; want empty, true", podNames(denied), ok)
		}

		unsched, ok := cache.ReadablePodsByNode("", nil)
		if !ok || len(unsched) != 0 {
			t.Fatalf("empty nodeName = %v, %v; want empty, true", podNames(unsched), ok)
		}
	})

	t.Run("namespace-scoped cache isolates collected namespaces", func(t *testing.T) {
		ResetResourceCache()
		t.Cleanup(ResetResourceCache)
		if err := InitScopedTestResourceCacheNamespaces(
			client,
			map[string]k8score.ResourceScope{
				k8score.Nodes: {Enabled: true},
				k8score.Pods:  {Enabled: true, Namespace: "alpha"},
			},
			map[string][]string{k8score.Pods: {"alpha", "beta"}},
		); err != nil {
			t.Fatal(err)
		}
		cache := GetResourceCache()

		got, ok := cache.ReadablePodsByNode("node-1", []string{"alpha"})
		if !ok || !slices.Equal(podNames(got), []string{"alpha/a1"}) {
			t.Fatalf("alpha = %v, %v; want [alpha/a1]", podNames(got), ok)
		}

		if _, ok := cache.ReadablePodsByNode("node-1", []string{"secret"}); ok {
			t.Fatal("uncovered namespace must return ok=false")
		}
	})
}
