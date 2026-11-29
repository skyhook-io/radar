package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func setupTypedAndDynamicK8sStub(t *testing.T, handler func(http.ResponseWriter, *http.Request)) *Server {
	t.Helper()
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")
		handler(rec, r)
		return rec.Result(), nil
	})
	cfg := &rest.Config{Host: "http://apiserver.test", Transport: rt}
	dynClient, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatalf("dynamic.NewForConfig: %v", err)
	}
	typedClient, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatalf("kubernetes.NewForConfig: %v", err)
	}

	prevStatus := k8s.GetConnectionStatus()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(prevStatus) })

	if err := k8s.InitTestDynamicResourceCache(dynClient, []k8s.APIResource{
		{Group: "", Version: "v1", Kind: "Pod", Name: "pods", Namespaced: true, Verbs: []string{"get", "list"}},
		{Group: "policy", Version: "v1", Kind: "PodDisruptionBudget", Name: "poddisruptionbudgets", Namespaced: true, Verbs: []string{"list"}},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	prevCfg := k8s.SetTestConfig(cfg)
	t.Cleanup(func() { k8s.SetTestConfig(prevCfg) })
	k8s.SetTestClient(typedClient)

	return New(Config{DevMode: true})
}

func TestMountedD4CatalogContainsExact14ApprovedActions(t *testing.T) {
	s := setupMountedD4TestServer(t, Config{}, nil, nil, nil)

	rec := doD4Request(t, s.router, http.MethodGet, "/api/resource-actions", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/resource-actions = %d: %s", rec.Code, rec.Body.String())
	}
	var cat pkgactions.CatalogResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cat); err != nil {
		t.Fatal(err)
	}

	wantObserve := map[pkgactions.ActionID]bool{
		"apps/Deployment/scale":       false,
		"apps/StatefulSet/scale":      false,
		"argoproj.io/Rollout/scale":   false,
		"apps/Deployment/pause":       false,
		"apps/Deployment/resume":      false,
		"batch/CronJob/suspend":       false,
		"batch/CronJob/resume":        false,
		"apps/Deployment/restart":     true,
		"apps/StatefulSet/restart":    true,
		"apps/DaemonSet/restart":      true,
		"argoproj.io/Rollout/restart": false,
		"apps/Deployment/rollback":    false,
		"batch/CronJob/trigger":       true,
		"core/Pod/evict":              false,
	}
	if len(cat.Actions) != len(wantObserve) {
		t.Fatalf("catalog count = %d, want %d (%+v)", len(cat.Actions), len(wantObserve), cat.Actions)
	}
	for _, entry := range cat.Actions {
		wantObs, ok := wantObserve[entry.ID]
		if !ok {
			t.Errorf("unexpected action in D4 catalog: %q", entry.ID)
			continue
		}
		if entry.Observe != wantObs {
			t.Errorf("%s observe = %v, want %v", entry.ID, entry.Observe, wantObs)
		}
		if entry.ActionVersion != 1 || entry.Scope != pkgactions.ScopeNamespaced {
			t.Errorf("%s metadata = %+v", entry.ID, entry)
		}
		if ap, ok := entry.ParametersSchema["additionalProperties"].(bool); !ok || ap {
			t.Errorf("%s parametersSchema must be closed (additionalProperties:false): %+v", entry.ID, entry.ParametersSchema)
		}
	}
	if strings.Contains(rec.Body.String(), `"reviewable"`) || strings.Contains(rec.Body.String(), `"effectClasses"`) {
		t.Fatalf("catalog JSON must omit removed reviewable/effectClasses fields: %s", rec.Body.String())
	}

	// GET /api/capabilities also advertises resourceActions:true and contractVersion:1 with the same 14 IDs.
	capRec := doD4Request(t, s.router, http.MethodGet, "/api/capabilities", nil, nil)
	if capRec.Code != http.StatusOK {
		t.Fatalf("GET /api/capabilities = %d: %s", capRec.Code, capRec.Body.String())
	}
	var caps struct {
		Features struct {
			ResourceActions bool `json:"resourceActions"`
		} `json:"features"`
		ReviewedActions *pkgactions.ReviewedActionsCapability `json:"reviewedActions"`
	}
	if err := json.Unmarshal(capRec.Body.Bytes(), &caps); err != nil {
		t.Fatal(err)
	}
	if !caps.Features.ResourceActions || caps.ReviewedActions == nil || caps.ReviewedActions.ContractVersion != 1 || len(caps.ReviewedActions.Actions) != 14 {
		t.Fatalf("capabilities = %+v", caps)
	}
	wantIDs := make([]pkgactions.ActionID, 0, len(wantObserve))
	for id := range wantObserve {
		wantIDs = append(wantIDs, id)
	}
	slices.Sort(wantIDs)
	if !slices.Equal(caps.ReviewedActions.Actions, wantIDs) {
		t.Fatalf("capabilities reviewedActions = %v, want %v", caps.ReviewedActions.Actions, wantIDs)
	}
}

func TestMountedD4PodEvictionUIDGuardAcceptedAndUnknownOnAllPostDispatchErrors(t *testing.T) {
	isCtrl := true
	pod := &corev1.Pod{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "shop", Name: "web-abc", UID: "pod-uid-1", ResourceVersion: "10",
			Labels: map[string]string{"app": "web"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-rs", UID: "rs-uid-1", Controller: &isCtrl,
			}},
		},
		Spec: corev1.PodSpec{NodeName: "node-1"},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}
	unmanagedPod := &corev1.Pod{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "bare", UID: "bare-uid-1", ResourceVersion: "1"},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}

	var mu sync.Mutex
	pdbStatus := http.StatusOK
	evictStatus := http.StatusCreated
	evictRespBody := map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success"}
	evictPostCount := 0
	var lastEvictionBody string
	var sarSubresourceSeen string

	s := setupTypedAndDynamicK8sStub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
			var sar authv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&sar)
			if sar.Spec.ResourceAttributes != nil && sar.Spec.ResourceAttributes.Subresource != "" {
				sarSubresourceSeen = sar.Spec.ResourceAttributes.Subresource
			}
			sar.APIVersion = authv1.SchemeGroupVersion.String()
			sar.Kind = "SelfSubjectAccessReview"
			sar.Status.Allowed = true
			_ = json.NewEncoder(w).Encode(sar)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/shop/pods/web-abc":
			_ = json.NewEncoder(w).Encode(pod)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/shop/pods/bare":
			_ = json.NewEncoder(w).Encode(unmanagedPod)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/policy/v1/namespaces/shop/poddisruptionbudgets":
			if pdbStatus != http.StatusOK {
				w.WriteHeader(pdbStatus)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": pdbStatus})
				return
			}
			_ = json.NewEncoder(w).Encode(&policyv1.PodDisruptionBudgetList{
				TypeMeta: metav1.TypeMeta{APIVersion: "policy/v1", Kind: "PodDisruptionBudgetList"},
				Items: []policyv1.PodDisruptionBudget{{
					ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web-pdb"},
					Spec:       policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}},
					Status:     policyv1.PodDisruptionBudgetStatus{DisruptionsAllowed: 0, ExpectedPods: 1},
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/shop/pods/web-abc/eviction":
			evictPostCount++
			b, _ := io.ReadAll(r.Body)
			lastEvictionBody = string(b)
			w.WriteHeader(evictStatus)
			_ = json.NewEncoder(w).Encode(evictRespBody)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	// 1. Access checks pods/eviction subresource.
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/access",
		`{"target":{"namespace":"shop","name":"web-abc"}}`, nil)
	if rec.Code != http.StatusOK || sarSubresourceSeen != "eviction" {
		t.Fatalf("evict access status=%d subresource=%q body=%s", rec.Code, sarSubresourceSeen, rec.Body.String())
	}

	// 2. Unmanaged pod refused with 422 action_not_applicable.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/preview",
		`{"target":{"namespace":"shop","name":"bare"}}`, nil)
	if rec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, rec).Code != pkgactions.ErrCodeActionNotApplicable {
		t.Fatalf("unmanaged pod status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Preview with blocking PDB surfaces pdb_may_block warning and uid_only precondition.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/preview",
		`{"target":{"namespace":"shop","name":"web-abc"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("evict preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prev)
	if pre := decodeTestPrecondition(t, prev.FromPreview.Preconditions[0]); pre.Strategy != resourceactions.PreconditionUIDOnly || pre.ResourceVersion != "" {
		t.Fatalf("evict precondition = %+v, want uid_only without RV", pre)
	}
	if len(prev.Warnings) == 0 || prev.Warnings[0].Code != "pdb_may_block" {
		t.Fatalf("evict warnings = %+v, want pdb_may_block", prev.Warnings)
	}

	// 4. Preview when PDB list returns 403 succeeds with pdb_unchecked warning (and IDENTICAL digest!).
	mu.Lock()
	pdbStatus = http.StatusForbidden
	mu.Unlock()
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/preview",
		`{"target":{"namespace":"shop","name":"web-abc"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("evict preview with 403 PDB status=%d body=%s", rec.Code, rec.Body.String())
	}
	var prevUnchecked pkgactions.PreviewResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &prevUnchecked)
	if prevUnchecked.FromPreview.Digest != prev.FromPreview.Digest {
		t.Fatalf("PDB visibility changed digest: %s != %s", prevUnchecked.FromPreview.Digest, prev.FromPreview.Digest)
	}
	if len(prevUnchecked.Warnings) == 0 || prevUnchecked.Warnings[0].Code != "pdb_unchecked" {
		t.Fatalf("warnings = %+v, want pdb_unchecked", prevUnchecked.Warnings)
	}

	// 5. Execute succeeds -> 202 Accepted, single POST with UID precondition and NO ResourceVersion.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/execute", pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web-abc"}, ExecutionID: "evict-1", FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("evict execute status=%d, want 202: %s", rec.Code, rec.Body.String())
	}
	var execResp pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &execResp)
	if execResp.Outcome != pkgactions.OutcomeAccepted || evictPostCount != 1 || execResp.ExecutedAs == nil || execResp.ExecutedAs.User == "" {
		t.Fatalf("execResp=%+v postCount=%d", execResp, evictPostCount)
	}
	if strings.Contains(rec.Body.String(), `"effects"`) {
		t.Fatalf("202 accepted body must omit effects: %s", rec.Body.String())
	}
	if !strings.Contains(lastEvictionBody, `"uid":"pod-uid-1"`) || strings.Contains(lastEvictionBody, `"resourceVersion"`) {
		t.Fatalf("eviction POST body = %s, want UID only without resourceVersion", lastEvictionBody)
	}

	// 6. EVERY post-dispatch failure (429 PDB denied, 429 generic, 409 Conflict, 500 Internal) -> 503 dispatch_unknown, retry: none, dispatch: unknown, zero retries.
	// Only a structured DisruptionBudget cause gets the static PDB refusal message, and raw Kubernetes cause/names are never echoed.
	for _, tc := range []struct {
		name            string
		status          int
		body            map[string]any
		wantMsgContains []string
		forbidInBody    []string
	}{
		{
			name:   "pdb_429",
			status: http.StatusTooManyRequests,
			body: map[string]any{
				"kind": "Status", "apiVersion": "v1", "status": "Failure",
				"message": "Cannot evict pod as it would violate the pod's disruption budget: secret-pdb-name",
				"reason":  "TooManyRequests", "code": 429,
				"details": map[string]any{"causes": []any{map[string]any{
					"reason":  "DisruptionBudget",
					"message": "The disruption budget secret-pdb-name needs 2 healthy pods",
				}}},
			},
			wantMsgContains: []string{"Kubernetes reported a PodDisruptionBudget refusal", "Pod shop/web-abc", "inspect the Pod and PodDisruptionBudget"},
			forbidInBody:    []string{"secret-pdb-name", "needs 2 healthy pods", "Cannot evict pod"},
		},
		{
			name:   "throttle_429",
			status: http.StatusTooManyRequests,
			body: map[string]any{
				"kind": "Status", "apiVersion": "v1", "status": "Failure",
				"message": "apiserver rate limit: secret-throttle-detail",
				"reason":  "TooManyRequests", "code": 429,
			},
			wantMsgContains: []string{"did not return an accepted confirmation"},
			forbidInBody:    []string{"PodDisruptionBudget refusal", "secret-throttle-detail"},
		},
		{
			name:            "conflict_409",
			status:          http.StatusConflict,
			body:            map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Conflict", "code": 409},
			wantMsgContains: []string{"did not return an accepted confirmation"},
			forbidInBody:    []string{"PodDisruptionBudget refusal"},
		},
		{
			name:            "error_500",
			status:          http.StatusInternalServerError,
			body:            map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "InternalError", "code": 500},
			wantMsgContains: []string{"did not return an accepted confirmation"},
			forbidInBody:    []string{"PodDisruptionBudget refusal"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			evictStatus = tc.status
			evictRespBody = tc.body
			before := evictPostCount
			mu.Unlock()
			rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/execute", pkgactions.ExecuteRequest{
				Target: pkgactions.TargetRef{Namespace: "shop", Name: "web-abc"}, ExecutionID: "evict-" + tc.name, FromPreview: &prev.FromPreview,
			}, nil)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status=%d, want 503: %s", rec.Code, rec.Body.String())
			}
			e := decodeD4Error(t, rec)
			if e.Code != pkgactions.ErrCodeDispatchUnknown || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchUnknown || e.ExecutionID != "evict-"+tc.name {
				t.Fatalf("error = %+v", e)
			}
			for _, want := range tc.wantMsgContains {
				if !strings.Contains(e.Message, want) {
					t.Fatalf("error message %q missing %q", e.Message, want)
				}
			}
			rawBody := rec.Body.String()
			for _, forbid := range tc.forbidInBody {
				if strings.Contains(rawBody, forbid) {
					t.Fatalf("wire body leaked %q: %s", forbid, rawBody)
				}
			}
			if evictPostCount != before+1 {
				t.Fatalf("eviction retried: postCount=%d, want %d", evictPostCount, before+1)
			}
		})
	}

	// 7. Observe is off for eviction -> 422 action_not_applicable.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/observe", pkgactions.ObserveRequest{
		ExecutionID: "evict-1", Target: pkgactions.TargetRef{Namespace: "shop", Name: "web-abc"}, FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, rec).Code != pkgactions.ErrCodeActionNotApplicable {
		t.Fatalf("evict observe status=%d body=%s", rec.Code, rec.Body.String())
	}
}
