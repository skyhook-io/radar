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

func setupTypedAndDynamicK8sRoundTripStub(t *testing.T, rt roundTripFunc) *Server {
	t.Helper()
	cfg := &rest.Config{QPS: -1, Host: "http://apiserver.test", Transport: rt}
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
	prevClient := k8s.SetTestClient(typedClient)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	return New(Config{DevMode: true})
}

func TestMountedD4CatalogContainsExactApprovedActions(t *testing.T) {
	s := setupMountedD4TestServer(t, Config{ListenAddress: DefaultListenAddress}, nil, nil, nil)

	rec := doD4Request(t, s.router, http.MethodGet, "/api/resource-actions", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/resource-actions = %d: %s", rec.Code, rec.Body.String())
	}
	var cat pkgactions.CatalogResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cat); err != nil {
		t.Fatal(err)
	}

	wantActions := map[pkgactions.ActionID]struct {
		observe bool
		scope   pkgactions.TargetScope
	}{
		pkgactions.ActionServiceRouteToDeployment:             {observe: false, scope: pkgactions.ScopeNamespaced},
		"apps/Deployment/scale":                               {observe: false, scope: pkgactions.ScopeNamespaced},
		"apps/StatefulSet/scale":                              {observe: false, scope: pkgactions.ScopeNamespaced},
		"argoproj.io/Rollout/scale":                           {observe: false, scope: pkgactions.ScopeNamespaced},
		"argoproj.io/Workflow/stop":                           {observe: false, scope: pkgactions.ScopeNamespaced},
		"apps/Deployment/pause":                               {observe: false, scope: pkgactions.ScopeNamespaced},
		"apps/Deployment/resume":                              {observe: false, scope: pkgactions.ScopeNamespaced},
		"batch/CronJob/suspend":                               {observe: false, scope: pkgactions.ScopeNamespaced},
		"batch/CronJob/resume":                                {observe: false, scope: pkgactions.ScopeNamespaced},
		"batch/Job/suspend":                                   {observe: false, scope: pkgactions.ScopeNamespaced},
		"batch/Job/resume":                                    {observe: false, scope: pkgactions.ScopeNamespaced},
		"apps/Deployment/restart":                             {observe: true, scope: pkgactions.ScopeNamespaced},
		"apps/StatefulSet/restart":                            {observe: true, scope: pkgactions.ScopeNamespaced},
		"apps/DaemonSet/restart":                              {observe: true, scope: pkgactions.ScopeNamespaced},
		"argoproj.io/Rollout/abort":                           {observe: false, scope: pkgactions.ScopeNamespaced},
		"argoproj.io/Rollout/restart":                         {observe: false, scope: pkgactions.ScopeNamespaced},
		"argoproj.io/Rollout/retry":                           {observe: false, scope: pkgactions.ScopeNamespaced},
		"apps/Deployment/rollback":                            {observe: false, scope: pkgactions.ScopeNamespaced},
		"apps/StatefulSet/rollback":                           {observe: false, scope: pkgactions.ScopeNamespaced},
		"apps/DaemonSet/rollback":                             {observe: false, scope: pkgactions.ScopeNamespaced},
		"argoproj.io/Rollout/rollback":                        {observe: false, scope: pkgactions.ScopeNamespaced},
		"batch/CronJob/trigger":                               {observe: true, scope: pkgactions.ScopeNamespaced},
		"cert-manager.io/Certificate/renew":                   {observe: false, scope: pkgactions.ScopeNamespaced},
		"core/Pod/evict":                                      {observe: false, scope: pkgactions.ScopeNamespaced},
		"helm.toolkit.fluxcd.io/HelmRelease/reconcile":        {observe: false, scope: pkgactions.ScopeNamespaced},
		"helm.toolkit.fluxcd.io/HelmRelease/resume":           {observe: false, scope: pkgactions.ScopeNamespaced},
		"helm.toolkit.fluxcd.io/HelmRelease/suspend":          {observe: false, scope: pkgactions.ScopeNamespaced},
		"config.projectsveltos.io/ClusterProfile/pause":       {observe: false, scope: pkgactions.ScopeCluster},
		"config.projectsveltos.io/ClusterProfile/resume":      {observe: false, scope: pkgactions.ScopeCluster},
		"config.projectsveltos.io/Profile/pause":              {observe: false, scope: pkgactions.ScopeNamespaced},
		"config.projectsveltos.io/Profile/resume":             {observe: false, scope: pkgactions.ScopeNamespaced},
		"keda.sh/ScaledJob/pause":                             {observe: false, scope: pkgactions.ScopeNamespaced},
		"keda.sh/ScaledJob/resume":                            {observe: false, scope: pkgactions.ScopeNamespaced},
		"keda.sh/ScaledObject/pause":                          {observe: false, scope: pkgactions.ScopeNamespaced},
		"keda.sh/ScaledObject/resume":                         {observe: false, scope: pkgactions.ScopeNamespaced},
		"external-secrets.io/ExternalSecret/sync":             {observe: false, scope: pkgactions.ScopeNamespaced},
		"external-secrets.io/PushSecret/sync":                 {observe: false, scope: pkgactions.ScopeNamespaced},
		"kueue.x-k8s.io/Workload/resume":                      {observe: false, scope: pkgactions.ScopeNamespaced},
		"kueue.x-k8s.io/Workload/stop":                        {observe: false, scope: pkgactions.ScopeNamespaced},
		"kustomize.toolkit.fluxcd.io/Kustomization/reconcile": {observe: false, scope: pkgactions.ScopeNamespaced},
		"kustomize.toolkit.fluxcd.io/Kustomization/resume":    {observe: false, scope: pkgactions.ScopeNamespaced},
		"kustomize.toolkit.fluxcd.io/Kustomization/suspend":   {observe: false, scope: pkgactions.ScopeNamespaced},
		"notification.toolkit.fluxcd.io/Alert/resume":         {observe: false, scope: pkgactions.ScopeNamespaced},
		"notification.toolkit.fluxcd.io/Alert/suspend":        {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/Bucket/reconcile":           {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/Bucket/resume":              {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/Bucket/suspend":             {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/GitRepository/reconcile":    {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/GitRepository/resume":       {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/GitRepository/suspend":      {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/HelmChart/reconcile":        {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/HelmChart/resume":           {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/HelmChart/suspend":          {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/HelmRepository/reconcile":   {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/HelmRepository/resume":      {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/HelmRepository/suspend":     {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/OCIRepository/reconcile":    {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/OCIRepository/resume":       {observe: false, scope: pkgactions.ScopeNamespaced},
		"source.toolkit.fluxcd.io/OCIRepository/suspend":      {observe: false, scope: pkgactions.ScopeNamespaced},
		"core/Node/cordon":                                    {observe: false, scope: pkgactions.ScopeCluster},
		"core/Node/drain":                                     {observe: false, scope: pkgactions.ScopeCluster},
		"core/Node/uncordon":                                  {observe: false, scope: pkgactions.ScopeCluster},
		"apps/Deployment/set-images":                          {observe: false, scope: pkgactions.ScopeNamespaced},
		"apps/StatefulSet/set-images":                         {observe: false, scope: pkgactions.ScopeNamespaced},
		"apps/DaemonSet/set-images":                           {observe: false, scope: pkgactions.ScopeNamespaced},
	}
	if len(cat.Actions) != len(wantActions) {
		t.Fatalf("catalog count = %d, want %d (%+v)", len(cat.Actions), len(wantActions), cat.Actions)
	}
	for _, entry := range cat.Actions {
		want, ok := wantActions[entry.ID]
		if !ok {
			t.Errorf("unexpected action in D4 catalog: %q", entry.ID)
			continue
		}
		if entry.Observe != want.observe {
			t.Errorf("%s observe = %v, want %v", entry.ID, entry.Observe, want.observe)
		}
		if entry.ActionVersion != 1 || entry.Scope != want.scope {
			t.Errorf("%s metadata = %+v, want version=1 scope=%q", entry.ID, entry, want.scope)
		}
		if ap, ok := entry.ParametersSchema["additionalProperties"].(bool); !ok || ap {
			t.Errorf("%s parametersSchema must be closed (additionalProperties:false): %+v", entry.ID, entry.ParametersSchema)
		}
	}
	if strings.Contains(rec.Body.String(), `"reviewable"`) || strings.Contains(rec.Body.String(), `"effectClasses"`) {
		t.Fatalf("catalog JSON must omit removed reviewable/effectClasses fields: %s", rec.Body.String())
	}

	// GET /api/capabilities also advertises resourceActions:true and contractVersion:1 with the same action IDs.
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
	if !caps.Features.ResourceActions || caps.ReviewedActions == nil || caps.ReviewedActions.ContractVersion != 1 || len(caps.ReviewedActions.Actions) != len(wantActions) {
		t.Fatalf("capabilities = %+v", caps)
	}
	wantIDs := make([]pkgactions.ActionID, 0, len(wantActions))
	for id := range wantActions {
		wantIDs = append(wantIDs, id)
	}
	slices.Sort(wantIDs)
	if !slices.Equal(caps.ReviewedActions.Actions, wantIDs) {
		t.Fatalf("capabilities reviewedActions = %v, want %v", caps.ReviewedActions.Actions, wantIDs)
	}
}

func TestMountedD4PodEvictionUIDGuardAndClassification(t *testing.T) {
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
	podGetStatus := http.StatusOK
	pdbStatus := http.StatusOK
	evictStatus := http.StatusCreated
	evictContentType := "application/json"
	evictRawBody := `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Success","code":201}`
	var evictTransportErr error
	evictPostCount := 0
	var lastEvictionBody string
	var sarChecked []authv1.ResourceAttributes

	s := setupTypedAndDynamicK8sRoundTripStub(t, func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/shop/pods/web-abc/eviction" {
			evictPostCount++
			b, _ := io.ReadAll(r.Body)
			lastEvictionBody = string(b)
			if evictTransportErr != nil {
				return nil, evictTransportErr
			}
			rec := httptest.NewRecorder()
			if evictContentType != "" {
				rec.Header().Set("Content-Type", evictContentType)
			}
			rec.WriteHeader(evictStatus)
			_, _ = io.WriteString(rec, evictRawBody)
			return rec.Result(), nil
		}

		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
			var sar authv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&sar)
			if sar.Spec.ResourceAttributes != nil {
				sarChecked = append(sarChecked, *sar.Spec.ResourceAttributes)
			}
			sar.APIVersion = authv1.SchemeGroupVersion.String()
			sar.Kind = "SelfSubjectAccessReview"
			sar.Status.Allowed = true
			_ = json.NewEncoder(w).Encode(sar)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/shop/pods/web-abc":
			if podGetStatus != http.StatusOK {
				reason := "Forbidden"
				if podGetStatus == http.StatusUnauthorized {
					reason = "Unauthorized"
				}
				w.WriteHeader(podGetStatus)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"kind": "Status", "apiVersion": "v1", "status": "Failure",
					"message": "pre-dispatch pod get denied", "reason": reason, "code": podGetStatus,
				})
				return w.Result(), nil
			}
			_ = json.NewEncoder(w).Encode(pod)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/shop/pods/bare":
			_ = json.NewEncoder(w).Encode(unmanagedPod)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/policy/v1/namespaces/shop/poddisruptionbudgets":
			if pdbStatus != http.StatusOK {
				w.WriteHeader(pdbStatus)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": pdbStatus})
				return w.Result(), nil
			}
			_ = json.NewEncoder(w).Encode(&policyv1.PodDisruptionBudgetList{
				TypeMeta: metav1.TypeMeta{APIVersion: "policy/v1", Kind: "PodDisruptionBudgetList"},
				Items: []policyv1.PodDisruptionBudget{{
					ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web-pdb"},
					Spec:       policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}},
					Status:     policyv1.PodDisruptionBudgetStatus{DisruptionsAllowed: 0, ExpectedPods: 1},
				}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})

	// 1. Access checks exact named pods get and pods/eviction create.
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/access",
		`{"target":{"namespace":"shop","name":"web-abc"}}`, nil)
	if rec.Code != http.StatusOK || len(sarChecked) != 2 {
		t.Fatalf("evict access status=%d sarChecked=%+v body=%s", rec.Code, sarChecked, rec.Body.String())
	}
	if sarChecked[0].Group != "" || sarChecked[0].Resource != "pods" || sarChecked[0].Subresource != "" ||
		sarChecked[0].Verb != "get" || sarChecked[0].Namespace != "shop" || sarChecked[0].Name != "web-abc" ||
		sarChecked[1].Group != "" || sarChecked[1].Resource != "pods" || sarChecked[1].Subresource != "eviction" ||
		sarChecked[1].Verb != "create" || sarChecked[1].Namespace != "shop" || sarChecked[1].Name != "web-abc" {
		t.Fatalf("evict access SARs = %+v, want named pods/get and pods/eviction/create", sarChecked)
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

	// 6. Post-POST wire-shape classification: only 429+DisruptionBudget is retry-later;
	// every other post-POST failure defaults to 503 dispatch_unknown (retry: none) with 1 POST.
	execEvict := func(t *testing.T, id string, fp *pkgactions.FromPreview) *httptest.ResponseRecorder {
		t.Helper()
		return doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/execute", pkgactions.ExecuteRequest{
			Target: pkgactions.TargetRef{Namespace: "shop", Name: "web-abc"}, ExecutionID: id, FromPreview: fp,
		}, nil)
	}
	statusJSON := func(code int32, reason metav1.StatusReason, msg string, causes ...metav1.StatusCause) string {
		st := metav1.Status{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
			Status:   metav1.StatusFailure, Message: msg, Reason: reason, Code: code,
		}
		if len(causes) > 0 {
			st.Details = &metav1.StatusDetails{Causes: causes}
		}
		b, _ := json.Marshal(st)
		return string(b)
	}
	pdbCause := func(msg string) metav1.StatusCause {
		return metav1.StatusCause{Type: policyv1.DisruptionBudgetCause, Message: msg}
	}

	t.Run("pdb_429_with_cause", func(t *testing.T) {
		mu.Lock()
		evictStatus, evictContentType, evictTransportErr = http.StatusTooManyRequests, "application/json", nil
		evictRawBody = statusJSON(429, metav1.StatusReasonTooManyRequests,
			"Cannot evict pod as it would violate the pod's disruption budget: secret-pdb-name",
			pdbCause("The disruption budget secret-pdb-name needs 2 healthy pods"))
		before := evictPostCount
		mu.Unlock()

		rec := execEvict(t, "evict-pdb-429", &prev.FromPreview)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("status=%d, want 429: %s", rec.Code, rec.Body.String())
		}
		e := decodeD4Error(t, rec)
		if e.Code != pkgactions.ErrCodeTemporarilyUnavailable || e.Retry != pkgactions.RetryLater ||
			e.Dispatch != pkgactions.DispatchNotDispatched || e.ExecutionID != "evict-pdb-429" {
			t.Fatalf("error = %+v", e)
		}
		for _, want := range []string{"PodDisruptionBudget", "Pod shop/web-abc", "try again later"} {
			if !strings.Contains(e.Message, want) {
				t.Fatalf("error message %q missing %q", e.Message, want)
			}
		}
		for _, forbid := range []string{"secret-pdb-name", "needs 2 healthy pods", "Cannot evict pod"} {
			if strings.Contains(rec.Body.String(), forbid) {
				t.Fatalf("wire body leaked %q: %s", forbid, rec.Body.String())
			}
		}
		if evictPostCount != before+1 {
			t.Fatalf("eviction POST count = %d, want %d", evictPostCount, before+1)
		}
	})

	for _, tc := range []struct {
		name         string
		status       int
		contentType  string
		rawBody      string
		transportErr error
		forbid       string
	}{
		{"post_401", http.StatusUnauthorized, "application/json", statusJSON(401, metav1.StatusReasonUnauthorized, "secret-token"), nil, "secret-token"},
		{"post_403_no_pdb", http.StatusForbidden, "application/json", statusJSON(403, metav1.StatusReasonForbidden, "secret-rbac"), nil, "secret-rbac"},
		{"post_403_pdb_k8s_1_37", http.StatusForbidden, "application/json", statusJSON(403, metav1.StatusReasonForbidden, "secret-pdb-137", pdbCause("still processing")), nil, "secret-pdb-137"},
		{"plain_429", http.StatusTooManyRequests, "application/json", statusJSON(429, metav1.StatusReasonTooManyRequests, "secret-throttle"), nil, "secret-throttle"},
		{"conflict_409", http.StatusConflict, "application/json", statusJSON(409, metav1.StatusReasonConflict, "conflict"), nil, ""},
		{"error_500", http.StatusInternalServerError, "application/json", statusJSON(500, metav1.StatusReasonInternalError, "internal"), nil, ""},
		{"transport_loss", 0, "", "", io.ErrUnexpectedEOF, ""},
		{"missing_201_body", http.StatusCreated, "application/json", "", nil, ""},
		{"unreadable_200_html", http.StatusOK, "text/html", "<html>proxy</html>", nil, ""},
		{"typeless_200_status_json", http.StatusOK, "application/json", `{"status":"Success"}`, nil, ""},
		{"truncated_201_json", http.StatusCreated, "application/json", `{"kind":"Status","status":"Succ`, nil, ""},
		{"non_success_200_status", http.StatusOK, "application/json", statusJSON(429, metav1.StatusReasonTooManyRequests, "secret-200", pdbCause("budget")), nil, "secret-200"},
		{"post_403_mismatched_429_pdb_body", http.StatusForbidden, "application/json", statusJSON(429, metav1.StatusReasonTooManyRequests, "secret-403-429", pdbCause("budget")), nil, "secret-403-429"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			evictStatus, evictContentType, evictRawBody, evictTransportErr = tc.status, tc.contentType, tc.rawBody, tc.transportErr
			before := evictPostCount
			mu.Unlock()
			rec := execEvict(t, "evict-"+tc.name, &prev.FromPreview)
			e := decodeD4Error(t, rec)
			if rec.Code != http.StatusServiceUnavailable || e.Code != pkgactions.ErrCodeDispatchUnknown ||
				e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchUnknown || e.ExecutionID != "evict-"+tc.name ||
				!strings.Contains(e.Message, "did not return an accepted confirmation") {
				t.Fatalf("status=%d error=%+v", rec.Code, e)
			}
			if tc.forbid != "" && strings.Contains(rec.Body.String(), tc.forbid) {
				t.Fatalf("wire body leaked %q: %s", tc.forbid, rec.Body.String())
			}
			if evictPostCount != before+1 {
				t.Fatalf("eviction POST count = %d, want %d", evictPostCount, before+1)
			}
		})
	}

	// 7. Pre-dispatch 401/403 on Pods.Get stay identity_required / forbidden with 0 POSTs.
	for _, tc := range []struct {
		name      string
		getStatus int
		wantCode  pkgactions.ErrorCode
	}{
		{"pre_dispatch_401", http.StatusUnauthorized, pkgactions.ErrCodeIdentityRequired},
		{"pre_dispatch_403", http.StatusForbidden, pkgactions.ErrCodeForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			podGetStatus = tc.getStatus
			before := evictPostCount
			mu.Unlock()
			defer func() { mu.Lock(); podGetStatus = http.StatusOK; mu.Unlock() }()
			rec := execEvict(t, "evict-"+tc.name, &prev.FromPreview)
			e := decodeD4Error(t, rec)
			if rec.Code != tc.getStatus || e.Code != tc.wantCode || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched {
				t.Fatalf("status=%d error=%+v", rec.Code, e)
			}
			if evictPostCount != before {
				t.Fatalf("pre-dispatch denial sent eviction POST: postCount=%d, want %d", evictPostCount, before)
			}
		})
	}

	// 8. B3: Pending -> Running change detected at execute requires a new preview (409 preview_mismatch, 0 POSTs)
	// while keeping C3's atomic UID-only precondition.
	t.Run("pending_to_running_requires_repreview", func(t *testing.T) {
		mu.Lock()
		pod.Status.Phase = corev1.PodPending
		evictStatus, evictContentType, evictTransportErr = http.StatusCreated, "application/json", nil
		evictRawBody = `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Success","code":201}`
		mu.Unlock()
		defer func() { mu.Lock(); pod.Status.Phase = corev1.PodRunning; mu.Unlock() }()

		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/preview",
			`{"target":{"namespace":"shop","name":"web-abc"}}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("pending preview status=%d body=%s", rec.Code, rec.Body.String())
		}
		var prevPending pkgactions.PreviewResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &prevPending)
		if prevPending.FromPreview.Digest == prev.FromPreview.Digest {
			t.Fatalf("Pending and Running previews produced identical digest %s", prevPending.FromPreview.Digest)
		}
		if len(prevPending.Warnings) == 0 || prevPending.Warnings[0].Code != "bypasses_pdb" {
			t.Fatalf("pending preview warnings = %+v, want bypasses_pdb", prevPending.Warnings)
		}

		mu.Lock()
		pod.Status.Phase = corev1.PodRunning
		before := evictPostCount
		mu.Unlock()

		rec = execEvict(t, "evict-b3-stale", &prevPending.FromPreview)
		e := decodeD4Error(t, rec)
		if rec.Code != http.StatusConflict || e.Code != pkgactions.ErrCodePreviewMismatch ||
			e.Retry != pkgactions.RetryReapprove || e.Dispatch != pkgactions.DispatchNotDispatched || evictPostCount != before {
			t.Fatalf("Pending->Running execute status=%d err=%+v postCount=%d/%d", rec.Code, e, evictPostCount, before)
		}

		// Re-preview while Running succeeds and keeps UID-only precondition without RV.
		rec = execEvict(t, "evict-b3-fresh", &prev.FromPreview)
		if rec.Code != http.StatusAccepted || evictPostCount != before+1 ||
			!strings.Contains(lastEvictionBody, `"uid":"pod-uid-1"`) || strings.Contains(lastEvictionBody, `"resourceVersion"`) {
			t.Fatalf("fresh Running execute status=%d postCount=%d/%d body=%s", rec.Code, evictPostCount, before+1, lastEvictionBody)
		}
	})

	t.Run("target_replaced_and_terminal_or_terminating_drift_refuse_before_post", func(t *testing.T) {
		origUID, origOwners, origPhase, origDel := pod.UID, pod.OwnerReferences, pod.Status.Phase, pod.DeletionTimestamp
		now := metav1.Now()
		for _, tc := range []struct {
			name       string
			mutate     func()
			wantStatus int
			wantCode   pkgactions.ErrorCode
		}{
			{"replaced_unmanaged", func() { pod.UID = "pod-uid-replacement"; pod.OwnerReferences = nil }, http.StatusConflict, pkgactions.ErrCodeTargetReplaced},
			{"succeeded", func() { pod.Status.Phase = corev1.PodSucceeded }, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable},
			{"terminating", func() { pod.DeletionTimestamp = &now }, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable},
		} {
			mu.Lock()
			pod.UID, pod.OwnerReferences, pod.Status.Phase, pod.DeletionTimestamp = origUID, origOwners, origPhase, origDel
			tc.mutate()
			before := evictPostCount
			mu.Unlock()
			rec := execEvict(t, "evict-"+tc.name, &prev.FromPreview)
			e := decodeD4Error(t, rec)
			if rec.Code != tc.wantStatus || e.Code != tc.wantCode || e.Retry != pkgactions.RetryNone || e.Dispatch != pkgactions.DispatchNotDispatched || evictPostCount != before {
				t.Fatalf("%s status=%d err=%+v postCount=%d/%d", tc.name, rec.Code, e, evictPostCount, before)
			}
		}
		mu.Lock()
		pod.UID, pod.OwnerReferences, pod.Status.Phase, pod.DeletionTimestamp = origUID, origOwners, origPhase, origDel
		mu.Unlock()
	})

	// 9. Observe is off for eviction -> 422 action_not_applicable.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/observe", pkgactions.ObserveRequest{
		ExecutionID: "evict-1", Target: pkgactions.TargetRef{Namespace: "shop", Name: "web-abc"}, FromPreview: &prev.FromPreview,
	}, nil)
	if rec.Code != http.StatusUnprocessableEntity || decodeD4Error(t, rec).Code != pkgactions.ErrCodeActionNotApplicable {
		t.Fatalf("evict observe status=%d body=%s", rec.Code, rec.Body.String())
	}
}
