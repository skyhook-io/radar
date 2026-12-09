package helm

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/internal/search"
	"github.com/skyhook-io/radar/pkg/k8score"
)

func encodeTestHelmReleaseSecret(t *testing.T, storageNS, name string, version int, manifest string) *corev1.Secret {
	t.Helper()
	rel := &release.Release{
		Name:      name,
		Namespace: storageNS,
		Version:   version,
		Info:      &release.Info{Status: release.StatusDeployed},
		Chart:     &chart.Chart{Metadata: &chart.Metadata{Name: name, Version: "1.0.0"}},
		Manifest:  manifest,
	}
	raw, err := json.Marshal(rel)
	if err != nil {
		t.Fatal(err)
	}
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	if _, err := gz.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(gzBuf.Bytes())
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: storageNS,
			Name:      "sh.helm.release.v1." + name + ".v" + string(rune('0'+version)),
			Labels: map[string]string{
				"owner":   "helm",
				"name":    name,
				"version": string(rune('0' + version)),
			},
		},
		Type: "helm.sh/release.v1",
		Data: map[string][]byte{"release": []byte(encoded)},
	}
}

func TestReadStoredReleaseManifests_LatestAndDecodeBounds(t *testing.T) {
	v1 := encodeTestHelmReleaseSecret(t, "cert-manager", "cert-manager", 1, `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: old-dep
`)
	v2 := encodeTestHelmReleaseSecret(t, "cert-manager", "cert-manager", 2, `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: cert-manager
---
apiVersion: batch/v1
kind: Job
metadata:
  name: cert-manager-startupapicheck
`)
	huge := encodeTestHelmReleaseSecret(t, "cert-manager", "huge-release", 1, strings.Repeat("# padding\n", 1024))

	secretList := corev1.SecretList{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "SecretList"},
		Items:    []corev1.Secret{*v1, *v2, *huge},
	}
	listJSON, err := json.Marshal(secretList)
	if err != nil {
		t.Fatal(err)
	}
	k8sClient, err := kubernetes.NewForConfig(&rest.Config{
		Host: "https://k8s.test",
		ContentConfig: rest.ContentConfig{
			ContentType: "application/json",
		},
		Transport: batchRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(listJSON)),
			}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	prev := k8s.SetTestClient(k8sClient)
	t.Cleanup(func() { k8s.SetTestClient(prev) })

	c := &Client{conn: k8s.Current()}
	batchBudget := int64(16 << 20)
	got, err := c.ReadStoredReleaseManifests(t.Context(), "cert-manager", []string{"cert-manager", "huge-release", "absent"}, nil, 512, &batchBudget)
	if err != nil {
		t.Fatalf("ReadStoredReleaseManifests err = %v", err)
	}

	cm := got["cert-manager"]
	if !cm.Found || cm.Revision != 2 || cm.DecodeTruncated || len(cm.Resources) != 2 {
		t.Fatalf("cert-manager = %+v, want found rev 2 with 2 resources", cm)
	}

	hg := got["huge-release"]
	if !hg.Found || !hg.DecodeTruncated || len(hg.Resources) != 0 {
		t.Fatalf("huge-release = %+v, want DecodeTruncated=true with 0 resources", hg)
	}

	ab := got["absent"]
	if ab.Found || len(ab.Resources) != 0 {
		t.Fatalf("absent = %+v, want Found=false", ab)
	}

	// Secret policy blocks Radar's own identity when ForceDisableSecretCollection is set.
	prevPolicy := k8s.ForceDisableSecretCollection
	t.Cleanup(func() { k8s.ForceDisableSecretCollection = prevPolicy })
	k8s.ForceDisableSecretCollection = true
	if _, err := c.ReadStoredReleaseManifests(t.Context(), "cert-manager", []string{"cert-manager"}, nil, 1<<20, nil); !errors.Is(err, k8s.ErrSecretCollectionDisabled) {
		t.Fatalf("expected ErrSecretCollectionDisabled, got %v", err)
	}
}

var fluxHRGVR = schema.GroupVersionResource{Group: fluxHelmReleaseGroup, Version: "v2", Resource: "helmreleases"}

type fakeBatchSearchProvider struct {
	search.Provider
	typed   map[string][]runtime.Object
	dynamic map[schema.GroupVersionResource][]*unstructured.Unstructured
}

func (f *fakeBatchSearchProvider) Current() bool                 { return true }
func (f *fakeBatchSearchProvider) DynamicCacheStopped() bool     { return false }
func (f *fakeBatchSearchProvider) KnownMissingNamespaces([]string) []string { return nil }
func (f *fakeBatchSearchProvider) PrepareDynamicObservations([]schema.GroupVersionResource) {}
func (f *fakeBatchSearchProvider) WarmDynamic(context.Context, schema.GroupVersionResource, string) error {
	return nil
}
func (f *fakeBatchSearchProvider) ListTyped(resource string, _ []string) ([]runtime.Object, error) {
	return f.typed[resource], nil
}
func (f *fakeBatchSearchProvider) ListDynamic(_ context.Context, gvr schema.GroupVersionResource, _ string) ([]*unstructured.Unstructured, error) {
	return f.dynamic[gvr], nil
}
func (f *fakeBatchSearchProvider) DynamicResources() ([]schema.GroupVersionResource, error) {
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
	if gvr == fluxHRGVR {
		return fluxHelmReleaseKind
	}
	return ""
}

func TestScanObservedBatch_AmbiguousFluxRefusalAndVisitorCap(t *testing.T) {
	hr1 := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2",
		"kind":       "HelmRelease",
		"metadata":   map[string]any{"namespace": "flux-a", "name": "app"},
		"spec": map[string]any{
			"releaseName":      "app",
			"targetNamespace":  "app-ns",
			"storageNamespace": "flux-a",
		},
	}}
	hr2 := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2",
		"kind":       "HelmRelease",
		"metadata":   map[string]any{"namespace": "flux-b", "name": "app"},
		"spec": map[string]any{
			"releaseName":      "app",
			"targetNamespace":  "app-ns",
			"storageNamespace": "flux-b",
		},
	}}
	stampedDep := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "app-ns",
			Name:      "cfg",
			Annotations: map[string]string{
				releaseNameAnnotation:      "app",
				releaseNamespaceAnnotation: "app-ns",
			},
		},
	}

	provider := &fakeBatchSearchProvider{
		typed: map[string][]runtime.Object{
			"configmaps": {stampedDep},
		},
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			fluxHRGVR: {hr1, hr2},
		},
	}

	// Ambiguous storage mapping (two Flux HelmReleases targeting app-ns/app from
	// different storage namespaces) must be refused.
	scan, err := ScanObservedBatch(t.Context(), &ObjectScope{Provider: provider}, 100)
	if err != nil {
		t.Fatalf("ScanObservedBatch err = %v", err)
	}
	if scan.ScanBudgetExceeded() {
		t.Fatalf("unexpected scanBudgetExceeded")
	}
	refs, ambiguous := scan.ResolveReleaseInStorage("flux-a", "app")
	if !ambiguous || len(refs) != 0 {
		t.Fatalf("ambiguous storage: got refs=%v ambiguous=%v, want empty+ambiguous", refs, ambiguous)
	}

	// Visitor cap triggers ScanBudgetExceeded cleanly.
	capped, err := ScanObservedBatch(t.Context(), &ObjectScope{Provider: provider}, 1)
	if err != nil {
		t.Fatalf("capped ScanObservedBatch err = %v", err)
	}
	if !capped.ScanBudgetExceeded() {
		t.Fatalf("expected ScanBudgetExceeded=true when maxVisited=1")
	}
}

type batchRoundTripFunc func(*http.Request) (*http.Response, error)

func (f batchRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

var _ runtime.Object = (*corev1.Secret)(nil)
