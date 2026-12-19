package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/readreason"
)

func TestEndpointSliceNotFound_WithServiceAndDeployment(t *testing.T) {
	client := k8sfake.NewSimpleClientset(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "phoenix-api", Namespace: "ledger"}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "phoenix-api", Namespace: "ledger"}},
	)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)

	for _, kind := range []string{"endpointslice", "endpointslices", "EndpointSlice", " EndpointSlices "} {
		next := notFoundNext(context.Background(), kind, "ledger", "phoenix-api")
		for _, want := range []string{
			"<service>-<hash>",
			"found Service ledger/phoenix-api",
			`diagnose(kind="service", namespace="ledger", name="phoenix-api")`,
			`get_resource(kind="service", namespace="ledger", name="phoenix-api")`,
			`list_resources(kind="endpointslices", group="discovery.k8s.io", namespace="ledger")`,
		} {
			if !strings.Contains(next, want) {
				t.Errorf("notFoundNext(%q) = %q, missing %q", kind, next, want)
			}
		}
		for _, unwanted := range []string{"Deployment", "kind=deployment", "label_selector", "call search"} {
			if strings.Contains(next, unwanted) {
				t.Errorf("notFoundNext(%q) = %q, should not contain %q", kind, next, unwanted)
			}
		}

		suggestion := notFoundSuggestion(context.Background(), kind, "ledger", "phoenix-api")
		if !strings.Contains(suggestion, "found Service ledger/phoenix-api") ||
			!strings.Contains(suggestion, `list_resources(kind="endpointslices", group="discovery.k8s.io", namespace="ledger")`) ||
			strings.Contains(suggestion, "Deployment") {
			t.Errorf("notFoundSuggestion(%q) = %q", kind, suggestion)
		}
	}
}

func TestEndpointSliceNotFound_WithoutService(t *testing.T) {
	client := k8sfake.NewSimpleClientset(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "phoenix-api", Namespace: "ledger"}},
	)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)

	next := notFoundNext(context.Background(), "endpointslices", "ledger", "phoenix-api")
	for _, want := range []string{
		"<service>-<hash>",
		`list_resources(kind="endpointslices", group="discovery.k8s.io", namespace="ledger")`,
	} {
		if !strings.Contains(next, want) {
			t.Errorf("notFoundNext = %q, missing %q", next, want)
		}
	}
	for _, unwanted := range []string{"Service ledger/phoenix-api", "Deployment", "diagnose(", "label_selector"} {
		if strings.Contains(next, unwanted) {
			t.Errorf("notFoundNext = %q, should not contain %q", next, unwanted)
		}
	}

	emptyNS := notFoundNext(context.Background(), "endpointslices", "", "phoenix-api")
	if !strings.Contains(emptyNS, `list_resources(kind="endpointslices", group="discovery.k8s.io")`) || strings.Contains(emptyNS, "namespace=") {
		t.Errorf("empty namespace notFoundNext = %q", emptyNS)
	}
}

func TestEndpointSliceNotFound_ServiceLookupRespectsRBAC(t *testing.T) {
	client := k8sfake.NewSimpleClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "phoenix-api", Namespace: "ledger"}},
	)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)
	kubeClient, err := kubernetes.NewForConfig(&rest.Config{Host: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatalf("NewForConfig: %v", err)
	}
	prevClient := k8s.SetTestClient(kubeClient)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	t.Run("denied namespace never reveals service and skips SAR", func(t *testing.T) {
		sarCalled := false
		stubSubjectCanI(t, func(context.Context, kubernetes.Interface, string, []string, string, string, string, string) (bool, error) {
			sarCalled = true
			return true, nil
		})
		ctx := withTestUserPerms(t, "other-ns-user", nil, []string{"other"})
		next := notFoundNext(ctx, "endpointslices", "ledger", "phoenix-api")
		if sarCalled {
			t.Fatal("expected SAR not to run when namespace access is denied")
		}
		if strings.Contains(next, "found Service") || strings.Contains(next, "diagnose(") {
			t.Fatalf("denied-namespace hint leaked Service existence: %q", next)
		}
		if !strings.Contains(next, `list_resources(kind="endpointslices", group="discovery.k8s.io", namespace="ledger")`) {
			t.Fatalf("hint missing list_resources guidance: %q", next)
		}
	})

	t.Run("allowed namespace but denied services get never reveals service", func(t *testing.T) {
		var checkedGroup, checkedResource, checkedNS, checkedVerb string
		stubSubjectCanI(t, func(_ context.Context, _ kubernetes.Interface, _ string, _ []string, ns, group, resource, verb string) (bool, error) {
			checkedGroup, checkedResource, checkedNS, checkedVerb = group, resource, ns, verb
			return false, nil
		})
		ctx := withTestUserPerms(t, "slices-only", nil, []string{"ledger"})
		next := notFoundNext(ctx, "endpointslices", "ledger", "phoenix-api")
		if checkedGroup != "" || checkedResource != "services" || checkedNS != "ledger" || checkedVerb != "get" {
			t.Fatalf("SAR checked (%q, %q, %q, %q), want (\"\", \"services\", \"ledger\", \"get\")", checkedGroup, checkedResource, checkedNS, checkedVerb)
		}
		if strings.Contains(next, "found Service") || strings.Contains(next, "diagnose(") {
			t.Fatalf("services-denied hint leaked Service existence: %q", next)
		}
		if !strings.Contains(next, `list_resources(kind="endpointslices", group="discovery.k8s.io", namespace="ledger")`) {
			t.Fatalf("hint missing list_resources guidance: %q", next)
		}
	})

	t.Run("SAR error fails closed", func(t *testing.T) {
		stubSubjectCanI(t, func(context.Context, kubernetes.Interface, string, []string, string, string, string, string) (bool, error) {
			return false, errors.New("apiserver unavailable")
		})
		ctx := withTestUserPerms(t, "flaky-sar", nil, []string{"ledger"})
		next := notFoundNext(ctx, "endpointslices", "ledger", "phoenix-api")
		if strings.Contains(next, "found Service") || strings.Contains(next, "diagnose(") {
			t.Fatalf("SAR-error hint leaked Service existence: %q", next)
		}
	})

	t.Run("SAR runs before cache lookup so denied callers get no existence timing signal", func(t *testing.T) {
		sarCalled := false
		stubSubjectCanI(t, func(context.Context, kubernetes.Interface, string, []string, string, string, string, string) (bool, error) {
			sarCalled = true
			return false, nil
		})
		ctx := withTestUserPerms(t, "no-timing-oracle", nil, []string{"ledger"})
		next := notFoundNext(ctx, "endpointslices", "ledger", "does-not-exist")
		if !sarCalled {
			t.Fatal("expected SAR to run before cache lookup even when Service does not exist")
		}
		if strings.Contains(next, "found Service") {
			t.Fatalf("unexpected Service hint: %q", next)
		}
	})

	t.Run("allowed namespace and allowed services get reveals service", func(t *testing.T) {
		stubSubjectCanI(t, func(_ context.Context, _ kubernetes.Interface, _ string, _ []string, ns, group, resource, verb string) (bool, error) {
			return group == "" && resource == "services" && ns == "ledger" && verb == "get", nil
		})
		ctx := withTestUserPerms(t, "operator", nil, []string{"ledger"})
		next := notFoundNext(ctx, "endpointslices", "ledger", "phoenix-api")
		for _, want := range []string{
			"found Service ledger/phoenix-api",
			`diagnose(kind="service", namespace="ledger", name="phoenix-api")`,
			`get_resource(kind="service", namespace="ledger", name="phoenix-api")`,
		} {
			if !strings.Contains(next, want) {
				t.Errorf("permitted hint = %q, missing %q", next, want)
			}
		}
	})

	t.Run("SAR timeout falls back to generic hint without stalling", func(t *testing.T) {
		prevTimeout := endpointSliceHintSARTimeout
		endpointSliceHintSARTimeout = 20 * time.Millisecond
		t.Cleanup(func() { endpointSliceHintSARTimeout = prevTimeout })

		started := make(chan struct{})
		exited := make(chan struct{})
		stubSubjectCanI(t, func(ctx context.Context, _ kubernetes.Interface, _ string, _ []string, _, _, _, _ string) (bool, error) {
			close(started)
			defer close(exited)
			<-ctx.Done()
			return false, ctx.Err()
		})
		baseCtx, cancel := context.WithTimeout(withTestUserPerms(t, "slow-sar", nil, []string{"ledger"}), 2*time.Second)
		defer cancel()
		t.Cleanup(func() {
			cancel()
			select {
			case <-started:
				<-exited
			default:
			}
		})

		start := time.Now()
		next := notFoundNext(baseCtx, "endpointslices", "ledger", "phoenix-api")
		select {
		case <-started:
		default:
			t.Fatal("expected SAR stub to start")
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("SAR timeout took too long: %v", elapsed)
		}
		if strings.Contains(next, "found Service") || !strings.Contains(next, `list_resources(kind="endpointslices", group="discovery.k8s.io", namespace="ledger")`) {
			t.Fatalf("timeout fallback hint = %q", next)
		}
	})

	t.Run("connection retirement during SAR suppresses Service hint even with cache attached", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		oldStatus := k8s.GetConnectionStatus()
		t.Cleanup(func() { k8s.PublishTestConnectionStatus(oldStatus) })

		k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected, Context: "cluster-a"})
		admitted, err := k8s.CaptureServingConnection()
		if err != nil {
			t.Fatalf("CaptureServingConnection: %v", err)
		}
		ctx := admitted.Bind(withTestUserPerms(t, "rotating-conn", nil, []string{"ledger"}))
		if !k8s.StillBound(ctx) {
			t.Fatal("expected request binding to be active before SAR")
		}
		connA := k8s.BoundOrCurrent(ctx)

		sarCalled := false
		stubSubjectCanI(t, func(context.Context, kubernetes.Interface, string, []string, string, string, string, string) (bool, error) {
			sarCalled = true
			// Retire the serving connection without detaching connA's typed cache.
			k8s.RetireServingConnection()
			return true, nil
		})
		next := notFoundNext(ctx, "endpointslices", "ledger", "phoenix-api")
		if !sarCalled {
			t.Fatal("expected SAR stub to run")
		}
		if k8s.StillBound(ctx) {
			t.Fatal("expected request binding to become stale after retirement")
		}
		if connA.ResourceCache() == nil {
			t.Fatal("test setup expected connA cache to remain attached after retirement")
		}
		if strings.Contains(next, "found Service") {
			t.Fatalf("retired connection should not produce Service hint: %q", next)
		}
	})
}

func TestDirectReadBuiltinsUseListResourcesInsteadOfSearch(t *testing.T) {
	client := k8sfake.NewSimpleClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "phoenix-api", Namespace: "ledger"}},
	)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)

	for _, tc := range []struct {
		kind     string
		wantList string
	}{
		{"endpoints", `list_resources(kind="endpoints", namespace="ledger")`},
		{"ep", `list_resources(kind="endpoints", namespace="ledger")`},
		{"lease", `list_resources(kind="leases", group="coordination.k8s.io", namespace="ledger")`},
		{"leases", `list_resources(kind="leases", group="coordination.k8s.io", namespace="ledger")`},
	} {
		next := notFoundNext(context.Background(), tc.kind, "ledger", "phoenix-api")
		if strings.Contains(next, "EndpointSlices") || strings.Contains(next, "<service>-<hash>") {
			t.Errorf("%s miss unexpectedly got EndpointSlice hint: %q", tc.kind, next)
		}
		if strings.Contains(next, "call search") {
			t.Errorf("%s miss pointed to unsupported search: %q", tc.kind, next)
		}
		if !strings.Contains(next, tc.wantList) {
			t.Errorf("%s miss = %q, missing %q", tc.kind, next, tc.wantList)
		}

		suggestion := notFoundSuggestion(context.Background(), tc.kind, "ledger", "phoenix-api")
		if strings.Contains(suggestion, "use search") || !strings.Contains(suggestion, tc.wantList) {
			t.Errorf("%s suggestion = %q, want %q without search", tc.kind, suggestion, tc.wantList)
		}
	}
}

func TestCustomGroupEndpointSliceCRDNotTreatedAsBuiltin(t *testing.T) {
	client := k8sfake.NewSimpleClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "phoenix-api", Namespace: "ledger"}},
	)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)

	next := notFoundNextWithGroup(context.Background(), "endpointslices", "custom.example.com", "ledger", "phoenix-api")
	if strings.Contains(next, "<service>-<hash>") {
		t.Fatalf("custom-group EndpointSlice CRD got Kubernetes EndpointSlice hint: %q", next)
	}
	if !strings.Contains(next, "call search") {
		t.Fatalf("custom-group EndpointSlice CRD = %q, expected normal search fallback", next)
	}
}

func TestGetResourceEndpointSliceNotFoundEndToEnd(t *testing.T) {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ledger"}}
	deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "phoenix-api", Namespace: "ledger"}}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "phoenix-api", Namespace: "ledger"}}
	if err := k8s.InitTestResourceCache(k8sfake.NewSimpleClientset(ns, deploy, svc)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)

	gvr := schema.GroupVersionResource{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "EndpointSliceList"},
	)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{
		Group:      "discovery.k8s.io",
		Version:    "v1",
		Name:       "endpointslices",
		Kind:       "EndpointSlice",
		Namespaced: true,
		Verbs:      []string{"get", "list", "watch"},
	}}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	_, _, err := handleGetResource(context.Background(), nil, getResourceInput{
		Kind:      "endpointslice",
		Namespace: "ledger",
		Name:      "phoenix-api",
	})
	var re *readError
	if !errors.As(err, &re) {
		t.Fatalf("handleGetResource error = %T (%v), want *readError", err, err)
	}
	if re.code != readreason.ObjectNotFound {
		t.Fatalf("error code = %q, want %q", re.code, readreason.ObjectNotFound)
	}
	for _, want := range []string{
		"<service>-<hash>",
		"found Service ledger/phoenix-api",
		`diagnose(kind="service", namespace="ledger", name="phoenix-api")`,
		`list_resources(kind="endpointslices", group="discovery.k8s.io", namespace="ledger")`,
	} {
		if !strings.Contains(re.next, want) {
			t.Errorf("readError.next = %q, missing %q", re.next, want)
		}
	}
	if strings.Contains(re.next, "Deployment") || strings.Contains(re.next, "label_selector") {
		t.Errorf("readError.next = %q, contains unwanted guidance", re.next)
	}

	// Verify resourceGetError also normalizes singular "endpointslice" directly.
	err = resourceGetError(context.Background(), apierrors.NewNotFound(gvr.GroupResource(), "phoenix-api"), "endpointslice", "ledger", "phoenix-api")
	if !errors.As(err, &re) || !strings.Contains(re.next, "<service>-<hash>") {
		t.Fatalf("resourceGetError = %v, want EndpointSlice next hint", err)
	}

	// Omitting namespace on a direct-read builtin must point to list_resources
	// rather than search, which does not index endpointslices.
	_, _, err = handleGetResource(context.Background(), nil, getResourceInput{
		Kind: "endpointslice",
		Name: "phoenix-api",
	})
	if !errors.As(err, &re) || re.code != readreason.NamespaceRequired {
		t.Fatalf("missing-namespace error = %v, want namespace_required", err)
	}
	if strings.Contains(re.next, "call search") || !strings.Contains(re.next, `list_resources(kind="endpointslices", group="discovery.k8s.io")`) {
		t.Fatalf("missing-namespace next = %q, want list_resources without search", re.next)
	}
}
