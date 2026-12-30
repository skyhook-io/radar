package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
)

const historicalRSTestName = "web-old-rev1"

func historicalReplicaSetFixture() *appsv1.ReplicaSet {
	zero := int32(0)
	isController := true
	return &appsv1.ReplicaSet{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "ReplicaSet"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      historicalRSTestName,
			Namespace: "default",
			UID:       "uid-rs-old",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "web",
				UID:        "uid-deploy-web",
				Controller: &isController,
			}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Replicas: &zero,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "app",
						Image: "acme/web:v1",
						Args:  []string{"--port=8080"},
						Env:   []corev1.EnvVar{{Name: "PLAIN_ENV", Value: "keep-in-live"}},
					}},
				},
			},
		},
		Status: appsv1.ReplicaSetStatus{Replicas: 0},
	}
}

func activeReplicaSetFixture() *appsv1.ReplicaSet {
	one := int32(1)
	isController := true
	return &appsv1.ReplicaSet{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "ReplicaSet"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web-active-rev2",
			Namespace: "default",
			UID:       "uid-rs-active",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "web",
				UID:        "uid-deploy-web",
				Controller: &isController,
			}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Replicas: &one,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "app",
						Image: "acme/web:v2",
						Args:  []string{"--port=8080"},
					}},
				},
			},
		},
		Status: appsv1.ReplicaSetStatus{Replicas: 1, ReadyReplicas: 1},
	}
}

type fakeReplicaSetAPI struct {
	gets     int
	serveUID string
}

func useHistoricalReplicaSetCluster(t *testing.T) *fakeReplicaSetAPI {
	t.Helper()
	useTestResourceCache(t, fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}},
		historicalReplicaSetFixture(),
		activeReplicaSetFixture(),
	))

	fakeAPI := &fakeReplicaSetAPI{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/apis/apps/v1/namespaces/default/replicasets/"+historicalRSTestName {
			http.NotFound(w, r)
			return
		}
		fakeAPI.gets++
		w.Header().Set("Content-Type", "application/json")
		live := historicalReplicaSetFixture()
		if fakeAPI.serveUID != "" {
			live.UID = types.UID(fakeAPI.serveUID)
		}
		_ = json.NewEncoder(w).Encode(live)
	}))
	t.Cleanup(api.Close)
	prev := k8s.SetTestClient(kubernetes.NewForConfigOrDie(&rest.Config{Host: api.URL}))
	t.Cleanup(func() { k8s.SetTestClient(prev) })
	return fakeAPI
}

func TestReplicaSetGet_HistoricalServesLiveTemplate(t *testing.T) {
	fakeAPI := useHistoricalReplicaSetCluster(t)

	// Verify the cached copy really was trimmed before testing the live read.
	cached, err := k8s.GetResourceCache().ReplicaSets().ReplicaSets("default").Get(historicalRSTestName)
	if err != nil {
		t.Fatalf("cached Get: %v", err)
	}
	if len(cached.Spec.Template.Spec.Containers[0].Args) != 0 {
		t.Fatalf("expected cached historical RS args to be trimmed, got %v", cached.Spec.Template.Spec.Containers[0].Args)
	}

	resp := get(t, "/api/resources/replicasets/default/"+historicalRSTestName)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var body struct {
		Resource appsv1.ReplicaSet `json:"resource"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	gotC := body.Resource.Spec.Template.Spec.Containers[0]
	if len(gotC.Args) != 1 || gotC.Args[0] != "--port=8080" {
		t.Fatalf("live RS args = %v, want [--port=8080]", gotC.Args)
	}
	if len(gotC.Env) != 1 || gotC.Env[0].Value != "keep-in-live" {
		t.Fatalf("live RS env = %+v, want PLAIN_ENV=keep-in-live", gotC.Env)
	}
	if fakeAPI.gets != 1 {
		t.Fatalf("live GETs = %d, want 1", fakeAPI.gets)
	}

	// Active ReplicaSets are served from cache without an API round trip.
	resp2 := get(t, "/api/resources/replicasets/default/web-active-rev2")
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("active RS: expected 200, got %d", resp2.StatusCode)
	}
	if fakeAPI.gets != 1 {
		t.Fatalf("active RS triggered a live GET (gets = %d)", fakeAPI.gets)
	}
}

func TestReplicaSetGet_HistoricalLiveReadFailuresDoNotFallbackToTrimmed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason metav1.StatusReason
		code   int
	}{
		{"not found", metav1.StatusReasonNotFound, http.StatusNotFound},
		{"forbidden", metav1.StatusReasonForbidden, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useHistoricalReplicaSetCluster(t)
			failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.code)
				_ = json.NewEncoder(w).Encode(metav1.Status{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
					Status:   metav1.StatusFailure, Reason: tc.reason, Code: int32(tc.code),
				})
			}))
			t.Cleanup(failing.Close)
			prev := k8s.SetTestClient(kubernetes.NewForConfigOrDie(&rest.Config{Host: failing.URL}))
			t.Cleanup(func() { k8s.SetTestClient(prev) })

			resp := get(t, "/api/resources/replicasets/default/"+historicalRSTestName)
			defer resp.Body.Close()
			if resp.StatusCode != tc.code {
				t.Fatalf("expected %d, got %d", tc.code, resp.StatusCode)
			}
		})
	}
}

func TestReplicaSetGet_HistoricalLiveReadUIDMismatchIsRetryable(t *testing.T) {
	fakeAPI := useHistoricalReplicaSetCluster(t)
	fakeAPI.serveUID = "uid-from-another-cluster"

	resp := get(t, "/api/resources/replicasets/default/"+historicalRSTestName)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", resp.StatusCode)
	}
	var body struct {
		Code string `json:"error_code"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if body.Code != "cluster_connecting" {
		t.Fatalf("code = %q, want cluster_connecting", body.Code)
	}
}
