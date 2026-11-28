package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	fakeclientset "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/pkg/jobset"
	"github.com/skyhook-io/radar/pkg/k8score"
)

var (
	testBatchJobsGVR      = schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}
	testKueueWorkloadsGVR = schema.GroupVersionResource{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "workloads"}
)

type failingDiscoveryClient struct {
	discovery.DiscoveryInterface
	resources []*metav1.APIResourceList
	err       error
}

func (f *failingDiscoveryClient) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	return nil, f.resources, f.err
}

func testBatchJob(suspended bool) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata": map[string]any{
			"name":            "nightly-etl",
			"namespace":       "batch-ns",
			"uid":             "job-uid-1",
			"resourceVersion": "42",
			"generation":      int64(2),
		},
		"spec": map[string]any{
			"suspend": suspended,
		},
		"status": map[string]any{
			"active": int64(2),
		},
	}}
}

func testBatchDiscovery(withKueue bool) discovery.DiscoveryInterface {
	d := fakeclientset.NewSimpleClientset().Discovery().(*fakediscovery.FakeDiscovery)
	d.Resources = []*metav1.APIResourceList{{
		GroupVersion: "batch/v1",
		APIResources: []metav1.APIResource{{
			Name:       "jobs",
			Kind:       "Job",
			Namespaced: true,
			Verbs:      metav1.Verbs{"get", "list", "watch", "patch"},
		}},
	}}
	if withKueue {
		d.Resources = append(d.Resources, &metav1.APIResourceList{
			GroupVersion: "kueue.x-k8s.io/v1beta2",
			APIResources: []metav1.APIResource{{
				Name:       "workloads",
				Kind:       "Workload",
				Namespaced: true,
				Verbs:      metav1.Verbs{"get", "list", "watch"},
			}},
		})
	}
	return d
}

func jobSuspendTestServer(t *testing.T, disc discovery.DiscoveryInterface, objects ...runtime.Object) (*Server, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		testBatchJobsGVR:      "JobList",
		testKueueWorkloadsGVR: "WorkloadList",
	}, objects...)
	if _, err := k8s.InstallTestServingConnection("job-test", &rest.Config{Host: "https://job-test"}, dyn, disc); err != nil {
		t.Fatalf("InstallTestServingConnection: %v", err)
	}
	return New(Config{DevMode: true}), dyn
}

func postJobSuspendAction(srv *Server, namespace, name, action, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/jobs/"+namespace+"/"+name+"/"+action, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.router.ServeHTTP(rec, req)
	return rec
}

func jobPatches(dyn *dynamicfake.FakeDynamicClient) []k8stesting.PatchAction {
	var out []k8stesting.PatchAction
	for _, a := range dyn.Actions() {
		if p, ok := a.(k8stesting.PatchAction); ok && a.GetResource() == testBatchJobsGVR {
			out = append(out, p)
		}
	}
	return out
}

func TestJobSuspendAndResumeDirectHandlers(t *testing.T) {
	t.Run("suspends a running Job and stores spec.suspend=true", func(t *testing.T) {
		srv, dyn := jobSuspendTestServer(t, testBatchDiscovery(false), testBatchJob(false))
		rec := postJobSuspendAction(srv, "batch-ns", "nightly-etl", "suspend", `{"uid":"job-uid-1"}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}

		var resp jobSuspendResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp.ActionID != resourceactions.ActionJobSuspend {
			t.Fatalf("actionId = %q, want %q", resp.ActionID, resourceactions.ActionJobSuspend)
		}
		if !resp.Suspended || !resp.Changed || !resp.PatchAdmitted {
			t.Fatalf("unexpected suspend result: %+v", resp)
		}
		if resp.ObservedStatus.ActivePods != 2 {
			t.Fatalf("observedStatus.activePods = %d, want 2", resp.ObservedStatus.ActivePods)
		}

		patches := jobPatches(dyn)
		if len(patches) != 1 {
			t.Fatalf("expected 1 Job patch, got %d", len(patches))
		}
		stored, err := dyn.Resource(testBatchJobsGVR).Namespace("batch-ns").Get(context.Background(), "nightly-etl", metav1.GetOptions{})
		if err != nil {
			t.Fatalf("get stored Job: %v", err)
		}
		gotSuspend, found, err := unstructured.NestedBool(stored.Object, "spec", "suspend")
		if err != nil || !found || !gotSuspend {
			t.Fatalf("stored spec.suspend = %v (found=%v, err=%v), want true", gotSuspend, found, err)
		}
	})

	t.Run("resumes a suspended Job and stores spec.suspend=false", func(t *testing.T) {
		srv, dyn := jobSuspendTestServer(t, testBatchDiscovery(false), testBatchJob(true))
		rec := postJobSuspendAction(srv, "batch-ns", "nightly-etl", "resume", `{"uid":"job-uid-1"}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}

		var resp jobSuspendResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp.ActionID != resourceactions.ActionJobResume {
			t.Fatalf("actionId = %q, want %q", resp.ActionID, resourceactions.ActionJobResume)
		}
		if resp.Suspended || !resp.Changed || !resp.PatchAdmitted {
			t.Fatalf("unexpected resume result: %+v", resp)
		}

		stored, err := dyn.Resource(testBatchJobsGVR).Namespace("batch-ns").Get(context.Background(), "nightly-etl", metav1.GetOptions{})
		if err != nil {
			t.Fatalf("get stored Job: %v", err)
		}
		gotSuspend, found, err := unstructured.NestedBool(stored.Object, "spec", "suspend")
		if err != nil || !found || gotSuspend {
			t.Fatalf("stored spec.suspend = %v (found=%v, err=%v), want false", gotSuspend, found, err)
		}
	})

	t.Run("requires UID and validates route names", func(t *testing.T) {
		srv, dyn := jobSuspendTestServer(t, testBatchDiscovery(false), testBatchJob(false))

		for _, tc := range []struct {
			name   string
			ns     string
			target string
			body   string
		}{
			{name: "empty body", ns: "batch-ns", target: "nightly-etl", body: ""},
			{name: "missing uid", ns: "batch-ns", target: "nightly-etl", body: `{}`},
			{name: "blank uid", ns: "batch-ns", target: "nightly-etl", body: `{"uid":"   "}`},
			{name: "unknown field", ns: "batch-ns", target: "nightly-etl", body: `{"uid":"job-uid-1","extra":true}`},
			{name: "empty resourceVersion", ns: "batch-ns", target: "nightly-etl", body: `{"uid":"job-uid-1","resourceVersion":""}`},
			{name: "invalid namespace", ns: "INVALID_NS", target: "nightly-etl", body: `{"uid":"job-uid-1"}`},
			{name: "invalid name", ns: "batch-ns", target: "INVALID_NAME", body: `{"uid":"job-uid-1"}`},
		} {
			rec := postJobSuspendAction(srv, tc.ns, tc.target, "suspend", tc.body, nil)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s: status = %d, want 400 (body=%s)", tc.name, rec.Code, rec.Body.String())
			}
		}
		if len(jobPatches(dyn)) != 0 {
			t.Fatalf("invalid requests produced %d patches", len(jobPatches(dyn)))
		}
	})

	t.Run("enforces namespace pin", func(t *testing.T) {
		prev := k8s.ForceNamespaceScope
		k8s.ForceNamespaceScope = true
		k8s.SetFallbackNamespace("allowed-ns")
		t.Cleanup(func() { k8s.ForceNamespaceScope = prev; k8s.SetFallbackNamespace("") })

		srv, dyn := jobSuspendTestServer(t, testBatchDiscovery(false), testBatchJob(false))
		rec := postJobSuspendAction(srv, "batch-ns", "nightly-etl", "suspend", `{"uid":"job-uid-1"}`, nil)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "outside_namespace_pin") {
			t.Fatalf("status = %d, want 409 outside_namespace_pin (body=%s)", rec.Code, rec.Body.String())
		}
		if len(jobPatches(dyn)) != 0 {
			t.Fatalf("namespace-pinned refusal produced %d patches", len(jobPatches(dyn)))
		}
	})

	t.Run("refuses terminal, Kueue-labelled, owned-Kueue-Workload, and UID-mismatched Jobs", func(t *testing.T) {
		terminalJob := testBatchJob(false)
		_ = unstructured.SetNestedField(terminalJob.Object, "2026-11-28T10:00:00Z", "status", "completionTime")
		srv, dyn := jobSuspendTestServer(t, testBatchDiscovery(false), terminalJob)
		rec := postJobSuspendAction(srv, "batch-ns", "nightly-etl", "suspend", `{"uid":"job-uid-1"}`, nil)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errCodeJobTerminal) {
			t.Fatalf("terminal Job: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if len(jobPatches(dyn)) != 0 {
			t.Fatalf("terminal Job produced %d patches", len(jobPatches(dyn)))
		}

		labelledJob := testBatchJob(false)
		labelledJob.SetLabels(map[string]string{k8score.KueueQueueNameLabel: "gpu-queue"})
		srv, dyn = jobSuspendTestServer(t, testBatchDiscovery(false), labelledJob)
		rec = postJobSuspendAction(srv, "batch-ns", "nightly-etl", "suspend", `{"uid":"job-uid-1"}`, nil)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errCodeJobKueueManaged) {
			t.Fatalf("Kueue-labelled Job: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if len(jobPatches(dyn)) != 0 {
			t.Fatalf("Kueue-labelled Job produced %d patches", len(jobPatches(dyn)))
		}

		controller := true
		ownedWorkload := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta2",
			"kind":       "Workload",
			"metadata": map[string]any{
				"name":      "job-nightly-etl-abcde",
				"namespace": "batch-ns",
				"ownerReferences": []any{map[string]any{
					"apiVersion": "batch/v1",
					"kind":       "Job",
					"name":       "nightly-etl",
					"uid":        "job-uid-1",
					"controller": controller,
				}},
			},
		}}
		srv, dyn = jobSuspendTestServer(t, testBatchDiscovery(true), testBatchJob(false), ownedWorkload)
		rec = postJobSuspendAction(srv, "batch-ns", "nightly-etl", "suspend", `{"uid":"job-uid-1"}`, nil)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errCodeJobKueueManaged) {
			t.Fatalf("owned Kueue Workload: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if len(jobPatches(dyn)) != 0 {
			t.Fatalf("owned Kueue Workload produced %d patches", len(jobPatches(dyn)))
		}

		srv, dyn = jobSuspendTestServer(t, testBatchDiscovery(false), testBatchJob(false))
		rec = postJobSuspendAction(srv, "batch-ns", "nightly-etl", "suspend", `{"uid":"other-uid"}`, nil)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errCodeJobReplaced) {
			t.Fatalf("UID mismatch: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if len(jobPatches(dyn)) != 0 {
			t.Fatalf("UID mismatch produced %d patches", len(jobPatches(dyn)))
		}
	})

	t.Run("refuses unlabeled JobSet-owned child Job with zero patches while preserving CronJob-owned Jobs", func(t *testing.T) {
		controller := true
		jobSetChild := testBatchJob(false)
		jobSetChild.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: jobset.APIVersion,
			Kind:       jobset.Kind,
			Name:       "train",
			UID:        "jobset-uid-1",
			Controller: &controller,
		}})
		srv, dyn := jobSuspendTestServer(t, testBatchDiscovery(false), jobSetChild)
		for _, action := range []string{"suspend", "resume"} {
			rec := postJobSuspendAction(srv, "batch-ns", "nightly-etl", action, `{"uid":"job-uid-1"}`, nil)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errCodeJobJobSetManaged) || !strings.Contains(rec.Body.String(), "JobSet") {
				t.Fatalf("JobSet child %s: status=%d body=%s", action, rec.Code, rec.Body.String())
			}
		}
		if len(jobPatches(dyn)) != 0 {
			t.Fatalf("JobSet child produced %d patches, want 0", len(jobPatches(dyn)))
		}

		// CronJob-owned Jobs remain directly suspendable.
		cronChild := testBatchJob(false)
		cronChild.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: "batch/v1",
			Kind:       "CronJob",
			Name:       "nightly",
			UID:        "cronjob-uid-1",
			Controller: &controller,
		}})
		srv, dyn = jobSuspendTestServer(t, testBatchDiscovery(false), cronChild)
		rec := postJobSuspendAction(srv, "batch-ns", "nightly-etl", "suspend", `{"uid":"job-uid-1"}`, nil)
		if rec.Code != http.StatusOK || len(jobPatches(dyn)) != 1 {
			t.Fatalf("CronJob child suspend: status=%d patches=%d body=%s", rec.Code, len(jobPatches(dyn)), rec.Body.String())
		}
	})

	t.Run("preserves API absence vs discovery failure when checking Kueue", func(t *testing.T) {
		// Partial discovery failure on kueue.x-k8s.io must fail closed with 503.
		kueuePartialErr := &discovery.ErrGroupDiscoveryFailed{
			Groups: map[schema.GroupVersion]error{
				{Group: "kueue.x-k8s.io", Version: "v1beta2"}: errors.New("kueue discovery unavailable"),
			},
		}
		kueueFailedDisc := &failingDiscoveryClient{
			DiscoveryInterface: testBatchDiscovery(false),
			resources: []*metav1.APIResourceList{{
				GroupVersion: "batch/v1",
				APIResources: []metav1.APIResource{{Name: "jobs", Kind: "Job", Namespaced: true, Verbs: metav1.Verbs{"get", "list", "patch"}}},
			}},
			err: kueuePartialErr,
		}
		srv, dyn := jobSuspendTestServer(t, kueueFailedDisc, testBatchJob(false))
		rec := postJobSuspendAction(srv, "batch-ns", "nightly-etl", "suspend", `{"uid":"job-uid-1"}`, nil)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), errCodeJobKueueCheckIncomplete) {
			t.Fatalf("kueue discovery failure: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if len(jobPatches(dyn)) != 0 {
			t.Fatalf("kueue discovery failure produced %d patches", len(jobPatches(dyn)))
		}

		// Total discovery failure must fail closed with 503.
		totalFailedDisc := &failingDiscoveryClient{
			DiscoveryInterface: testBatchDiscovery(false),
			resources:          nil,
			err:                errors.New("apiserver unreachable"),
		}
		srv, dyn = jobSuspendTestServer(t, totalFailedDisc, testBatchJob(false))
		rec = postJobSuspendAction(srv, "batch-ns", "nightly-etl", "suspend", `{"uid":"job-uid-1"}`, nil)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), errCodeJobKueueCheckIncomplete) {
			t.Fatalf("total discovery failure: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if len(jobPatches(dyn)) != 0 {
			t.Fatalf("total discovery failure produced %d patches", len(jobPatches(dyn)))
		}

		// Unrelated group partial failure (e.g. metrics.k8s.io) does not block a non-Kueue Job.
		unrelatedPartialErr := &discovery.ErrGroupDiscoveryFailed{
			Groups: map[schema.GroupVersion]error{
				{Group: "metrics.k8s.io", Version: "v1beta1"}: errors.New("metrics-server unavailable"),
			},
		}
		unrelatedPartialDisc := &failingDiscoveryClient{
			DiscoveryInterface: testBatchDiscovery(false),
			resources: []*metav1.APIResourceList{{
				GroupVersion: "batch/v1",
				APIResources: []metav1.APIResource{{Name: "jobs", Kind: "Job", Namespaced: true, Verbs: metav1.Verbs{"get", "list", "patch"}}},
			}},
			err: unrelatedPartialErr,
		}
		srv, dyn = jobSuspendTestServer(t, unrelatedPartialDisc, testBatchJob(false))
		rec = postJobSuspendAction(srv, "batch-ns", "nightly-etl", "suspend", `{"uid":"job-uid-1"}`, nil)
		if rec.Code != http.StatusOK || len(jobPatches(dyn)) != 1 {
			t.Fatalf("unrelated partial discovery: status=%d patches=%d body=%s", rec.Code, len(jobPatches(dyn)), rec.Body.String())
		}

		// Kueue served + caller forbidden to list Workloads fails closed with 403.
		srv, dyn = jobSuspendTestServer(t, testBatchDiscovery(true), testBatchJob(false))
		dyn.PrependReactor("list", "workloads", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(testKueueWorkloadsGVR.GroupResource(), "", errors.New("forbidden"))
		})
		rec = postJobSuspendAction(srv, "batch-ns", "nightly-etl", "suspend", `{"uid":"job-uid-1"}`, nil)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), errCodeJobKueueCheckIncomplete) {
			t.Fatalf("forbidden Kueue Workload list: status=%d body=%s", rec.Code, rec.Body.String())
		}
		if len(jobPatches(dyn)) != 0 {
			t.Fatalf("forbidden Kueue Workload list produced %d patches", len(jobPatches(dyn)))
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonHTTPResponse(req *http.Request, status int, payload any) *http.Response {
	raw, _ := json.Marshal(payload)
	return &http.Response{
		StatusCode:    status,
		Status:        http.StatusText(status),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(raw)),
		ContentLength: int64(len(raw)),
		Request:       req,
	}
}

func TestJobSuspendRunsAsCallerIdentity(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())

	var mu sync.Mutex
	var calls []string
	groups := []string{"batch-ops"}
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path+" as "+r.Header.Get("Impersonate-User"))
		mu.Unlock()
		if got := r.Header.Values("Impersonate-Group"); !slices.Equal(got, groups) {
			t.Errorf("%s %s groups = %v, want %v", r.Method, r.URL.Path, got, groups)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/batch-ns/jobs/nightly-etl":
			return jsonHTTPResponse(r, http.StatusOK, testBatchJob(false).Object), nil
		case r.Method == http.MethodGet && r.URL.Path == "/apis/kueue.x-k8s.io/v1beta2/namespaces/batch-ns/workloads":
			return jsonHTTPResponse(r, http.StatusOK, map[string]any{
				"apiVersion": "kueue.x-k8s.io/v1beta2",
				"kind":       "WorkloadList",
				"items":      []any{},
			}), nil
		case r.Method == http.MethodPatch && r.URL.Path == "/apis/batch/v1/namespaces/batch-ns/jobs/nightly-etl":
			return jsonHTTPResponse(r, http.StatusOK, testBatchJob(true).Object), nil
		default:
			return jsonHTTPResponse(r, http.StatusNotFound, map[string]any{"message": "unexpected path " + r.URL.Path}), nil
		}
	})

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		testBatchJobsGVR:      "JobList",
		testKueueWorkloadsGVR: "WorkloadList",
	})
	if _, err := k8s.InstallTestServingConnection("impersonate-job", &rest.Config{Host: "https://impersonate-job.test", Transport: transport}, dyn, testBatchDiscovery(true)); err != nil {
		t.Fatalf("InstallTestServingConnection: %v", err)
	}
	srv := New(Config{DevMode: true})

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/jobs/batch-ns/nightly-etl/suspend", strings.NewReader(`{"uid":"job-uid-1"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "alice", Groups: groups}))
	rec := httptest.NewRecorder()
	srv.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"GET /apis/batch/v1/namespaces/batch-ns/jobs/nightly-etl as alice",
		"GET /apis/kueue.x-k8s.io/v1beta2/namespaces/batch-ns/workloads as alice",
		"PATCH /apis/batch/v1/namespaces/batch-ns/jobs/nightly-etl as alice",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("API calls = %v, want %v", calls, want)
	}
	if len(dyn.Actions()) != 0 {
		t.Fatalf("shared dynamic client received %d actions during impersonated request", len(dyn.Actions()))
	}
}
