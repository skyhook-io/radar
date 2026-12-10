package k8score

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes/fake"
)

// sharePodJSON is shaped like a replica as the apiserver serves it, with every
// field the sharer touches set.
const sharePodJSON = `{
  "apiVersion": "v1", "kind": "Pod",
  "metadata": {"name": %q, "namespace": %q, "labels": {"app": "web"}},
  "spec": {
    "nodeSelector": {"kubernetes.io/os": "linux", "pool": "general"},
    "tolerations": [
      {"key": "node.kubernetes.io/not-ready", "operator": "Exists", "effect": "NoExecute", "tolerationSeconds": 300},
      {"key": "dedicated", "operator": "Equal", "value": "web", "effect": "NoSchedule"}
    ],
    "resources": {"requests": {"cpu": "500m"}},
    "overhead": {"memory": "64Mi"},
    "initContainers": [{"name": "init", "image": "busybox", "resources": {"requests": {"cpu": "10m", "memory": "16Mi"}}}],
    "containers": [
      {"name": "app", "image": "web:1", "resources": {"requests": {"cpu": %q, "memory": "256Mi"}, "limits": {"memory": "512Mi"}}},
      {"name": "sidecar", "image": "proxy:1", "resources": {"requests": {"cpu": "100m", "memory": "64Mi"}, "limits": {"cpu": "1", "memory": "1Gi"}}}
    ],
    "ephemeralContainers": [{"name": "debug", "image": "busybox", "resources": {}}],
    "volumes": [
      {"name": "kube-api-access", "projected": {"defaultMode": 420, "sources": [
        {"serviceAccountToken": {"expirationSeconds": 3607, "path": "token"}},
        {"configMap": {"name": "kube-root-ca.crt", "items": [{"key": "ca.crt", "path": "ca.crt"}]}},
        {"downwardAPI": {"items": [{"path": "namespace", "fieldRef": {"apiVersion": "v1", "fieldPath": "metadata.namespace"}}]}}
      ]}},
      {"name": "config", "configMap": {"name": "web-config", "defaultMode": 420}},
      {"name": "certs", "secret": {"secretName": "web-tls", "defaultMode": 420}},
      {"name": "scratch", "emptyDir": {"sizeLimit": "1Gi"}}
    ]
  },
  "status": {
    "phase": "Running",
    "resources": {"requests": {"cpu": "500m"}},
    "allocatedResources": {"cpu": "500m"},
    "initContainerStatuses": [{"name": "init", "ready": false, "restartCount": 0, "image": "busybox", "imageID": "", "allocatedResources": {"cpu": "10m", "memory": "16Mi"}}],
    "containerStatuses": [
      {"name": "app", "ready": true, "restartCount": 0, "image": "web:1", "imageID": "",
       "allocatedResources": {"cpu": %q, "memory": "256Mi"},
       "resources": {"requests": {"cpu": %q, "memory": "256Mi"}, "limits": {"memory": "512Mi"}}}
    ],
    "ephemeralContainerStatuses": [{"name": "debug", "ready": false, "restartCount": 0, "image": "busybox", "imageID": "", "allocatedResources": {"cpu": "1"}}]
  }
}`

func decodeSharePod(t testing.TB, name, namespace, cpu string) *corev1.Pod {
	t.Helper()
	var pod corev1.Pod
	if err := json.Unmarshal(fmt.Appendf(nil, sharePodJSON, name, namespace, cpu, cpu, cpu), &pod); err != nil {
		t.Fatal(err)
	}
	return &pod
}

func sameMap[K comparable, V any](a, b map[K]V) bool {
	return a != nil && reflect.ValueOf(a).UnsafePointer() == reflect.ValueOf(b).UnsafePointer()
}

func sameSlice[T any](a, b []T) bool {
	return len(a) > 0 && &a[0] == &b[0]
}

func TestContentSharerKeepsContent(t *testing.T) {
	s := newContentSharer()
	for i, cpu := range []string{"250m", "250m", "2", "1500m"} {
		pod := decodeSharePod(t, fmt.Sprintf("web-%d", i), "shop", cpu)
		want := pod.DeepCopy()
		wantJSON, _ := json.Marshal(want)
		s.sharePod(pod)
		gotJSON, _ := json.Marshal(pod)
		if string(gotJSON) != string(wantJSON) {
			t.Fatalf("pod %d JSON changed:\n got %s\nwant %s", i, gotJSON, wantJSON)
		}
		if !reflect.DeepEqual(pod, want) {
			t.Fatalf("pod %d changed after sharing", i)
		}
	}
}

func TestContentSharerSharesRepeatedValues(t *testing.T) {
	s := newContentSharer()
	a := decodeSharePod(t, "web-a", "shop", "250m")
	b := decodeSharePod(t, "web-b", "other", "250m")
	c := decodeSharePod(t, "web-c", "shop", "750m")
	for _, p := range []*corev1.Pod{a, b, c} {
		s.sharePod(p)
	}

	shared := map[string]bool{
		"container requests":   sameMap(a.Spec.Containers[0].Resources.Requests, b.Spec.Containers[0].Resources.Requests),
		"container limits":     sameMap(a.Spec.Containers[1].Resources.Limits, b.Spec.Containers[1].Resources.Limits),
		"init requests":        sameMap(a.Spec.InitContainers[0].Resources.Requests, b.Spec.InitContainers[0].Resources.Requests),
		"pod requests":         sameMap(a.Spec.Resources.Requests, b.Spec.Resources.Requests),
		"overhead":             sameMap(a.Spec.Overhead, b.Spec.Overhead),
		"node selector":        sameMap(a.Spec.NodeSelector, b.Spec.NodeSelector),
		"tolerations":          sameSlice(a.Spec.Tolerations, b.Spec.Tolerations),
		"projected volume":     a.Spec.Volumes[0].Projected == b.Spec.Volumes[0].Projected,
		"status allocated":     sameMap(a.Status.AllocatedResources, b.Status.AllocatedResources),
		"status requests":      sameMap(a.Status.Resources.Requests, b.Status.Resources.Requests),
		"status container":     sameMap(a.Status.ContainerStatuses[0].Resources.Requests, b.Status.ContainerStatuses[0].Resources.Requests),
		"container allocated":  sameMap(a.Status.ContainerStatuses[0].AllocatedResources, b.Status.ContainerStatuses[0].AllocatedResources),
		"init allocated":       sameMap(a.Status.InitContainerStatuses[0].AllocatedResources, b.Status.InitContainerStatuses[0].AllocatedResources),
		"ephemeral allocated":  sameMap(a.Status.EphemeralContainerStatuses[0].AllocatedResources, b.Status.EphemeralContainerStatuses[0].AllocatedResources),
		"same list, two roles": sameMap(a.Spec.Resources.Requests, a.Status.AllocatedResources),
	}
	for name, ok := range shared {
		if !ok {
			t.Errorf("%s not shared between replicas", name)
		}
	}

	if sameMap(a.Spec.Containers[0].Resources.Requests, c.Spec.Containers[0].Resources.Requests) {
		t.Error("different requests share one map")
	}
	if !sameMap(a.Spec.Containers[1].Resources.Limits, c.Spec.Containers[1].Resources.Limits) {
		t.Error("identical sidecar limits not shared with a Pod whose app container differs")
	}
	if a.Spec.Volumes[3].EmptyDir == b.Spec.Volumes[3].EmptyDir {
		t.Error("emptyDir shared; its SizeLimit quantity is written by readers")
	}
	if sameMap(a.Labels, b.Labels) {
		t.Error("labels shared")
	}
}

func TestContentSharerOnlySharesIdenticalResourceLists(t *testing.T) {
	cases := []struct {
		name string
		a, b corev1.ResourceList
	}{
		// Same String, different Format: arithmetic on them prints differently.
		{"format", corev1.ResourceList{"cpu": *resource.NewQuantity(512, resource.BinarySI)}, corev1.ResourceList{"cpu": *resource.NewQuantity(512, resource.DecimalSI)}},
		// Same String, different representation, as a fake client hands them over.
		{"representation", corev1.ResourceList{"cpu": resource.MustParse("1000m")}, corev1.ResourceList{"cpu": resource.MustParse("1")}},
		// Decimal-backed quantities alias their decimal across copies.
		{"decimal-backed", corev1.ResourceList{"ephemeral-storage": resource.MustParse("1Pi")}, corev1.ResourceList{"ephemeral-storage": resource.MustParse("1Pi")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newContentSharer()
			a, b := s.resourceList(tc.a), s.resourceList(tc.b)
			if sameMap(a, b) {
				t.Fatal("lists that differ in Go share one map")
			}
			if !sameMap(b, tc.b) {
				t.Fatal("list was replaced by one that differs")
			}
		})
	}
}

func TestContentSharerSkipsUnsafeProjectedVolumes(t *testing.T) {
	s := newContentSharer()
	divisor := func() *corev1.ProjectedVolumeSource {
		return &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{DownwardAPI: &corev1.DownwardAPIProjection{
			Items: []corev1.DownwardAPIVolumeFile{{Path: "cpu", ResourceFieldRef: &corev1.ResourceFieldSelector{Resource: "limits.cpu", Divisor: resource.MustParse("1m")}}},
		}}}}
	}
	if s.projected(divisor()) == s.projected(divisor()) {
		t.Error("projected volume with a resource divisor shared")
	}

	// Protobuf encodes nil and empty Sources alike; JSON does not.
	empty := &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{}}
	if s.projected(empty) != empty || s.projected(&corev1.ProjectedVolumeSource{}) == empty {
		t.Error("projected volumes with nil and empty sources shared")
	}

	big := func() *corev1.ProjectedVolumeSource {
		cm := &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "big"}}
		for i := range 100 {
			cm.Items = append(cm.Items, corev1.KeyToPath{Key: fmt.Sprintf("key-%03d", i), Path: fmt.Sprintf("path/to/file-%03d", i)})
		}
		return &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{ConfigMap: cm}}}
	}
	s = newContentSharer()
	if s.projected(big()) == s.projected(big()) || len(s.current) != 0 {
		t.Error("value over the key size limit entered the table")
	}
}

func TestContentSharerToleranceOfAppend(t *testing.T) {
	s := newContentSharer()
	a := decodeSharePod(t, "web-a", "shop", "250m")
	b := decodeSharePod(t, "web-b", "shop", "250m")
	s.sharePod(a)
	s.sharePod(b)
	if !sameSlice(a.Spec.Tolerations, b.Spec.Tolerations) {
		t.Fatal("tolerations not shared")
	}
	extended := append(a.Spec.Tolerations, corev1.Toleration{Key: "extra"})
	if sameSlice(extended, b.Spec.Tolerations) || len(b.Spec.Tolerations) != 2 {
		t.Fatal("append on one Pod's tolerations wrote into the shared array")
	}
}

func TestContentSharerIsIdempotent(t *testing.T) {
	s := newContentSharer()
	pod := decodeSharePod(t, "web-a", "shop", "250m")
	s.sharePod(pod)
	requests := pod.Spec.Containers[0].Resources.Requests
	projected := pod.Spec.Volumes[0].Projected
	want, _ := json.Marshal(pod)
	// Watch-list informers transform objects present at startup twice.
	s.sharePod(pod)
	got, _ := json.Marshal(pod)
	if string(got) != string(want) || !sameMap(requests, pod.Spec.Containers[0].Resources.Requests) || projected != pod.Spec.Volumes[0].Projected {
		t.Fatal("sharing a Pod twice changed it")
	}
}

func TestContentSharerRotation(t *testing.T) {
	s := newContentSharer()
	s.generation = 4
	list := func(cpu string) corev1.ResourceList {
		var rl corev1.ResourceList
		if err := json.Unmarshal(fmt.Appendf(nil, `{"cpu": %q}`, cpu), &rl); err != nil {
			t.Fatal(err)
		}
		return rl
	}
	hot := s.resourceList(list("1"))
	cold := s.resourceList(list("2"))
	for i := range 12 {
		s.resourceList(list(fmt.Sprintf("%dm", 100+i)))
		if !sameMap(hot, s.resourceList(list("1"))) {
			t.Fatalf("value used every generation lost its canonical copy after %d inserts", i+1)
		}
	}
	if sameMap(cold, s.resourceList(list("2"))) {
		t.Fatal("value unused for several generations was kept")
	}
	if len(s.current)+len(s.previous) > 2*s.generation {
		t.Fatalf("table holds %d entries; want at most %d", len(s.current)+len(s.previous), 2*s.generation)
	}

	// A stale entry with the same key but a different value doesn't block
	// newer equal values from sharing with each other.
	s = newContentSharer()
	s.generation = 2
	stale := &corev1.ProjectedVolumeSource{}
	s.projected(stale)
	s.resourceList(list("3"))
	s.resourceList(list("4")) // rotates; stale is now in the previous generation
	a := s.projected(&corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{}})
	if b := s.projected(&corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{}}); a != b {
		t.Fatal("equal values didn't share once a stale same-key entry sat in the previous generation")
	}
}

func TestContentSharerRotatesByKeyBytes(t *testing.T) {
	s := newContentSharer()
	s.generationBytes = 64
	for i := range 20 {
		s.stringMap('n', map[string]string{"pool": fmt.Sprintf("pool-%02d", i)})
		if s.currentBytes >= s.generationBytes {
			t.Fatalf("current generation holds %d key bytes; want it rotated below %d", s.currentBytes, s.generationBytes)
		}
	}
	if len(s.previous) == 0 || len(s.current)+len(s.previous) >= 20 {
		t.Fatalf("table holds %d+%d entries after 20 inserts; want byte-triggered rotation", len(s.current), len(s.previous))
	}
}

func TestContentSharerConcurrentShareAndRead(t *testing.T) {
	s := newContentSharer()
	var mu sync.Mutex
	var published []*corev1.Pod
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := range 200 {
				pod := decodeSharePod(t, fmt.Sprintf("w%d-%d", w, i), "shop", fmt.Sprintf("%dm", 100+i%5))
				s.sharePod(pod)
				mu.Lock()
				published = append(published, pod)
				mu.Unlock()
			}
		}()
		go func() {
			defer wg.Done()
			for range 200 {
				mu.Lock()
				pods := published
				mu.Unlock()
				if len(pods) == 0 {
					continue
				}
				if _, err := json.Marshal(pods[len(pods)-1]); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
}

func TestResourceCacheSharesPodContent(t *testing.T) {
	a := decodeSharePod(t, "web-a", "shop", "250m")
	b := decodeSharePod(t, "web-b", "shop", "250m")
	rc, err := NewResourceCache(CacheConfig{Client: fake.NewClientset(a, b), ResourceTypes: map[string]bool{Pods: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Stop()
	var pods []*corev1.Pod
	waitUntil(t, 5*time.Second, "pods cached", func() bool {
		pods, _ = rc.Pods().Pods("shop").List(labels.Everything())
		return len(pods) == 2
	})
	if !sameMap(pods[0].Spec.Containers[0].Resources.Requests, pods[1].Spec.Containers[0].Resources.Requests) {
		t.Fatal("cached replicas hold separate copies of identical requests")
	}
	want, _ := json.Marshal(a.Spec)
	for _, p := range pods {
		if p.Name == "web-a" {
			got, _ := json.Marshal(p.Spec)
			if string(got) != string(want) {
				t.Fatalf("cached spec changed:\n got %s\nwant %s", got, want)
			}
		}
	}
}

// BenchmarkContentSharerReplicas times sharing freshly decoded replicas, as the
// informer transform sees them, once their values are in the table.
func BenchmarkContentSharerReplicas(b *testing.B) {
	s := newContentSharer()
	fresh := func() []*corev1.Pod {
		pods := make([]*corev1.Pod, 1000)
		for i := range pods {
			pods[i] = decodeSharePod(b, fmt.Sprintf("web-%d", i), "shop", fmt.Sprintf("%dm", 100+i%20))
		}
		return pods
	}
	for _, p := range fresh() {
		s.sharePod(p)
	}
	var pods []*corev1.Pod
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%1000 == 0 {
			b.StopTimer()
			pods = fresh()
			b.StartTimer()
		}
		s.sharePod(pods[i%1000])
	}
}
