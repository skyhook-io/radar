package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func externalSecretsTestAPIResources() []k8s.APIResource {
	verbs := []string{"get", "list", "watch", "patch"}
	return []k8s.APIResource{
		{Group: "external-secrets.io", Version: "v1", Kind: "ExternalSecret", Name: "externalsecrets", Namespaced: true, IsCRD: true, Verbs: verbs},
		{Group: "external-secrets.io", Version: "v1alpha1", Kind: "PushSecret", Name: "pushsecrets", Namespaced: true, IsCRD: true, Verbs: verbs},
	}
}

func syncTestTarget(name string) map[string]any {
	return map[string]any{"target": map[string]string{"namespace": "shop", "name": name}}
}

func TestMountedExternalSecretsSync(t *testing.T) {
	const (
		externalSecretPath = "/apis/external-secrets.io/v1/namespaces/shop/externalsecrets/db"
		pushSecretPath     = "/apis/external-secrets.io/v1alpha1/namespaces/shop/pushsecrets/db"
		createdOncePath    = "/apis/external-secrets.io/v1/namespaces/shop/externalsecrets/once"
	)
	externalSecret := resourceActionFluxObject("external-secrets.io/v1", "ExternalSecret", "shop", "db", "uid-es", "10", map[string]any{"refreshInterval": "1h"})
	externalSecret["metadata"].(map[string]any)["labels"] = map[string]any{"argocd.argoproj.io/instance": "shop"}
	createdOnce := resourceActionFluxObject("external-secrets.io/v1", "ExternalSecret", "shop", "once", "uid-once", "10", map[string]any{"refreshPolicy": "CreatedOnce"})
	createdOnce["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True", "reason": "SecretSynced"}}}
	stub := newMountedFluxStub(t, externalSecretsTestAPIResources(), map[string]map[string]any{
		externalSecretPath: externalSecret,
		createdOncePath:    createdOnce,
		pushSecretPath: resourceActionFluxObject("external-secrets.io/v1alpha1", "PushSecret", "shop", "db", "uid-ps", "10", map[string]any{
			"secretStoreRefs": []any{map[string]any{"name": "aws"}},
			"selector":        map[string]any{"secret": map[string]any{"name": "db"}},
		}),
	})
	s := stub.server

	for _, tc := range []struct {
		kind, version, resource, path, summary string
	}{
		{"ExternalSecret", "v1", "externalsecrets", externalSecretPath, "Request a sync of ExternalSecret shop/db"},
		{"PushSecret", "v1alpha1", "pushsecrets", pushSecretPath, "Push Secret shop/db to SecretStore aws now. Entries that already exist there are overwritten, unless the provider refuses entries the operator didn't create."},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			base := "/api/resource-actions/external-secrets.io/" + tc.kind + "/sync"
			stub.resetSAR()
			rec := doD4Request(t, s.router, http.MethodPost, base+"/access", syncTestTarget("db"), nil)
			if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"access":"allowed"}` {
				t.Fatalf("access = (%d, %s), want 200 allowed", rec.Code, rec.Body.String())
			}
			sar := stub.takeSAR()
			if len(sar) != 2 || sar[0].Verb != "get" || sar[1].Verb != "patch" {
				t.Fatalf("SAR checks = %+v, want named get + patch", sar)
			}
			for _, a := range sar {
				if a.Group != "external-secrets.io" || a.Version != tc.version || a.Resource != tc.resource || a.Namespace != "shop" || a.Name != "db" {
					t.Fatalf("SAR attributes = %+v", a)
				}
			}

			rec = doD4Request(t, s.router, http.MethodPost, base+"/preview", syncTestTarget("db"), nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
			}
			var prev pkgactions.PreviewResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
				t.Fatal(err)
			}
			if prev.Summary != tc.summary || len(prev.Facts) != 0 {
				t.Fatalf("preview = %+v", prev)
			}
			if len(prev.Changes) != 1 || len(prev.Changes[0].Deltas) != 1 ||
				prev.Changes[0].Deltas[0].Path != "/metadata/annotations/external-secrets.io~1force-sync" ||
				prev.Changes[0].Deltas[0].Before != nil || prev.Changes[0].Deltas[0].After != "<generated-at-execute>" {
				t.Fatalf("changes = %+v", prev.Changes)
			}

			rec = doD4Request(t, s.router, http.MethodPost, base+"/execute", pkgactions.ExecuteRequest{
				Target:      pkgactions.TargetRef{Namespace: "shop", Name: "db"},
				ExecutionID: "exec-sync-" + tc.resource,
				FromPreview: &prev.FromPreview,
			}, nil)
			var resp pkgactions.ExecuteResponse
			_ = json.Unmarshal(rec.Body.Bytes(), &resp)
			if rec.Code != http.StatusOK || resp.Outcome != pkgactions.OutcomeApplied || len(resp.Effects) != 1 {
				t.Fatalf("execute = %d: %s", rec.Code, rec.Body.String())
			}
			if last := (*stub.calls)[len(*stub.calls)-1]; last.Method != http.MethodPatch || last.Path != tc.path || last.ContentType != "application/merge-patch+json" {
				t.Fatalf("last call = %+v", last)
			}
		})
	}

	t.Run("refuses a request the operator would ignore", func(t *testing.T) {
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/external-secrets.io/ExternalSecret/sync/preview", syncTestTarget("once"), nil)
		got := assertD4ErrorResponse(t, rec, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
		if want := "ExternalSecret shop/once: refreshPolicy is CreatedOnce, so the operator syncs once and ignores sync requests. Change refreshPolicy to sync again."; got.Message != want {
			t.Fatalf("message = %q, want %q", got.Message, want)
		}
	})
}

// A shared Radar without sign-in acts as its own ServiceAccount, which the chart
// gives no write access to these kinds.
func TestExternalSecretsSyncSharedWithoutSignIn(t *testing.T) {
	old := k8s.ForceInCluster
	k8s.ForceInCluster = true
	t.Cleanup(func() { k8s.ForceInCluster = old })
	s, calls := setupInProcessK8sStubWithResources(t, externalSecretsTestAPIResources(), func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
			var review authv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&review)
			review.APIVersion = authv1.SchemeGroupVersion.String()
			review.Kind = "SelfSubjectAccessReview"
			review.Status.Allowed = review.Spec.ResourceAttributes != nil && review.Spec.ResourceAttributes.Verb == "get"
			_ = json.NewEncoder(w).Encode(review)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403})
	})

	for _, kind := range []string{"ExternalSecret", "PushSecret"} {
		base := "/api/resource-actions/external-secrets.io/" + kind + "/sync"
		rec := doD4Request(t, s.router, http.MethodPost, base+"/access", syncTestTarget("db"), nil)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"access":"denied"}` {
			t.Fatalf("%s access = (%d, %s), want 200 denied", kind, rec.Code, rec.Body.String())
		}
		rec = doD4Request(t, s.router, http.MethodPost, base+"/preview", syncTestTarget("db"), nil)
		assertD4ErrorResponse(t, rec, http.StatusForbidden, pkgactions.ErrCodeForbidden, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
	}
	for _, c := range *calls {
		if c.Method == http.MethodPatch {
			t.Fatalf("denied caller dispatched PATCH: %+v", c)
		}
	}
}
