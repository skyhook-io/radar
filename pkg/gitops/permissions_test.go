package gitops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	ktesting "k8s.io/client-go/testing"
)

func TestGitOpsDenialPreservesExactOperation(t *testing.T) {
	app := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Application", "metadata": map[string]any{"name": "demo", "namespace": "argocd"}}}
	for _, verb := range []string{"get", "patch"} {
		t.Run(verb, func(t *testing.T) {
			client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), app)
			client.PrependReactor(verb, "applications", func(action ktesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "argoproj.io", Resource: "applications"}, "demo", fmt.Errorf(`User "alice" cannot %s resource "applications"`, verb))
			})
			_, err := SyncArgoApp(context.Background(), client, "argocd", "demo", ArgoSyncOptions{})
			var denied *PermissionDenied
			if !apierrors.IsForbidden(err) || !errors.As(err, &denied) || denied.Verb != verb || denied.Namespace != "argocd" || denied.Resource != "applications" {
				t.Fatalf("denial=%+v err=%v", denied, err)
			}
		})
	}
}

func TestArgoValidationPollDeniedIsPermissionDenied(t *testing.T) {
	app := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Application", "metadata": map[string]any{"name": "demo", "namespace": "argocd"}, "spec": map[string]any{"source": map[string]any{"repoURL": "https://example.com/repo.git"}}}}
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), app)
	gets := 0
	client.PrependReactor("get", "applications", func(ktesting.Action) (bool, runtime.Object, error) {
		gets++
		if gets == 1 {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "argoproj.io", Resource: "applications"}, "demo", errors.New(`User "alice" cannot get resource "applications": denied by webhook read-policy.example`))
	})
	_, err := ValidateArgoResource(context.Background(), client, "argocd", "demo", ArgoSyncResource{Kind: "Service", Name: "api"}, ArgoSyncOptions{})
	var denied *PermissionDenied
	if gets < 2 || !errors.As(err, &denied) || denied.Verb != "get" || denied.Resource != "applications" {
		t.Fatalf("gets=%d denial=%+v err=%v", gets, denied, err)
	}
}

func TestFluxSourceReadDeniedDoesNotPatch(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization", "metadata": map[string]any{"name": "demo", "namespace": "apps"}, "spec": map[string]any{"sourceRef": map[string]any{"kind": "GitRepository", "name": "repo", "namespace": "sources"}}}}
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), obj)
	client.PrependReactor("get", "gitrepositories", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "source.toolkit.fluxcd.io", Resource: "gitrepositories"}, "repo", errors.New(`User "alice" cannot get resource "gitrepositories"`))
	})
	_, err := SyncFluxWithSource(context.Background(), client, "kustomization", "apps", "demo")
	var denied *PermissionDenied
	if !errors.As(err, &denied) || denied.Verb != "get" || denied.Namespace != "sources" || denied.Resource != "gitrepositories" {
		t.Fatalf("denial=%+v err=%v", denied, err)
	}
	for _, action := range client.Actions() {
		if action.GetVerb() == "patch" {
			t.Fatalf("patch after denied source GET: %v", action)
		}
	}
}

func TestGitOpsForbiddenClassification(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "argoproj.io", Resource: "applications"}
	forbidden := func(message string) error {
		return apierrors.NewForbidden(gvr.GroupResource(), "demo", errors.New(message))
	}
	// Mirrors the apiserver: a ValidatingAdmissionPolicy denial is built with
	// admission.NewForbidden, then takes the validation's reason (Invalid
	// when unset) and that reason's code.
	policy := func(message string, reason metav1.StatusReason, code int32) error {
		err := apierrors.NewForbidden(gvr.GroupResource(), "demo", errors.New(message))
		err.ErrStatus.Reason, err.ErrStatus.Code = reason, code
		return err
	}
	webhookWithoutCode := &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: 400, Message: `admission webhook "policy.example.com" denied the request: owner label required`}}
	for _, tc := range []struct {
		name    string
		err     error
		want    string // "rbac", "admission" or "" for unclassified
		summary string
	}{
		{"policy default reason", policy(`ValidatingAdmissionPolicy 'freeze' with binding 'freeze-binding' denied request: Application demo is change-frozen`, metav1.StatusReasonInvalid, 422), "admission", "Request for Application argocd/demo rejected by ValidatingAdmissionPolicy freeze: Application demo is change-frozen"},
		{"policy forbidden reason", policy(`ValidatingAdmissionPolicy 'freeze' with binding 'freeze-binding' denied request: Application demo is change-frozen`, metav1.StatusReasonForbidden, 403), "admission", "Request for Application argocd/demo rejected by ValidatingAdmissionPolicy freeze: Application demo is change-frozen"},
		{"policy without binding", policy(`ValidatingAdmissionPolicy 'freeze' denied request: frozen`, metav1.StatusReasonInvalid, 422), "admission", "Request for Application argocd/demo rejected by ValidatingAdmissionPolicy freeze: frozen"},
		{"webhook", forbidden(`admission webhook "validation.gatekeeper.sh" denied the request: missing owner`), "admission", "Request for Application argocd/demo rejected by admission webhook validation.gatekeeper.sh: missing owner"},
		{"webhook without code", webhookWithoutCode, "admission", "Request for Application argocd/demo rejected by admission webhook policy.example.com: owner label required"},
		{"webhook without explanation", forbidden(`admission webhook "validation.gatekeeper.sh" denied the request without explanation`), "admission", "Request for Application argocd/demo rejected by admission webhook validation.gatekeeper.sh."},
		{"authorization webhook reason", forbidden(`User "alice" cannot patch resource "applications": denied by webhook policy.example`), "rbac", "Kubernetes denied permission to patch Argo CD Application demo in argocd."},
		{"authorization reason resembling admission", forbidden(`User "alice" cannot patch resource "applications": admission webhook "policy.example" denied the request: frozen`), "rbac", "Kubernetes denied permission to patch Argo CD Application demo in argocd."},
		{"unrecognized webhook text", forbidden(`denied by a webhook`), "", ""},
		{"mismatched verb", forbidden(`User "alice" cannot get resource "applications"`), "", ""},
		{"rbac", forbidden(`User "alice" cannot patch resource "applications" in API group "argoproj.io" in the namespace "argocd"`), "rbac", "Kubernetes denied permission to patch Argo CD Application demo in argocd."},
		{"radar impersonation refused", forbidden(`User "system:serviceaccount:radar:radar" cannot impersonate resource "users" in API group "" at the cluster scope`), "", ""},
		{"unrecognized forbidden", forbidden(`policy rejected this change`), "", ""},
		{"invalid without policy", apierrors.NewInvalid(schema.GroupKind{Group: "argoproj.io", Kind: "Application"}, "demo", nil), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ClassifyPermissionError(tc.err, "patch", gvr, "argocd", "demo")
			var denied *PermissionDenied
			var admission *AdmissionDenied
			got := ""
			switch {
			case errors.As(err, &denied):
				got = "rbac"
				if denied.Summary() != tc.summary {
					t.Errorf("summary=%q, want %q", denied.Summary(), tc.summary)
				}
			case errors.As(err, &admission):
				got = "admission"
				if tc.summary != "" && admission.Summary() != tc.summary {
					t.Errorf("summary=%q, want %q", admission.Summary(), tc.summary)
				}
			}
			if got != tc.want || apierrors.ReasonForError(err) != apierrors.ReasonForError(tc.err) {
				t.Fatalf("classified %q as %q (%T), want %q", tc.err, got, err, tc.want)
			}
		})
	}
}

func TestPermissionDeniedSummaryNamesTheObject(t *testing.T) {
	for _, tc := range []struct {
		denied PermissionDenied
		want   string
	}{
		{PermissionDenied{Verb: "get", Group: "argoproj.io", Resource: "applications", Kind: "Application", Namespace: "argocd", Name: "demo"}, "Kubernetes denied permission to read Argo CD Application demo in argocd."},
		{PermissionDenied{Verb: "patch", Group: "source.toolkit.fluxcd.io", Resource: "gitrepositories", Kind: "GitRepository", Namespace: "sources", Name: "repo"}, "Kubernetes denied permission to patch Flux GitRepository repo in sources."},
		{PermissionDenied{Verb: "patch", Group: "config.projectsveltos.io", Resource: "clusterprofiles", Kind: "ClusterProfile", Name: "platform"}, "Kubernetes denied permission to patch Sveltos ClusterProfile platform."},
		{PermissionDenied{Verb: "get", Group: "config.projectsveltos.io", Resource: "profiles", Kind: "Profile", Namespace: "fleet", Name: "app"}, "Kubernetes denied permission to read Sveltos Profile app in fleet."},
	} {
		if got := tc.denied.Summary(); got != tc.want {
			t.Errorf("Summary()=%q, want %q", got, tc.want)
		}
	}
}

func TestTerminateReportsPolicyDenialNotFinishedOperation(t *testing.T) {
	app := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Application", "metadata": map[string]any{"name": "demo", "namespace": "argocd"},
		"operation": map[string]any{"sync": map[string]any{}}, "status": map[string]any{"operationState": map[string]any{"phase": "Running"}}}}
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), app)
	client.PrependReactor("patch", "applications", func(ktesting.Action) (bool, runtime.Object, error) {
		err := apierrors.NewForbidden(schema.GroupResource{Group: "argoproj.io", Resource: "applications"}, "demo", errors.New(`ValidatingAdmissionPolicy 'freeze' with binding 'freeze' denied request: frozen`))
		err.ErrStatus.Reason, err.ErrStatus.Code = metav1.StatusReasonInvalid, 422
		return true, nil, err
	})
	_, err := TerminateArgoSync(context.Background(), client, "argocd", "demo")
	var admission *AdmissionDenied
	if !errors.As(err, &admission) || errors.Is(err, ErrNoOperationInProgress) {
		t.Fatalf("err=%v", err)
	}
}

func TestGitOpsArgoSyncPreservesAdmissionConflict(t *testing.T) {
	client := newFakeArgo(argoAppForTest("argocd", "demo", func(map[string]any) {}))
	patches := 0
	client.PrependReactor("patch", "applications", func(ktesting.Action) (bool, runtime.Object, error) {
		patches++
		return true, nil, &apierrors.StatusError{ErrStatus: metav1.Status{
			Code: 409, Reason: metav1.StatusReasonConflict,
			Message: `admission webhook "change-window.example" denied the request: sync is frozen`,
		}}
	})
	_, err := SyncArgoApp(t.Context(), client, "argocd", "demo", ArgoSyncOptions{})
	var admission *AdmissionDenied
	if !errors.As(err, &admission) || admission.Policy != "change-window.example" || patches != 1 {
		t.Fatalf("patches=%d, error=%v, want one patch and an admission refusal", patches, err)
	}
}

func TestFluxSyncChainPermissionDenials(t *testing.T) {
	for _, verb := range []string{"get", "patch"} {
		for _, target := range []struct{ kind, resource, namespace, name, group string }{
			{"HelmRelease", "helmreleases", "apps", "demo", "helm.toolkit.fluxcd.io"},
			{"HelmChart", "helmcharts", "charts", "shared", "source.toolkit.fluxcd.io"},
			{"HelmRepository", "helmrepositories", "charts", "repo", "source.toolkit.fluxcd.io"},
		} {
			t.Run(verb+"/"+target.kind, func(t *testing.T) {
				hr := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease", "metadata": map[string]any{"name": "demo", "namespace": "apps"}, "spec": map[string]any{"chartRef": map[string]any{"kind": "HelmChart", "name": "shared", "namespace": "charts"}}}}
				chart := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "HelmChart", "metadata": map[string]any{"name": "shared", "namespace": "charts"}, "spec": map[string]any{"sourceRef": map[string]any{"kind": "HelmRepository", "name": "repo"}}}}
				repo := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "HelmRepository", "metadata": map[string]any{"name": "repo", "namespace": "charts"}}}
				client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), hr, chart, repo)
				client.PrependReactor(verb, target.resource, func(ktesting.Action) (bool, runtime.Object, error) {
					return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: target.group, Resource: target.resource}, target.name, fmt.Errorf(`User "alice" cannot %s resource "%s"`, verb, target.resource))
				})
				_, err := SyncFluxWithSource(context.Background(), client, "helmrelease", "apps", "demo")
				var denied *PermissionDenied
				if !apierrors.IsForbidden(err) || !errors.As(err, &denied) || denied.Verb != verb || denied.Group != target.group || denied.Resource != target.resource || denied.Namespace != target.namespace || denied.Name != target.name || denied.Kind != target.kind {
					t.Fatalf("denial=%+v err=%v", denied, err)
				}
				var partial *PartialSyncError
				wantPartial := verb == "patch" && target.kind != "HelmRepository"
				if errors.As(err, &partial) != wantPartial {
					t.Fatalf("partial requests missing or unexpected: %v", err)
				}
				if wantPartial {
					want := []SourceRef{{Kind: "HelmRepository", Namespace: "charts", Name: "repo"}}
					if target.kind == "HelmRelease" {
						want = append(want, SourceRef{Kind: "HelmChart", Namespace: "charts", Name: "shared"})
					}
					if !slices.Equal(partial.Requested, want) || !strings.Contains(err.Error(), partial.Note()) {
						t.Fatalf("requested=%+v want=%+v err=%v", partial.Requested, want, err)
					}
				}
				if verb == "get" {
					for _, action := range client.Actions() {
						if action.GetVerb() == "patch" {
							t.Fatalf("patch after denied preflight: %v", action)
						}
					}
				}
			})
		}
	}
}

func TestFluxSyncPartialSourceFailure(t *testing.T) {
	for _, failure := range []error{
		apierrors.NewNotFound(schema.GroupResource{Group: "source.toolkit.fluxcd.io", Resource: "helmcharts"}, "shared"),
		apierrors.NewForbidden(schema.GroupResource{Group: "source.toolkit.fluxcd.io", Resource: "helmcharts"}, "shared", errors.New(`admission webhook "freeze" denied the request: frozen`)),
		context.DeadlineExceeded,
	} {
		t.Run(failure.Error(), func(t *testing.T) {
			hr := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease", "metadata": map[string]any{"name": "demo", "namespace": "apps"}, "spec": map[string]any{"chartRef": map[string]any{"kind": "HelmChart", "name": "shared", "namespace": "charts"}}}}
			chart := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "HelmChart", "metadata": map[string]any{"name": "shared", "namespace": "charts"}, "spec": map[string]any{"sourceRef": map[string]any{"kind": "HelmRepository", "name": "repo"}}}}
			repo := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "HelmRepository", "metadata": map[string]any{"name": "repo", "namespace": "charts"}}}
			client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), hr, chart, repo)
			client.PrependReactor("patch", "helmcharts", func(ktesting.Action) (bool, runtime.Object, error) { return true, nil, failure })
			_, err := SyncFluxWithSource(context.Background(), client, "helmrelease", "apps", "demo")
			var partial *PartialSyncError
			if !errors.Is(err, failure) || !errors.As(err, &partial) {
				t.Fatalf("lost partial effect or leaf error: %v", err)
			}
			if want := []SourceRef{{Kind: "HelmRepository", Namespace: "charts", Name: "repo"}}; !slices.Equal(partial.Requested, want) {
				t.Fatalf("requested=%+v, want %+v", partial.Requested, want)
			}
			if partial.Note() != "Reconcile already requested for HelmRepository charts/repo." {
				t.Fatal(partial.Note())
			}
			updated, getErr := client.Resource(schema.GroupVersionResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "helmrepositories"}).Namespace("charts").Get(context.Background(), "repo", metav1.GetOptions{})
			if getErr != nil || updated.GetAnnotations()["reconcile.fluxcd.io/requestedAt"] == "" {
				t.Fatalf("repository request was not written: %v %v", updated, getErr)
			}
			for _, action := range client.Actions() {
				if action.GetVerb() == "patch" && action.GetResource().Resource == "helmreleases" {
					t.Fatal("consumer patched after source failure")
				}
			}
		})
	}
}
