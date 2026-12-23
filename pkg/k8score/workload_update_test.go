package k8score

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/pkg/resourceid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
)

const clusterPolicyYAML = `
apiVersion: kyverno.io/v1
kind: ClusterPolicy
metadata:
  name: restrict-image-registries
  resourceVersion: "12345"
  uid: 5e8a1b2c-3d4f-5a6b-7c8d-9e0f1a2b3c4d
  managedFields:
  - manager: kyverno
    operation: Update
spec:
  validationFailureAction: Audit
status:
  ready: true
`

func newFakeDynamicWithClusterPolicy(t *testing.T) (*dynamicfake.FakeDynamicClient, schema.GroupVersionResource) {
	t.Helper()
	gvr := schema.GroupVersionResource{Group: "kyverno.io", Version: "v1", Resource: "clusterpolicies"}
	scheme := runtime.NewScheme()
	listKinds := map[schema.GroupVersionResource]string{gvr: "ClusterPolicyList"}
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, listKinds), gvr
}

func stubDiscovery(t *testing.T, kind string, gvr schema.GroupVersionResource) *ResourceDiscovery {
	t.Helper()
	rd := &ResourceDiscovery{
		resourceMap: map[string]APIResource{},
		gvrMap:      map[string]schema.GroupVersionResource{},
	}
	rd.AddAPIResource(APIResource{Kind: kind, Name: gvr.Resource, Group: gvr.Group, Version: gvr.Version, Namespaced: false})
	return rd
}

// TestUpdateResource_UsesServerSideApply pins the SSA wire shape: PATCH with
// ApplyPatchType, FieldManager=radar, Force=true, and server-managed metadata
// stripped from the body. Editor flows submit YAML without a resourceVersion,
// which PUT rejects — SSA is the contract.
func TestUpdateResource_UsesServerSideApply(t *testing.T) {
	dyn, gvr := newFakeDynamicWithClusterPolicy(t)
	disc := stubDiscovery(t, "ClusterPolicy", gvr)
	mgr := NewWorkloadManager(dyn, disc)

	var captured clienttesting.PatchAction
	dyn.PrependReactor("patch", "clusterpolicies", func(a clienttesting.Action) (bool, runtime.Object, error) {
		captured = a.(clienttesting.PatchAction)
		// Return a minimal object so the call succeeds.
		return true, nil, nil
	})

	_, err := mgr.UpdateResource(context.Background(), UpdateResourceOptions{
		Kind:  "clusterpolicies",
		Name:  "restrict-image-registries",
		YAML:  clusterPolicyYAML,
		Force: true,
	})
	if err != nil {
		t.Fatalf("UpdateResource failed: %v", err)
	}

	if captured == nil {
		t.Fatal("expected a PATCH action; got none")
	}
	if got := captured.GetPatchType(); got != types.ApplyPatchType {
		t.Errorf("patch type = %v, want %v (server-side apply)", got, types.ApplyPatchType)
	}

	impl, ok := captured.(clienttesting.PatchActionImpl)
	if !ok {
		t.Fatalf("captured action is %T, want clienttesting.PatchActionImpl", captured)
	}
	if impl.PatchOptions.FieldManager != "radar" {
		t.Errorf("FieldManager = %q, want %q", impl.PatchOptions.FieldManager, "radar")
	}
	if impl.PatchOptions.FieldValidation != metav1.FieldValidationStrict {
		t.Errorf("FieldValidation = %q, want %q", impl.PatchOptions.FieldValidation, metav1.FieldValidationStrict)
	}
	if impl.PatchOptions.Force == nil || !*impl.PatchOptions.Force {
		t.Errorf("Force = %v, want *true", impl.PatchOptions.Force)
	}

	var body map[string]any
	if err := json.Unmarshal(captured.GetPatch(), &body); err != nil {
		t.Fatalf("patch body is not JSON: %v", err)
	}
	meta, _ := body["metadata"].(map[string]any)
	for _, banned := range []string{"resourceVersion", "uid", "managedFields", "generation", "creationTimestamp", "selfLink"} {
		if _, present := meta[banned]; present {
			t.Errorf("patch body still contains metadata.%s; SSA expects these stripped", banned)
		}
	}
	// status must NOT be stripped: CRDs without a status subresource treat it
	// as a user-writable field, and stripping silently discards user edits.
	// For subresourced kinds, the apiserver ignores status on /apply anyway.
	if _, present := body["status"]; !present {
		t.Error("status was stripped from the patch body; CRDs without status subresource need it preserved")
	}
}

// TestUpdateResource_ForcePlumbedToPatchOptions verifies the caller's Force
// choice reaches the SSA PatchOptions (the editor's Force checkbox opts out).
func TestUpdateResource_ForcePlumbedToPatchOptions(t *testing.T) {
	dyn, gvr := newFakeDynamicWithClusterPolicy(t)
	disc := stubDiscovery(t, "ClusterPolicy", gvr)
	mgr := NewWorkloadManager(dyn, disc)

	var captured clienttesting.PatchAction
	dyn.PrependReactor("patch", "clusterpolicies", func(a clienttesting.Action) (bool, runtime.Object, error) {
		captured = a.(clienttesting.PatchAction)
		return true, nil, nil
	})

	_, err := mgr.UpdateResource(context.Background(), UpdateResourceOptions{
		Kind:  "ClusterPolicy",
		Name:  "restrict-image-registries",
		YAML:  clusterPolicyYAML,
		Force: false,
	})
	if err != nil {
		t.Fatalf("UpdateResource failed: %v", err)
	}
	impl, ok := captured.(clienttesting.PatchActionImpl)
	if !ok {
		t.Fatalf("captured action is %T, want clienttesting.PatchActionImpl", captured)
	}
	if impl.PatchOptions.Force == nil || *impl.PatchOptions.Force {
		t.Errorf("Force = %v, want *false", impl.PatchOptions.Force)
	}
}

// TestUpdateResource_RejectsMismatchedName guards the existing safety check
// (caller's URL params must match the YAML body).
func TestUpdateResource_RejectsMismatchedName(t *testing.T) {
	dyn, gvr := newFakeDynamicWithClusterPolicy(t)
	disc := stubDiscovery(t, "ClusterPolicy", gvr)
	mgr := NewWorkloadManager(dyn, disc)

	_, err := mgr.UpdateResource(context.Background(), UpdateResourceOptions{
		Kind: "ClusterPolicy",
		Name: "different-name",
		YAML: clusterPolicyYAML,
	})
	if err == nil || !strings.Contains(err.Error(), "name mismatch") {
		t.Fatalf("expected name mismatch error, got: %v", err)
	}
}

func TestUpdateResource_RejectsMismatchedKind(t *testing.T) {
	dyn, gvr := newFakeDynamicWithClusterPolicy(t)
	disc := stubDiscovery(t, "ClusterPolicy", gvr)
	podGVR := schema.GroupVersionResource{Group: "", Version: "v1", Resource: "pods"}
	disc.resources = append(disc.resources,
		APIResource{Kind: "ClusterPolicy", Name: gvr.Resource, Group: gvr.Group, Version: gvr.Version},
		APIResource{Kind: "Pod", Name: podGVR.Resource, Group: podGVR.Group, Version: podGVR.Version},
	)
	disc.resourceMap["pod"] = APIResource{Kind: "Pod", Name: podGVR.Resource, Group: podGVR.Group, Version: podGVR.Version}
	disc.resourceMap[podGVR.Resource] = APIResource{Kind: "Pod", Name: podGVR.Resource, Group: podGVR.Group, Version: podGVR.Version}
	disc.gvrMap["pod"] = podGVR
	disc.gvrMap[podGVR.Resource] = podGVR
	mgr := NewWorkloadManager(dyn, disc)

	_, err := mgr.UpdateResource(context.Background(), UpdateResourceOptions{
		Kind: "Pod",
		Name: "restrict-image-registries",
		YAML: clusterPolicyYAML,
	})
	if err == nil || !strings.Contains(err.Error(), "kind mismatch") {
		t.Fatalf("expected kind mismatch error, got: %v", err)
	}
}

func TestPreviewUpdateResource_DryRunsSamePatchWithResourceVersion(t *testing.T) {
	dyn, gvr := newFakeDynamicWithClusterPolicy(t)
	disc := stubDiscovery(t, "ClusterPolicy", gvr)
	mgr := NewWorkloadManager(dyn, disc)
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kyverno.io/v1",
		"kind":       "ClusterPolicy",
		"metadata": map[string]any{
			"name":            "restrict-image-registries",
			"resourceVersion": "42",
		},
	}}
	getCount := 0
	dyn.PrependReactor("get", "clusterpolicies", func(clienttesting.Action) (bool, runtime.Object, error) {
		getCount++
		return true, live.DeepCopy(), nil
	})
	var captured clienttesting.PatchActionImpl
	dyn.PrependReactor("patch", "clusterpolicies", func(a clienttesting.Action) (bool, runtime.Object, error) {
		captured = a.(clienttesting.PatchActionImpl)
		return true, live.DeepCopy(), nil
	})

	result, err := mgr.PreviewUpdateResource(context.Background(), UpdateResourceOptions{
		Kind: "ClusterPolicy",
		Name: "restrict-image-registries",
		YAML: clusterPolicyYAML,
	})
	if err != nil {
		t.Fatalf("PreviewUpdateResource failed: %v", err)
	}
	if result.ResourceVersion != "42" {
		t.Fatalf("ResourceVersion = %q, want 42", result.ResourceVersion)
	}
	if getCount != 1 {
		t.Fatalf("GET count = %d, want one live read", getCount)
	}
	if len(captured.PatchOptions.DryRun) != 1 || captured.PatchOptions.DryRun[0] != metav1.DryRunAll {
		t.Fatalf("DryRun = %v, want [%q]", captured.PatchOptions.DryRun, metav1.DryRunAll)
	}
	if captured.PatchOptions.FieldValidation != metav1.FieldValidationStrict {
		t.Fatalf("FieldValidation = %q, want %q", captured.PatchOptions.FieldValidation, metav1.FieldValidationStrict)
	}
	var body map[string]any
	if err := json.Unmarshal(captured.GetPatch(), &body); err != nil {
		t.Fatalf("patch body is not JSON: %v", err)
	}
	meta := body["metadata"].(map[string]any)
	if meta["resourceVersion"] != "42" {
		t.Fatalf("metadata.resourceVersion = %v, want 42", meta["resourceVersion"])
	}
}

func TestUpdateResource_RejectsStaleReviewedVersionBeforePatch(t *testing.T) {
	dyn, gvr := newFakeDynamicWithClusterPolicy(t)
	disc := stubDiscovery(t, "ClusterPolicy", gvr)
	mgr := NewWorkloadManager(dyn, disc)
	dyn.PrependReactor("get", "clusterpolicies", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": "restrict-image-registries", "resourceVersion": "new"},
		}}, nil
	})
	patched := false
	dyn.PrependReactor("patch", "clusterpolicies", func(clienttesting.Action) (bool, runtime.Object, error) {
		patched = true
		return true, nil, nil
	})

	_, err := mgr.UpdateResource(context.Background(), UpdateResourceOptions{
		Kind:                    "ClusterPolicy",
		Name:                    "restrict-image-registries",
		YAML:                    clusterPolicyYAML,
		ExpectedResourceVersion: "reviewed",
	})
	if !apierrors.IsConflict(err) {
		t.Fatalf("error = %v, want conflict", err)
	}
	if patched {
		t.Fatal("stale review reached PATCH")
	}
}

func TestApplyResource_RejectsStaleReviewedVersionBeforePatch(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	pre := mkWorkload(t, "Deployment", nil)
	pre.SetResourceVersion("new")
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "DeploymentList"},
		pre,
	)
	patched := false
	dyn.PrependReactor("patch", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
		patched = true
		return true, nil, nil
	})
	discovery := &ResourceDiscovery{
		resourceMap: map[string]APIResource{},
		gvrMap:      map[string]schema.GroupVersionResource{},
	}
	discovery.AddAPIResource(APIResource{
		Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true,
	})
	mgr := NewWorkloadManager(dyn, discovery)

	_, err := mgr.ApplyResource(context.Background(), ApplyResourceOptions{
		ExpectedResourceVersion: "reviewed",
		YAML: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: w
  namespace: ns
`,
	})
	if !apierrors.IsConflict(err) {
		t.Fatalf("error = %v, want conflict", err)
	}
	if patched {
		t.Fatal("stale review reached PATCH")
	}
}

func TestApplyResource_RejectsResourceCreatedAfterReview(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	createdAfterReview := mkWorkload(t, "Deployment", nil)
	createdAfterReview.SetResourceVersion("1")
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "DeploymentList"},
		createdAfterReview,
	)
	patched := false
	dyn.PrependReactor("patch", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
		patched = true
		return true, nil, nil
	})
	discovery := &ResourceDiscovery{
		resourceMap: map[string]APIResource{},
		gvrMap:      map[string]schema.GroupVersionResource{},
	}
	discovery.AddAPIResource(APIResource{
		Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true,
	})
	mgr := NewWorkloadManager(dyn, discovery)

	_, err := mgr.ApplyResource(context.Background(), ApplyResourceOptions{
		ExpectedResourceAbsent: true,
		YAML: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: w
  namespace: ns
`,
	})
	if !apierrors.IsConflict(err) {
		t.Fatalf("error = %v, want conflict", err)
	}
	if patched {
		t.Fatal("resource created after review reached PATCH")
	}
}

func TestApplyResource_ReviewedCreateIsAtomic(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "DeploymentList"},
	)
	patched := false
	dyn.PrependReactor("get", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(gvr.GroupResource(), "w")
	})
	dyn.PrependReactor("create", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
		create := action.(clienttesting.CreateActionImpl)
		if create.GetCreateOptions().FieldManager != "radar" {
			t.Fatalf("field manager = %q, want radar", create.GetCreateOptions().FieldManager)
		}
		if create.GetCreateOptions().FieldValidation != metav1.FieldValidationStrict {
			t.Fatalf("field validation = %q, want %q", create.GetCreateOptions().FieldValidation, metav1.FieldValidationStrict)
		}
		return true, nil, apierrors.NewAlreadyExists(gvr.GroupResource(), "w")
	})
	dyn.PrependReactor("patch", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
		patched = true
		return true, nil, nil
	})
	discovery := &ResourceDiscovery{
		resourceMap: map[string]APIResource{},
		gvrMap:      map[string]schema.GroupVersionResource{},
	}
	discovery.AddAPIResource(APIResource{
		Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true,
	})
	mgr := NewWorkloadManager(dyn, discovery)

	_, err := mgr.ApplyResource(context.Background(), ApplyResourceOptions{
		ExpectedResourceAbsent: true,
		YAML: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: w
  namespace: ns
`,
	})
	if !apierrors.IsAlreadyExists(err) {
		t.Fatalf("error = %v, want already exists", err)
	}
	if patched {
		t.Fatal("reviewed create reached PATCH")
	}
}

func TestApplyResource_ReviewedAbsenceWithoutReadAccess(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	discovery := &ResourceDiscovery{
		resourceMap: map[string]APIResource{},
		gvrMap:      map[string]schema.GroupVersionResource{},
	}
	discovery.AddAPIResource(APIResource{
		Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true,
	})
	forbidden := apierrors.NewForbidden(gvr.GroupResource(), "w", nil)
	exists := apierrors.NewAlreadyExists(gvr.GroupResource(), "w")

	for _, tc := range []struct {
		name, mode string
		createErr  error
		check      func(error) bool
	}{
		{"strict create needs no read", "create", nil, func(err error) bool { return err == nil }},
		{"strict create still refuses an existing object", "create", exists, apierrors.IsAlreadyExists},
		{"apply cannot confirm absence", "apply", nil, apierrors.IsForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
				runtime.NewScheme(),
				map[schema.GroupVersionResource]string{gvr: "DeploymentList"},
			)
			dyn.PrependReactor("get", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, forbidden
			})
			if tc.createErr != nil {
				dyn.PrependReactor("create", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
					return true, nil, tc.createErr
				})
			}
			_, err := NewWorkloadManager(dyn, discovery).ApplyResource(context.Background(), ApplyResourceOptions{
				Mode:                   tc.mode,
				ExpectedResourceAbsent: true,
				YAML: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: w
  namespace: ns
`,
			})
			if !tc.check(err) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestApplyResource_ReviewedCreateReportsCreated(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "DeploymentList"},
	)
	discovery := &ResourceDiscovery{
		resourceMap: map[string]APIResource{},
		gvrMap:      map[string]schema.GroupVersionResource{},
	}
	discovery.AddAPIResource(APIResource{
		Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true,
	})
	mgr := NewWorkloadManager(dyn, discovery)

	result, err := mgr.ApplyResource(context.Background(), ApplyResourceOptions{
		ExpectedResourceAbsent: true,
		YAML: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: w
  namespace: ns
`,
	})
	if err != nil {
		t.Fatalf("ApplyResource failed: %v", err)
	}
	if !result.Created {
		t.Fatal("Created = false, want true")
	}
	if result.Action != "create" {
		t.Fatalf("Action = %q, want create", result.Action)
	}
	if result.APIVersion != "apps/v1" {
		t.Fatalf("APIVersion = %q, want apps/v1", result.APIVersion)
	}
}

func TestApplyResource_PreviewUsesCreateForAbsentResource(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "DeploymentList"},
	)
	var captured clienttesting.CreateActionImpl
	patched := false
	dyn.PrependReactor("create", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
		captured = action.(clienttesting.CreateActionImpl)
		return false, nil, nil
	})
	dyn.PrependReactor("patch", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
		patched = true
		return true, nil, nil
	})
	discovery := &ResourceDiscovery{
		resourceMap: map[string]APIResource{},
		gvrMap:      map[string]schema.GroupVersionResource{},
	}
	discovery.AddAPIResource(APIResource{
		Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true,
	})
	mgr := NewWorkloadManager(dyn, discovery)

	result, err := mgr.ApplyResource(context.Background(), ApplyResourceOptions{
		DryRun:             true,
		UseCreateForAbsent: true,
		YAML: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: w
  namespace: ns
`,
	})
	if err != nil {
		t.Fatalf("ApplyResource failed: %v", err)
	}
	if patched {
		t.Fatal("absent-resource preview reached PATCH")
	}
	if len(captured.CreateOptions.DryRun) != 1 || captured.CreateOptions.DryRun[0] != metav1.DryRunAll {
		t.Fatalf("DryRun = %v, want [%q]", captured.CreateOptions.DryRun, metav1.DryRunAll)
	}
	if captured.CreateOptions.FieldManager != "radar" {
		t.Fatalf("FieldManager = %q, want radar", captured.CreateOptions.FieldManager)
	}
	if captured.CreateOptions.FieldValidation != metav1.FieldValidationStrict {
		t.Fatalf("FieldValidation = %q, want %q", captured.CreateOptions.FieldValidation, metav1.FieldValidationStrict)
	}
	if !result.Created || result.Action != "create" {
		t.Fatalf("result = %+v, want created action", result)
	}
}

func TestApplyResource_RetriesOnlyRadarOwnershipConflictWithForce(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	existing := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":            "w",
			"namespace":       "ns",
			"resourceVersion": "1",
		},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "DeploymentList"},
		existing,
	)
	patches := make([]clienttesting.PatchActionImpl, 0, 3)
	dyn.PrependReactor("patch", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
		patch := action.(clienttesting.PatchActionImpl)
		patches = append(patches, patch)
		if patch.PatchOptions.Force == nil || !*patch.PatchOptions.Force {
			return true, nil, &apierrors.StatusError{ErrStatus: metav1.Status{
				Status: metav1.StatusFailure,
				Reason: metav1.StatusReasonConflict,
				Code:   409,
				Details: &metav1.StatusDetails{Causes: []metav1.StatusCause{{
					Type:    metav1.CauseTypeFieldManagerConflict,
					Field:   ".spec.replicas",
					Message: `conflict with "radar" using apps/v1`,
				}}},
			}}
		}
		return true, existing.DeepCopy(), nil
	})
	discovery := &ResourceDiscovery{
		resourceMap: map[string]APIResource{},
		gvrMap:      map[string]schema.GroupVersionResource{},
	}
	discovery.AddAPIResource(APIResource{
		Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true,
	})
	mgr := NewWorkloadManager(dyn, discovery)

	result, err := mgr.ApplyResource(context.Background(), ApplyResourceOptions{
		YAML: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: w
  namespace: ns
`,
	})
	if err != nil {
		t.Fatalf("ApplyResource failed: %v", err)
	}
	if len(patches) != 3 {
		t.Fatalf("patch count = %d, want 3", len(patches))
	}
	if patches[0].PatchOptions.Force == nil || *patches[0].PatchOptions.Force {
		t.Fatalf("first force = %v, want false", patches[0].PatchOptions.Force)
	}
	if patches[1].PatchOptions.Force == nil || *patches[1].PatchOptions.Force {
		t.Fatalf("verified retry force = %v, want false", patches[1].PatchOptions.Force)
	}
	if patches[2].PatchOptions.Force == nil || !*patches[2].PatchOptions.Force {
		t.Fatalf("reclaim force = %v, want true", patches[2].PatchOptions.Force)
	}
	for index, patch := range patches[1:] {
		var body unstructured.Unstructured
		if err := json.Unmarshal(patch.GetPatch(), &body.Object); err != nil {
			t.Fatalf("decode patch %d: %v", index+1, err)
		}
		if body.GetResourceVersion() != "1" {
			t.Fatalf("patch %d resourceVersion = %q, want 1", index+1, body.GetResourceVersion())
		}
	}
	if len(result.Warnings) == 0 || !strings.Contains(result.Warnings[0], "Radar reclaimed field ownership") {
		t.Fatalf("warnings = %v, want Radar ownership warning", result.Warnings)
	}
}

func TestApplyResource_DoesNotReclaimWhenExternalConflictAppears(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	existing := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":            "w",
			"namespace":       "ns",
			"resourceVersion": "1",
		},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "DeploymentList"},
		existing,
	)
	patchCount := 0
	dyn.PrependReactor("patch", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
		patchCount++
		patch := action.(clienttesting.PatchActionImpl)
		if patch.PatchOptions.Force != nil && *patch.PatchOptions.Force {
			t.Fatal("external conflict reached forced retry")
		}
		manager := "radar"
		if patchCount == 2 {
			manager = "argocd"
		}
		return true, nil, &apierrors.StatusError{ErrStatus: metav1.Status{
			Status: metav1.StatusFailure,
			Reason: metav1.StatusReasonConflict,
			Code:   409,
			Details: &metav1.StatusDetails{Causes: []metav1.StatusCause{{
				Type:    metav1.CauseTypeFieldManagerConflict,
				Field:   ".spec.replicas",
				Message: fmt.Sprintf("conflict with %q using apps/v1", manager),
			}}},
		}}
	})
	discovery := &ResourceDiscovery{
		resourceMap: map[string]APIResource{},
		gvrMap:      map[string]schema.GroupVersionResource{},
	}
	discovery.AddAPIResource(APIResource{
		Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true,
	})
	mgr := NewWorkloadManager(dyn, discovery)

	_, err := mgr.ApplyResource(context.Background(), ApplyResourceOptions{
		YAML: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: w
  namespace: ns
`,
	})
	if !apierrors.IsConflict(err) {
		t.Fatalf("error = %v, want external-manager conflict", err)
	}
	if patchCount != 2 {
		t.Fatalf("patch count = %d, want 2", patchCount)
	}
}

func TestPreviewUpdateResource_ReclaimsRadarOwnershipWithWarning(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	existing := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":            "w",
			"namespace":       "ns",
			"resourceVersion": "1",
		},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "DeploymentList"},
		existing,
	)
	patchCount := 0
	dyn.PrependReactor("patch", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
		patchCount++
		patch := action.(clienttesting.PatchActionImpl)
		if patch.PatchOptions.Force == nil || !*patch.PatchOptions.Force {
			return true, nil, &apierrors.StatusError{ErrStatus: metav1.Status{
				Status: metav1.StatusFailure,
				Reason: metav1.StatusReasonConflict,
				Code:   409,
				Details: &metav1.StatusDetails{Causes: []metav1.StatusCause{{
					Type:    metav1.CauseTypeFieldManagerConflict,
					Field:   ".spec.replicas",
					Message: `conflict with "radar" using apps/v1`,
				}}},
			}}
		}
		return true, existing.DeepCopy(), nil
	})
	discovery := &ResourceDiscovery{
		resourceMap: map[string]APIResource{},
		gvrMap:      map[string]schema.GroupVersionResource{},
	}
	discovery.AddAPIResource(APIResource{
		Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true,
	})
	mgr := NewWorkloadManager(dyn, discovery)

	result, err := mgr.PreviewUpdateResource(context.Background(), UpdateResourceOptions{
		Kind:      "Deployment",
		Namespace: "ns",
		Name:      "w",
		YAML: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: w
  namespace: ns
`,
	})
	if err != nil {
		t.Fatalf("PreviewUpdateResource failed: %v", err)
	}
	if patchCount != 2 {
		t.Fatalf("patch count = %d, want 2", patchCount)
	}
	if len(result.Warnings) == 0 || !strings.Contains(result.Warnings[0], "Radar reclaimed field ownership") {
		t.Fatalf("warnings = %v, want Radar ownership warning", result.Warnings)
	}
}

func TestIsOnlyRadarFieldManagerConflict(t *testing.T) {
	statusConflict := func(messages ...string) error {
		causes := make([]metav1.StatusCause, 0, len(messages))
		for _, message := range messages {
			causes = append(causes, metav1.StatusCause{
				Type:    metav1.CauseTypeFieldManagerConflict,
				Message: message,
			})
		}
		return &apierrors.StatusError{ErrStatus: metav1.Status{
			Reason:  metav1.StatusReasonConflict,
			Details: &metav1.StatusDetails{Causes: causes},
		}}
	}

	if !isOnlyRadarFieldManagerConflict(statusConflict(`conflict with "radar" using apps/v1`)) {
		t.Fatal("Radar-only conflict was not recognized")
	}
	if isOnlyRadarFieldManagerConflict(statusConflict(`conflict with "helm" using apps/v1`)) {
		t.Fatal("external-manager conflict was recognized as Radar-only")
	}
	if isOnlyRadarFieldManagerConflict(statusConflict(
		`conflict with "radar" using apps/v1`,
		`conflict with "argocd" using apps/v1`,
	)) {
		t.Fatal("mixed-manager conflict was recognized as Radar-only")
	}
	if isOnlyRadarFieldManagerConflict(apierrors.NewConflict(
		schema.GroupResource{Group: "apps", Resource: "deployments"},
		"w",
		fmt.Errorf("resource version changed"),
	)) {
		t.Fatal("generic conflict was recognized as Radar field ownership")
	}
}

func TestApplyResource_DryRunWarningsUseAdmittedObject(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	pre := mkWorkload(t, "Deployment", map[string]any{
		"nodeSelector": map[string]any{"disk": "ssd"},
		"containers":   []any{map[string]any{"name": "app", "image": "example:v1"}},
	})
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "DeploymentList"},
		pre,
	)
	var captured clienttesting.PatchActionImpl
	dyn.PrependReactor("patch", "deployments", func(action clienttesting.Action) (bool, runtime.Object, error) {
		captured = action.(clienttesting.PatchActionImpl)
		return true, pre.DeepCopy(), nil
	})
	discovery := &ResourceDiscovery{
		resourceMap: map[string]APIResource{},
		gvrMap:      map[string]schema.GroupVersionResource{},
	}
	discovery.AddAPIResource(APIResource{
		Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true,
	})
	mgr := NewWorkloadManager(dyn, discovery)

	result, err := mgr.ApplyResource(context.Background(), ApplyResourceOptions{
		DryRun: true,
		YAML: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: w
  namespace: ns
spec:
  template:
    spec:
      containers:
      - name: app
        image: example:v2
`,
	})
	if err != nil {
		t.Fatalf("ApplyResource failed: %v", err)
	}
	if len(captured.PatchOptions.DryRun) != 1 || captured.PatchOptions.DryRun[0] != metav1.DryRunAll {
		t.Fatalf("DryRun = %v, want [%q]", captured.PatchOptions.DryRun, metav1.DryRunAll)
	}
	if captured.PatchOptions.FieldValidation != metav1.FieldValidationStrict {
		t.Fatalf("FieldValidation = %q, want %q", captured.PatchOptions.FieldValidation, metav1.FieldValidationStrict)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "nodeSelector") {
		t.Fatalf("Warnings = %v, want retained nodeSelector warning", result.Warnings)
	}
}

func TestRejectMaskedSecretBeforeWrite(t *testing.T) {
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	mgr := NewWorkloadManager(dyn, stubDiscovery(t, "Secret", gvr))
	const body = `apiVersion: v1
kind: Secret
metadata:
  name: db
  namespace: shop
data:
  user: dXNlcg==
  password: null
`
	_, updateErr := mgr.UpdateResource(t.Context(), UpdateResourceOptions{Kind: "Secret", Name: "db", Namespace: "shop", YAML: body})
	_, applyErr := mgr.ApplyResource(t.Context(), ApplyResourceOptions{YAML: body})
	for _, err := range []error{updateErr, applyErr} {
		if err == nil || !strings.Contains(err.Error(), "hidden or null") {
			t.Errorf("expected masked Secret rejection, got %v", err)
		}
	}
	if len(dyn.Actions()) != 0 {
		t.Fatal("masked Secret reached Kubernetes")
	}
	if err := rejectMaskedSecret(&unstructured.Unstructured{Object: map[string]any{"data": nil}}, gvr); err == nil {
		t.Fatal("allowed null Secret data")
	}
	empty := &unstructured.Unstructured{Object: map[string]any{"data": map[string]any{"password": ""}}}
	if err := rejectMaskedSecret(empty, gvr); err != nil {
		t.Fatal(err)
	}
}

func TestApplyAndUpdateResource_MultiVersionGVRResolution(t *testing.T) {
	v1GVR := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "referencegrants"}
	v1beta1GVR := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "referencegrants"}
	coreSvcGVR := schema.GroupVersionResource{Group: "", Version: "v1", Resource: "services"}
	knativeSvcGVR := schema.GroupVersionResource{Group: "serving.knative.dev", Version: "v1", Resource: "services"}

	disc := &ResourceDiscovery{
		resourceMap: map[string]APIResource{},
		gvrMap:      map[string]schema.GroupVersionResource{},
	}
	disc.AddAPIResource(APIResource{Group: v1GVR.Group, Version: v1GVR.Version, Kind: "ReferenceGrant", Name: v1GVR.Resource, Namespaced: true, IsCRD: true})
	disc.AddAPIResource(APIResource{Group: v1beta1GVR.Group, Version: v1beta1GVR.Version, Kind: "ReferenceGrant", Name: v1beta1GVR.Resource, Namespaced: true, IsCRD: true})
	disc.AddAPIResource(APIResource{Group: coreSvcGVR.Group, Version: coreSvcGVR.Version, Kind: "Service", Name: coreSvcGVR.Resource, Namespaced: true})
	disc.AddAPIResource(APIResource{Group: knativeSvcGVR.Group, Version: knativeSvcGVR.Version, Kind: "Service", Name: knativeSvcGVR.Resource, Namespaced: true, IsCRD: true})

	newMgr := func() (*WorkloadManager, *dynamicfake.FakeDynamicClient) {
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			v1GVR:         "ReferenceGrantList",
			v1beta1GVR:    "ReferenceGrantList",
			coreSvcGVR:    "ServiceList",
			knativeSvcGVR: "ServiceList",
		})
		dyn.PrependReactor("patch", "*", func(a clienttesting.Action) (bool, runtime.Object, error) {
			patch := a.(clienttesting.PatchAction)
			obj := &unstructured.Unstructured{}
			if err := json.Unmarshal(patch.GetPatch(), &obj.Object); err != nil {
				return true, nil, err
			}
			return true, obj, nil
		})
		return NewWorkloadManager(dyn, disc), dyn
	}

	t.Run("apply non-preferred served version targets submitted GVR", func(t *testing.T) {
		mgr, dyn := newMgr()
		res, err := mgr.ApplyResource(context.Background(), ApplyResourceOptions{
			YAML: `apiVersion: gateway.networking.k8s.io/v1beta1
kind: ReferenceGrant
metadata:
  name: allow-tls
  namespace: certs
`,
		})
		if err != nil {
			t.Fatalf("ApplyResource(v1beta1) failed: %v", err)
		}
		if res.APIVersion != "gateway.networking.k8s.io/v1beta1" {
			t.Fatalf("APIVersion = %q, want gateway.networking.k8s.io/v1beta1", res.APIVersion)
		}
		if len(dyn.Actions()) == 0 {
			t.Fatal("expected dynamic client actions")
		}
		for _, act := range dyn.Actions() {
			if act.GetResource() != v1beta1GVR {
				t.Errorf("action %s targeted %v, want %v", act.GetVerb(), act.GetResource(), v1beta1GVR)
			}
		}
	})

	t.Run("apply preferred version targets preferred GVR", func(t *testing.T) {
		mgr, dyn := newMgr()
		if _, err := mgr.ApplyResource(context.Background(), ApplyResourceOptions{
			YAML: `apiVersion: gateway.networking.k8s.io/v1
kind: ReferenceGrant
metadata:
  name: allow-tls
  namespace: certs
`,
		}); err != nil {
			t.Fatalf("ApplyResource(v1) failed: %v", err)
		}
		for _, act := range dyn.Actions() {
			if act.GetResource() != v1GVR {
				t.Errorf("action %s targeted %v, want %v", act.GetVerb(), act.GetResource(), v1GVR)
			}
		}
	})

	t.Run("apply core v1 targets core group even when CRD shares kind", func(t *testing.T) {
		mgr, dyn := newMgr()
		if _, err := mgr.ApplyResource(context.Background(), ApplyResourceOptions{
			YAML: `apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: default
`,
		}); err != nil {
			t.Fatalf("ApplyResource(core v1 Service) failed: %v", err)
		}
		for _, act := range dyn.Actions() {
			if act.GetResource() != coreSvcGVR {
				t.Errorf("action %s targeted %v, want %v", act.GetVerb(), act.GetResource(), coreSvcGVR)
			}
		}
	})

	t.Run("apply unserved version returns actionable ErrUnsupportedAPIVersion", func(t *testing.T) {
		mgr, dyn := newMgr()
		_, err := mgr.ApplyResource(context.Background(), ApplyResourceOptions{
			YAML: `apiVersion: gateway.networking.k8s.io/v1alpha2
kind: ReferenceGrant
metadata:
  name: allow-tls
  namespace: certs
`,
		})
		if !errors.Is(err, ErrUnsupportedAPIVersion) {
			t.Fatalf("err = %v, want ErrUnsupportedAPIVersion", err)
		}
		if !strings.Contains(err.Error(), "gateway.networking.k8s.io/v1") || !strings.Contains(err.Error(), "gateway.networking.k8s.io/v1beta1") {
			t.Fatalf("error %q should list served versions", err.Error())
		}
		if len(dyn.Actions()) != 0 {
			t.Fatalf("unexpected cluster calls on unserved version: %v", dyn.Actions())
		}
	})

	t.Run("apply malformed apiVersion returns ErrInvalidAPIVersion", func(t *testing.T) {
		mgr, dyn := newMgr()
		for _, bad := range []string{"gateway.networking.k8s.io/", "/v1", "a/b/c", " v1"} {
			_, err := mgr.ApplyResource(context.Background(), ApplyResourceOptions{
				YAML: fmt.Sprintf("apiVersion: %q\nkind: ReferenceGrant\nmetadata:\n  name: allow-tls\n  namespace: certs\n", bad),
			})
			if !errors.Is(err, resourceid.ErrInvalidAPIVersion) {
				t.Errorf("apiVersion %q: err = %v, want ErrInvalidAPIVersion", bad, err)
			}
		}
		if len(dyn.Actions()) != 0 {
			t.Fatalf("unexpected cluster calls on malformed apiVersion: %v", dyn.Actions())
		}
	})

	t.Run("update and preview update target submitted non-preferred version", func(t *testing.T) {
		mgr, dyn := newMgr()
		live := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "gateway.networking.k8s.io/v1beta1",
			"kind":       "ReferenceGrant",
			"metadata": map[string]any{
				"name":            "allow-tls",
				"namespace":       "certs",
				"resourceVersion": "7",
			},
		}}
		dyn.PrependReactor("get", "referencegrants", func(a clienttesting.Action) (bool, runtime.Object, error) {
			if a.GetResource() != v1beta1GVR {
				return true, nil, fmt.Errorf("unexpected GET GVR %v", a.GetResource())
			}
			return true, live.DeepCopy(), nil
		})
		const body = `apiVersion: gateway.networking.k8s.io/v1beta1
kind: ReferenceGrant
metadata:
  name: allow-tls
  namespace: certs
`
		if _, err := mgr.UpdateResource(context.Background(), UpdateResourceOptions{
			Kind:      "referencegrants",
			Namespace: "certs",
			Name:      "allow-tls",
			YAML:      body,
		}); err != nil {
			t.Fatalf("UpdateResource(v1beta1) failed: %v", err)
		}
		if _, err := mgr.PreviewUpdateResource(context.Background(), UpdateResourceOptions{
			Kind:      "referencegrants",
			Namespace: "certs",
			Name:      "allow-tls",
			YAML:      body,
		}); err != nil {
			t.Fatalf("PreviewUpdateResource(v1beta1) failed: %v", err)
		}
		for _, act := range dyn.Actions() {
			if act.GetResource() != v1beta1GVR {
				t.Errorf("action %s targeted %v, want %v", act.GetVerb(), act.GetResource(), v1beta1GVR)
			}
		}
	})

	t.Run("update rejects unserved and malformed apiVersion cleanly", func(t *testing.T) {
		mgr, dyn := newMgr()
		_, err := mgr.UpdateResource(context.Background(), UpdateResourceOptions{
			Kind:      "referencegrants",
			Namespace: "certs",
			Name:      "allow-tls",
			YAML: `apiVersion: gateway.networking.k8s.io/v1alpha2
kind: ReferenceGrant
metadata:
  name: allow-tls
  namespace: certs
`,
		})
		if !errors.Is(err, ErrUnsupportedAPIVersion) {
			t.Fatalf("unserved UpdateResource err = %v, want ErrUnsupportedAPIVersion", err)
		}
		_, err = mgr.UpdateResource(context.Background(), UpdateResourceOptions{
			Kind:      "referencegrants",
			Namespace: "certs",
			Name:      "allow-tls",
			YAML: `apiVersion: "gateway.networking.k8s.io/"
kind: ReferenceGrant
metadata:
  name: allow-tls
  namespace: certs
`,
		})
		if !errors.Is(err, resourceid.ErrInvalidAPIVersion) {
			t.Fatalf("malformed UpdateResource err = %v, want ErrInvalidAPIVersion", err)
		}
		if len(dyn.Actions()) != 0 {
			t.Fatalf("unexpected cluster calls: %v", dyn.Actions())
		}
	})
}
