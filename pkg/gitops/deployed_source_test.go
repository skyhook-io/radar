package gitops

import (
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/resourceid"
)

func TestSelectDeployedManager(t *testing.T) {
	argoLead := resourceid.NewRef("argoproj.io", "Application", "argocd", "api-prod")
	argoNoNS := resourceid.NewRef("argoproj.io", "Application", "", "api-prod")
	fluxLead := resourceid.NewRef("kustomize.toolkit.fluxcd.io", "Kustomization", "flux-system", "apps")
	helmLead := resourceid.NewRef("", "HelmRelease", "prod", "api")

	tests := []struct {
		name       string
		state      string
		lead       *resourceid.Ref
		claims     []ManagerClaimSummary
		wantRef    resourceid.Ref
		wantReason string
	}{
		{name: "none", state: "none", wantReason: DeploymentUnknownNoManager},
		{name: "shared", state: "shared", lead: &argoLead, wantReason: DeploymentUnknownManagerAmbiguous},
		{name: "disagree", state: "disagree", wantReason: DeploymentUnknownManagerAmbiguous},
		{name: "unknown", state: "unknown", wantReason: DeploymentUnknownManagerAmbiguous},
		{name: "empty state", state: "", wantReason: DeploymentUnknownManagerAmbiguous},
		{name: "agree", state: "agree", lead: &argoLead, wantRef: argoLead},
		{name: "listed", state: "listed", lead: &fluxLead, wantRef: fluxLead},
		{
			name:    "claimed by tracking-id unreadable",
			state:   "claimed",
			lead:    &argoLead,
			claims:  []ManagerClaimSummary{{Source: ClaimArgoTrackingID, Check: "unreadable"}},
			wantRef: argoLead,
		},
		{
			name:    "claimed by tracking-id unchecked",
			state:   "claimed",
			lead:    &argoLead,
			claims:  []ManagerClaimSummary{{Source: ClaimArgoTrackingID, Check: "unchecked"}},
			wantRef: argoLead,
		},
		{
			name:       "claimed by tracking-id omitted is ambiguous",
			state:      "claimed",
			lead:       &argoLead,
			claims:     []ManagerClaimSummary{{Source: ClaimArgoTrackingID, Check: "omitted"}},
			wantReason: DeploymentUnknownManagerAmbiguous,
		},
		{
			name:       "claimed by tracking-id remote is ambiguous",
			state:      "claimed",
			lead:       &argoLead,
			claims:     []ManagerClaimSummary{{Source: ClaimArgoTrackingID, Check: "remote"}},
			wantReason: DeploymentUnknownManagerAmbiguous,
		},
		{
			name:       "claimed by tracking-id unresolved is ambiguous",
			state:      "claimed",
			lead:       &argoLead,
			claims:     []ManagerClaimSummary{{Source: ClaimArgoTrackingID, Check: "unresolved"}},
			wantReason: DeploymentUnknownManagerAmbiguous,
		},
		{
			name:       "claimed by tracking-id missing is no_manager",
			state:      "claimed",
			lead:       &argoLead,
			claims:     []ManagerClaimSummary{{Source: ClaimArgoTrackingID, Check: "missing"}},
			wantReason: DeploymentUnknownNoManager,
		},
		{
			name:       "claimed by tracking-id without namespace",
			state:      "claimed",
			lead:       &argoNoNS,
			claims:     []ManagerClaimSummary{{Source: ClaimArgoTrackingID, Check: "unresolved"}},
			wantReason: DeploymentUnknownManagerAmbiguous,
		},
		{
			name:       "claimed by instance label only",
			state:      "claimed",
			lead:       &argoLead,
			claims:     []ManagerClaimSummary{{Source: ClaimArgoInstanceLabel, Check: "omitted"}},
			wantReason: DeploymentUnknownManagerAmbiguous,
		},
		{
			name:       "claimed with withheld argo tracking-id",
			state:      "claimed",
			lead:       &argoLead,
			claims:     []ManagerClaimSummary{{Source: ClaimArgoTrackingID, Check: "withheld"}},
			wantReason: DeploymentUnknownManagerUnreadable,
		},
		{
			name:       "claimed with withheld flux label",
			state:      "claimed",
			lead:       &fluxLead,
			claims:     []ManagerClaimSummary{{Source: ClaimFluxKustomization, Check: "withheld"}},
			wantReason: DeploymentUnknownManagerUnreadable,
		},
		{
			name:       "copied tracking-id ignored",
			state:      "claimed",
			lead:       &argoLead,
			claims:     []ManagerClaimSummary{{Source: ClaimArgoTrackingID, Check: "withheld", Copied: true}},
			wantReason: DeploymentUnknownManagerAmbiguous,
		},
		{
			name:       "native helm lead unsupported",
			state:      "claimed",
			lead:       &helmLead,
			claims:     []ManagerClaimSummary{{Source: ClaimHelmRelease, Check: "not-recording"}},
			wantReason: DeploymentUnknownManagerUnsupported,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotRef, gotUnknown := SelectDeployedManager(tc.state, tc.lead, tc.claims)
			if tc.wantReason != "" {
				if gotUnknown == nil || gotUnknown.Reason != tc.wantReason {
					t.Fatalf("SelectDeployedManager = (%+v, %+v), want unknown reason %q", gotRef, gotUnknown, tc.wantReason)
				}
				return
			}
			if gotUnknown != nil || gotRef != tc.wantRef {
				t.Fatalf("SelectDeployedManager = (%+v, %+v), want (%+v, nil)", gotRef, gotUnknown, tc.wantRef)
			}
		})
	}
}

func TestResolveDeployedSource_ArgoSingleSource(t *testing.T) {
	app := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"namespace": "argocd", "name": "api-prod"},
			"spec": map[string]any{
				// Mutated spec.source must NEVER be paired with status.sync.revision.
				"source": map[string]any{
					"repoURL":        "https://github.com/acme/wrong-repo",
					"path":           "wrong/path",
					"targetRevision": "next",
				},
			},
			"status": map[string]any{
				"sync": map[string]any{
					"status":   "Synced",
					"revision": "1111111111111111111111111111111111111111",
					"comparedTo": map[string]any{
						"source": map[string]any{
							"repoURL":        "https://user:secret@github.com/acme/gitops.git?token=abc#frag",
							"path":           "apps/api/prod",
							"targetRevision": "main",
						},
					},
				},
				"operationState": map[string]any{
					"phase":      "Succeeded",
					"finishedAt": "2026-11-28T10:00:00Z",
					"syncResult": map[string]any{
						"revision": "1111111111111111111111111111111111111111",
					},
				},
				"history": []any{
					map[string]any{
						"id":         int64(1),
						"revision":   "1111111111111111111111111111111111111111",
						"deployedAt": "2026-11-28T09:00:00Z",
						"source": map[string]any{
							"repoURL":        "https://user:secret@github.com/acme/gitops.git?token=abc#frag",
							"path":           "apps/api/prod",
							"targetRevision": "main",
						},
					},
				},
			},
		},
	}

	got, unknown := ResolveDeployedSource(app, nil)
	if unknown != nil || got == nil {
		t.Fatalf("ResolveDeployedSource = (%+v, %+v), want deployment", got, unknown)
	}
	want := &Deployment{
		Scope:      DeploymentScopeManager,
		Manager:    resourceid.NewRef("argoproj.io", "Application", "argocd", "api-prod"),
		Tool:       DeploymentToolArgoCD,
		SyncStatus: "Synced",
		Sources: []DeploymentSource{{
			RepoURL:        "https://github.com/acme/gitops.git",
			Path:           "apps/api/prod",
			Revision:       "1111111111111111111111111111111111111111",
			TargetRevision: "main",
		}},
		SyncedAt: "2026-11-28T09:00:00Z",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestResolveDeployedSource_ArgoSyncedAtFallsBackToHistory(t *testing.T) {
	app := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"namespace": "argocd", "name": "api-prod"},
			"status": map[string]any{
				"sync": map[string]any{
					"revision": "aaaaaaa111111111111111111111111111111111",
					"comparedTo": map[string]any{
						"source": map[string]any{
							"repoURL": "git@github.com:acme/gitops.git",
							"path":    "deploy",
						},
					},
				},
				"operationState": map[string]any{
					"phase":      "Failed",
					"finishedAt": "2026-11-28T12:00:00Z",
					"syncResult": map[string]any{
						"revision": "aaaaaaa111111111111111111111111111111111",
					},
				},
				"history": []any{
					map[string]any{"id": int64(1), "revision": "aaaaaaa111111111111111111111111111111111", "deployedAt": "2026-11-28T08:00:00Z"},
					map[string]any{"id": int64(2), "revision": "bbbbbbb222222222222222222222222222222222", "deployedAt": "2026-11-28T09:00:00Z"},
					map[string]any{"id": int64(3), "revision": "aaaaaaa111111111111111111111111111111111", "deployedAt": "2026-11-28T11:30:00Z"},
				},
			},
		},
	}

	got, unknown := ResolveDeployedSource(app, nil)
	if unknown != nil || got == nil {
		t.Fatalf("got (%+v, %+v)", got, unknown)
	}
	if got.SyncedAt != "2026-11-28T11:30:00Z" {
		t.Fatalf("SyncedAt = %q, want newest matching history entry 2026-11-28T11:30:00Z", got.SyncedAt)
	}
	if len(got.Sources) != 1 || got.Sources[0].RepoURL != "https://github.com/acme/gitops" {
		t.Fatalf("Sources = %+v, want normalized SCP repoURL", got.Sources)
	}

	// Dry-run succeeded operation must not count as syncedAt when no history matches.
	_ = unstructured.SetNestedField(app.Object, "Succeeded", "status", "operationState", "phase")
	_ = unstructured.SetNestedField(app.Object, true, "status", "operationState", "operation", "sync", "dryRun")
	unstructured.RemoveNestedField(app.Object, "status", "history")
	got, _ = ResolveDeployedSource(app, nil)
	if got.SyncedAt != "" {
		t.Fatalf("dryRun SyncedAt = %q, want empty", got.SyncedAt)
	}
}

func TestResolveDeployedSource_ArgoMultiSource(t *testing.T) {
	app := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "argoproj.io/v1alpha1",
			"kind":       "Application",
			"metadata":   map[string]any{"namespace": "argocd", "name": "payments"},
			"status": map[string]any{
				"sync": map[string]any{
					"revisions": []any{"2.4.1", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"},
					"comparedTo": map[string]any{
						"sources": []any{
							map[string]any{
								"repoURL":        "https://charts.example.com",
								"chart":          "payments",
								"targetRevision": "2.4.*",
							},
							map[string]any{
								"repoURL":        "https://github.com/acme/values.git",
								"path":           "prod/payments",
								"targetRevision": "main",
							},
						},
					},
				},
				"operationState": map[string]any{
					"phase":      "Succeeded",
					"finishedAt": "2026-11-28T15:00:00Z",
					"syncResult": map[string]any{
						"revisions": []any{"2.4.1", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"},
					},
				},
			},
		},
	}

	got, unknown := ResolveDeployedSource(app, nil)
	if unknown != nil || got == nil {
		t.Fatalf("got (%+v, %+v)", got, unknown)
	}
	wantSources := []DeploymentSource{
		{
			RepoURL:        "https://charts.example.com",
			Chart:          "payments",
			Revision:       "2.4.1",
			TargetRevision: "2.4.*",
		},
		{
			RepoURL:        "https://github.com/acme/values.git",
			Path:           "prod/payments",
			Revision:       "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
			TargetRevision: "main",
		},
	}
	if !reflect.DeepEqual(got.Sources, wantSources) {
		t.Fatalf("Sources = %+v\nwant %+v", got.Sources, wantSources)
	}
	if got.SyncedAt != "2026-11-28T15:00:00Z" {
		t.Fatalf("SyncedAt = %q", got.SyncedAt)
	}
}

func TestResolveDeployedSource_FluxKustomization(t *testing.T) {
	ks := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
			"kind":       "Kustomization",
			"metadata":   map[string]any{"namespace": "flux-system", "name": "apps"},
			"spec": map[string]any{
				"path": "./clusters/prod/apps",
				"sourceRef": map[string]any{
					"kind": "GitRepository",
					"name": "fleet-infra",
				},
			},
			"status": map[string]any{
				"lastAppliedRevision": "main@sha1:0123456789abcdef0123456789abcdef01234567",
				"history": []any{
					map[string]any{
						"lastReconciled":       "2026-11-28T14:00:00Z",
						"lastReconciledStatus": "ReconciliationSucceeded",
						"metadata":             map[string]any{"revision": "main@sha1:0123456789abcdef0123456789abcdef01234567"},
					},
				},
			},
		},
	}
	gitRepo := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "source.toolkit.fluxcd.io/v1",
			"kind":       "GitRepository",
			"metadata":   map[string]any{"namespace": "flux-system", "name": "fleet-infra"},
			"spec": map[string]any{
				"url": "https://token:secret@github.com/acme/fleet-infra.git?foo=bar",
				"ref": map[string]any{"branch": "main"},
			},
		},
	}

	lookup := func(ref resourceid.Ref) (*unstructured.Unstructured, bool) {
		if ref == resourceid.NewRef("source.toolkit.fluxcd.io", "GitRepository", "flux-system", "fleet-infra") {
			return gitRepo, true
		}
		return nil, false
	}

	got, unknown := ResolveDeployedSource(ks, lookup)
	if unknown != nil || got == nil {
		t.Fatalf("got (%+v, %+v)", got, unknown)
	}
	want := &Deployment{
		Scope:   DeploymentScopeManager,
		Manager: resourceid.NewRef("kustomize.toolkit.fluxcd.io", "Kustomization", "flux-system", "apps"),
		Tool:    DeploymentToolFlux,
		Sources: []DeploymentSource{{
			RepoURL:        "https://github.com/acme/fleet-infra.git",
			Path:           "./clusters/prod/apps",
			Ref:            "main",
			Revision:       "0123456789abcdef0123456789abcdef01234567",
			TargetRevision: "main",
		}},
		SyncedAt: "2026-11-28T14:00:00Z",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}

	// Cross-namespace source that caller cannot read: URL is omitted, revision kept.
	_ = unstructured.SetNestedField(ks.Object, "restricted", "spec", "sourceRef", "namespace")
	gotNoURL, unknown := ResolveDeployedSource(ks, func(resourceid.Ref) (*unstructured.Unstructured, bool) { return nil, false })
	if unknown != nil || gotNoURL == nil || len(gotNoURL.Sources) != 1 {
		t.Fatalf("cross-ns denied got (%+v, %+v)", gotNoURL, unknown)
	}
	if gotNoURL.Sources[0].RepoURL != "" || gotNoURL.Sources[0].Revision != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("cross-ns denied source = %+v, want empty RepoURL and kept Revision", gotNoURL.Sources[0])
	}
}

func TestResolveDeployedSource_FluxHelmRelease(t *testing.T) {
	hr := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "helm.toolkit.fluxcd.io/v2",
			"kind":       "HelmRelease",
			"metadata":   map[string]any{"namespace": "apps", "name": "api"},
			"spec": map[string]any{
				"chart": map[string]any{
					"spec": map[string]any{
						"chart":   "api-chart",
						"version": "1.x",
						"sourceRef": map[string]any{
							"kind":      "HelmRepository",
							"name":      "internal-charts",
							"namespace": "flux-system",
						},
					},
				},
			},
			"status": map[string]any{
				"history": []any{
					map[string]any{
						"version":      int64(4),
						"chartName":    "api-chart",
						"chartVersion": "1.9.0",
						"status":       "failed",
						"lastDeployed": "2026-11-28T16:00:00Z",
					},
					map[string]any{
						"version":      int64(3),
						"chartName":    "api-chart",
						"chartVersion": "1.8.2",
						"status":       "deployed",
						"lastDeployed": "2026-11-28T13:00:00Z",
					},
				},
			},
		},
	}
	helmRepo := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "source.toolkit.fluxcd.io/v1",
			"kind":       "HelmRepository",
			"metadata":   map[string]any{"namespace": "flux-system", "name": "internal-charts"},
			"spec": map[string]any{
				"url": "oci://registry.example.com/charts?secret=no",
			},
		},
	}

	got, unknown := ResolveDeployedSource(hr, func(ref resourceid.Ref) (*unstructured.Unstructured, bool) {
		if ref == resourceid.NewRef("source.toolkit.fluxcd.io", "HelmRepository", "flux-system", "internal-charts") {
			return helmRepo, true
		}
		return nil, false
	})
	if unknown != nil || got == nil {
		t.Fatalf("got (%+v, %+v)", got, unknown)
	}
	want := &Deployment{
		Scope:   DeploymentScopeManager,
		Manager: resourceid.NewRef("helm.toolkit.fluxcd.io", "HelmRelease", "apps", "api"),
		Tool:    DeploymentToolFlux,
		Sources: []DeploymentSource{{
			RepoURL:        "oci://registry.example.com/charts",
			Chart:          "api-chart",
			Revision:       "1.8.2",
			TargetRevision: "1.x",
		}},
		SyncedAt: "2026-11-28T13:00:00Z",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestResolveDeployedSource_UnsupportedAndNil(t *testing.T) {
	if _, unknown := ResolveDeployedSource(nil, nil); unknown == nil || unknown.Reason != DeploymentUnknownManagerUnreadable {
		t.Fatalf("nil manager unknown = %+v, want manager_unreadable", unknown)
	}
	other := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.io/v1",
		"kind":       "CustomManager",
		"metadata":   map[string]any{"namespace": "default", "name": "m"},
	}}
	if _, unknown := ResolveDeployedSource(other, nil); unknown == nil || unknown.Reason != DeploymentUnknownManagerUnsupported {
		t.Fatalf("unsupported manager unknown = %+v, want manager_unsupported", unknown)
	}
}

func TestResolveDeployedSource_ArgoOutOfSyncAndSourceChange(t *testing.T) {
	t.Run("OutOfSync reports deployed history revision and latestRevision from status.sync", func(t *testing.T) {
		app := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"namespace": "argocd", "name": "api-prod"},
				"status": map[string]any{
					"sync": map[string]any{
						"status":   "OutOfSync",
						"revision": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
						"comparedTo": map[string]any{
							"source": map[string]any{
								"repoURL":        "https://github.com/acme/gitops.git",
								"path":           "apps/api/prod",
								"targetRevision": "main",
							},
						},
					},
					"history": []any{
						map[string]any{
							"id":         int64(1),
							"revision":   "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
							"deployedAt": "2026-11-28T10:00:00Z",
							"source": map[string]any{
								"repoURL":        "https://github.com/acme/gitops.git",
								"path":           "apps/api/prod",
								"targetRevision": "main",
							},
						},
					},
				},
			},
		}

		got, unknown := ResolveDeployedSource(app, nil)
		if unknown != nil || got == nil {
			t.Fatalf("got (%+v, %+v)", got, unknown)
		}
		want := &Deployment{
			Scope:      DeploymentScopeManager,
			Manager:    resourceid.NewRef("argoproj.io", "Application", "argocd", "api-prod"),
			Tool:       DeploymentToolArgoCD,
			SyncStatus: "OutOfSync",
			Sources: []DeploymentSource{{
				RepoURL:        "https://github.com/acme/gitops.git",
				Path:           "apps/api/prod",
				Revision:       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				TargetRevision: "main",
			}},
			SyncedAt:       "2026-11-28T10:00:00Z",
			LatestRevision: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v\nwant %+v", got, want)
		}
	})

	t.Run("source path change at same revision keeps deployed path and syncedAt", func(t *testing.T) {
		app := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"namespace": "argocd", "name": "api-prod"},
				"status": map[string]any{
					"sync": map[string]any{
						"status":   "OutOfSync",
						"revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
						"comparedTo": map[string]any{
							"source": map[string]any{
								"repoURL":        "https://github.com/acme/gitops.git",
								"path":           "apps/prod",
								"targetRevision": "main",
							},
						},
					},
					"history": []any{
						map[string]any{
							"id":         int64(1),
							"revision":   "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
							"deployedAt": "2026-11-28T10:00:00Z",
							"source": map[string]any{
								"repoURL":        "https://github.com/acme/gitops.git",
								"path":           "apps/staging",
								"targetRevision": "main",
							},
						},
					},
				},
			},
		}

		got, unknown := ResolveDeployedSource(app, nil)
		if unknown != nil || got == nil {
			t.Fatalf("got (%+v, %+v)", got, unknown)
		}
		if got.SyncStatus != "OutOfSync" || got.LatestRevision != "" || got.SyncedAt != "2026-11-28T10:00:00Z" {
			t.Fatalf("unexpected deployment metadata = %+v", got)
		}
		if len(got.Sources) != 1 || got.Sources[0].Path != "apps/staging" || got.Sources[0].Revision != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
			t.Fatalf("Sources = %+v, want deployed path apps/staging", got.Sources)
		}
	})

	t.Run("multi-source OutOfSync reports deployed history sources and latestRevision", func(t *testing.T) {
		app := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"namespace": "argocd", "name": "payments"},
				"status": map[string]any{
					"sync": map[string]any{
						"status":    "OutOfSync",
						"revisions": []any{"2.5.0", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
						"comparedTo": map[string]any{
							"sources": []any{
								map[string]any{"repoURL": "https://charts.example.com", "chart": "payments", "targetRevision": "2.x"},
								map[string]any{"repoURL": "https://github.com/acme/values.git", "path": "prod-v2", "targetRevision": "main"},
							},
						},
					},
					"history": []any{
						map[string]any{
							"id":         int64(4),
							"revisions":  []any{"2.4.1", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
							"deployedAt": "2026-11-28T12:00:00Z",
							"sources": []any{
								map[string]any{"repoURL": "https://charts.example.com", "chart": "payments", "targetRevision": "2.4.*"},
								map[string]any{"repoURL": "https://github.com/acme/values.git", "path": "prod", "targetRevision": "main"},
							},
						},
					},
				},
			},
		}

		got, unknown := ResolveDeployedSource(app, nil)
		if unknown != nil || got == nil {
			t.Fatalf("got (%+v, %+v)", got, unknown)
		}
		if got.SyncStatus != "OutOfSync" || got.SyncedAt != "2026-11-28T12:00:00Z" ||
			got.LatestRevision != "2.5.0, bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
			t.Fatalf("unexpected multi-source OutOfSync deployment = %+v", got)
		}
		wantSources := []DeploymentSource{
			{RepoURL: "https://charts.example.com", Chart: "payments", Revision: "2.4.1", TargetRevision: "2.4.*"},
			{RepoURL: "https://github.com/acme/values.git", Path: "prod", Revision: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", TargetRevision: "main"},
		}
		if !reflect.DeepEqual(got.Sources, wantSources) {
			t.Fatalf("Sources = %+v\nwant %+v", got.Sources, wantSources)
		}
	})
}

func TestResolveDeployedSource_FluxUnappliedAndSyncStatus(t *testing.T) {
	t.Run("Flux Kustomization with no lastAppliedRevision emits empty sources and syncStatus", func(t *testing.T) {
		ks := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
				"kind":       "Kustomization",
				"metadata":   map[string]any{"namespace": "flux-system", "name": "pending", "generation": int64(1)},
				"spec": map[string]any{
					"path":      "./clusters/prod",
					"sourceRef": map[string]any{"kind": "GitRepository", "name": "fleet"},
				},
				"status": map[string]any{
					"conditions": []any{
						map[string]any{"type": "Ready", "status": "False", "reason": "ArtifactFailed", "observedGeneration": int64(1)},
					},
				},
			},
		}
		got, unknown := ResolveDeployedSource(ks, nil)
		if unknown != nil || got == nil {
			t.Fatalf("got (%+v, %+v)", got, unknown)
		}
		if got.Sources == nil || len(got.Sources) != 0 {
			t.Fatalf("Sources = %#v, want empty non-nil slice", got.Sources)
		}
		if got.SyncStatus != "OutOfSync" || got.SyncedAt != "" {
			t.Fatalf("SyncStatus=%q SyncedAt=%q, want OutOfSync and empty", got.SyncStatus, got.SyncedAt)
		}
	})

	t.Run("Flux HelmRelease with no deployed history emits empty sources and syncStatus", func(t *testing.T) {
		hr := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "helm.toolkit.fluxcd.io/v2",
				"kind":       "HelmRelease",
				"metadata":   map[string]any{"namespace": "apps", "name": "new-app", "generation": int64(1)},
				"spec": map[string]any{
					"chart": map[string]any{
						"spec": map[string]any{"chart": "new-app", "version": "1.0.0"},
					},
				},
				"status": map[string]any{
					"conditions": []any{
						map[string]any{"type": "Reconciling", "status": "True", "reason": "Progressing"},
					},
				},
			},
		}
		got, unknown := ResolveDeployedSource(hr, nil)
		if unknown != nil || got == nil {
			t.Fatalf("got (%+v, %+v)", got, unknown)
		}
		if got.Sources == nil || len(got.Sources) != 0 {
			t.Fatalf("Sources = %#v, want empty non-nil slice", got.Sources)
		}
		if got.SyncStatus != "Reconciling" || got.SyncedAt != "" {
			t.Fatalf("SyncStatus=%q SyncedAt=%q, want Reconciling and empty", got.SyncStatus, got.SyncedAt)
		}
	})
}

func TestRedactDeploymentURL(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "scp with user:pass strips credentials and keeps ssh display for non-public host",
			raw:  "user:s3cr3t@git.internal:org/repo.git",
			want: "ssh://git.internal/org/repo",
		},
		{
			name: "scp with user:pass on github strips credentials and normalizes to https",
			raw:  "user:s3cr3t@github.com:org/repo.git?token=topsecret#frag",
			want: "https://github.com/org/repo",
		},
		{
			name: "scheme url strips token in query and userinfo",
			raw:  "https://tok:s3cr3t@git.internal/org/repo.git?token=abc&sig=xyz#frag",
			want: "https://git.internal/org/repo.git",
		},
		{
			name: "ip bucket endpoint preserved cleanly",
			raw:  "10.0.0.1:9000/my-bucket",
			want: "10.0.0.1:9000/my-bucket",
		},
		{
			name: "ip bucket endpoint drops query token and fragment",
			raw:  "10.0.0.1:9000/my-bucket?token=s3cr3t#frag",
			want: "10.0.0.1:9000/my-bucket",
		},
		{
			name: "unparseable schemeless string with at-sign fails closed to empty",
			raw:  "user:s3cr3t@not-a-valid-scp",
			want: "",
		},
		{
			name: "unparseable scheme url fails closed to empty",
			raw:  "https://user:s3cr3t@host:notaport/path",
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := redactDeploymentURL(tc.raw)
			if got != tc.want {
				t.Fatalf("redactDeploymentURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
			if got != "" && (got == "<redacted>" || (tc.raw != "" && got != tc.want)) {
				t.Fatalf("unexpected redaction output %q", got)
			}
		})
	}
}
