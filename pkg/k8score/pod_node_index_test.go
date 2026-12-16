package k8score

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apiruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientfeatures "k8s.io/client-go/features"
	clientfeaturestesting "k8s.io/client-go/features/testing"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func scheduledPod(namespace, name, nodeName string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      name,
			UID:       types.UID("uid-" + namespace + "-" + name),
		},
		Spec: corev1.PodSpec{NodeName: nodeName},
	}
}

func TestPodNodeNames(t *testing.T) {
	bound := scheduledPod("alpha", "p1", "node-a")
	if got, err := podNodeNames(bound); err != nil || !slices.Equal(got, []string{"node-a"}) {
		t.Fatalf("bound pod = %v, %v; want [node-a], nil", got, err)
	}
	unscheduled := scheduledPod("alpha", "pending", "")
	if got, err := podNodeNames(unscheduled); err != nil || got != nil {
		t.Fatalf("unscheduled pod = %v, %v; want nil, nil", got, err)
	}
	if got, err := podNodeNames((*corev1.Pod)(nil)); err != nil || got != nil {
		t.Fatalf("nil pod = %v, %v; want nil, nil", got, err)
	}
	if got, err := podNodeNames(&corev1.ConfigMap{}); err != nil || got != nil {
		t.Fatalf("non-pod = %v, %v; want nil, nil", got, err)
	}
	if allocs := testing.AllocsPerRun(100, func() { _, _ = podNodeNames(bound) }); allocs > 1 {
		t.Errorf("bound pod: %v allocs, want <= 1", allocs)
	}
	if allocs := testing.AllocsPerRun(100, func() { _, _ = podNodeNames(unscheduled) }); allocs != 0 {
		t.Errorf("unscheduled pod: %v allocs, want 0", allocs)
	}
}

func TestReadablePodsByNodeAcrossScopesAndPaging(t *testing.T) {
	allPods := []*corev1.Pod{
		scheduledPod("alpha", "a-n1-1", "node-1"),
		scheduledPod("alpha", "a-n1-2", "node-1"),
		scheduledPod("alpha", "a-n2", "node-2"),
		scheduledPod("alpha", "a-pending", ""),
		scheduledPod("beta", "b-n1", "node-1"),
		scheduledPod("beta", "b-pending", ""),
		scheduledPod("gamma", "g-n1", "node-1"),
	}
	objs := make([]apiruntime.Object, len(allPods))
	for i, p := range allPods {
		objs[i] = p
	}

	cases := []struct {
		name           string
		cfg            CacheConfig
		wantAllOnNode1 []string
		wantAlphaOnly  []string
		gammaCovered   bool
	}{
		{
			name:           "cluster-wide",
			cfg:            CacheConfig{ResourceTypes: map[string]bool{Pods: true}},
			wantAllOnNode1: []string{"a-n1-1", "a-n1-2", "b-n1", "g-n1"},
			wantAlphaOnly:  []string{"a-n1-1", "a-n1-2"},
			gammaCovered:   true,
		},
		{
			name:           "cluster-wide paged",
			cfg:            CacheConfig{ResourceTypes: map[string]bool{Pods: true}, ListPageSize: 2},
			wantAllOnNode1: []string{"a-n1-1", "a-n1-2", "b-n1", "g-n1"},
			wantAlphaOnly:  []string{"a-n1-1", "a-n1-2"},
			gammaCovered:   true,
		},
		{
			name: "single namespace",
			cfg: CacheConfig{
				ResourceScopes: map[string]ResourceScope{
					Pods: {Enabled: true, Namespace: "alpha"},
				},
			},
			wantAllOnNode1: []string{"a-n1-1", "a-n1-2"},
			wantAlphaOnly:  []string{"a-n1-1", "a-n1-2"},
			gammaCovered:   false,
		},
		{
			name: "multi-namespace partitioned",
			cfg: CacheConfig{
				ResourceScopes: map[string]ResourceScope{
					Pods: {Enabled: true, Namespace: "alpha"},
				},
				ResourceScopeNamespaces: map[string][]string{
					Pods: {"alpha", "beta"},
				},
			},
			wantAllOnNode1: []string{"a-n1-1", "a-n1-2", "b-n1"},
			wantAlphaOnly:  []string{"a-n1-1", "a-n1-2"},
			gammaCovered:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewClientset(objs...)
			var pagedListCalls atomic.Int32
			if tc.cfg.ListPageSize > 0 {
				clientfeaturestesting.SetFeatureDuringTest(t, clientfeatures.WatchListClient, false)
				pageSize := int(tc.cfg.ListPageSize)
				client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, apiruntime.Object, error) {
					page := int(pagedListCalls.Add(1)) - 1
					start := page * pageSize
					list := &corev1.PodList{ListMeta: metav1.ListMeta{ResourceVersion: "1"}}
					if start >= len(allPods) {
						return true, list, nil
					}
					end := min(start+pageSize, len(allPods))
					for _, p := range allPods[start:end] {
						list.Items = append(list.Items, *p.DeepCopy())
					}
					if end < len(allPods) {
						list.Continue = strconv.Itoa(end)
					}
					return true, list, nil
				})
			}
			cfg := tc.cfg
			cfg.Client = client
			rc, err := NewResourceCache(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Stop()
			if tc.cfg.ListPageSize > 0 && pagedListCalls.Load() < 4 {
				t.Fatalf("expected multi-page list (>=4 pages for 7 pods at pageSize=2), got %d calls", pagedListCalls.Load())
			}

			all, ok := rc.ReadablePodsByNode("node-1", nil)
			if !ok || !slices.Equal(names(all), tc.wantAllOnNode1) {
				t.Fatalf("node-1 whole scope = %v, %v; want %v", names(all), ok, tc.wantAllOnNode1)
			}

			alpha, ok := rc.ReadablePodsByNode("node-1", []string{"alpha"})
			if !ok || !slices.Equal(names(alpha), tc.wantAlphaOnly) {
				t.Fatalf("node-1 alpha = %v, %v; want %v", names(alpha), ok, tc.wantAlphaOnly)
			}

			// Duplicate namespaces must not duplicate Pods.
			dup, ok := rc.ReadablePodsByNode("node-1", []string{"alpha", "alpha"})
			if !ok || !slices.Equal(names(dup), tc.wantAlphaOnly) {
				t.Fatalf("node-1 duplicate namespaces = %v, %v; want %v", names(dup), ok, tc.wantAlphaOnly)
			}

			// Non-nil empty namespace list means zero namespace access — never cluster-wide.
			none, ok := rc.ReadablePodsByNode("node-1", []string{})
			if !ok || len(none) != 0 {
				t.Fatalf("node-1 empty namespaces = %v, %v; want empty, true", names(none), ok)
			}

			// Unscheduled Pods must never match an empty nodeName lookup.
			emptyNode, ok := rc.ReadablePodsByNode("", nil)
			if !ok || len(emptyNode) != 0 {
				t.Fatalf("empty nodeName = %v, %v; want empty, true", names(emptyNode), ok)
			}

			// Uncovered namespace must fail closed on scoped collectors.
			gamma, ok := rc.ReadablePodsByNode("node-1", []string{"gamma"})
			if tc.gammaCovered {
				if !ok || !slices.Equal(names(gamma), []string{"g-n1"}) {
					t.Fatalf("node-1 gamma = %v, %v; want [g-n1], true", names(gamma), ok)
				}
			} else if ok {
				t.Fatalf("node-1 uncovered gamma = %v, ok=true; want ok=false", names(gamma))
			}
		})
	}
}

func TestPodNodeIndexFollowsBindingAndDeletes(t *testing.T) {
	client := fake.NewClientset(scheduledPod("alpha", "p", ""))
	rc, err := NewResourceCache(CacheConfig{Client: client, ResourceTypes: map[string]bool{Pods: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Stop()

	if got, ok := rc.ReadablePodsByNode("node-1", nil); !ok || len(got) != 0 {
		t.Fatalf("before bind: got %v, %v; want empty, true", names(got), ok)
	}

	ctx := context.Background()
	bound := scheduledPod("alpha", "p", "node-1")
	if _, err := client.CoreV1().Pods("alpha").Update(ctx, bound, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "pod bind indexed", func() bool {
		got, ok := rc.ReadablePodsByNode("node-1", nil)
		return ok && len(got) == 1 && got[0].Name == "p"
	})

	if err := client.CoreV1().Pods("alpha").Delete(ctx, "p", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "pod delete unindexed", func() bool {
		got, ok := rc.ReadablePodsByNode("node-1", nil)
		return ok && len(got) == 0
	})
}

func TestReadablePodsByNodeRefusesDisabledNilOrUnloadedStore(t *testing.T) {
	var nilCache *ResourceCache
	if _, ok := nilCache.ReadablePodsByNode("node-1", nil); ok {
		t.Fatal("nil cache must return ok=false")
	}

	// Disabled Pods kind.
	rcDisabled, err := NewResourceCache(CacheConfig{Client: fake.NewClientset(), ResourceTypes: map[string]bool{Nodes: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer rcDisabled.Stop()
	if _, ok := rcDisabled.ReadablePodsByNode("node-1", nil); ok {
		t.Fatal("disabled Pods kind must return ok=false")
	}

	// Unsynced Pods store.
	client := fake.NewClientset()
	client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, apiruntime.Object, error) {
		return true, nil, errors.New("initial list held")
	})
	rcPending, err := NewResourceCache(CacheConfig{
		Client:        client,
		ResourceTypes: map[string]bool{Nodes: true, Pods: true},
		DeferredTypes: map[string]bool{Pods: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rcPending.Stop()
	if _, ok := rcPending.ReadablePodsByNode("node-1", nil); ok {
		t.Fatal("unsynced Pods store must return ok=false")
	}
	if _, ok := rcPending.ReadablePodsByNode("node-1", []string{"alpha"}); ok {
		t.Fatal("unsynced Pods store for namespace must return ok=false")
	}
	if _, ok := rcPending.ReadablePodsByNode("", nil); ok {
		t.Fatal("unsynced Pods store for empty nodeName must return ok=false")
	}
}
