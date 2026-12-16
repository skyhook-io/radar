package k8s

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

var secretGVR = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}

// secretRecordingServer answers every Secret and ConfigMap request with an object
// and records it, with the identity it was asserted for. Subject access
// reviews are allowed and not recorded.
type secretRecordingServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []sentRequest
}

type sentRequest struct {
	path, impersonated string
}

func newSecretRecordingServer(t *testing.T, prefix string) *secretRecordingServer {
	t.Helper()
	s := &secretRecordingServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, prefix)
		if strings.HasSuffix(path, "/subjectaccessreviews") {
			_, _ = w.Write([]byte(`{"kind":"SubjectAccessReview","apiVersion":"authorization.k8s.io/v1","status":{"allowed":true}}`))
			return
		}
		s.mu.Lock()
		s.requests = append(s.requests, sentRequest{path: path, impersonated: r.Header.Get("Impersonate-User")})
		s.mu.Unlock()
		kind := "ConfigMap"
		if strings.Contains(path, "/secrets") {
			kind = "Secret"
		}
		if strings.HasSuffix(path, "/secrets") || strings.HasSuffix(path, "/configmaps") {
			_, _ = w.Write([]byte(`{"kind":"` + kind + `List","apiVersion":"v1","metadata":{},"items":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"kind":"` + kind + `","apiVersion":"v1","metadata":{"name":"x","namespace":"apps"}}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *secretRecordingServer) secretRequests() []sentRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []sentRequest
	for _, r := range s.requests {
		if strings.Contains(r.path, "/secrets") {
			out = append(out, r)
		}
	}
	return out
}

func (s *secretRecordingServer) reset() {
	s.mu.Lock()
	s.requests = nil
	s.mu.Unlock()
}

// radarConfig is Radar's own config for srv, built the way Initialize builds it.
func radarConfig(srv *secretRecordingServer, prefix string) *rest.Config {
	cfg := &rest.Config{Host: srv.URL + prefix, QPS: 50, Burst: 100}
	guardOwnSecretRequests(cfg)
	return cfg
}

// secretCalls makes one typed get and list, one dynamic get and one metadata
// get of a Secret with cfg, returning their errors.
func secretCalls(t *testing.T, cfg *rest.Config) []error {
	t.Helper()
	ctx := context.Background()
	typed, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := metadata.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var errs []error
	_, err = typed.CoreV1().Secrets("apps").Get(ctx, "db", metav1.GetOptions{})
	errs = append(errs, err)
	_, err = typed.CoreV1().Secrets("").List(ctx, metav1.ListOptions{LabelSelector: "owner=helm"})
	errs = append(errs, err)
	_, err = dyn.Resource(secretGVR).Namespace("apps").Get(ctx, "db", metav1.GetOptions{})
	errs = append(errs, err)
	_, err = meta.Resource(secretGVR).Namespace("apps").Get(ctx, "db", metav1.GetOptions{})
	errs = append(errs, err)
	return errs
}

func setCredentialMode(t *testing.T, mode pkgauth.CredentialMode) {
	t.Helper()
	prev := pkgauth.CurrentCredentialMode()
	pkgauth.SetCredentialMode(mode)
	t.Cleanup(func() { pkgauth.SetCredentialMode(prev) })
}

func TestOwnIdentitySendsNoSecretRequestWhenCollectionDisabled(t *testing.T) {
	system := &pkgauth.User{Username: "radar:system:alerts", Groups: []string{"radar:system"}, System: true}
	ai := &pkgauth.User{Username: "radar:ai:org-1", Groups: []string{"radar:ai:reader"}, System: true}
	for _, prefix := range []string{"", "/k8s/clusters/c-1"} {
		for _, mode := range []pkgauth.CredentialMode{pkgauth.CredentialsImpersonate, pkgauth.CredentialsUserToken} {
			t.Run(string(mode)+prefix, func(t *testing.T) {
				setSecretCollectionDisabled(t, true)
				setCredentialMode(t, mode)
				srv := newSecretRecordingServer(t, prefix)
				base := radarConfig(srv, prefix)
				identities := map[string]*rest.Config{
					"Radar's own identity": base,
					"radar:system":         UserRESTConfig(base, system),
					"the AI reader":        UserRESTConfig(base, ai),
				}
				for name, cfg := range identities {
					srv.reset()
					for i, err := range secretCalls(t, cfg) {
						if !errors.Is(err, ErrSecretCollectionDisabled) {
							t.Errorf("%s: call %d returned %v, want ErrSecretCollectionDisabled", name, i, err)
						}
						if c := ClassifyError(err); isAuthClassification(c) || c == "rbac" {
							t.Errorf("%s: call %d classified as %q: the policy is neither lost credentials nor RBAC", name, i, c)
						}
					}
					if got := srv.secretRequests(); len(got) != 0 {
						t.Errorf("%s sent %d Secret requests with collection disabled: %+v", name, len(got), got)
					}
				}

				// Everything else still reaches the API server.
				srv.reset()
				typed, _ := kubernetes.NewForConfig(base)
				if _, err := typed.CoreV1().ConfigMaps("apps").Get(context.Background(), "x", metav1.GetOptions{}); err != nil {
					t.Fatalf("ConfigMap get: %v", err)
				}
				if _, err := typed.CoreV1().Namespaces().Get(context.Background(), "secrets", metav1.GetOptions{}); err != nil {
					t.Fatalf("a Namespace named secrets was refused: %v", err)
				}
				srv.mu.Lock()
				requests := srv.requests
				srv.mu.Unlock()
				if len(requests) != 2 {
					t.Fatalf("requests = %+v, want the ConfigMap and the Namespace", requests)
				}
			})
		}
	}
}

// A signed-in person reads Secrets under their own RBAC, so their requests
// are sent: impersonated, or with their own token.
func TestPersonSecretRequestsStillSentWhenCollectionDisabled(t *testing.T) {
	person := &pkgauth.User{Username: "alice", Groups: []string{"devs"}, Token: "alice-token"}
	for _, mode := range []pkgauth.CredentialMode{pkgauth.CredentialsImpersonate, pkgauth.CredentialsUserToken} {
		t.Run(string(mode), func(t *testing.T) {
			setSecretCollectionDisabled(t, true)
			setCredentialMode(t, mode)
			srv := newSecretRecordingServer(t, "")
			for i, err := range secretCalls(t, UserRESTConfig(radarConfig(srv, ""), person)) {
				if err != nil {
					t.Errorf("call %d: %v", i, err)
				}
			}
			got := srv.secretRequests()
			if len(got) != 4 {
				t.Fatalf("sent %d Secret requests, want 4: %+v", len(got), got)
			}
			if mode == pkgauth.CredentialsImpersonate && got[0].impersonated != "alice" {
				t.Fatalf("request impersonated %q, want alice", got[0].impersonated)
			}
		})
	}
}

func TestOwnIdentityStillReadsSecretsWithCollectionAuto(t *testing.T) {
	setSecretCollectionDisabled(t, false)
	srv := newSecretRecordingServer(t, "")
	cfg := radarConfig(srv, "")
	if cfg.WrapTransport != nil {
		t.Fatal("auto installed a transport wrapper on Radar's config")
	}
	for i, err := range secretCalls(t, cfg) {
		if err != nil {
			t.Errorf("call %d: %v", i, err)
		}
	}
	if got := srv.secretRequests(); len(got) != 4 {
		t.Fatalf("sent %d Secret requests, want 4", len(got))
	}
}

// The drift read is a direct GET that bypasses the cache's Secret guard; the
// shared clients built from Radar's config must still refuse it.
func TestPreserveLastAppliedSecretReadRefusedWhenCollectionDisabled(t *testing.T) {
	restoreClientGlobals(t)
	defer ResetDynamicResourceCache()
	setSecretCollectionDisabled(t, true)
	srv := newSecretRecordingServer(t, "")
	clients, err := newSharedKubernetesClients(radarConfig(srv, ""))
	if err != nil {
		t.Fatalf("newSharedKubernetesClients: %v", err)
	}
	clientMu.Lock()
	installedConn.Store(installedConnectionLocked(nil, clients))
	clientMu.Unlock()
	if err := InitDynamicResourceCache(nil); err != nil {
		t.Fatalf("InitDynamicResourceCache: %v", err)
	}
	dc := GetDynamicResourceCache()
	if _, err := dc.GetDirectPreserveLastApplied(context.Background(), secretGVR, "apps", "db"); !errors.Is(err, ErrSecretCollectionDisabled) {
		t.Fatalf("GetDirectPreserveLastApplied = %v, want ErrSecretCollectionDisabled", err)
	}
	if got := srv.secretRequests(); len(got) != 0 {
		t.Fatalf("sent %d Secret requests: %+v", len(got), got)
	}
	cmGVR := schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	if _, err := dc.GetDirectPreserveLastApplied(context.Background(), cmGVR, "apps", "x"); err != nil {
		t.Fatalf("ConfigMap drift read: %v", err)
	}
}

// A background identity is Radar's own whatever groups it carries, and a
// kubeconfig that impersonates a user (`as:`) is still Radar's own identity.
func TestOwnIdentityVariantsSendNoSecretRequestWhenCollectionDisabled(t *testing.T) {
	setSecretCollectionDisabled(t, true)
	setCredentialMode(t, pkgauth.CredentialsImpersonate)
	srv := newSecretRecordingServer(t, "")

	legacy := &pkgauth.User{Username: "radar:system:alerts", Groups: []string{"radar:system", "radar:owner", "cloud:owner"}, System: true}
	if !OwnSecretReadBlocked(legacy) {
		t.Fatal("OwnSecretReadBlocked = false for a background identity with extra groups")
	}

	asAlice := &rest.Config{Host: srv.URL, Impersonate: rest.ImpersonationConfig{UserName: "alice"}}
	guardOwnSecretRequests(asAlice)

	for name, cfg := range map[string]*rest.Config{
		"radar:system with extra groups": UserRESTConfig(radarConfig(srv, ""), legacy),
		"kubeconfig impersonating alice": asAlice,
	} {
		srv.reset()
		for i, err := range secretCalls(t, cfg) {
			if !errors.Is(err, ErrSecretCollectionDisabled) {
				t.Errorf("%s: call %d returned %v, want ErrSecretCollectionDisabled", name, i, err)
			}
		}
		if got := srv.secretRequests(); len(got) != 0 {
			t.Errorf("%s sent %d Secret requests: %+v", name, len(got), got)
		}
	}

	// A signed-in person on top of that kubeconfig still reads as themselves.
	srv.reset()
	other := UserRESTConfig(asAlice, &pkgauth.User{Username: "bob", Groups: []string{"devs"}})
	for i, err := range secretCalls(t, other) {
		if err != nil {
			t.Errorf("bob: call %d: %v", i, err)
		}
	}
	if got := srv.secretRequests(); len(got) != 4 {
		t.Errorf("bob sent %d Secret requests, want 4", len(got))
	}
}
