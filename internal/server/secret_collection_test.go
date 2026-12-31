package server

import (
	"encoding/json"
	"errors"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/certs"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

func disableSecretCollection(t *testing.T) {
	t.Helper()
	prev := k8s.ForceDisableSecretCollection
	k8s.ForceDisableSecretCollection = true
	t.Cleanup(func() { k8s.ForceDisableSecretCollection = prev })
}

func tlsSecretFixture(t *testing.T) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-tls"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{corev1.TLSCertKey: traefikTestCertPEM(t, time.Now().Add(90*24*time.Hour))},
	}
}

// useCertManagerFixture serves the dynamic cache with Pods, plus
// cert-manager Certificates when certificates are given. Without them the
// cluster has no cert-manager, which the handler treats as no rows.
func useCertManagerFixture(t *testing.T, certificates ...*unstructured.Unstructured) {
	t.Helper()
	podsGVR := schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	certGVR := schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
	kinds := map[schema.GroupVersionResource]string{podsGVR: "PodList"}
	resources := []k8s.APIResource{{Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true, Verbs: []string{"get", "list", "watch"}}}
	if len(certificates) > 0 {
		kinds[certGVR] = "CertificateList"
		resources = append(resources, k8s.APIResource{Group: certGVR.Group, Version: certGVR.Version, Name: certGVR.Resource, Kind: "Certificate", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}})
	}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds)
	for _, c := range certificates {
		if err := client.Tracker().Create(certGVR, c, c.GetNamespace()); err != nil {
			t.Fatal(err)
		}
	}
	if err := k8s.InitTestDynamicResourceCache(client, resources); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	if len(certificates) > 0 {
		dc := k8s.GetDynamicResourceCache()
		if err := dc.EnsureWatching(certGVR); err != nil {
			t.Fatal(err)
		}
		if !dc.WaitForSync(certGVR, 5*time.Second) {
			t.Fatal("cert-manager Certificates did not sync")
		}
	}
}

func certManagerCertificate(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1",
		"kind":       "Certificate",
		"metadata":   map[string]any{"namespace": "default", "name": name},
		"spec": map[string]any{
			"secretName": name + "-tls",
			"issuerRef":  map[string]any{"name": "issuer"},
			"dnsNames":   []any{"api.example.com"},
		},
		"status": map[string]any{"notAfter": time.Now().Add(60 * 24 * time.Hour).UTC().Format(time.RFC3339)},
	}}
}

func getCertificates(t *testing.T) (int, []certs.Cert) {
	t.Helper()
	resp, err := http.Get(testServer.URL + "/api/certificates")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil
	}
	var rows []certs.Cert
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, rows
}

func TestCertificatesSkipTLSSecretsWhenCollectionDisabled(t *testing.T) {
	t.Run("cert-manager rows still returned, TLS Secret rows not read", func(t *testing.T) {
		useTestResourceCache(t, fake.NewClientset(tlsSecretFixture(t)))
		useCertManagerFixture(t, certManagerCertificate("api"))
		disableSecretCollection(t)

		status, rows := getCertificates(t)
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if len(rows) != 1 || rows[0].Name != "api" || rows[0].Source != certs.SourceCertManager {
			t.Fatalf("rows = %+v, want only the cert-manager Certificate", rows)
		}
	})

	t.Run("no cert-manager answers not collected, never an empty inventory", func(t *testing.T) {
		useTestResourceCache(t, fake.NewClientset(tlsSecretFixture(t)))
		useCertManagerFixture(t)
		disableSecretCollection(t)

		resp, err := http.Get(testServer.URL + "/api/certificates")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body struct {
			Error     string `json:"error"`
			ErrorCode string `json:"error_code"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusServiceUnavailable || body.ErrorCode != "radar_kind_not_collected" || !strings.Contains(body.Error, "Radar doesn't collect Secrets") {
			t.Fatalf("got %d %+v, want 503 radar_kind_not_collected naming the setting", resp.StatusCode, body)
		}
	})

	t.Run("collection on, TLS Secrets read", func(t *testing.T) {
		useTestResourceCache(t, fake.NewClientset(tlsSecretFixture(t)))
		useCertManagerFixture(t)

		status, rows := getCertificates(t)
		if status != http.StatusOK || len(rows) != 1 || rows[0].Source != certs.SourceTLSSecret {
			t.Fatalf("got %d %+v, want the TLS Secret row", status, rows)
		}
	})

	t.Run("collection on, an unreadable Secret leg with no rows is still 503", func(t *testing.T) {
		scopes := map[string]k8score.ResourceScope{k8score.Pods: {Enabled: true}, k8score.Secrets: {}}
		t.Cleanup(k8s.SwapResourceCacheForTest(nil))
		t.Cleanup(k8s.ResetResourceCache)
		if err := k8s.InitScopedTestResourceCache(fake.NewClientset(), scopes); err != nil {
			t.Fatal(err)
		}
		useCertManagerFixture(t)

		if status, _ := getCertificates(t); status != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", status)
		}
	})
}

// getCertificatesEnvelope reads /api/certificates?envelope=1 and returns the
// raw keys too, so a test can tell an absent field from an empty one.
func getCertificatesEnvelope(t *testing.T) (certificatesEnvelope, map[string]json.RawMessage) {
	t.Helper()
	resp, err := http.Get(testServer.URL + "/api/certificates?envelope=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var raw map[string]json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	var env certificatesEnvelope
	if err := json.Unmarshal(raw["items"], &env.Items); err != nil {
		t.Fatal(err)
	}
	if v, ok := raw["tlsSecretsUnchecked"]; ok {
		if err := json.Unmarshal(v, &env.TLSSecretsUnchecked); err != nil {
			t.Fatal(err)
		}
	}
	return env, raw
}

func TestCertificatesEnvelopeSaysTLSSecretsWereNotRead(t *testing.T) {
	t.Run("none with cert-manager: rows plus the reason", func(t *testing.T) {
		useTestResourceCache(t, fake.NewClientset(tlsSecretFixture(t)))
		useCertManagerFixture(t, certManagerCertificate("api"))
		disableSecretCollection(t)

		env, _ := getCertificatesEnvelope(t)
		if len(env.Items) != 1 || env.Items[0].Source != certs.SourceCertManager {
			t.Fatalf("items = %+v, want only the cert-manager Certificate", env.Items)
		}
		if env.TLSSecretsUnchecked != issuesapi.UncheckedReasonCollectionDisabledByPolicy {
			t.Fatalf("tlsSecretsUnchecked = %q, want %q", env.TLSSecretsUnchecked, issuesapi.UncheckedReasonCollectionDisabledByPolicy)
		}
	})

	t.Run("auto: TLS Secrets read, no reason", func(t *testing.T) {
		useTestResourceCache(t, fake.NewClientset(tlsSecretFixture(t)))
		useCertManagerFixture(t, certManagerCertificate("api"))

		env, raw := getCertificatesEnvelope(t)
		if len(env.Items) != 2 {
			t.Fatalf("items = %+v, want the cert-manager and TLS Secret rows", env.Items)
		}
		if _, ok := raw["tlsSecretsUnchecked"]; ok {
			t.Fatalf("tlsSecretsUnchecked present with collection on: %s", raw["tlsSecretsUnchecked"])
		}
	})

	t.Run("without envelope=1 the body stays a bare array", func(t *testing.T) {
		useTestResourceCache(t, fake.NewClientset(tlsSecretFixture(t)))
		useCertManagerFixture(t, certManagerCertificate("api"))
		disableSecretCollection(t)

		if status, rows := getCertificates(t); status != http.StatusOK || len(rows) != 1 {
			t.Fatalf("got %d %+v, want 200 with the cert-manager row as an array", status, rows)
		}
	})
}

func TestSecretListReportsCollectionDisabledByPolicy(t *testing.T) {
	disableSecretCollection(t)
	// Secret collection off leaves Secrets out of the scope map entirely.
	scopes := map[string]k8score.ResourceScope{k8score.Pods: {Enabled: true}, k8score.Namespaces: {Enabled: true}}
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitScopedTestResourceCache(fake.NewClientset(testNamespaces("default")...), scopes); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/api/resources/secrets", "/api/resources/secrets/default/web-tls"} {
		resp, err := http.Get(testServer.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Error     string `json:"error"`
			ErrorCode string `json:"error_code"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if body.ErrorCode != string(readreason.RadarKindNotCollected) || body.Error != k8s.SecretCollectionDisabledMessage {
			t.Errorf("%s: %d %+v, want %s with the policy message", path, resp.StatusCode, body, readreason.RadarKindNotCollected)
		}
	}
}

// A kind the chart stops granting under none names the setting, not RBAC.
func TestCredentialBearingKindRefusalNamesTheSetting(t *testing.T) {
	forbidden := func(resource string) error {
		return apierrors.NewForbidden(schema.GroupResource{Group: "operator.victoriametrics.com", Resource: resource}, "", errors.New("denied"))
	}
	if got := collectionFailure("vmagents", forbidden("vmagents")); got.code != readreason.RadarForbidden || strings.Contains(got.message, "rbac.secretAccess") {
		t.Fatalf("with auto: %+v, want the plain collector refusal", got)
	}
	disableSecretCollection(t)
	got := collectionFailure("vmagents", forbidden("vmagents"))
	if got.code != readreason.RadarForbidden || !strings.Contains(got.message, "rbac.secretAccess: none") {
		t.Fatalf("with none: %+v, want the refusal to name rbac.secretAccess: none", got)
	}
	for _, kind := range []string{"remotemcpservers", "modelconfigs", "harnesses", "sandboxtemplates"} {
		got := collectionFailure(kind, apierrors.NewForbidden(schema.GroupResource{Group: "api.kagent.dev", Resource: kind}, "", errors.New("denied")))
		if got.code != readreason.RadarForbidden || !strings.Contains(got.message, "rbac.secretAccess: none") {
			t.Fatalf("kagent %s with none: %+v, want the refusal to name rbac.secretAccess: none", kind, got)
		}
	}
	if other := collectionFailure("widgets", forbidden("widgets")); strings.Contains(other.message, "rbac.secretAccess") {
		t.Fatalf("an unrelated kind named the setting: %+v", other)
	}
}

// newSecretScopedCache collects Namespaces cluster-wide and Secrets with the
// given scope, over a cluster with namespaces a and b.
func newSecretScopedCache(t *testing.T, secrets k8score.ResourceScope) *k8s.ResourceCache {
	t.Helper()
	core, err := k8score.NewResourceCache(k8score.CacheConfig{
		Client: fake.NewClientset(append(testNamespaces("a", "b"),
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "a-tls"}, Type: corev1.SecretTypeTLS},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "b", Name: "b-tls"}, Type: corev1.SecretTypeTLS})...),
		ResourceScopes: map[string]k8score.ResourceScope{
			k8score.Namespaces: {Enabled: true},
			k8score.Secrets:    secrets,
		},
		DeferredTypes: map[string]bool{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(core.Stop)
	return &k8s.ResourceCache{ResourceCache: core}
}

// Under rbac.secretAccess: manual an admin grants Secrets in some namespaces:
// the certificates read names the rest as not collected instead of reading
// as complete.
func tlsSecretGapsOf(cache *k8s.ResourceCache, target []string) []resourceapi.Gap {
	_, _, gaps := tlsSecretRead(cache, target)
	return gaps
}

func TestTLSSecretGapsNameNamespacesRadarDoesNotCollect(t *testing.T) {
	partial := newSecretScopedCache(t, k8score.ResourceScope{Enabled: true, Namespace: "a"})
	secrets, err := k8s.NewTopologyResourceProvider(partial).Secrets()
	if err != nil {
		t.Fatal(err)
	}
	if len(secrets) != 1 || secrets[0].Namespace != "a" {
		t.Fatalf("collected Secrets = %v, want only namespace a's", secrets)
	}
	gaps := tlsSecretGapsOf(partial, nil)
	if len(gaps) != 1 || gaps[0].Code != readreason.RadarNamespaceNotCollected || gaps[0].Namespaces == nil || !slices.Equal(gaps[0].Namespaces.Names, []string{"b"}) {
		t.Fatalf("gaps = %+v, want b not collected", gaps)
	}
	if gaps := tlsSecretGapsOf(partial, []string{"a"}); len(gaps) != 0 {
		t.Fatalf("gaps for a target Radar collects = %+v, want none", gaps)
	}

	whole := newSecretScopedCache(t, k8score.ResourceScope{Enabled: true})
	if gaps := tlsSecretGapsOf(whole, nil); len(gaps) != 0 {
		t.Fatalf("gaps with cluster-wide collection = %+v, want none", gaps)
	}

	none := newSecretScopedCache(t, k8score.ResourceScope{})
	gaps = tlsSecretGapsOf(none, nil)
	if len(gaps) != 1 || gaps[0].Code != readreason.RadarKindNotCollected {
		t.Fatalf("gaps with no Secret collection = %+v, want the kind not collected", gaps)
	}
}

func TestSecretMessagesUnderManual(t *testing.T) {
	prev := k8s.ManualSecretAccess
	k8s.ManualSecretAccess = true
	t.Cleanup(func() { k8s.ManualSecretAccess = prev })

	got := collectionFailure("vmagents", apierrors.NewForbidden(schema.GroupResource{Group: "operator.victoriametrics.com", Resource: "vmagents"}, "", errors.New("denied")))
	if got.code != readreason.RadarForbidden || !strings.Contains(got.message, "rbac.secretAccess: manual") {
		t.Fatalf("with manual: %+v, want the refusal to name rbac.secretAccess: manual", got)
	}
	for _, kind := range []string{"remotemcpservers", "modelconfigs", "harnesses", "sandboxtemplates"} {
		got := collectionFailure(kind, apierrors.NewForbidden(schema.GroupResource{Group: "api.kagent.dev", Resource: kind}, "", errors.New("denied")))
		if got.code != readreason.RadarForbidden || !strings.Contains(got.message, "rbac.secretAccess: manual") {
			t.Fatalf("kagent %s with manual: %+v, want the refusal to name rbac.secretAccess: manual", kind, got)
		}
	}

	for _, kind := range []string{"projectconfigs", "clusterconfigs"} {
		got := collectionFailure(kind, apierrors.NewForbidden(schema.GroupResource{Group: "kargo.akuity.io", Resource: kind}, "", errors.New("denied")))
		if got.code != readreason.RadarForbidden || !strings.Contains(got.message, "rbac.secretAccess: manual") {
			t.Fatalf("Kargo %s with manual: %+v, want the refusal to name rbac.secretAccess: manual", kind, got)
		}
	}

	cache := newSecretScopedCache(t, k8score.ResourceScope{})
	_, err := typedReadCoverageFrom(cache, &k8s.PermissionCheckResult{Scopes: map[string]k8score.ResourceScope{k8score.Secrets: {}}}, k8score.Secrets, nil, false, false)
	var failure *resourceReadFailure
	if !errors.As(err, &failure) || failure.code != readreason.RadarForbidden || failure.message != k8s.SecretCollectionManualNoAccessMessage {
		t.Fatalf("Secrets list with no grant under manual = %v, want the manual message", err)
	}
}

// useManualCertificateCache installs a cache whose Secrets scope is secrets,
// over namespaces a and b, as the startup probe would leave it under
// rbac.secretAccess: manual.
func useManualCertificateCache(t *testing.T, secrets k8score.ResourceScope) {
	t.Helper()
	prev := k8s.ManualSecretAccess
	k8s.ManualSecretAccess = true
	t.Cleanup(func() { k8s.ManualSecretAccess = prev })
	tls := func(ns string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: ns + "-tls"}, Type: corev1.SecretTypeTLS,
			Data: map[string][]byte{corev1.TLSCertKey: traefikTestCertPEM(t, time.Now().Add(90*24*time.Hour))}}
	}
	t.Cleanup(func() {
		k8s.ResetResourceCache()
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Fatalf("restore package fixture cache: %v", err)
		}
	})
	k8s.ResetResourceCache()
	scopes := map[string]k8score.ResourceScope{k8score.Namespaces: {Enabled: true}, k8score.Secrets: secrets}
	if err := k8s.InitTestResourceCacheFromConfig(k8score.CacheConfig{
		Client:         fake.NewClientset(append(testNamespaces("a", "b"), tls("a"), tls("b"))...),
		ResourceScopes: scopes,
		DeferredTypes:  map[string]bool{},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.SetTestPermissionResult(&k8s.PermissionCheckResult{Perms: &k8s.ResourcePermissions{}, Scopes: scopes}))
}

func getCertificatesBody(t *testing.T) (int, map[string]json.RawMessage) {
	t.Helper()
	resp, err := http.Get(testServer.URL + "/api/certificates?envelope=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, body
}

func TestCertificatesUnderManualSecretAccess(t *testing.T) {
	t.Run("granted in a: rows from a, b named as not collected", func(t *testing.T) {
		useManualCertificateCache(t, k8score.ResourceScope{Enabled: true, Namespace: "a"})
		useCertManagerFixture(t)
		status, body := getCertificatesBody(t)
		if status != http.StatusOK {
			t.Fatalf("status = %d, body %v", status, body)
		}
		var items []certs.Cert
		var gaps []struct {
			Code       readreason.Code `json:"code"`
			Namespaces struct {
				Names []string `json:"names"`
			} `json:"namespaces"`
		}
		_ = json.Unmarshal(body["items"], &items)
		_ = json.Unmarshal(body["tlsSecretsGaps"], &gaps)
		if len(items) != 1 || items[0].Namespace != "a" {
			t.Fatalf("items = %+v, want namespace a's certificate only", items)
		}
		if len(gaps) != 1 || gaps[0].Code != readreason.RadarNamespaceNotCollected || !slices.Equal(gaps[0].Namespaces.Names, []string{"b"}) {
			t.Fatalf("tlsSecretsGaps = %s, want b not collected", body["tlsSecretsGaps"])
		}
	})

	t.Run("granted nowhere, no cert-manager: says why instead of a temporary failure", func(t *testing.T) {
		useManualCertificateCache(t, k8score.ResourceScope{})
		useCertManagerFixture(t)
		status, body := getCertificatesBody(t)
		var code string
		_ = json.Unmarshal(body["error_code"], &code)
		if status != readStatusFor(readreason.RadarForbidden) || code != string(readreason.RadarForbidden) || !strings.Contains(string(body["error"]), "rbac.secretAccess: manual") {
			t.Fatalf("got %d %v, want radar_forbidden naming rbac.secretAccess: manual", status, body)
		}
	})

	t.Run("granted nowhere, with cert-manager: its rows plus the gap", func(t *testing.T) {
		useManualCertificateCache(t, k8score.ResourceScope{})
		useCertManagerFixture(t, certManagerCertificate("api"))
		status, body := getCertificatesBody(t)
		if status != http.StatusOK || !strings.Contains(string(body["tlsSecretsGaps"]), string(readreason.RadarForbidden)) {
			t.Fatalf("got %d %v, want 200 with a radar_forbidden gap", status, body)
		}
	})
}

// An unfiltered Secrets list under manual names the namespaces Radar doesn't
// collect as a gap, so it doesn't read as complete. Auto keeps narrowing.
func TestUnfilteredSecretListUnderManualNamesUncollectedNamespaces(t *testing.T) {
	list := func(t *testing.T) resourceapi.Coverage {
		t.Helper()
		resp, err := http.Get(testServer.URL + "/api/resources/secrets?coverage=1")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body struct {
			Items    []corev1.Secret      `json:"items"`
			Coverage resourceapi.Coverage `json:"coverage"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d, %v", resp.StatusCode, err)
		}
		for _, item := range body.Items {
			if item.Namespace != "a" {
				t.Fatalf("listed a Secret from %s", item.Namespace)
			}
		}
		return body.Coverage
	}

	t.Run("manual", func(t *testing.T) {
		useManualCertificateCache(t, k8score.ResourceScope{Enabled: true, Namespace: "a"})
		cov := list(t)
		if cov.Status != resourceapi.CoveragePartial || len(cov.Gaps) != 1 || cov.Gaps[0].Code != readreason.RadarNamespaceNotCollected ||
			cov.Gaps[0].Namespaces == nil || !slices.Contains(cov.Gaps[0].Namespaces.Names, "b") || slices.Contains(cov.Gaps[0].Namespaces.Names, "a") {
			t.Fatalf("coverage = %+v, want partial with b not collected", cov)
		}
	})

	t.Run("auto narrows instead", func(t *testing.T) {
		useManualCertificateCache(t, k8score.ResourceScope{Enabled: true, Namespace: "a"})
		k8s.ManualSecretAccess = false
		cov := list(t)
		if cov.Status != resourceapi.CoverageComplete || !slices.Contains(cov.NarrowedBy, resourceapi.NarrowedByNamespaceCollection) {
			t.Fatalf("coverage = %+v, want complete, narrowed by collection", cov)
		}
	})
}

// With Secrets loaded in a and still loading in b, the certificates from a
// are listed and b is named as loading, rather than both coming back empty.
func TestCertificatesWhileAnotherNamespaceLoads(t *testing.T) {
	tls := func(ns string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: ns + "-tls"}, Type: corev1.SecretTypeTLS,
			Data: map[string][]byte{corev1.TLSCertKey: traefikTestCertPEM(t, time.Now().Add(90*24*time.Hour))}}
	}
	client := fake.NewClientset(append(testNamespaces("a", "b"), tls("a"), tls("b"))...)
	client.PrependReactor("list", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetNamespace() == "b" {
			return true, nil, errors.New("b does not answer")
		}
		return false, nil, nil
	})
	t.Cleanup(func() {
		k8s.ResetResourceCache()
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Fatalf("restore package fixture cache: %v", err)
		}
	})
	k8s.ResetResourceCache()
	scopes := map[string]k8score.ResourceScope{k8score.Namespaces: {Enabled: true}, k8score.Secrets: {Enabled: true, Namespace: "a"}}
	scopeNamespaces := map[string][]string{k8score.Secrets: {"a", "b"}}
	if err := k8s.InitTestResourceCacheFromConfig(k8score.CacheConfig{
		Client:                  client,
		ResourceTypes:           map[string]bool{k8score.Namespaces: true, k8score.Secrets: true},
		ResourceScopes:          scopes,
		ResourceScopeNamespaces: scopeNamespaces,
		DeferredTypes:           map[string]bool{k8score.Secrets: true},
		DeferredSyncTimeout:     time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.SetTestPermissionResult(&k8s.PermissionCheckResult{Perms: &k8s.ResourcePermissions{}, Scopes: scopes, ScopeNamespaces: scopeNamespaces}))
	deadline := time.Now().Add(5 * time.Second)
	for !k8s.GetResourceCache().AssessKindRead(k8score.Secrets, []string{"a"}).Complete {
		if time.Now().After(deadline) {
			t.Fatal("a never synced")
		}
		time.Sleep(10 * time.Millisecond)
	}

	status, body := getCertificatesBody(t)
	if status != http.StatusOK {
		t.Fatalf("status = %d, body %v", status, body)
	}
	var items []certs.Cert
	var gaps []struct {
		Code       readreason.Code `json:"code"`
		Namespaces struct {
			Names []string `json:"names"`
		} `json:"namespaces"`
	}
	if err := json.Unmarshal(body["items"], &items); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body["tlsSecretsGaps"], &gaps); err != nil {
		t.Fatalf("tlsSecretsGaps: %v (body %v)", err, body)
	}
	if len(items) != 1 || items[0].Namespace != "a" {
		t.Fatalf("items = %+v, want the certificate in a", items)
	}
	if len(gaps) != 1 || gaps[0].Code != readreason.KindSyncPending || !slices.Equal(gaps[0].Namespaces.Names, []string{"b"}) {
		t.Fatalf("gaps = %+v, want b still loading", gaps)
	}
}

// getCertificatesAsViewer reads /api/certificates as a signed-in person who
// may list nothing in Secrets.
func getCertificatesAsViewer(t *testing.T) (int, map[string]json.RawMessage) {
	t.Helper()
	env := newAuthTestServer(t)
	env.srv.seedUserPerms("viewer", nil, &auth.UserPermissions{AllowedNamespaces: nil})
	env.srv.permCache.Get("viewer", nil).SetCanI("list", "", "secrets", "", false)
	r := httptest.NewRequest(http.MethodGet, "/api/certificates?envelope=1", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "viewer"}))
	w := httptest.NewRecorder()
	env.srv.handleCertificates(w, r)
	var body map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("%d %s: %v", w.Code, w.Body.String(), err)
	}
	return w.Code, body
}

// With manual and no grant anywhere, a person who can't read Secrets gets
// the no-grant answer, not "temporarily unavailable".
func TestCertificatesUnderManualWithNoGrantAsViewer(t *testing.T) {
	t.Run("no cert-manager", func(t *testing.T) {
		useManualCertificateCache(t, k8score.ResourceScope{})
		useCertManagerFixture(t)
		status, body := getCertificatesAsViewer(t)
		var code string
		_ = json.Unmarshal(body["error_code"], &code)
		if status != readStatusFor(readreason.RadarForbidden) || code != string(readreason.RadarForbidden) || !strings.Contains(string(body["error"]), "rbac.secretAccess: manual") {
			t.Fatalf("got %d %v, want radar_forbidden naming rbac.secretAccess: manual", status, body)
		}
	})
	t.Run("with cert-manager", func(t *testing.T) {
		useManualCertificateCache(t, k8score.ResourceScope{})
		useCertManagerFixture(t, certManagerCertificate("api"))
		status, body := getCertificatesAsViewer(t)
		if status != http.StatusOK || !strings.Contains(string(body["tlsSecretsGaps"]), string(readreason.RadarForbidden)) {
			t.Fatalf("got %d %v, want 200 with a radar_forbidden gap", status, body)
		}
	})
}
