package helm

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/internal/search"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func encodeTestHelmReleaseSecretWithStatus(t *testing.T, storageNS, secretRelName, payloadRelName string, labelVer, payloadVer int, secType corev1.SecretType, status release.Status, manifest string) *corev1.Secret {
	t.Helper()
	rel := &release.Release{
		Name:      payloadRelName,
		Namespace: storageNS,
		Version:   payloadVer,
		Info:      &release.Info{Status: status},
		Chart:     &chart.Chart{Metadata: &chart.Metadata{Name: payloadRelName, Version: "1.0.0"}},
		Manifest:  manifest,
	}
	raw, err := json.Marshal(rel)
	if err != nil {
		t.Fatal(err)
	}
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, _ = gz.Write(raw)
	_ = gz.Close()
	encoded := base64.StdEncoding.EncodeToString(gzBuf.Bytes())
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: storageNS,
			Name:      "sh.helm.release.v1." + secretRelName + ".v" + strconv.Itoa(labelVer),
			Labels: map[string]string{
				"owner":   "helm",
				"name":    secretRelName,
				"version": strconv.Itoa(labelVer),
			},
		},
		Type: secType,
		Data: map[string][]byte{"release": []byte(encoded)},
	}
}

func encodeTestHelmReleaseSecret(t *testing.T, storageNS, secretRelName, payloadRelName string, labelVer, payloadVer int, secType corev1.SecretType, manifest string) *corev1.Secret {
	t.Helper()
	return encodeTestHelmReleaseSecretWithStatus(t, storageNS, secretRelName, payloadRelName, labelVer, payloadVer, secType, release.StatusDeployed, manifest)
}

func TestReadStoredReleaseManifests_ValidationSelectorIdentityAndSiblingIsolation(t *testing.T) {
	goodV2 := encodeTestHelmReleaseSecret(t, "ns", "good", "good", 2, 2, helmReleaseSecretType, `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: good-dep
---
apiVersion: apps/v1
kind: Deployment
`) // second doc missing metadata.name -> ParseErrors == 1
	badIdentity := encodeTestHelmReleaseSecret(t, "ns", "mismatch", "other-name", 1, 1, helmReleaseSecretType, "")
	wrongType := encodeTestHelmReleaseSecret(t, "ns", "wrongtype", "wrongtype", 1, 1, corev1.SecretTypeOpaque, "")
	corrupt := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "sh.helm.release.v1.corrupt.v1", Labels: map[string]string{"owner": "helm", "name": "corrupt", "version": "1"}},
		Type:       helmReleaseSecretType,
		Data:       map[string][]byte{"release": []byte("not-valid-base64!!!")},
	}
	huge := encodeTestHelmReleaseSecret(t, "ns", "huge", "huge", 1, 1, helmReleaseSecretType, strings.Repeat("# pad\n", 1024))

	listJSON, _ := json.Marshal(corev1.SecretList{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "SecretList"},
		Items:    []corev1.Secret{*goodV2, *badIdentity, *wrongType, *corrupt, *huge},
	})

	var calls atomic.Int32
	var gotSelector, gotLimit, gotImpersonateUser, gotAuthHeader string
	// Use a net.Pipe Dial function so the mock survives rest.AnonymousClientConfig
	// in user-token mode without opening any TCP/loopback socket.
	cfg := &rest.Config{
		Host:          "http://k8s.test",
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
		Dial: pipeDialer(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			gotSelector = r.URL.Query().Get("labelSelector")
			gotLimit = r.URL.Query().Get("limit")
			gotImpersonateUser = r.Header.Get("Impersonate-User")
			gotAuthHeader = r.Header.Get("Authorization")
			return &http.Response{
				StatusCode: http.StatusOK,
				ProtoMajor: 1,
				ProtoMinor: 1,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(listJSON)),
			}, nil
		}),
	}
	c := &Client{conn: k8s.Current(), restConfig: cfg}
	batchBudget := int64(16 << 20)
	user := &pkgauth.User{Username: "alice", Groups: []string{"devs"}}

	got, err := c.ReadStoredReleaseManifests(t.Context(), "ns", []string{"good", "mismatch", "wrongtype", "corrupt", "huge", "absent"}, user, 512, &batchBudget)
	if err != nil {
		t.Fatalf("ReadStoredReleaseManifests err = %v", err)
	}
	if !strings.Contains(gotSelector, "owner=helm,name in (") || gotLimit != "100" {
		t.Fatalf("expected name-filtered paginated selector, got selector=%q limit=%q", gotSelector, gotLimit)
	}
	if gotImpersonateUser != "alice" {
		t.Fatalf("expected Impersonate-User=alice, got %q", gotImpersonateUser)
	}

	// Valid sibling preserved with parse error surfaced.
	if g := got["good"]; g.Status != StoredReleaseComplete || g.Revision != 2 || g.ParseErrors != 1 || len(g.Resources) != 1 || g.Resources[0].Name != "good-dep" {
		t.Fatalf("good = %+v", g)
	}
	// Invalid siblings isolated (never aborting good).
	for _, name := range []string{"mismatch", "wrongtype", "corrupt"} {
		if got[name].Status != StoredReleaseInvalid {
			t.Fatalf("%s status = %q, want invalid (%+v)", name, got[name].Status, got[name])
		}
	}
	if got["huge"].Status != StoredReleaseTruncated || len(got["huge"].Resources) != 0 {
		t.Fatalf("huge = %+v, want truncated", got["huge"])
	}
	if got["absent"].Status != StoredReleaseAbsent || len(got["absent"].Resources) != 0 {
		t.Fatalf("absent = %+v, want absent", got["absent"])
	}

	// User-token mode: Bearer token reaches storage transport; tokenless caller
	// is refused locally with ZERO outbound Secret requests.
	prevCredMode := pkgauth.CurrentCredentialMode()
	t.Cleanup(func() { pkgauth.SetCredentialMode(prevCredMode) })
	pkgauth.SetCredentialMode(pkgauth.CredentialsUserToken)
	tokenUser := &pkgauth.User{Username: "hub-viewer", Token: "tok-xyz"}
	if _, err := c.ReadStoredReleaseManifests(t.Context(), "ns", []string{"good"}, tokenUser, 4096, nil); err != nil {
		t.Fatalf("token user err = %v", err)
	}
	if gotAuthHeader != "Bearer tok-xyz" {
		t.Fatalf("expected Bearer token header, got %q", gotAuthHeader)
	}
	beforeTokenless := calls.Load()
	if _, err := c.ReadStoredReleaseManifests(t.Context(), "ns", []string{"good"}, &pkgauth.User{Username: "no-tok"}, 4096, nil); err == nil || !k8s.IsUserTokenRequired(err.Error()) {
		t.Fatalf("expected UserTokenRequired error, got %v", err)
	}
	if calls.Load() != beforeTokenless {
		t.Fatalf("tokenless refusal made %d outbound Secret requests, want 0", calls.Load()-beforeTokenless)
	}
	pkgauth.SetCredentialMode(prevCredMode)

	// ForceDisableSecretCollection refuses Radar identity with ZERO outbound Secret requests.
	prevPolicy := k8s.ForceDisableSecretCollection
	t.Cleanup(func() { k8s.ForceDisableSecretCollection = prevPolicy })
	k8s.ForceDisableSecretCollection = true
	before := calls.Load()
	if _, err := c.ReadStoredReleaseManifests(t.Context(), "ns", []string{"good"}, nil, 1<<20, nil); !errors.Is(err, k8s.ErrSecretCollectionDisabled) {
		t.Fatalf("expected ErrSecretCollectionDisabled, got %v", err)
	}
	if calls.Load() != before {
		t.Fatalf("ForceDisableSecretCollection made %d outbound Secret requests, want 0", calls.Load()-before)
	}
}

var fluxHRGVR = schema.GroupVersionResource{Group: fluxHelmReleaseGroup, Version: "v2", Resource: "helmreleases"}
var trivyGVR = schema.GroupVersionResource{Group: "aquasecurity.github.io", Version: "v1alpha1", Resource: "vulnerabilityreports"}

type fakeBatchSearchProvider struct {
	search.Provider
	typed       map[string][]runtime.Object
	dynamic     map[schema.GroupVersionResource][]*unstructured.Unstructured
	gvrs        []schema.GroupVersionResource
	listCalls   atomic.Int32
	dynamicList atomic.Int32
}

func (f *fakeBatchSearchProvider) Current() bool                                      { return true }
func (f *fakeBatchSearchProvider) DynamicCacheStopped() bool                          { return false }
func (f *fakeBatchSearchProvider) KnownMissingNamespaces([]string) []string           { return nil }
func (f *fakeBatchSearchProvider) PrepareDynamicObservations([]schema.GroupVersionResource) {}
func (f *fakeBatchSearchProvider) WarmDynamic(context.Context, schema.GroupVersionResource, string) error {
	return nil
}
func (f *fakeBatchSearchProvider) ListTyped(resource string, _ []string) ([]runtime.Object, error) {
	f.listCalls.Add(1)
	return f.typed[resource], nil
}
func (f *fakeBatchSearchProvider) ListDynamic(_ context.Context, gvr schema.GroupVersionResource, _ string) ([]*unstructured.Unstructured, error) {
	f.dynamicList.Add(1)
	return f.dynamic[gvr], nil
}
func (f *fakeBatchSearchProvider) DynamicResources() ([]schema.GroupVersionResource, error) {
	if f.gvrs != nil {
		return f.gvrs, nil
	}
	return []schema.GroupVersionResource{fluxHRGVR}, nil
}
func (f *fakeBatchSearchProvider) PlanTyped(_ string, _ []string) readplan.Plan {
	return readplan.Plan{Partitions: []readplan.Partition{{Extent: readplan.AllNamespaces, Verdict: readplan.Verdict{State: readplan.Readable}}}}
}
func (f *fakeBatchSearchProvider) PlanDynamic(gvr schema.GroupVersionResource, namespaces []string, clusterScoped bool) readplan.Plan {
	return readplan.Dynamic(f, gvr, namespaces, clusterScoped)
}
func (f *fakeBatchSearchProvider) NamespaceObservation(schema.GroupVersionResource, string) k8score.DynamicResourceObservation {
	return k8score.DynamicResourceObservation{State: k8score.DynamicObservationSynced}
}
func (f *fakeBatchSearchProvider) KindForGVR(gvr schema.GroupVersionResource) string {
	switch gvr {
	case fluxHRGVR:
		return fluxHelmReleaseKind
	case trivyGVR:
		return "VulnerabilityReport"
	}
	return ""
}

func TestScanObservedBatch_FluxFirstMappingBoundedProviderAndNoObjectDerivedSAR(t *testing.T) {
	hr1 := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
		"metadata": map[string]any{"namespace": "flux-a", "name": "app"},
		"spec":     map[string]any{"releaseName": "app", "targetNamespace": "app-ns", "storageNamespace": "flux-a"},
	}}
	hr2 := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
		"metadata": map[string]any{"namespace": "flux-b", "name": "app"},
		"spec":     map[string]any{"releaseName": "app", "targetNamespace": "app-ns", "storageNamespace": "flux-b"},
	}}
	stampedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   "app-ns",
			Name:        "p1",
			Annotations: map[string]string{releaseNameAnnotation: "app", releaseNamespaceAnnotation: "app-ns"},
		},
	}

	provider := &fakeBatchSearchProvider{
		typed:   map[string][]runtime.Object{"pods": {stampedPod, stampedPod}},
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{fluxHRGVR: {hr1, hr2}},
	}

	// Ambiguous Flux mapping refused.
	scan, err := ScanObservedBatch(t.Context(), &ObjectScope{Provider: provider}, 100, nil)
	if err != nil {
		t.Fatalf("ScanObservedBatch err = %v", err)
	}
	if refs, res := scan.ResolveReleaseInStorage("flux-a", "app"); res != ObservedStorageAmbiguous || len(refs) != 0 {
		t.Fatalf("ambiguous storage: got refs=%v res=%v", refs, res)
	}

	// Visitor cap hit during Flux scan refuses storage mapping (never guesses!).
	provider.listCalls.Store(0)
	capped, err := ScanObservedBatch(t.Context(), &ObjectScope{Provider: provider}, 1, nil)
	if err != nil {
		t.Fatalf("capped err = %v", err)
	}
	if !capped.ScanBudgetExceeded() {
		t.Fatalf("expected ScanBudgetExceeded=true")
	}
	if _, res := capped.ResolveReleaseInStorage("flux-a", "app"); res != ObservedStorageMappingIncomplete {
		t.Fatalf("truncated Flux scan must return ObservedStorageMappingIncomplete, got %v", res)
	}
	if provider.listCalls.Load() != 0 {
		t.Fatalf("expected 0 typed ListTyped calls after Flux scan exhausted visitor cap, got %d", provider.listCalls.Load())
	}

	// Protected dynamic CRD with cluster-wide namespace visibility and denied cluster-wide
	// exact grant must NOT enumerate hidden object namespaces via InNamespaces SARs.
	trivyObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "aquasecurity.github.io/v1alpha1", "kind": "VulnerabilityReport",
		"metadata": map[string]any{"namespace": "hidden-ns", "name": "r1"},
	}}
	provTrivy := &fakeBatchSearchProvider{
		gvrs:    []schema.GroupVersionResource{fluxHRGVR, trivyGVR},
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{trivyGVR: {trivyObj}},
	}
	var inNamespacesCalls atomic.Int32
	access := search.ScanAccess{
		DynamicKindAccess: &search.DynamicKindAccess{
			ClusterWide: func(string, string) (bool, bool) { return false, true },
			InNamespaces: func(string, string, []string) ([]string, []string) {
				inNamespacesCalls.Add(1)
				return nil, nil
			},
		},
	}
	if _, err := ScanObservedBatch(t.Context(), &ObjectScope{Provider: provTrivy, Access: access}, 100, nil); err != nil {
		t.Fatalf("trivy scan err = %v", err)
	}
	if inNamespacesCalls.Load() != 0 {
		t.Fatalf("expected 0 object-derived InNamespaces SAR calls, got %d", inNamespacesCalls.Load())
	}
}

func TestReadStoredReleaseManifests_SelectsDeployedRevisionOverFailedAndPending(t *testing.T) {
	v1Manifest := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: v1-dep\n"
	v2Manifest := v1Manifest + "---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: v2-never-created\n"

	relFailedUpgradeV1 := encodeTestHelmReleaseSecretWithStatus(t, "ns", "app-failed", "app-failed", 1, 1, helmReleaseSecretType, release.StatusDeployed, v1Manifest)
	relFailedUpgradeV2 := encodeTestHelmReleaseSecretWithStatus(t, "ns", "app-failed", "app-failed", 2, 2, helmReleaseSecretType, release.StatusFailed, v2Manifest)
	relPendingUpgradeV1 := encodeTestHelmReleaseSecretWithStatus(t, "ns", "app-pending", "app-pending", 1, 1, helmReleaseSecretType, release.StatusDeployed, v1Manifest)
	relPendingUpgradeV2 := encodeTestHelmReleaseSecretWithStatus(t, "ns", "app-pending", "app-pending", 2, 2, helmReleaseSecretType, release.StatusPendingUpgrade, v2Manifest)
	relOnlyFailed := encodeTestHelmReleaseSecretWithStatus(t, "ns", "only-failed", "only-failed", 1, 1, helmReleaseSecretType, release.StatusFailed, v2Manifest)

	listJSON, _ := json.Marshal(corev1.SecretList{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "SecretList"},
		Items:    []corev1.Secret{*relFailedUpgradeV1, *relFailedUpgradeV2, *relPendingUpgradeV1, *relPendingUpgradeV2, *relOnlyFailed},
	})
	cfg := &rest.Config{
		Host:          "http://k8s.test",
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
		Dial: pipeDialer(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK, ProtoMajor: 1, ProtoMinor: 1,
				Header: http.Header{"Content-Type": []string{"application/json"}},
				Body:   io.NopCloser(bytes.NewReader(listJSON)),
			}, nil
		}),
	}
	c := &Client{conn: k8s.Current(), restConfig: cfg}
	budget := int64(16 << 20)
	got, err := c.ReadStoredReleaseManifests(t.Context(), "ns", []string{"app-failed", "app-pending", "only-failed"}, &pkgauth.User{Username: "alice"}, 1<<20, &budget)
	if err != nil {
		t.Fatalf("ReadStoredReleaseManifests err = %v", err)
	}
	for _, name := range []string{"app-failed", "app-pending"} {
		m := got[name]
		if m.Status != StoredReleaseComplete || m.Revision != 1 || len(m.Resources) != 1 || m.Resources[0].Name != "v1-dep" {
			t.Fatalf("%s = %+v, want rev 1 deployed with v1-dep only", name, m)
		}
	}
	if m := got["only-failed"]; m.Status != StoredReleaseNotDeployed || len(m.Resources) != 0 {
		t.Fatalf("only-failed = %+v, want not_deployed with no resources", m)
	}
}

func TestObservedInventoryAndBatchScanParity_FluxCrossNamespaceStorage(t *testing.T) {
	fluxHRGVR := schema.GroupVersionResource{Group: fluxHelmReleaseGroup, Version: "v2", Resource: "helmreleases"}
	hr := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": fluxHelmReleaseGroup + "/v2", "kind": fluxHelmReleaseKind,
		"metadata": map[string]any{"namespace": "flux-sys", "name": "podinfo"},
		"spec":     map[string]any{"releaseName": "podinfo", "targetNamespace": "apps", "storageNamespace": "flux-sys"},
	}}
	stampedPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace:   "apps",
		Name:        "podinfo-0",
		Annotations: map[string]string{releaseNameAnnotation: "podinfo", releaseNamespaceAnnotation: "apps"},
	}}
	provider := &fakeBatchSearchProvider{
		gvrs:    []schema.GroupVersionResource{fluxHRGVR},
		typed:   map[string][]runtime.Object{"pods": {stampedPod}},
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{fluxHRGVR: {hr}},
	}
	scope := &ObjectScope{Provider: provider}

	ordinary, err := GetObservedReleaseInStorage(t.Context(), scope, "flux-sys", "podinfo")
	if err != nil {
		t.Fatalf("ObservedInStorage err = %v", err)
	}
	if ordinary == nil || ordinary.Namespace != "apps" || ordinary.StorageNamespace != "flux-sys" || len(ordinary.Resources) != 1 || ordinary.Resources[0].Name != "podinfo-0" {
		t.Fatalf("ordinary ObservedInStorage = %+v, want apps/podinfo stored in flux-sys with podinfo-0", ordinary)
	}

	batch, err := ScanObservedBatch(t.Context(), scope, 100, nil)
	if err != nil {
		t.Fatalf("ScanObservedBatch err = %v", err)
	}
	refs, res := batch.ResolveReleaseInStorage("flux-sys", "podinfo")
	if res != ObservedStorageResolved || len(refs) != 1 || refs[0].Namespace != "apps" || refs[0].Name != "podinfo-0" {
		t.Fatalf("batch ResolveReleaseInStorage = refs %+v res %v, want resolved apps/podinfo-0", refs, res)
	}
}

func pipeDialer(fn func(*http.Request) (*http.Response, error)) func(context.Context, string, string) (net.Conn, error) {
	return func(_ context.Context, _, _ string) (net.Conn, error) {
		clientConn, serverConn := net.Pipe()
		go func() {
			defer serverConn.Close()
			br := bufio.NewReader(serverConn)
			for {
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				resp, err := fn(req)
				if err != nil {
					return
				}
				resp.Close = true
				_ = resp.Write(serverConn)
				if resp.Body != nil {
					_ = resp.Body.Close()
				}
				return
			}
		}()
		return clientConn, nil
	}
}
