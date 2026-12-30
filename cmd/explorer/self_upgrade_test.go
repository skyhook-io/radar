package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	versionpkg "github.com/skyhook-io/radar/internal/version"
)

func setSelfUpgradeVersion(t *testing.T, v string) {
	previous := versionpkg.Current
	t.Cleanup(func() { versionpkg.SetCurrent(previous) })
	versionpkg.SetCurrent(v)
}

func TestCanSelfUpgradeInstall(t *testing.T) {
	setSelfUpgradeVersion(t, "1.24.0")
	for _, tc := range []struct {
		name                            string
		tracking, flux, argoLabel       string
		noHelm, otherNamespace          bool
		noSecret, denied, missingDeploy bool
		patchDenied, probeError         bool
		build                           string
		optIn, want                     bool
	}{
		{name: "native Helm", want: true},
		{name: "dev default", build: "dev-abc1234"},
		{name: "dev opted in", build: "dev-abc1234", optIn: true, want: true},
		{name: "patch denied", patchDenied: true},
		{name: "access review failed", probeError: true},
		{name: "copied tracking annotation", tracking: "app:apps/Deployment:other/radar", want: true},
		{name: "Argo CD tracking", tracking: "app:apps/Deployment:radar/radar"},
		{name: "Argo CD instance label", argoLabel: "radar"},
		{name: "Flux HelmRelease with real Helm storage", flux: "helm"},
		{name: "Flux Kustomization", flux: "kustomize"},
		{name: "helm template with leftover storage", noHelm: true},
		{name: "different release namespace", otherNamespace: true},
		{name: "no matching Helm release", noSecret: true},
		{name: "Secret list denied", denied: true},
		{name: "Deployment unavailable", missingDeploy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.build != "" {
				setSelfUpgradeVersion(t, tc.build)
				t.Setenv("RADAR_SELF_UPGRADE_ALLOW_TEST_BUILDS", strconv.FormatBool(tc.optIn))
			}
			live := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
				Name: "radar", Namespace: "radar",
				Labels:      map[string]string{"app.kubernetes.io/instance": "custom", "app.kubernetes.io/managed-by": "Helm"},
				Annotations: map[string]string{"argocd.argoproj.io/tracking-id": tc.tracking},
			}}
			if !tc.noHelm {
				live.Annotations["meta.helm.sh/release-name"] = "custom"
				live.Annotations["meta.helm.sh/release-namespace"] = "radar"
			}
			if tc.otherNamespace {
				live.Annotations["meta.helm.sh/release-namespace"] = "other"
			}
			if tc.flux != "" {
				live.Labels[tc.flux+".toolkit.fluxcd.io/name"] = "my-app"
				live.Labels[tc.flux+".toolkit.fluxcd.io/namespace"] = "flux-system"
			}
			live.Labels["argocd.argoproj.io/instance"] = tc.argoLabel
			kc := fake.NewSimpleClientset()
			if !tc.missingDeploy {
				if err := kc.Tracker().Add(live); err != nil {
					t.Fatal(err)
				}
			}
			kc.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
				got := action.(k8stesting.CreateAction).GetObject().(*authv1.SelfSubjectAccessReview).Spec.ResourceAttributes
				want := authv1.ResourceAttributes{Namespace: "radar", Group: "apps", Resource: "deployments", Name: "radar", Verb: "patch"}
				if *got != want {
					t.Fatalf("unexpected access review: %+v", got)
				}
				if tc.probeError {
					return true, nil, errors.New("apiserver unavailable")
				}
				return true, &authv1.SelfSubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: !tc.patchDenied}}, nil
			})
			var listed atomic.Bool
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				listed.Store(true)
				q := r.URL.Query()
				if r.Method != "GET" || r.URL.Path != "/api/v1/namespaces/radar/secrets" ||
					q.Get("labelSelector") != "name=custom,owner=helm" || q.Get("fieldSelector") != "type=helm.sh/release.v1" ||
					q.Get("limit") != "1" || !strings.Contains(r.Header.Get("Accept"), "as=PartialObjectMetadataList") {
					t.Errorf("unexpected probe: %s %s, Accept %s", r.Method, r.URL, r.Header.Get("Accept"))
				}
				if tc.denied {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				list := metav1.PartialObjectMetadataList{TypeMeta: metav1.TypeMeta{APIVersion: "meta.k8s.io/v1", Kind: "PartialObjectMetadataList"}}
				if !tc.noSecret {
					list.Items = []metav1.PartialObjectMetadata{{ObjectMeta: metav1.ObjectMeta{Name: "sh.helm.release.v1.custom.v1"}}}
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(list)
			}))
			t.Cleanup(api.Close)
			got := canSelfUpgrade(t.Context(), kc, &rest.Config{Host: api.URL}, "radar", "radar")
			if got != tc.want || listed.Load() != (tc.want || tc.noSecret || tc.denied) {
				t.Fatalf("available=%t, Secret list=%t", got, listed.Load())
			}
		})
	}
}

func TestCanSelfUpgradeRequiresIdentityAndClient(t *testing.T) {
	setSelfUpgradeVersion(t, "1.24.0")
	ctx := t.Context()
	kc := fake.NewSimpleClientset()
	if canSelfUpgrade(ctx, kc, &rest.Config{}, "", "radar") ||
		canSelfUpgrade(ctx, kc, &rest.Config{}, "radar", "") ||
		canSelfUpgrade(ctx, nil, &rest.Config{}, "radar", "radar") ||
		canSelfUpgrade(ctx, kc, nil, "radar", "radar") || len(kc.Actions()) != 0 {
		t.Fatal("capability probed or advertised without identity or client")
	}
}

// With --secret-access=none the upgrade can't read the Helm release manifest,
// so the capability is off and no probe reaches the apiserver.
func TestCanSelfUpgradeOffWhenSecretCollectionDisabled(t *testing.T) {
	setSelfUpgradeVersion(t, "1.24.0")
	previous := k8s.ForceDisableSecretCollection
	k8s.ForceDisableSecretCollection = true
	t.Cleanup(func() { k8s.ForceDisableSecretCollection = previous })

	kc := fake.NewSimpleClientset()
	probes := 0
	kc.PrependReactor("create", "selfsubjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		probes++
		return true, &authv1.SelfSubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: true}}, nil
	})
	if canSelfUpgrade(context.Background(), kc, &rest.Config{}, "radar", "radar") {
		t.Fatal("self-upgrade advertised with Secret collection off")
	}
	if probes != 0 {
		t.Fatalf("ran %d access probes with Secret collection off, want none", probes)
	}
}

// --disable-self-upgrade wins over RBAC: with every probe allowed the
// capability is still off, and no probe reaches the apiserver.
func TestCanSelfUpgradeOffWhenDisabled(t *testing.T) {
	setSelfUpgradeVersion(t, "1.24.0")
	previous := k8s.ForceDisableSelfUpgrade
	k8s.ForceDisableSelfUpgrade = true
	t.Cleanup(func() { k8s.ForceDisableSelfUpgrade = previous })

	kc := fake.NewSimpleClientset()
	probes := 0
	kc.PrependReactor("create", "selfsubjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		probes++
		return true, &authv1.SelfSubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: true}}, nil
	})
	if canSelfUpgrade(context.Background(), kc, &rest.Config{}, "radar", "radar") {
		t.Fatal("self-upgrade advertised with --disable-self-upgrade")
	}
	if probes != 0 {
		t.Fatalf("ran %d access probes with self-upgrade disabled, want none", probes)
	}
}
