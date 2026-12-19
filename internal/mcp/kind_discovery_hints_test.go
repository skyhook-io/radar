package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	fakeclientset "k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/readreason"
)

func TestKindUnknownNextUnifiedAndConditional(t *testing.T) {
	withGroup := errorNext(readreason.KindUnknown)
	if !strings.Contains(withGroup, "pass group") {
		t.Fatalf("errorNext(KindUnknown) missing group guidance: %q", withGroup)
	}
	if !strings.Contains(withGroup, "if your access allows it") || !strings.Contains(withGroup, "kind=customresourcedefinitions") {
		t.Fatalf("errorNext(KindUnknown) should qualify CRD listing on access: %q", withGroup)
	}

	withoutGroup := readErrorHint(readErrorf(readreason.KindUnknown, "Radar doesn't know a resource kind named %q.", "Bogus"))
	if strings.Contains(withoutGroup, "pass group") {
		t.Fatalf("get_changes readErrorHint should not suggest unsupported group parameter: %q", withoutGroup)
	}
	if !strings.Contains(withoutGroup, "if your access allows it") || !strings.Contains(withoutGroup, "kind=customresourcedefinitions") {
		t.Fatalf("get_changes readErrorHint should qualify CRD listing on access: %q", withoutGroup)
	}
}

func TestKindAllReturnsActionableRecovery(t *testing.T) {
	setupFakeCacheForFilterTests(t)
	restore, err := k8s.SetTestResourceDiscovery(&stubDiscoveryClient{
		DiscoveryInterface: fakeclientset.NewSimpleClientset().Discovery(),
		lists: []*metav1.APIResourceList{{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{{Name: "pods", Kind: "Pod", Namespaced: true}},
		}},
	})
	if err != nil {
		t.Fatalf("SetTestResourceDiscovery: %v", err)
	}
	t.Cleanup(restore)

	_, _, listErr := handleListResources(context.Background(), nil, listResourcesInput{Kind: "all", Namespace: "alpha"})
	if listErr == nil {
		t.Fatal("expected error for list_resources(kind=all)")
	}
	res, ok := readErrorResult(listErr)
	if !ok {
		t.Fatalf("expected structured readError, got %T: %v", listErr, listErr)
	}
	var body mcpReadError
	if err := json.Unmarshal([]byte(extractText(t, res)), &body); err != nil {
		t.Fatalf("unmarshal readError: %v", err)
	}
	if body.ErrorCode != readreason.KindUnknown {
		t.Fatalf("error_code = %q, want %q", body.ErrorCode, readreason.KindUnknown)
	}
	if !strings.Contains(body.Error, "kubectl get all") {
		t.Fatalf("error missing kubectl get all explanation: %q", body.Error)
	}
	for _, want := range []string{"get_cluster_overview", "issues", "search", "list_resources"} {
		if !strings.Contains(body.Next, want) {
			t.Fatalf("next missing %q: %q", want, body.Next)
		}
	}

	// get_changes(kind="all") gives a get_changes-tailored hint scoped to current discovery.
	col, err := changesKindCollection(context.Background(), "all", "alpha", time.Hour)
	if err != nil {
		t.Fatalf("changesKindCollection(all): %v", err)
	}
	if len(col.hints) != 1 || !strings.Contains(col.hints[0], "currently served") || !strings.Contains(col.hints[0], "omit kind on get_changes") {
		t.Fatalf("changesKindCollection(all) hints = %v, want discovery-scoped omit-kind guidance", col.hints)
	}
}

func TestKindAllPreservesRetryWhenDiscoveryRefreshFailed(t *testing.T) {
	setupFakeCacheForFilterTests(t)
	client := &stubDiscoveryClient{
		DiscoveryInterface: fakeclientset.NewSimpleClientset().Discovery(),
		lists: []*metav1.APIResourceList{{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{{Name: "pods", Kind: "Pod", Namespaced: true}},
		}},
	}
	restore, err := k8s.SetTestResourceDiscovery(client)
	if err != nil {
		t.Fatalf("SetTestResourceDiscovery: %v", err)
	}
	t.Cleanup(restore)

	client.lists = nil
	client.err = errors.New("apiserver unreachable")
	_ = k8s.GetResourceDiscovery().Refresh()

	err = errKindUnknown(k8s.BoundOrCurrent(context.Background()), "all", "", nil)
	var re *readError
	if !errors.As(err, &re) {
		t.Fatalf("expected *readError, got %T", err)
	}
	if re.code != readreason.ReadError {
		t.Fatalf("failed refresh must preserve read_error retry semantics, got %q", re.code)
	}

	// get_changes(kind="all") must also preserve retry guidance after a failed
	// refresh without claiming "read nothing" (retained timeline rows may exist).
	col, colErr := changesKindCollection(context.Background(), "all", "alpha", time.Hour)
	if colErr != nil {
		t.Fatalf("changesKindCollection(all, failed refresh): %v", colErr)
	}
	if len(col.hints) != 1 || !strings.Contains(col.hints[0], "last discovery refresh failed") || !strings.Contains(col.hints[0], "Retry") || strings.Contains(col.hints[0], "read nothing") {
		t.Fatalf("changesKindCollection(all, failed refresh) hints = %v, want discovery retry guidance without 'read nothing'", col.hints)
	}
}

func TestKindAllPreservesPartialDiscoveryCaveat(t *testing.T) {
	setupFakeCacheForFilterTests(t)
	restore, err := k8s.SetTestResourceDiscovery(&stubDiscoveryClient{
		DiscoveryInterface: fakeclientset.NewSimpleClientset().Discovery(),
		lists: []*metav1.APIResourceList{{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{{Name: "pods", Kind: "Pod", Namespaced: true}},
		}},
		err: &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{
			{Group: "broken.example.io", Version: "v1"}: errors.New("aggregated API down"),
		}},
	})
	if err != nil {
		t.Fatalf("SetTestResourceDiscovery: %v", err)
	}
	t.Cleanup(restore)

	err = errKindUnknown(k8s.BoundOrCurrent(context.Background()), "all", "", nil)
	res, ok := readErrorResult(err)
	if !ok {
		t.Fatalf("expected readError, got %v", err)
	}
	var body mcpReadError
	if err := json.Unmarshal([]byte(extractText(t, res)), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.ErrorCode != readreason.KindUnknown {
		t.Fatalf("error_code = %q, want %q", body.ErrorCode, readreason.KindUnknown)
	}
	if !strings.Contains(body.Error, "Discovery of some API groups failed") || !strings.Contains(body.Error, "kubectl get all") {
		t.Fatalf("expected partial-discovery caveat + kubectl get all explanation, got %q", body.Error)
	}

	col, colErr := changesKindCollection(context.Background(), "all", "alpha", time.Hour)
	if colErr != nil {
		t.Fatalf("changesKindCollection(all, partial): %v", colErr)
	}
	if len(col.hints) != 1 || !strings.Contains(col.hints[0], "Discovery of some API groups failed") || !strings.Contains(col.hints[0], "omit kind on get_changes") {
		t.Fatalf("changesKindCollection(all, partial) hints = %v", col.hints)
	}
}

func TestGapSetFailureAndWithListCoverageNextPropagation(t *testing.T) {
	single := &gapSet{}
	single.add(readreason.KindUnknown, &readError{code: readreason.KindUnknown, err: errors.New("not a kind"), next: "custom single next"}, "alpha")
	var singleRE *readError
	if !errors.As(single.failure(), &singleRE) || singleRE.next != "custom single next" {
		t.Fatalf("single-code gapSet.failure() dropped next: %+v", singleRE)
	}

	wrappedSingle := withListCoverage(context.Background(), single.failure(), "all", readTarget{namespaces: []string{"alpha"}, explicit: true}, false)
	var wrappedSingleRE *readError
	if !errors.As(wrappedSingle, &wrappedSingleRE) || wrappedSingleRE.next != "custom single next" {
		t.Fatalf("single-gap withListCoverage dropped next: %+v", wrappedSingleRE)
	}

	// Put custom next on the primary-ranked code (KindSyncPending outranks
	// UserForbidden) so the test proves gapSet.failure() actually clears it.
	mixed := &gapSet{}
	mixed.add(readreason.KindSyncPending, &readError{code: readreason.KindSyncPending, err: errors.New("loading"), next: "primary single-cause next"}, "beta")
	mixed.add(readreason.UserForbidden, readErrorf(readreason.UserForbidden, "denied"), "alpha")
	var mixedRE *readError
	if !errors.As(mixed.failure(), &mixedRE) || mixedRE.next != "" {
		t.Fatalf("multi-code gapSet.failure() should clear primary next so retrySteps runs, got %+v", mixedRE)
	}

	// Independently verify withListCoverage clears custom next when a multi-gap
	// error still carries one.
	multiGapWithNext := &readError{
		code:   readreason.KindSyncPending,
		err:    errors.New("loading"),
		unread: mixed,
		next:   "must be cleared by withListCoverage",
	}
	wrappedMixed := withListCoverage(context.Background(), multiGapWithNext, "widgets", readTarget{namespaces: []string{"alpha", "beta"}}, false)
	var wrappedMixedRE *readError
	if !errors.As(wrappedMixed, &wrappedMixedRE) || wrappedMixedRE.next != "" {
		t.Fatalf("multi-gap withListCoverage should clear custom next, got %+v", wrappedMixedRE)
	}
	res, ok := readErrorResult(wrappedMixed)
	if !ok {
		t.Fatalf("expected structured readError, got %v", wrappedMixed)
	}
	var body mcpReadError
	if err := json.Unmarshal([]byte(extractText(t, res)), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Next == "must be cleared by withListCoverage" || !strings.Contains(body.Next, "Retry") {
		t.Fatalf("multi-gap failure should use retrySteps, got next=%q", body.Next)
	}
}

func TestKindAllWithExplicitGroupStillUsesGenericKindUnknown(t *testing.T) {
	setupFakeCacheForFilterTests(t)
	restore, err := k8s.SetTestResourceDiscovery(&stubDiscoveryClient{
		DiscoveryInterface: fakeclientset.NewSimpleClientset().Discovery(),
		lists: []*metav1.APIResourceList{{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{{Name: "pods", Kind: "Pod", Namespaced: true}},
		}},
	})
	if err != nil {
		t.Fatalf("SetTestResourceDiscovery: %v", err)
	}
	t.Cleanup(restore)

	err = errKindUnknown(k8s.BoundOrCurrent(context.Background()), "all", "example.io", nil)
	res, ok := readErrorResult(err)
	if !ok {
		t.Fatalf("expected readError, got %v", err)
	}
	var body mcpReadError
	if err := json.Unmarshal([]byte(extractText(t, res)), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if strings.Contains(body.Error, "kubectl get all") {
		t.Fatalf("explicit group should not trigger kubectl get all special case: %q", body.Error)
	}
	if !strings.Contains(body.Next, "if your access allows it") {
		t.Fatalf("expected standard KindUnknown next, got %q", body.Next)
	}
}

var _ discovery.DiscoveryInterface = (*stubDiscoveryClient)(nil)
