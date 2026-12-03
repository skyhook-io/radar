package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/k8s"
)

// useCountingHelmStorage points the Helm client at empty release storage and
// counts the Secret requests it receives.
func useCountingHelmStorage(t *testing.T) *atomic.Int32 {
	t.Helper()
	var secrets atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"30","gitVersion":"v1.30.0"}`)
		case r.URL.Path == "/api":
			_, _ = io.WriteString(w, `{"kind":"APIVersions","versions":["v1"]}`)
		case r.URL.Path == "/apis":
			_, _ = io.WriteString(w, `{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`)
		case strings.Contains(r.URL.Path, "/secrets"):
			secrets.Add(1)
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"SecretList","items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	helm.ResetTestClient()
	if err := helm.InitializeWithRESTConfig(&rest.Config{Host: server.URL}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(helm.ResetTestClient)
	return &secrets
}

// /api/packages reads Helm inventory with Radar's own identity. With Secret
// collection off it sends no Secret request and reports one source error
// naming the setting, whatever the namespace scope.
func TestPackagesHelmSendsNoSecretRequestWhenCollectionDisabled(t *testing.T) {
	disableSecretCollection(t)
	secrets := useCountingHelmStorage(t)
	for _, namespaces := range [][]string{nil, {"shop"}, {"shop", "web"}} {
		releases, errs := collectHelmReleases(context.Background(), namespaces, nil, helm.NamespaceStatusScope{})
		if len(releases) != 0 || len(errs) != 1 || errs[0].Code != ErrCodeCollectionDisabledByPolicy || errs[0].Error != k8s.SecretCollectionDisabledMessage {
			t.Fatalf("namespaces %v: releases %v, errors %+v; want one %s error", namespaces, releases, errs, ErrCodeCollectionDisabledByPolicy)
		}
	}
	if n := secrets.Load(); n != 0 {
		t.Fatalf("sent %d Secret requests as Radar", n)
	}
}

func TestPackagesHelmReadsStorageWithCollectionAuto(t *testing.T) {
	secrets := useCountingHelmStorage(t)
	if _, errs := collectHelmReleases(context.Background(), []string{"shop"}, nil, helm.NamespaceStatusScope{}); len(errs) != 0 {
		t.Fatalf("errors %+v", errs)
	}
	if secrets.Load() == 0 {
		t.Fatal("no Secret request was sent with collection auto")
	}
}

// The policy sentence names rbac.secretAccess; it must not read as an RBAC
// denial on the dashboard and packages surfaces.
func TestHelmErrorCodeForCollectionDisabled(t *testing.T) {
	if got := errorCodeForHelm("ns=\"shop\": "+k8s.SecretCollectionDisabledMessage, 0); got != ErrCodeCollectionDisabledByPolicy {
		t.Fatalf("errorCodeForHelm = %q, want %q", got, ErrCodeCollectionDisabledByPolicy)
	}
}

// useRecordingHelmStorage points the Helm client at release storage that lets
// Radar list Secrets only in the shop namespace, and records the Secret paths
// it is asked for.
func useRecordingHelmStorage(t *testing.T) *[]string {
	t.Helper()
	var mu sync.Mutex
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"30","gitVersion":"v1.30.0"}`)
		case r.URL.Path == "/api":
			_, _ = io.WriteString(w, `{"kind":"APIVersions","versions":["v1"]}`)
		case r.URL.Path == "/apis":
			_, _ = io.WriteString(w, `{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`)
		case strings.HasSuffix(r.URL.Path, "/secrets"):
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			if r.URL.Path != "/api/v1/namespaces/shop/secrets" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"Forbidden","code":403,"message":"secrets is forbidden"}`)
				return
			}
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"SecretList","items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	helm.ResetTestClient()
	if err := helm.InitializeWithRESTConfig(&rest.Config{Host: server.URL}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(helm.ResetTestClient)
	return &paths
}

// Under manual an unfiltered packages read lists Helm storage in the
// namespaces Radar was granted, not cluster-wide (which would be refused and
// hide them), and names the refused namespaces. Under auto it stays one
// cluster-wide list.
func TestPackagesHelmUnderManualReadsGrantedNamespaces(t *testing.T) {
	prevScope := manualHelmStorageScope
	manualHelmStorageScope = func(context.Context) ([]string, []string) { return []string{"shop"}, []string{"web"} }
	t.Cleanup(func() { manualHelmStorageScope = prevScope })

	prev := k8s.ManualSecretAccess
	k8s.ManualSecretAccess = true
	t.Cleanup(func() { k8s.ManualSecretAccess = prev })
	paths := useRecordingHelmStorage(t)
	_, errs := collectHelmReleases(context.Background(), nil, nil, helm.NamespaceStatusScope{})
	if slices.Contains(*paths, "/api/v1/secrets") || !slices.Contains(*paths, "/api/v1/namespaces/shop/secrets") {
		t.Fatalf("Secret reads %v, want shop only", *paths)
	}
	if len(errs) != 1 || errs[0].Code != ErrCodeRBACDenied || !slices.Equal(errs[0].AffectedNamespaces, []string{"web"}) {
		t.Fatalf("errors %+v, want one %s naming web", errs, ErrCodeRBACDenied)
	}

	// With no grant anywhere, nothing is read and every namespace is named.
	manualHelmStorageScope = func(context.Context) ([]string, []string) { return nil, nil }
	prevNowhere := manualSecretsGrantedNowhere
	manualSecretsGrantedNowhere = func(context.Context) ([]string, bool) { return []string{"shop", "web"}, true }
	t.Cleanup(func() { manualSecretsGrantedNowhere = prevNowhere })
	paths = useRecordingHelmStorage(t)
	_, errs = collectHelmReleases(context.Background(), nil, nil, helm.NamespaceStatusScope{})
	if len(*paths) != 0 {
		t.Fatalf("Secret reads %v with no grant anywhere, want none", *paths)
	}
	if len(errs) != 1 || errs[0].Code != ErrCodeRBACDenied || !slices.Equal(errs[0].AffectedNamespaces, []string{"shop", "web"}) {
		t.Fatalf("errors %+v, want one %s naming shop and web", errs, ErrCodeRBACDenied)
	}

	k8s.ManualSecretAccess = false
	paths = useRecordingHelmStorage(t)
	collectHelmReleases(context.Background(), nil, nil, helm.NamespaceStatusScope{})
	if !slices.Equal(*paths, []string{"/api/v1/secrets"}) {
		t.Fatalf("auto Secret reads %v, want one cluster-wide list", *paths)
	}
}
