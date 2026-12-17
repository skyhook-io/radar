//go:build !windows

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/ai"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func TestLocalIssueInvestigationObservesRecovery(t *testing.T) {
	srv := diagnoseTestServer(t)
	if err := config.RecordAIConsent(ai.ConsentSurfaceFor("claude", ai.DefaultProfileFor("claude"))); err != nil {
		t.Fatal(err)
	}
	started := metav1.NewTime(time.Now().UTC().Add(-20 * time.Minute).Truncate(time.Second))
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "checkout", Namespace: "test", UID: "original", ResourceVersion: "1", CreationTimestamp: started},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "checkout"}}},
		Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", LastTransitionTime: metav1.NewTime(started.Add(time.Minute))},
		}},
	}
	client := fake.NewClientset(append(testNamespaces("test"), pod)...)
	useTestResourceCache(t, client)
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClient(scheme, pod.DeepCopy())
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{Version: "v1", Kind: "Pod", Name: "pods", Namespaced: true, Verbs: []string{"get", "watch", "list"}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	router := chi.NewRouter()
	router.Get("/api/issues/resource/{kind}/{namespace}/{name}", srv.handleResourceIssues)
	router.Post("/api/diagnose/runs", srv.handleDiagnoseStart)
	router.Get("/api/diagnose/runs/{id}/original-issue", srv.handleDiagnoseOriginalIssue)
	request := func(method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
		return rec
	}
	var issues ResourceIssuesResponse
	initial := request(http.MethodGet, "/api/issues/resource/Pod/test/checkout?coverage=1", "")
	if initial.Code != 200 || json.Unmarshal(initial.Body.Bytes(), &issues) != nil {
		t.Fatalf("initial issues: %d %s", initial.Code, initial.Body)
	}
	var issueID string
	for _, issue := range issues.Issues {
		if issue.Category == issuesapi.CategoryUnschedulable {
			issueID = issue.ID
		}
	}
	if issueID == "" {
		t.Fatalf("no scheduling issue: %s", initial.Body)
	}
	rec := request(http.MethodPost, "/api/diagnose/runs", `{"kind":"Pod","namespace":"test","name":"checkout","agent":"claude","issueId":"`+issueID+`"}`)
	var run ai.RunSummary
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &run) != nil || run.IssueID != issueID || run.IssueSnapshot == nil {
		t.Fatalf("issue was not bound at admission: %d %s", rec.Code, rec.Body)
	}
	readObservation := func() (issuesapi.OriginalIssueObservation, *httptest.ResponseRecorder) {
		result := request(http.MethodGet, "/api/diagnose/runs/"+run.ID+"/original-issue", "")
		var observation issuesapi.OriginalIssueObservation
		if result.Code == 200 {
			if err := json.Unmarshal(result.Body.Bytes(), &observation); err != nil {
				t.Fatal(err)
			}
		}
		return observation, result
	}
	observation, result := readObservation()
	if result.Code != 200 || observation.Status != "active" {
		t.Fatalf("open investigation: %d %s", result.Code, result.Body)
	}

	runs := srv.aiRunManager()
	bound := runs.Get(run.ID)
	connectionID := k8s.ServingConnectionID()
	if got := runs.OriginalIssue(t.Context(), bound, connectionID); got.Status != "active" {
		t.Fatalf("verification missed active issue: %+v", got)
	}
	if got := runs.OriginalIssue(t.Context(), bound, "other"); got.Status != "unknown" {
		t.Fatalf("verification crossed connections: %+v", got)
	}

	pod = pod.DeepCopy()
	pod.ResourceVersion = "2"
	pod.Spec.NodeName = "worker"
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionTrue}}
	if _, err := client.CoreV1().Pods("test").Update(t.Context(), pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(pod)
	if err != nil {
		t.Fatal(err)
	}
	gvr := corev1.SchemeGroupVersion.WithResource("pods")
	if _, err := dyn.Resource(gvr).Namespace("test").Update(t.Context(), &unstructured.Unstructured{Object: obj}, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		observation, result = readObservation()
		if result.Code == 200 && observation.Status == "cleared" {
			if got := runs.OriginalIssue(t.Context(), bound, connectionID); got.Status != "cleared" {
				t.Fatalf("verification missed recovery: %+v", got)
			}
			if observation.Evidence != "The pod is scheduled." || observation.CheckedAt.IsZero() {
				t.Fatalf("clearance missing evidence or time: %+v", observation)
			}
			return
		}
	}
	t.Fatalf("investigation still has no verified recovery: %d %s", result.Code, result.Body)
}
