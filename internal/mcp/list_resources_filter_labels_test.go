package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

func decodeListEnvelope(t *testing.T, text string) (string, resourceapi.Coverage, []map[string]any) {
	t.Helper()
	var env struct {
		Summary  string               `json:"summary"`
		Coverage resourceapi.Coverage `json:"coverage"`
		Items    []map[string]any     `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &env); err != nil {
		t.Fatalf("unmarshal list envelope: %v\n%s", err, text)
	}
	return env.Summary, env.Coverage, env.Items
}

func itemNames(items []map[string]any) []string {
	names := make([]string, 0, len(items))
	for _, item := range items {
		if n, ok := item["name"].(string); ok {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names
}

func TestListResourcesLabelSelectorValidationBeforeRead(t *testing.T) {
	// Even with no cluster connection / cache initialized, an invalid
	// label_selector must fail upfront with a clear validation error.
	k8s.ResetTestState()
	t.Cleanup(k8s.ResetTestState)

	for _, bad := range []string{"app===1", "tier in (", "===bad", "a/b/c=1"} {
		t.Run(bad, func(t *testing.T) {
			res, _, err := handleListResources(context.Background(), nil, listResourcesInput{
				Kind:          "pods",
				Namespace:     "alpha",
				LabelSelector: bad,
			})
			if res != nil || err == nil {
				t.Fatalf("expected error for invalid selector %q, got res=%v err=%v", bad, res, err)
			}
			if !strings.Contains(err.Error(), "invalid label_selector") {
				t.Fatalf("error %q should mention invalid label_selector", err.Error())
			}
		})
	}
}

func TestListResourcesTypedLabelSelectorAndIncludeLabels(t *testing.T) {
	pods := []runtime.Object{
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "api-1", Namespace: "alpha", Labels: map[string]string{"app": "api", "tier": "backend", "env": "prod"}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: "alpha", Labels: map[string]string{"app": "web", "tier": "frontend", "env": "prod"}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "bare-1", Namespace: "alpha"},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "api-beta", Namespace: "beta", Labels: map[string]string{"app": "api", "tier": "backend", "env": "staging"}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-gpu", Labels: map[string]string{"role": "gpu"}},
		},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-cpu", Labels: map[string]string{"role": "cpu"}},
		},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(fixtureNamespaces(pods...)...)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)

	// Unfiltered vs whitespace-only label_selector must produce identical summary, coverage, and per-row JSON (omitting labels).
	baseRes, _, err := handleListResources(context.Background(), nil, listResourcesInput{Kind: "pods", Namespace: "alpha", Context: "none"})
	if err != nil {
		t.Fatalf("baseline list: %v", err)
	}
	baseText := extractText(t, baseRes)
	wsRes, _, err := handleListResources(context.Background(), nil, listResourcesInput{Kind: "pods", Namespace: "alpha", LabelSelector: "   ", Context: "none"})
	if err != nil {
		t.Fatalf("whitespace selector list: %v", err)
	}
	baseSummary, baseCov, baseItems := decodeListEnvelope(t, baseText)
	wsSummary, wsCov, wsItems := decodeListEnvelope(t, extractText(t, wsRes))
	if wsSummary != baseSummary {
		t.Fatalf("whitespace label_selector changed summary: got %q, want %q", wsSummary, baseSummary)
	}
	baseCovJSON, _ := json.Marshal(baseCov)
	wsCovJSON, _ := json.Marshal(wsCov)
	if string(wsCovJSON) != string(baseCovJSON) {
		t.Fatalf("whitespace label_selector changed coverage: got %s, want %s", wsCovJSON, baseCovJSON)
	}
	if !slices.Equal(itemNames(wsItems), itemNames(baseItems)) {
		t.Fatalf("whitespace label_selector changed items: got %v, want %v", itemNames(wsItems), itemNames(baseItems))
	}
	baseByName := map[string]string{}
	for _, row := range baseItems {
		if _, hasLabels := row["labels"]; hasLabels {
			t.Fatalf("default list unexpectedly emitted labels on row: %v", row)
		}
		raw, _ := json.Marshal(row)
		baseByName[row["name"].(string)] = string(raw)
	}
	for _, row := range wsItems {
		raw, _ := json.Marshal(row)
		if want := baseByName[row["name"].(string)]; string(raw) != want {
			t.Fatalf("whitespace label_selector changed row %q:\ngot:  %s\nwant: %s", row["name"], raw, want)
		}
	}

	// Equality selector with leading/trailing whitespace.
	res, _, err := handleListResources(context.Background(), nil, listResourcesInput{
		Kind:          "pods",
		Namespace:     "alpha",
		LabelSelector: "  app=api  ",
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("equality selector: %v", err)
	}
	summary, cov, items := decodeListEnvelope(t, extractText(t, res))
	if got := itemNames(items); !slices.Equal(got, []string{"api-1"}) {
		t.Fatalf("equality items = %v, want [api-1]", got)
	}
	if want := `Complete: 1 Pod matching label selector "app=api" in namespace "alpha".`; summary != want {
		t.Fatalf("summary = %q, want %q", summary, want)
	}
	if cov.Status != resourceapi.CoverageComplete {
		t.Fatalf("coverage.status = %q, want complete", cov.Status)
	}

	// Set-based selector across all namespaces.
	res, _, err = handleListResources(context.Background(), nil, listResourcesInput{
		Kind:          "pods",
		LabelSelector: "tier in (backend,frontend),env=prod",
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("set-based selector: %v", err)
	}
	summary, _, items = decodeListEnvelope(t, extractText(t, res))
	if got := itemNames(items); !slices.Equal(got, []string{"api-1", "web-1"}) {
		t.Fatalf("set-based items = %v, want [api-1 web-1]", got)
	}
	if want := `Complete: 2 pods matching label selector "tier in (backend,frontend),env=prod" across every namespace.`; summary != want {
		t.Fatalf("summary = %q, want %q", summary, want)
	}

	// Negated existence matches unlabeled objects.
	res, _, err = handleListResources(context.Background(), nil, listResourcesInput{
		Kind:          "pods",
		Namespace:     "alpha",
		LabelSelector: "!app",
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("!app selector: %v", err)
	}
	_, _, items = decodeListEnvelope(t, extractText(t, res))
	if got := itemNames(items); !slices.Equal(got, []string{"bare-1"}) {
		t.Fatalf("!app items = %v, want [bare-1]", got)
	}

	// Empty filtered result in a namespace MUST name the selector in summary.
	res, _, err = handleListResources(context.Background(), nil, listResourcesInput{
		Kind:          "pods",
		Namespace:     "alpha",
		LabelSelector: "app=nonexistent",
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("empty filtered list: %v", err)
	}
	summary, cov, items = decodeListEnvelope(t, extractText(t, res))
	if len(items) != 0 {
		t.Fatalf("expected 0 items, got %v", items)
	}
	if want := `Complete: no pods matching label selector "app=nonexistent" in namespace "alpha".`; summary != want {
		t.Fatalf("empty filtered summary = %q, want %q", summary, want)
	}
	if cov.Status != resourceapi.CoverageComplete {
		t.Fatalf("coverage.status = %q, want complete", cov.Status)
	}

	// Empty filtered result across all namespaces.
	res, _, err = handleListResources(context.Background(), nil, listResourcesInput{
		Kind:          "pods",
		LabelSelector: "app=nonexistent",
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("empty all-ns filtered list: %v", err)
	}
	summary, _, _ = decodeListEnvelope(t, extractText(t, res))
	if want := `Complete: no pods matching label selector "app=nonexistent" in any namespace.`; summary != want {
		t.Fatalf("empty all-ns summary = %q, want %q", summary, want)
	}

	// Cluster-scoped resource filtering (nodes).
	res, _, err = handleListResources(context.Background(), nil, listResourcesInput{
		Kind:          "nodes",
		LabelSelector: "role=gpu",
		IncludeLabels: true,
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("cluster-scoped selector: %v", err)
	}
	summary, _, items = decodeListEnvelope(t, extractText(t, res))
	if got := itemNames(items); !slices.Equal(got, []string{"node-gpu"}) {
		t.Fatalf("node items = %v, want [node-gpu]", got)
	}
	if want := `Complete: 1 Node matching label selector "role=gpu" in the cluster.`; summary != want {
		t.Fatalf("cluster summary = %q, want %q", summary, want)
	}
	if gotLabels, _ := items[0]["labels"].(map[string]any); gotLabels["role"] != "gpu" {
		t.Fatalf("node labels = %v, want role=gpu", items[0]["labels"])
	}

	// include_labels=true on typed pods: populates labeled rows, omits unlabeled rows.
	res, _, err = handleListResources(context.Background(), nil, listResourcesInput{
		Kind:          "pods",
		Namespace:     "alpha",
		IncludeLabels: true,
	})
	if err != nil {
		t.Fatalf("include_labels list: %v", err)
	}
	_, _, items = decodeListEnvelope(t, extractText(t, res))
	byName := map[string]map[string]any{}
	for _, row := range items {
		byName[row["name"].(string)] = row
	}
	if got, _ := byName["api-1"]["labels"].(map[string]any); got["app"] != "api" || got["tier"] != "backend" {
		t.Fatalf("api-1 labels = %v, want app=api, tier=backend", byName["api-1"]["labels"])
	}
	if _, hasLabels := byName["bare-1"]["labels"]; hasLabels {
		t.Fatalf("unlabeled pod bare-1 should omit labels, got %v", byName["bare-1"]["labels"])
	}
	if _, hasCtx := byName["api-1"]["summaryContext"]; !hasCtx {
		t.Fatalf("expected summaryContext to remain populated with include_labels=true: %v", byName["api-1"])
	}
}

func TestListResourcesDynamicLabelSelectorAndIncludeLabels(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset(fixtureNamespaces()...)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)

	gvr := schema.GroupVersionResource{Group: "example.test", Version: "v1", Resource: "widgets"}
	objs := []runtime.Object{
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "example.test/v1",
			"kind":       "Widget",
			"metadata": map[string]any{
				"name":      "w-api",
				"namespace": "alpha",
				"labels":    map[string]any{"app": "api", "tier": "backend"},
			},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "example.test/v1",
			"kind":       "Widget",
			"metadata": map[string]any{
				"name":      "w-web",
				"namespace": "alpha",
				"labels":    map[string]any{"app": "web", "tier": "frontend"},
			},
		}},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "example.test/v1",
			"kind":       "Widget",
			"metadata": map[string]any{
				"name":      "w-bare",
				"namespace": "alpha",
			},
		}},
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "WidgetList"},
		objs...,
	)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{
		Group:      gvr.Group,
		Version:    gvr.Version,
		Kind:       "Widget",
		Name:       gvr.Resource,
		Namespaced: true,
		Verbs:      []string{"list", "watch", "get"},
	}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	// Default include_labels=false omits labels.
	res, _, err := handleListResources(context.Background(), nil, listResourcesInput{
		Kind:      "widgets",
		Group:     "example.test",
		Namespace: "alpha",
		Context:   "none",
	})
	if err != nil {
		t.Fatalf("dynamic baseline: %v", err)
	}
	_, _, items := decodeListEnvelope(t, extractText(t, res))
	if got := itemNames(items); !slices.Equal(got, []string{"w-api", "w-bare", "w-web"}) {
		t.Fatalf("dynamic baseline items = %v", got)
	}
	for _, row := range items {
		if _, hasLabels := row["labels"]; hasLabels {
			t.Fatalf("dynamic default unexpectedly emitted labels: %v", row)
		}
	}

	// Set-based selector + include_labels=true.
	res, _, err = handleListResources(context.Background(), nil, listResourcesInput{
		Kind:          "widgets",
		Group:         "example.test",
		Namespace:     "alpha",
		LabelSelector: "tier in (backend)",
		IncludeLabels: true,
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("dynamic filtered: %v", err)
	}
	summary, _, items := decodeListEnvelope(t, extractText(t, res))
	if got := itemNames(items); !slices.Equal(got, []string{"w-api"}) {
		t.Fatalf("dynamic filtered items = %v, want [w-api]", got)
	}
	if want := `Complete: 1 Widget matching label selector "tier in (backend)" in namespace "alpha".`; summary != want {
		t.Fatalf("dynamic summary = %q, want %q", summary, want)
	}
	if gotLabels, _ := items[0]["labels"].(map[string]any); gotLabels["app"] != "api" || gotLabels["tier"] != "backend" {
		t.Fatalf("dynamic labels = %v", items[0]["labels"])
	}

	// include_labels=true omits labels on unlabeled dynamic resource.
	res, _, err = handleListResources(context.Background(), nil, listResourcesInput{
		Kind:          "widgets",
		Group:         "example.test",
		Namespace:     "alpha",
		LabelSelector: "!app",
		IncludeLabels: true,
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("dynamic unlabeled: %v", err)
	}
	_, _, items = decodeListEnvelope(t, extractText(t, res))
	if got := itemNames(items); !slices.Equal(got, []string{"w-bare"}) {
		t.Fatalf("dynamic !app items = %v, want [w-bare]", got)
	}
	if _, hasLabels := items[0]["labels"]; hasLabels {
		t.Fatalf("unlabeled dynamic object should omit labels, got %v", items[0]["labels"])
	}

	// 0-row filtered dynamic result.
	res, _, err = handleListResources(context.Background(), nil, listResourcesInput{
		Kind:          "widgets",
		Group:         "example.test",
		Namespace:     "alpha",
		LabelSelector: "app=missing",
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("dynamic empty: %v", err)
	}
	summary, _, items = decodeListEnvelope(t, extractText(t, res))
	if len(items) != 0 {
		t.Fatalf("expected 0 items, got %v", items)
	}
	if want := `Complete: no widgets matching label selector "app=missing" in namespace "alpha".`; summary != want {
		t.Fatalf("dynamic empty summary = %q, want %q", summary, want)
	}
}

func TestListResourcesLiveSecretsLabelSelectorAndIncludeLabels(t *testing.T) {
	useMCPUncollectedSecrets(t)

	var mu sync.Mutex
	var requests []string
	var selectors []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		requests = append(requests, r.Header.Get("Impersonate-User")+" "+r.URL.Path)
		selectors = append(selectors, r.URL.Query().Get("labelSelector"))
		mu.Unlock()
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/"), "/")
		ns := parts[0]
		if ns == "gamma" {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(metav1.Status{
				TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
				Status:   metav1.StatusFailure,
				Reason:   metav1.StatusReasonForbidden,
				Code:     http.StatusForbidden,
			})
			return
		}
		list := corev1.SecretList{
			TypeMeta: metav1.TypeMeta{Kind: "SecretList", APIVersion: "v1"},
			Items: []corev1.Secret{
				{
					ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "db-creds", Labels: map[string]string{"app": "api", "env": "prod"}},
					Type:       corev1.SecretTypeOpaque,
					Data:       map[string][]byte{"password": []byte("hunter2")},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "tls-cert", Labels: map[string]string{"app": "web", "env": "prod"}},
					Type:       corev1.SecretTypeTLS,
					Data:       map[string][]byte{"tls.key": []byte("supersecret")},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "unlabeled-secret"},
					Type:       corev1.SecretTypeOpaque,
					Data:       map[string][]byte{"token": []byte("tok")},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(list)
	}))
	t.Cleanup(srv.Close)
	prev := k8s.SetTestConfig(&rest.Config{Host: srv.URL})
	t.Cleanup(func() { k8s.SetTestConfig(prev) })

	// Alice can access namespaces alpha, beta, gamma; only allowed to list secrets in alpha and gamma (gamma denied by API).
	ctx := secretReaderContext(t, "alice", nil, []string{"alpha", "beta", "gamma"}, "alpha", "gamma")

	// Filtered live secrets with include_labels=true preserves partial coverage/gaps and never leaks secret data.
	res, _, err := handleListResources(ctx, nil, listResourcesInput{
		Kind:          "secrets",
		LabelSelector: "app=api",
		IncludeLabels: true,
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("live secrets filtered: %v", err)
	}
	text := extractText(t, res)
	if strings.Contains(text, "hunter2") || strings.Contains(text, "supersecret") {
		t.Fatalf("live secrets leaked secret data: %s", text)
	}
	summary, cov, items := decodeListEnvelope(t, text)
	if got := itemNames(items); !slices.Equal(got, []string{"db-creds"}) {
		t.Fatalf("live secrets items = %v, want [db-creds]", got)
	}
	if cov.Status != resourceapi.CoveragePartial {
		t.Fatalf("coverage.status = %q, want partial", cov.Status)
	}
	if len(cov.Gaps) != 1 || cov.Gaps[0].Code != readreason.UserForbidden || !slices.Equal(cov.Gaps[0].Namespaces.Names, []string{"beta", "gamma"}) {
		t.Fatalf("coverage.gaps = %+v, want user_forbidden for beta,gamma", cov.Gaps)
	}
	if !strings.HasPrefix(summary, `Partial: 1 Secret matching label selector "app=api" from namespace "alpha".`) {
		t.Fatalf("unexpected partial summary: %q", summary)
	}
	if gotLabels, _ := items[0]["labels"].(map[string]any); gotLabels["app"] != "api" || gotLabels["env"] != "prod" {
		t.Fatalf("secret labels = %v", items[0]["labels"])
	}
	mu.Lock()
	sawAppAPI := slices.Contains(selectors, "app=api")
	mu.Unlock()
	if !sawAppAPI {
		t.Fatalf("live secret request did not pass labelSelector=app=api to API server; saw %v", selectors)
	}

	// Filtered 0-row live secrets keeps partial coverage and names selector in summary.
	res, _, err = handleListResources(ctx, nil, listResourcesInput{
		Kind:          "secrets",
		LabelSelector: "app=missing",
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("live secrets empty filtered: %v", err)
	}
	summary, cov, items = decodeListEnvelope(t, extractText(t, res))
	if len(items) != 0 || cov.Status != resourceapi.CoveragePartial {
		t.Fatalf("expected 0 items + partial coverage, got len=%d cov=%+v", len(items), cov)
	}
	if !strings.HasPrefix(summary, `Partial: no secrets matching label selector "app=missing" in namespace "alpha".`) {
		t.Fatalf("unexpected empty partial summary: %q", summary)
	}

	// include_labels=false omits labels; include_labels=true omits labels on unlabeled secret.
	res, _, err = handleListResources(ctx, nil, listResourcesInput{
		Kind:          "secrets",
		Namespace:     "alpha",
		LabelSelector: "app=api",
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("live secrets default include_labels: %v", err)
	}
	_, _, items = decodeListEnvelope(t, extractText(t, res))
	if _, hasLabels := items[0]["labels"]; hasLabels {
		t.Fatalf("include_labels=false unexpectedly emitted labels on live secret: %v", items[0])
	}

	res, _, err = handleListResources(ctx, nil, listResourcesInput{
		Kind:          "secrets",
		Namespace:     "alpha",
		LabelSelector: "!app",
		IncludeLabels: true,
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("live secrets unlabeled: %v", err)
	}
	_, _, items = decodeListEnvelope(t, extractText(t, res))
	if got := itemNames(items); !slices.Equal(got, []string{"unlabeled-secret"}) {
		t.Fatalf("live secrets !app items = %v, want [unlabeled-secret]", got)
	}
	if _, hasLabels := items[0]["labels"]; hasLabels {
		t.Fatalf("unlabeled live secret should omit labels, got %v", items[0])
	}

	// Invalid selector must fail BEFORE hitting the live secret API server.
	mu.Lock()
	before := len(requests)
	mu.Unlock()
	if _, _, err := handleListResources(ctx, nil, listResourcesInput{Kind: "secrets", LabelSelector: "bad in ("}); err == nil {
		t.Fatal("expected error for invalid label_selector on live secrets")
	}
	mu.Lock()
	after := len(requests)
	mu.Unlock()
	if after != before {
		t.Fatalf("invalid label_selector triggered %d API requests", after-before)
	}
}

func TestListResourcesLabelSelectorPreservesRBACAndCoverage(t *testing.T) {
	objs := []runtime.Object{
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "alpha-api", Namespace: "alpha", Labels: map[string]string{"app": "api"}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "beta-api", Namespace: "beta", Labels: map[string]string{"app": "api"}}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"role": "gpu"}}},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(fixtureNamespaces(objs...)...)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)

	// Namespace-restricted user can only see alpha (not beta, not cluster-scoped nodes).
	perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{"alpha"}}
	perms.SetCanI("list", "", "nodes", "", false)
	seedTestPermCache("ns-user", nil, perms)
	ctx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "ns-user"})

	// Unscoped list with label_selector must NOT leak beta-api and must keep user_access narrowing.
	res, _, err := handleListResources(ctx, nil, listResourcesInput{
		Kind:          "pods",
		LabelSelector: "app=api",
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("restricted filtered list: %v", err)
	}
	summary, cov, items := decodeListEnvelope(t, extractText(t, res))
	if got := itemNames(items); !slices.Equal(got, []string{"alpha-api"}) {
		t.Fatalf("restricted items = %v, want [alpha-api]", got)
	}
	if !slices.Equal(cov.NarrowedBy, []resourceapi.Narrowing{resourceapi.NarrowedByUserAccess}) {
		t.Fatalf("narrowedBy = %v, want [user_access]", cov.NarrowedBy)
	}
	if want := `Complete within your access: 1 Pod matching label selector "app=api" in namespace "alpha". Other namespaces are unknown. A cluster admin can widen your access.`; summary != want {
		t.Fatalf("summary = %q, want %q", summary, want)
	}

	// Explicit denied namespace must still fail with RBAC error.
	if _, _, err := handleListResources(ctx, nil, listResourcesInput{Kind: "pods", Namespace: "beta", LabelSelector: "app=api"}); err == nil || !strings.HasPrefix(err.Error(), string(readreason.UserNamespaceNotVisible)+": ") {
		t.Fatalf("denied namespace error = %v, want user_namespace_not_visible", err)
	}

	// Denied cluster-scoped kind must still fail with user_forbidden.
	if _, _, err := handleListResources(ctx, nil, listResourcesInput{Kind: "nodes", LabelSelector: "role=gpu"}); err == nil || !strings.HasPrefix(err.Error(), string(readreason.UserForbidden)+": ") {
		t.Fatalf("denied cluster-scoped error = %v, want user_forbidden", err)
	}
}

func TestListResourcesEventsPreserveLabelsAndSelectors(t *testing.T) {
	objs := []runtime.Object{
		&corev1.Event{
			ObjectMeta: metav1.ObjectMeta{Name: "ev-api", Namespace: "alpha", Labels: map[string]string{"app": "api"}},
			Type:       corev1.EventTypeWarning,
			Reason:     "BackOff",
		},
		&corev1.Event{
			ObjectMeta: metav1.ObjectMeta{Name: "ev-plain", Namespace: "alpha"},
			Type:       corev1.EventTypeNormal,
			Reason:     "Started",
		},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(fixtureNamespaces(objs...)...)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)

	res, _, err := handleListResources(context.Background(), nil, listResourcesInput{
		Kind:          "events",
		Namespace:     "alpha",
		LabelSelector: "app=api",
		IncludeLabels: true,
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("events app=api: %v", err)
	}
	_, _, items := decodeListEnvelope(t, extractText(t, res))
	if got := itemNames(items); !slices.Equal(got, []string{"ev-api"}) {
		t.Fatalf("events app=api = %v, want [ev-api]", got)
	}
	if gotLabels, _ := items[0]["labels"].(map[string]any); gotLabels["app"] != "api" {
		t.Fatalf("event labels = %v, want app=api", items[0]["labels"])
	}

	res, _, err = handleListResources(context.Background(), nil, listResourcesInput{
		Kind:          "events",
		Namespace:     "alpha",
		LabelSelector: "!app",
		Context:       "none",
	})
	if err != nil {
		t.Fatalf("events !app: %v", err)
	}
	_, _, items = decodeListEnvelope(t, extractText(t, res))
	if got := itemNames(items); !slices.Equal(got, []string{"ev-plain"}) {
		t.Fatalf("events !app = %v, want [ev-plain]", got)
	}
}

func TestListResourcesDirectReadPassesLabelSelectorServerSide(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "coordination.k8s.io", Version: "v1", Resource: "leases"}
	for _, tc := range []struct {
		name      string
		resources []k8s.APIResource
	}{
		{
			name: "discovered",
			resources: []k8s.APIResource{{
				Group:      gvr.Group,
				Version:    gvr.Version,
				Kind:       "Lease",
				Name:       gvr.Resource,
				Namespaced: true,
				Verbs:      []string{"list", "get"},
			}},
		},
		{
			name:      "builtin_fallback_omitted_from_discovery",
			resources: nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := k8s.InitTestResourceCache(fake.NewClientset(fixtureNamespaces()...)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(k8s.ResetTestState)

			objs := []runtime.Object{
				&unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "coordination.k8s.io/v1",
					"kind":       "Lease",
					"metadata": map[string]any{
						"name":      "leader-api",
						"namespace": "alpha",
						"labels":    map[string]any{"app": "api"},
					},
				}},
				&unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "coordination.k8s.io/v1",
					"kind":       "Lease",
					"metadata": map[string]any{
						"name":      "leader-web",
						"namespace": "alpha",
						"labels":    map[string]any{"app": "web"},
					},
				}},
			}
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
				runtime.NewScheme(),
				map[schema.GroupVersionResource]string{gvr: "LeaseList"},
				objs...,
			)
			var seenSelectors []string
			dyn.PrependReactor("list", "leases", func(action ktesting.Action) (bool, runtime.Object, error) {
				if la, ok := action.(ktesting.ListAction); ok {
					seenSelectors = append(seenSelectors, la.GetListRestrictions().Labels.String())
				}
				return false, nil, nil
			})
			if err := k8s.InitTestDynamicResourceCache(dyn, tc.resources); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(k8s.ResetTestDynamicState)

			res, _, err := handleListResources(context.Background(), nil, listResourcesInput{
				Kind:          "leases",
				Group:         "coordination.k8s.io",
				Namespace:     "alpha",
				LabelSelector: "app=api",
				IncludeLabels: true,
				Context:       "none",
			})
			if err != nil {
				t.Fatalf("direct leases list: %v", err)
			}
			_, _, items := decodeListEnvelope(t, extractText(t, res))
			if got := itemNames(items); !slices.Equal(got, []string{"leader-api"}) {
				t.Fatalf("direct leases items = %v, want [leader-api]", got)
			}
			if !slices.Contains(seenSelectors, "app=api") {
				t.Fatalf("ListDirectSelected did not pass labelSelector=app=api; saw %v", seenSelectors)
			}
		})
	}
}

func TestListSummaryWithSelectorBranches(t *testing.T) {
	ctx := context.Background()
	nsAlpha := resourceapi.Names([]string{"alpha"}, resourceapi.MCPSetLimit)
	nsBeta := resourceapi.Names([]string{"beta"}, resourceapi.MCPSetLimit)

	cases := []struct {
		name     string
		resource string
		rows     int
		rowKind  string
		cov      resourceapi.Coverage
		sel      string
		want     string
	}{
		{
			name:     "complete cluster 0 filtered",
			resource: "nodes",
			rows:     0,
			cov:      resourceapi.Coverage{Status: resourceapi.CoverageComplete, Scope: resourceapi.Scope{Type: resourceapi.ScopeCluster}},
			sel:      "role=gpu",
			want:     `Complete: no nodes matching label selector "role=gpu" in the cluster.`,
		},
		{
			name:     "complete namespace 0 filtered",
			resource: "pods",
			rows:     0,
			cov:      resourceapi.Coverage{Status: resourceapi.CoverageComplete, Scope: resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: nsAlpha}},
			sel:      "app=api",
			want:     `Complete: no pods matching label selector "app=api" in namespace "alpha".`,
		},
		{
			name:     "complete all namespaces 0 filtered",
			resource: "pods",
			rows:     0,
			cov:      resourceapi.Coverage{Status: resourceapi.CoverageComplete, Scope: resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}},
			sel:      "app=api",
			want:     `Complete: no pods matching label selector "app=api" in any namespace.`,
		},
		{
			name:     "complete all namespaces 2 filtered",
			resource: "pods",
			rows:     2,
			cov:      resourceapi.Coverage{Status: resourceapi.CoverageComplete, Scope: resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces}},
			sel:      "app=api",
			want:     `Complete: 2 pods matching label selector "app=api" across every namespace.`,
		},
		{
			name:     "complete narrowed 0 filtered",
			resource: "pods",
			rows:     0,
			cov: resourceapi.Coverage{
				Status:     resourceapi.CoverageComplete,
				NarrowedBy: []resourceapi.Narrowing{resourceapi.NarrowedByUserAccess},
				Scope:      resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: nsAlpha},
			},
			sel:  "app=api",
			want: `Complete within your access: no pods matching label selector "app=api" in namespace "alpha". Other namespaces are unknown. A cluster admin can widen your access.`,
		},
		{
			name:     "partial 0 filtered",
			resource: "pods",
			rows:     0,
			cov: resourceapi.Coverage{
				Status: resourceapi.CoveragePartial,
				Scope:  resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
				Read:   &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: nsAlpha},
				Gaps:   []resourceapi.Gap{{Code: readreason.KindSyncPending, Namespaces: nsBeta}},
			},
			sel:  "app=api",
			want: `Partial: no pods matching label selector "app=api" in namespace "alpha". Unknown: namespace "beta", because Radar is still loading pods there.`,
		},
		{
			name:     "partial 1 filtered",
			resource: "pods",
			rows:     1,
			rowKind:  "Pod",
			cov: resourceapi.Coverage{
				Status: resourceapi.CoveragePartial,
				Scope:  resourceapi.Scope{Type: resourceapi.ScopeAllNamespaces},
				Read:   &resourceapi.Scope{Type: resourceapi.ScopeNamespaces, Namespaces: nsAlpha},
				Gaps:   []resourceapi.Gap{{Code: readreason.KindSyncPending, Namespaces: nsBeta}},
			},
			sel:  "app=api",
			want: `Partial: 1 Pod matching label selector "app=api" from namespace "alpha". Unknown: namespace "beta", because Radar is still loading pods there.`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := listSummaryWithSelector(ctx, tc.resource, tc.rows, tc.rowKind, tc.cov, tc.sel); got != tc.want {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
			// Verify empty selector matches listSummary identically.
			if a, b := listSummaryWithSelector(ctx, tc.resource, tc.rows, tc.rowKind, tc.cov, ""), listSummary(ctx, tc.resource, tc.rows, tc.rowKind, tc.cov); a != b {
				t.Fatalf("empty selector diverged from listSummary:\ngot  %q\nwant %q", a, b)
			}
		})
	}
}
