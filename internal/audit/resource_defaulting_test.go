package audit

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestRunFromCacheUsesServerVersionForResourceDefaults(t *testing.T) {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "team"}, Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
		Resources:  &corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")}},
		Containers: []corev1.Container{{Name: "app", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")}}}, {Name: "helper"}},
	}}}}
	if err := k8s.InitScopedTestResourceCache(fake.NewClientset(d), map[string]k8score.ResourceScope{k8score.Deployments: {Enabled: true}, k8score.LimitRanges: {Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	var versionCalls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version" {
			http.NotFound(w, r)
			return
		}
		versionCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"major":"1","minor":"35","gitVersion":"v1.35.0"}`))
	}))
	defer server.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	previous := k8s.SetTestClient(client)
	k8s.InvalidateServerVersionCache()
	t.Cleanup(func() { k8s.SetTestClient(previous); k8s.InvalidateServerVersionCache() })
	for _, opts := range []*RunOptions{nil, {}, {ClusterVersion: "1.37"}, {ClusterVersion: "1.38"}, {ClusterVersion: "1.35"}} {
		result := RunFromCache(k8s.GetResourceCache(), []string{"team"}, opts)
		count := result.CheckCounts["memoryRequestMissing"]
		switch {
		case opts != nil && opts.ClusterVersion == "1.37":
			if count.Evaluated != 0 {
				t.Fatalf("explicit 1.37 version ignored: %+v", count)
			}
		case opts != nil && opts.ClusterVersion == "1.38":
			if count.Evaluated != 1 || count.Passed != 1 {
				t.Fatalf("explicit 1.38 version ignored: %+v", count)
			}
		default:
			if count.Evaluated != 1 || count.Passed != 0 {
				t.Fatalf("discovered legacy version ignored: %+v", count)
			}
		}
	}
	if versionCalls.Load() != 1 {
		t.Fatalf("version discovery calls = %d, want 1", versionCalls.Load())
	}
}

func TestRunFromCacheRespectsEmulationVersionForResourceDefaults(t *testing.T) {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "team"}, Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
		Resources:  &corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")}},
		Containers: []corev1.Container{{Name: "app", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")}}}, {Name: "helper"}},
	}}}}
	zeroLimit := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "zero-limit", Namespace: "team"}, Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
		Resources:  &corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi")}},
		Containers: []corev1.Container{{Name: "app", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("0"), corev1.ResourceMemory: resource.MustParse("0")}}}},
	}}}}
	if err := k8s.InitScopedTestResourceCache(fake.NewClientset(d, zeroLimit), map[string]k8score.ResourceScope{k8score.Deployments: {Enabled: true}, k8score.LimitRanges: {Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"major":"1","minor":"38","gitVersion":"v1.38.0","emulationMajor":"1","emulationMinor":"37"}`))
	}))
	defer server.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	previous := k8s.SetTestClient(client)
	k8s.InvalidateServerVersionCache()
	t.Cleanup(func() { k8s.SetTestClient(previous); k8s.InvalidateServerVersionCache() })

	result := RunFromCache(k8s.GetResourceCache(), []string{"team"}, nil)
	// Deployment "app" keeps uncertain 1.37 admission defaulting (skipped); "zero-limit" has explicit pod memory request (passes).
	if count := result.CheckCounts["memoryRequestMissing"]; count.Evaluated != 1 || count.Passed != 1 {
		t.Fatalf("1.38 binary emulating 1.37 memoryRequestMissing = %+v, want evaluated=1 passed=1", count)
	}
	// Both Deployments fail limit checks: "app" has no limits, and "zero-limit" hits the 1.38 binary's unconditional zero-limit filtering.
	if count := result.CheckCounts["cpuLimitMissing"]; count.Evaluated != 2 || count.Passed != 0 {
		t.Fatalf("1.38 binary emulating 1.37 cpuLimitMissing = %+v, want evaluated=2 passed=0", count)
	}
	if count := result.CheckCounts["memoryLimitMissing"]; count.Evaluated != 2 || count.Passed != 0 {
		t.Fatalf("1.38 binary emulating 1.37 memoryLimitMissing = %+v, want evaluated=2 passed=0", count)
	}
	if got := k8s.ServerVersionFor(k8s.Current()); got != "v1.38.0" {
		t.Fatalf("ServerVersionFor = %q, want binary version v1.38.0", got)
	}
	if got := k8s.EffectiveAPIVersionFor(k8s.Current()); got != "v1.37.0" {
		t.Fatalf("EffectiveAPIVersionFor = %q, want emulated version v1.37.0", got)
	}
}
