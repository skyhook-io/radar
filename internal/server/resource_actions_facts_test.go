package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authv1 "k8s.io/api/authorization/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/internal/resourceactions/facts"
	"github.com/skyhook-io/radar/pkg/readreason"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func setupMountedPreviewFactsCluster(
	t *testing.T,
	watchArgo bool,
	includeKEDA bool,
	sarDecide func(authv1.ResourceAttributes) bool,
) (*Server, *atomic.Int32) {
	t.Helper()

	verbs := []string{"create", "delete", "get", "list", "patch", "update", "watch"}
	argoAppGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	kedaGVR := schema.GroupVersionResource{Group: "keda.sh", Version: "v1alpha1", Resource: "scaledobjects"}
	deployGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}

	depWebObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"namespace":       "prod",
			"name":            "web",
			"uid":             "uid-web",
			"resourceVersion": "11",
			"annotations": map[string]any{
				"argocd.argoproj.io/tracking-id": "web-app:apps/Deployment:prod/web",
			},
		},
		"spec": map[string]any{"replicas": int64(2)},
	}}
	depPlainObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"namespace":       "prod",
			"name":            "plain",
			"uid":             "uid-plain",
			"resourceVersion": "12",
		},
		"spec": map[string]any{"replicas": int64(2)},
	}}
	cronJobObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "CronJob",
		"metadata": map[string]any{
			"namespace":       "prod",
			"name":            "nightly",
			"uid":             "uid-nightly",
			"resourceVersion": "21",
		},
		"spec": map[string]any{
			"schedule": "0 0 * * *",
			"suspend":  false,
			"jobTemplate": map[string]any{
				"spec": map[string]any{
					"template": map[string]any{
						"spec": map[string]any{
							"restartPolicy": "Never",
							"containers":    []any{map[string]any{"name": "run", "image": "busybox:1.36"}},
						},
					},
				},
			},
		},
	}}
	argoAppObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata": map[string]any{
			"namespace": "argocd",
			"name":      "web-app",
			"uid":       "uid-argo-web-app",
		},
		"spec": map[string]any{
			"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"},
			"syncPolicy":  map[string]any{"automated": map[string]any{"selfHeal": true, "prune": true}},
		},
		"status": map[string]any{
			"reconciledAt": "2026-11-29T12:00:00Z",
			"resources": []any{
				map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "web", "version": "v1"},
				map[string]any{"group": "batch", "kind": "CronJob", "namespace": "prod", "name": "nightly", "version": "v1"},
			},
		},
	}}

	listKinds := map[schema.GroupVersionResource]string{
		deployGVR:  "DeploymentList",
		argoAppGVR: "ApplicationList",
	}
	apiResources := []k8s.APIResource{
		{Group: "", Version: "v1", Kind: "Pod", Name: "pods", Namespaced: true, Verbs: verbs},
		{Group: "", Version: "v1", Kind: "Namespace", Name: "namespaces", Namespaced: false, Verbs: verbs},
		{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true, Verbs: verbs},
		{Group: "batch", Version: "v1", Kind: "CronJob", Name: "cronjobs", Namespaced: true, Verbs: verbs},
		{Group: "autoscaling", Version: "v2", Kind: "HorizontalPodAutoscaler", Name: "horizontalpodautoscalers", Namespaced: true, Verbs: verbs},
		{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application", Name: "applications", Namespaced: true, IsCRD: true, Verbs: verbs},
	}
	if includeKEDA {
		listKinds[kedaGVR] = "ScaledObjectList"
		apiResources = append(apiResources, k8s.APIResource{
			Group: "keda.sh", Version: "v1alpha1", Kind: "ScaledObject", Name: "scaledobjects", Namespaced: true, IsCRD: true, Verbs: verbs,
		})
	}

	dynClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		listKinds,
		depWebObj.DeepCopy(),
		depPlainObj.DeepCopy(),
		argoAppObj.DeepCopy(),
	)
	var deployGetCount atomic.Int32
	dynClient.PrependReactor("get", "deployments", func(_ k8stesting.Action) (bool, runtime.Object, error) {
		deployGetCount.Add(1)
		return false, nil, nil
	})

	replicas := int32(2)
	typedObjects := []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "argocd"}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   "prod",
				Name:        "web",
				UID:         types.UID("uid-web"),
				Annotations: map[string]string{"argocd.argoproj.io/tracking-id": "web-app:apps/Deployment:prod/web"},
			},
			Spec: appsv1.DeploymentSpec{Replicas: &replicas},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "plain", UID: types.UID("uid-plain")},
			Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
		},
		&batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "nightly", UID: types.UID("uid-nightly")},
		},
		&autoscalingv2.HorizontalPodAutoscaler{
			ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "web-hpa", UID: types.UID("uid-web-hpa")},
			Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
				ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
					APIVersion: "apps/v1",
					Kind:       "Deployment",
					Name:       "web",
				},
				MaxReplicas: 10,
			},
		},
	}

	prevStatus := k8s.GetConnectionStatus()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(prevStatus) })

	if err := k8s.InitTestDynamicResourceCache(dynClient, apiResources); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	useTestResourceCache(t, fake.NewClientset(typedObjects...))

	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/web":
			deployGetCount.Add(1)
			_ = json.NewEncoder(rec).Encode(depWebObj.Object)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/plain":
			deployGetCount.Add(1)
			_ = json.NewEncoder(rec).Encode(depPlainObj.Object)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/prod/cronjobs/nightly":
			_ = json.NewEncoder(rec).Encode(cronJobObj.Object)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/prod/pods/web-pod":
			_ = json.NewEncoder(rec).Encode(map[string]any{
				"apiVersion": "v1",
				"kind":       "Pod",
				"metadata": map[string]any{
					"namespace":       "prod",
					"name":            "web-pod",
					"uid":             "uid-pod-1",
					"resourceVersion": "5",
					"ownerReferences": []any{
						map[string]any{
							"apiVersion": "apps/v1",
							"kind":       "ReplicaSet",
							"name":       "web-rs",
							"uid":        "uid-rs-1",
							"controller": true,
						},
					},
				},
				"spec":   map[string]any{"nodeName": "node-a"},
				"status": map[string]any{"phase": "Running"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/policy/v1/namespaces/prod/poddisruptionbudgets":
			_ = json.NewEncoder(rec).Encode(map[string]any{"apiVersion": "policy/v1", "kind": "PodDisruptionBudgetList", "items": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/apis/authorization.k8s.io/v1/subjectaccessreviews":
			var review authv1.SubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil || review.Spec.ResourceAttributes == nil {
				rec.WriteHeader(http.StatusBadRequest)
				break
			}
			if sarDecide != nil {
				review.Status.Allowed = sarDecide(*review.Spec.ResourceAttributes)
			}
			_ = json.NewEncoder(rec).Encode(review)
		default:
			rec.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(rec).Encode(map[string]any{"kind": "Status", "status": "Failure", "reason": "NotFound", "code": 404})
		}
		return rec.Result(), nil
	})
	restCfg := &rest.Config{
		Host:          "http://apiserver.test",
		Transport:     rt,
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
		QPS:           -1,
	}
	clientset, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		t.Fatalf("kubernetes.NewForConfig: %v", err)
	}
	prevCfg := k8s.SetTestConfig(restCfg)
	t.Cleanup(func() { k8s.SetTestConfig(prevCfg) })
	prevClient := k8s.SetTestClient(clientset)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	if watchArgo {
		dc := k8s.GetDynamicResourceCache()
		if err := dc.EnsureWatching(argoAppGVR); err != nil {
			t.Fatalf("EnsureWatching(Application): %v", err)
		}
		if !dc.WaitForSync(argoAppGVR, 5*time.Second) {
			t.Fatal("WaitForSync(Application) timed out")
		}
	}

	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})

	cfg := Config{DevMode: true}
	if sarDecide != nil {
		cfg.AuthConfig = auth.Config{
			Mode:         "proxy",
			Secret:       "test-secret",
			UserHeader:   "X-Forwarded-User",
			GroupsHeader: "X-Forwarded-Groups",
		}
	}
	return New(cfg), &deployGetCount
}

func decodeRawPreview(t *testing.T, rec *httptest.ResponseRecorder) (pkgactions.PreviewResponse, map[string]map[string]json.RawMessage) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode PreviewResponse: %v", err)
	}
	var envelope struct {
		Facts map[string]map[string]json.RawMessage `json:"facts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode raw facts: %v", err)
	}
	return resp, envelope.Facts
}

func TestMountedD4PreviewFactsPositiveKnownAbsentOmittedAndDigestInvariance(t *testing.T) {
	s, deployGets := setupMountedPreviewFactsCluster(t, true, false, nil)

	// 1. Scale on HPA + Argo-managed Deployment: both facts present, single GET, tiny controller fields.
	deployGets.Store(0)
	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"prod","name":"web"},"parameters":{"replicas":5}}`, nil)
	webPreview, rawFacts := decodeRawPreview(t, rec)
	if got := deployGets.Load(); got != 1 {
		t.Fatalf("target Deployment GET count = %d, want 1 (no second target GET)", got)
	}
	if strings.Contains(rec.Body.String(), "tracking-id") {
		t.Fatalf("live object annotations leaked into preview response: %s", rec.Body.String())
	}

	// Verify autoscaler wire shape and typed decoder directly on PreviewResponse.Facts.
	autoRaw, ok := rawFacts[pkgactions.FactAutoscaler]
	if !ok {
		t.Fatalf("missing autoscaler fact: %+v", rawFacts)
	}
	if _, hasReason := autoRaw["reason"]; hasReason {
		t.Fatalf("known autoscaler must omit reason: %+v", autoRaw)
	}
	autoFact := webPreview.Facts[pkgactions.FactAutoscaler]
	if autoFact.State != pkgactions.FactStateKnown || autoFact.Reason != "" {
		t.Fatalf("autoscaler fact metadata = (state=%q reason=%q), want known/empty", autoFact.State, autoFact.Reason)
	}
	autoVal, err := autoFact.Autoscaler()
	if err != nil {
		t.Fatalf("Autoscaler(): %v", err)
	}
	if autoVal == nil || len(autoVal.Controllers) != 1 || autoVal.Controllers[0] != (pkgactions.FactControllerRef{
		Group: "autoscaling", Kind: "HorizontalPodAutoscaler", Namespace: "prod", Name: "web-hpa",
	}) {
		t.Fatalf("autoscaler controllers = %+v", autoVal)
	}

	// Verify compact gitops wire shape (identity fields + controller-wide flags only; no evidence/tool).
	gitRaw, ok := rawFacts[pkgactions.FactGitOps]
	if !ok {
		t.Fatalf("missing gitops fact: %+v", rawFacts)
	}
	if _, hasReason := gitRaw["reason"]; hasReason {
		t.Fatalf("known gitops must omit reason: %+v", gitRaw)
	}
	var gitValMap map[string]any
	if err := json.Unmarshal(gitRaw["value"], &gitValMap); err != nil {
		t.Fatalf("decode gitops value map: %v", err)
	}
	if _, hasEvidence := gitValMap["evidence"]; hasEvidence {
		t.Fatalf("gitops value must omit evidence classification: %+v", gitValMap)
	}
	if ctrls, _ := gitValMap["controllers"].([]any); len(ctrls) == 1 {
		if cMap, _ := ctrls[0].(map[string]any); cMap != nil {
			if _, hasTool := cMap["tool"]; hasTool {
				t.Fatalf("gitops controller must omit redundant tool field: %+v", cMap)
			}
		}
	}
	gitFact := webPreview.Facts[pkgactions.FactGitOps]
	if gitFact.State != pkgactions.FactStateKnown || gitFact.Reason != "" {
		t.Fatalf("gitops fact metadata = (state=%q reason=%q), want known/empty", gitFact.State, gitFact.Reason)
	}
	gitVal, err := gitFact.GitOps()
	if err != nil {
		t.Fatalf("GitOps(): %v", err)
	}
	if gitVal == nil || len(gitVal.Controllers) != 1 || gitVal.Via != nil {
		t.Fatalf("gitops value = %+v", gitVal)
	}
	ctrl := gitVal.Controllers[0]
	if ctrl.Group != "argoproj.io" || ctrl.Kind != "Application" || ctrl.Namespace != "argocd" || ctrl.Name != "web-app" {
		t.Fatalf("gitops controller identity = %+v", ctrl)
	}
	if ctrl.Auto == nil || !*ctrl.Auto || ctrl.SelfHeal == nil || !*ctrl.SelfHeal || ctrl.Prune == nil || !*ctrl.Prune || ctrl.Suspended != nil {
		t.Fatalf("gitops controller flags = (auto=%v selfHeal=%v prune=%v suspended=%v)", ctrl.Auto, ctrl.SelfHeal, ctrl.Prune, ctrl.Suspended)
	}

	// 2. Scale on unmanaged Deployment with synced caches: explicit known value:null, no reason.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"prod","name":"plain"},"parameters":{"replicas":5}}`, nil)
	plainPreview, plainFacts := decodeRawPreview(t, rec)
	for _, key := range []string{pkgactions.FactAutoscaler, pkgactions.FactGitOps} {
		f := plainFacts[key]
		if string(f["state"]) != `"known"` || string(f["value"]) != "null" {
			t.Fatalf("plain %s fact = %v, want state=known value=null", key, f)
		}
		if _, hasReason := f["reason"]; hasReason {
			t.Fatalf("plain %s known-absent fact must omit reason: %v", key, f)
		}
	}
	if auto, err := plainPreview.Facts[pkgactions.FactAutoscaler].Autoscaler(); err != nil || auto != nil {
		t.Fatalf("plain Autoscaler() = (%#v, %v), want (nil, nil)", auto, err)
	}
	if gitops, err := plainPreview.Facts[pkgactions.FactGitOps].GitOps(); err != nil || gitops != nil {
		t.Fatalf("plain GitOps() = (%#v, %v), want (nil, nil)", gitops, err)
	}

	// 3. Restart omits non-applicable autoscaler while keeping gitops.
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/preview",
		`{"target":{"namespace":"prod","name":"web"}}`, nil)
	_, restartFacts := decodeRawPreview(t, rec)
	if _, hasAuto := restartFacts[pkgactions.FactAutoscaler]; hasAuto {
		t.Fatalf("restart must omit autoscaler fact, got %+v", restartFacts)
	}
	if _, hasGit := restartFacts[pkgactions.FactGitOps]; !hasGit {
		t.Fatalf("restart must include gitops fact, got %+v", restartFacts)
	}

	// 4. CronJob suspend and resume keep gitops (omitting autoscaler), while run-now (trigger) omits all facts.
	for _, verb := range []string{"suspend", "resume"} {
		rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/"+verb+"/preview",
			`{"target":{"namespace":"prod","name":"nightly"}}`, nil)
		cjPreview, cjFacts := decodeRawPreview(t, rec)
		if _, hasAuto := cjFacts[pkgactions.FactAutoscaler]; hasAuto {
			t.Fatalf("cronjob %s must omit autoscaler fact, got %+v", verb, cjFacts)
		}
		cjGit, err := cjPreview.Facts[pkgactions.FactGitOps].GitOps()
		if err != nil {
			t.Fatalf("cronjob %s GitOps(): %v", verb, err)
		}
		if cjGit == nil || len(cjGit.Controllers) != 1 || cjGit.Controllers[0].Name != "web-app" {
			t.Fatalf("cronjob %s gitops = %+v, want argocd/web-app", verb, cjGit)
		}
	}
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/batch/CronJob/trigger/preview",
		`{"target":{"namespace":"prod","name":"nightly"}}`, nil)
	_, triggerFacts := decodeRawPreview(t, rec)
	if len(triggerFacts) != 0 {
		t.Fatalf("cronjob trigger (run-now) must omit all facts, got %+v", triggerFacts)
	}

	// 5. Pod evict omits both autoscaler and gitops ("facts": {}).
	rec = doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/preview",
		`{"target":{"namespace":"prod","name":"web-pod"}}`, nil)
	_, evictFacts := decodeRawPreview(t, rec)
	if len(evictFacts) != 0 {
		t.Fatalf("pod evict must omit all facts, got %+v", evictFacts)
	}

	// 6. Digest invariance: identical digest when caches are unavailable (incomplete facts) vs positive facts.
	restoreCache := k8s.SwapResourceCacheForTest(nil)
	t.Cleanup(restoreCache)
	recNoCache := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"prod","name":"web"},"parameters":{"replicas":5}}`, nil)
	noCachePreview, noCacheFacts := decodeRawPreview(t, recNoCache)
	if string(noCacheFacts[pkgactions.FactAutoscaler]["state"]) != `"incomplete"` || string(noCacheFacts[pkgactions.FactGitOps]["state"]) != `"incomplete"` {
		t.Fatalf("without cache expected incomplete facts, got %+v", noCacheFacts)
	}
	if auto, err := noCachePreview.Facts[pkgactions.FactAutoscaler].Autoscaler(); err != nil || auto != nil || noCachePreview.Facts[pkgactions.FactAutoscaler].Reason == "" {
		t.Fatalf("incomplete Autoscaler() = (%#v, %v, reason=%q), want (nil, nil, non-empty)", auto, err, noCachePreview.Facts[pkgactions.FactAutoscaler].Reason)
	}
	if gitops, err := noCachePreview.Facts[pkgactions.FactGitOps].GitOps(); err != nil || gitops != nil || noCachePreview.Facts[pkgactions.FactGitOps].Reason == "" {
		t.Fatalf("incomplete GitOps() = (%#v, %v, reason=%q), want (nil, nil, non-empty)", gitops, err, noCachePreview.Facts[pkgactions.FactGitOps].Reason)
	}
	if noCachePreview.FromPreview.Digest != webPreview.FromPreview.Digest {
		t.Fatalf("digest changed with facts: with=%q without=%q", webPreview.FromPreview.Digest, noCachePreview.FromPreview.Digest)
	}
}

func TestPreviewFactsScopeByActionID(t *testing.T) {
	want := map[resourceactions.ActionID]facts.Scope{
		"apps/Deployment/scale":                {Autoscaler: true, GitOps: true},
		"apps/StatefulSet/scale":               {Autoscaler: true, GitOps: true},
		"argoproj.io/Rollout/scale":            {Autoscaler: true, GitOps: true},
		"apps/Deployment/restart":              {GitOps: true},
		"apps/StatefulSet/restart":             {GitOps: true},
		"apps/DaemonSet/restart":               {GitOps: true},
		"argoproj.io/Rollout/restart":          {GitOps: true},
		resourceactions.ActionDeploymentPause:  {GitOps: true},
		resourceactions.ActionDeploymentResume: {GitOps: true},
		"apps/Deployment/rollback":             {GitOps: true},
		resourceactions.ActionCronJobSuspend:   {GitOps: true},
		resourceactions.ActionCronJobResume:    {GitOps: true},
		resourceactions.ActionCronJobTrigger:   {},
		resourceactions.ActionPodEvict:         {},
	}

	eng := resourceactions.DefaultEngine()
	ids := eng.ActionIDs()
	if len(ids) != len(want) {
		t.Fatalf("DefaultEngine action count = %d, want %d (%v)", len(ids), len(want), ids)
	}
	for _, id := range ids {
		def, ok := eng.Lookup(id)
		if !ok {
			t.Fatalf("missing action definition for %q", id)
		}
		wantScope, ok := want[id]
		if !ok {
			t.Fatalf("unexpected v1 action %q without preview fact scope expectation", id)
		}
		if got := previewFactsScope(def); got != wantScope {
			t.Errorf("previewFactsScope(%s) = %+v, want %+v", id, got, wantScope)
		}
	}

	clusterScoped := resourceactions.ActionDefinition{
		ID:    "apps/Deployment/scale",
		Scope: pkgactions.ScopeCluster,
	}
	if got := previewFactsScope(clusterScoped); got != (facts.Scope{}) {
		t.Fatalf("cluster-scoped previewFactsScope = %+v, want empty", got)
	}
}

func TestMountedD4PreviewFactsDeniedCallerNeverLeaksOrFailsPreview(t *testing.T) {
	allowSecondary := false
	s, _ := setupMountedPreviewFactsCluster(t, true, false, func(a authv1.ResourceAttributes) bool {
		if a.Group == "apps" && a.Resource == "deployments" && a.Namespace == "prod" && a.Verb == "get" {
			return true
		}
		if allowSecondary {
			if a.Group == "autoscaling" && a.Resource == "horizontalpodautoscalers" && a.Namespace == "prod" && a.Verb == "list" {
				return true
			}
			if a.Group == "argoproj.io" && a.Resource == "applications" && a.Namespace == "argocd" && a.Verb == "list" {
				return true
			}
		}
		return false
	})

	req := func(user, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/resource-actions/apps/Deployment/scale/preview", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Forwarded-User", user)
		r.Header.Set("X-Forwarded-Groups", "devs")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		return rec
	}

	// Denied on HPA and Argo Application: preview succeeds (200), reports incomplete/user_forbidden, leaks no names.
	rec := req("alice", `{"target":{"namespace":"prod","name":"web"},"parameters":{"replicas":5}}`)
	_, deniedWeb := decodeRawPreview(t, rec)
	if strings.Contains(rec.Body.String(), "web-hpa") || strings.Contains(rec.Body.String(), "web-app") {
		t.Fatalf("denied preview leaked hidden controller names: %s", rec.Body.String())
	}
	for _, key := range []string{pkgactions.FactAutoscaler, pkgactions.FactGitOps} {
		f := deniedWeb[key]
		if string(f["state"]) != `"incomplete"` || string(f["reason"]) != `"`+string(readreason.UserForbidden)+`"` {
			t.Fatalf("denied %s fact = %v, want incomplete/user_forbidden", key, f)
		}
		if _, hasValue := f["value"]; hasValue {
			t.Fatalf("incomplete %s fact must omit value: %v", key, f)
		}
	}

	// Denied caller on unmanaged Deployment must NOT get false known absence.
	rec = req("alice", `{"target":{"namespace":"prod","name":"plain"},"parameters":{"replicas":5}}`)
	_, deniedPlain := decodeRawPreview(t, rec)
	for _, key := range []string{pkgactions.FactAutoscaler, pkgactions.FactGitOps} {
		if string(deniedPlain[key]["state"]) != `"incomplete"` || string(deniedPlain[key]["reason"]) != `"`+string(readreason.UserForbidden)+`"` {
			t.Fatalf("denied plain %s fact = %v, want incomplete/user_forbidden", key, deniedPlain[key])
		}
	}

	// Caller with exact secondary reads (even without list pods in argocd): resolves both known facts.
	allowSecondary = true
	rec = req("bob", `{"target":{"namespace":"prod","name":"web"},"parameters":{"replicas":5}}`)
	_, allowedWeb := decodeRawPreview(t, rec)
	if string(allowedWeb[pkgactions.FactAutoscaler]["state"]) != `"known"` || string(allowedWeb[pkgactions.FactGitOps]["state"]) != `"known"` {
		t.Fatalf("authorized secondary read facts = %+v, want both known", allowedWeb)
	}
}

func TestMountedD4PreviewFactsIncompleteWhenDynamicKindsNotCollected(t *testing.T) {
	// Serve Argo Application + KEDA ScaledObject in discovery, but do not start dynamic watches.
	s, _ := setupMountedPreviewFactsCluster(t, false, true, nil)

	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
		`{"target":{"namespace":"prod","name":"plain"},"parameters":{"replicas":5}}`, nil)
	_, factsMap := decodeRawPreview(t, rec)

	wantReason := `"` + string(readreason.RadarKindNotCollected) + `"`
	for _, key := range []string{pkgactions.FactAutoscaler, pkgactions.FactGitOps} {
		f := factsMap[key]
		if string(f["state"]) != `"incomplete"` || string(f["reason"]) != wantReason {
			t.Fatalf("uncollected %s fact = %v, want incomplete/%s", key, f, readreason.RadarKindNotCollected)
		}
		if _, hasValue := f["value"]; hasValue {
			t.Fatalf("incomplete %s fact must omit value: %v", key, f)
		}
	}
}

func TestMountedD4PreviewFactsAdmissionAndTunnelFailClosed(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())
	s, deployGets := setupMountedPreviewFactsCluster(t, true, false, nil)
	body := `{"target":{"namespace":"prod","name":"web"},"parameters":{"replicas":5}}`

	// 1. Stale X-Radar-Connection fails admission before target GET or fact collection.
	deployGets.Store(0)
	staleReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/resource-actions/apps/Deployment/scale/preview", strings.NewReader(body))
	staleReq.Header.Set("Content-Type", "application/json")
	staleReq.Header.Set(connectionHeader, "stale-connection-id")
	staleRec := httptest.NewRecorder()
	s.router.ServeHTTP(staleRec, staleReq)
	if staleRec.Code != http.StatusConflict {
		t.Fatalf("stale connection preview status = %d, want 409; body=%s", staleRec.Code, staleRec.Body.String())
	}
	if errResp := decodeD4Error(t, staleRec); errResp.Code != pkgactions.ErrCodePreviewMismatch {
		t.Fatalf("stale connection error = %+v, want preview_mismatch", errResp)
	}
	if got := deployGets.Load(); got != 0 {
		t.Fatalf("stale connection preview issued %d target GETs, want 0", got)
	}

	// 2. Authenticated tunnel request without permCache fails closed via requiresAuthenticatedIdentity(req).
	tunnelReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/resource-actions/apps/Deployment/scale/preview", strings.NewReader(body))
	tunnelReq.Header.Set("Content-Type", "application/json")
	tunnelReq = tunnelReq.WithContext(auth.ContextWithUser(tunnelReq.Context(), &auth.User{Username: "alice", Groups: []string{"devs"}}))
	tunnelRec := httptest.NewRecorder()
	cloud.AuthenticatedTunnelHandler(s.router).ServeHTTP(tunnelRec, tunnelReq)
	_, tunnelFacts := decodeRawPreview(t, tunnelRec)
	if strings.Contains(tunnelRec.Body.String(), "web-hpa") || strings.Contains(tunnelRec.Body.String(), "web-app") {
		t.Fatalf("tunneled preview without permCache leaked controller names: %s", tunnelRec.Body.String())
	}
	wantFailClosed := `"` + string(readreason.UserPermissionCheckFailed) + `"`
	for _, key := range []string{pkgactions.FactAutoscaler, pkgactions.FactGitOps} {
		f := tunnelFacts[key]
		if string(f["state"]) != `"incomplete"` || string(f["reason"]) != wantFailClosed {
			t.Fatalf("tunneled %s fact = %v, want incomplete/%s", key, f, readreason.UserPermissionCheckFailed)
		}
		if _, hasValue := f["value"]; hasValue {
			t.Fatalf("incomplete %s fact must omit value: %v", key, f)
		}
	}

	// 3. Retired serving connection fails CaptureServingConnection admission before target GET or facts.
	deployGets.Store(0)
	k8s.RetireServingConnection()
	retiredRec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview", body, nil)
	if retiredRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("retired serving connection preview status = %d, want 503; body=%s", retiredRec.Code, retiredRec.Body.String())
	}
	if errResp := decodeD4Error(t, retiredRec); errResp.Code != pkgactions.ErrCodeTemporarilyUnavailable {
		t.Fatalf("retired serving connection error = %+v, want temporarily_unavailable", errResp)
	}
	if got := deployGets.Load(); got != 0 {
		t.Fatalf("retired serving connection preview issued %d target GETs, want 0", got)
	}
}
