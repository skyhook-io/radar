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
	profile := resourceid.NewRef("config.projectsveltos.io", "ClusterProfile", "", "base")
	helmLead := resourceid.NewRef("", "HelmRelease", "prod", "api")

	tests := []struct {
		name       string
		state      string
		lead       *resourceid.Ref
		claims     []ManagerClaimSummary
		wantRef    resourceid.Ref
		wantReason string
		wantTool   string
	}{
		{name: "Sveltos profile", state: "claimed", lead: &profile, wantReason: DeploymentUnknownManagerUnsupported, wantTool: "sveltos"},
		{name: "none", state: "none", wantReason: DeploymentUnknownNoManager},
		{name: "shared", state: "shared", lead: &argoLead, wantReason: DeploymentUnknownManagerAmbiguous},
		{name: "disagree", state: "disagree", wantReason: DeploymentUnknownManagerAmbiguous},
		{name: "unknown", state: "unknown", wantReason: DeploymentUnknownManagerUnknown},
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
			wantTool:   "helm",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotRef, gotUnknown := SelectDeployedManager(tc.state, tc.lead, tc.claims)
			if tc.wantReason != "" {
				if gotUnknown == nil || gotUnknown.Reason != tc.wantReason || gotUnknown.Tool != tc.wantTool {
					t.Fatalf("SelectDeployedManager = (%+v, %+v), want unknown {Reason:%q Tool:%q}", gotRef, gotUnknown, tc.wantReason, tc.wantTool)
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
							"path":    "deploy-new",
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
					map[string]any{"id": int64(1), "revision": "aaaaaaa111111111111111111111111111111111", "deployedAt": "2026-11-28T08:00:00Z", "source": map[string]any{"repoURL": "git@github.com:acme/gitops.git", "path": "deploy"}},
					map[string]any{"id": int64(2), "revision": "bbbbbbb222222222222222222222222222222222", "deployedAt": "2026-11-28T09:00:00Z", "source": map[string]any{"repoURL": "git@github.com:acme/gitops.git", "path": "deploy"}},
					map[string]any{"id": int64(3), "revision": "aaaaaaa111111111111111111111111111111111", "deployedAt": "2026-11-28T11:30:00Z", "source": map[string]any{"repoURL": "git@github.com:acme/gitops.git", "path": "deploy"}},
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
	if len(got.Sources) != 1 || got.Sources[0].RepoURL != "https://github.com/acme/gitops" || got.Sources[0].Path != "deploy" {
		t.Fatalf("Sources = %+v, want normalized SCP repoURL and deployed path", got.Sources)
	}

	// Dry-run succeeded operation must not count as syncedAt when no history matches.
	_ = unstructured.SetNestedField(app.Object, "Succeeded", "status", "operationState", "phase")
	_ = unstructured.SetNestedField(app.Object, true, "status", "operationState", "operation", "sync", "dryRun")
	unstructured.RemoveNestedField(app.Object, "status", "history")
	got, _ = ResolveDeployedSource(app, nil)
	if got.SyncedAt != "" || len(got.Sources) != 0 {
		t.Fatalf("dryRun got SyncedAt=%q Sources=%+v, want empty", got.SyncedAt, got.Sources)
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
				},
				"operationState": map[string]any{
					"phase":      "Succeeded",
					"finishedAt": "2026-11-28T15:00:00Z",
					"syncResult": map[string]any{
						"revisions": []any{"2.4.1", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"},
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

func TestResolveDeployedSource_ArgoSelectiveSyncComparisonAndRefAliases(t *testing.T) {
	t.Run("selective sync operationState without history is not promoted to deployment", func(t *testing.T) {
		app := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"namespace": "argocd", "name": "selective"},
				"status": map[string]any{
					"sync": map[string]any{
						"status":   "OutOfSync",
						"revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					},
					"operationState": map[string]any{
						"phase":      "Succeeded",
						"finishedAt": "2026-11-28T15:00:00Z",
						"operation": map[string]any{
							"sync": map[string]any{
								"resources": []any{
									map[string]any{"group": "", "kind": "ConfigMap", "name": "cm-1"},
								},
							},
						},
						"syncResult": map[string]any{
							"revision": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
							"source": map[string]any{
								"repoURL": "https://github.com/acme/gitops.git",
								"path":    "apps/api",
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
		if len(got.Sources) != 0 || got.SyncedAt != "" {
			t.Fatalf("selective sync must not become deployment: Sources=%+v SyncedAt=%q", got.Sources, got.SyncedAt)
		}
		if got.SyncStatus != "OutOfSync" {
			t.Fatalf("comparison fields: SyncStatus=%q", got.SyncStatus)
		}
	})

	t.Run("no history with Synced comparison stays in syncStatus only", func(t *testing.T) {
		app := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"namespace": "argocd", "name": "preexisting"},
				"status": map[string]any{
					"sync": map[string]any{
						"status":   "Synced",
						"revision": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
						"comparedTo": map[string]any{
							"source": map[string]any{
								"repoURL":        "https://github.com/acme/gitops.git",
								"path":           "apps/preexisting",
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
		if got.Sources == nil || len(got.Sources) != 0 || got.SyncedAt != "" {
			t.Fatalf("comparison must not become deployed source: Sources=%#v SyncedAt=%q", got.Sources, got.SyncedAt)
		}
		if got.SyncStatus != "Synced" {
			t.Fatalf("SyncStatus=%q", got.SyncStatus)
		}
	})

	t.Run("revision-only history does not attach changed chart path from comparedTo when version matches", func(t *testing.T) {
		app := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"namespace": "argocd", "name": "chart-app"},
				"status": map[string]any{
					"sync": map[string]any{
						"status":   "Synced",
						"revision": "1.2.3",
						"comparedTo": map[string]any{
							"source": map[string]any{
								"repoURL":        "https://github.com/acme/new-charts.git",
								"path":           "charts/v2",
								"targetRevision": "1.2.3",
							},
						},
					},
					"history": []any{
						map[string]any{
							"id":         int64(1),
							"revision":   "1.2.3",
							"deployedAt": "2026-11-28T10:00:00Z",
						},
					},
				},
			},
		}
		got, unknown := ResolveDeployedSource(app, nil)
		if unknown != nil || got == nil {
			t.Fatalf("got (%+v, %+v)", got, unknown)
		}
		want := []DeploymentSource{{Revision: "1.2.3"}}
		if !reflect.DeepEqual(got.Sources, want) {
			t.Fatalf("Sources = %+v, want %+v (unknown historical source must not borrow comparedTo path/repo)", got.Sources, want)
		}
		if got.SyncedAt != "2026-11-28T10:00:00Z" {
			t.Fatalf("SyncedAt = %q", got.SyncedAt)
		}
	})

	t.Run("two values-only sources from one repo preserve distinct ref aliases", func(t *testing.T) {
		app := &unstructured.Unstructured{
			Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"metadata":   map[string]any{"namespace": "argocd", "name": "multi-values"},
				"status": map[string]any{
					"sync": map[string]any{
						"status":    "Synced",
						"revisions": []any{"3.1.0", "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"},
					},
					"history": []any{
						map[string]any{
							"id":         int64(7),
							"deployedAt": "2026-11-28T14:00:00Z",
							"revisions":  []any{"3.1.0", "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"},
							"sources": []any{
								map[string]any{"repoURL": "https://charts.example.com", "chart": "app", "targetRevision": "3.1.0"},
								map[string]any{"repoURL": "https://github.com/acme/values.git", "targetRevision": "main", "ref": "baseValues"},
								map[string]any{"repoURL": "https://github.com/acme/values.git", "targetRevision": "prod", "ref": "envValues"},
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
		want := []DeploymentSource{
			{RepoURL: "https://charts.example.com", Chart: "app", Revision: "3.1.0", TargetRevision: "3.1.0"},
			{RepoURL: "https://github.com/acme/values.git", Ref: "baseValues", Revision: "1111111111111111111111111111111111111111", TargetRevision: "main"},
			{RepoURL: "https://github.com/acme/values.git", Ref: "envValues", Revision: "2222222222222222222222222222222222222222", TargetRevision: "prod"},
		}
		if !reflect.DeepEqual(got.Sources, want) {
			t.Fatalf("Sources = %+v\nwant %+v", got.Sources, want)
		}
	})
}

func TestResolveDeployedSource_FluxKustomization(t *testing.T) {
	ks := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
			"kind":       "Kustomization",
			"metadata":   map[string]any{"namespace": "flux-system", "name": "apps", "generation": int64(2)},
			"spec": map[string]any{
				"path": "./clusters/prod/apps",
				"sourceRef": map[string]any{
					"kind": "GitRepository",
					"name": "fleet-infra",
				},
			},
			"status": map[string]any{
				"observedGeneration":    int64(2),
				"lastAppliedRevision":   "main@sha1:0123456789abcdef0123456789abcdef01234567",
				"lastAttemptedRevision": "main@sha1:0123456789abcdef0123456789abcdef01234567",
				"conditions": []any{
					map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(2)},
				},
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
			"metadata":   map[string]any{"namespace": "flux-system", "name": "fleet-infra", "generation": int64(1)},
			"spec": map[string]any{
				"url": "https://token:secret@github.com/acme/fleet-infra.git?foo=bar",
				"ref": map[string]any{"branch": "main"},
			},
			"status": map[string]any{
				"observedGeneration": int64(1),
				"conditions": []any{
					map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)},
				},
				"artifact": map[string]any{
					"revision": "main@sha1:0123456789abcdef0123456789abcdef01234567",
				},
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
		Scope:      DeploymentScopeManager,
		Manager:    resourceid.NewRef("kustomize.toolkit.fluxcd.io", "Kustomization", "flux-system", "apps"),
		Tool:       "fluxcd",
		SyncStatus: "Synced",
		Sources: []DeploymentSource{{
			RepoURL:        "https://github.com/acme/fleet-infra.git",
			Path:           "./clusters/prod/apps",
			AppliedRef:     "main",
			Revision:       "0123456789abcdef0123456789abcdef01234567",
			TargetRevision: "main",
		}},
		SyncedAt: "2026-11-28T14:00:00Z",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}

	// Cross-namespace source that caller cannot read: sourceCurrent=false,
	// repoURL and targetRevision omitted, Kustomization's own path and deployed revision kept.
	ksCross := ks.DeepCopy()
	_ = unstructured.SetNestedField(ksCross.Object, "restricted", "spec", "sourceRef", "namespace")
	gotNoURL, unknown := ResolveDeployedSource(ksCross, func(resourceid.Ref) (*unstructured.Unstructured, bool) { return nil, false })
	if unknown != nil || gotNoURL == nil || len(gotNoURL.Sources) != 1 {
		t.Fatalf("cross-ns denied got (%+v, %+v)", gotNoURL, unknown)
	}
	if gotNoURL.SourceCurrent == nil || *gotNoURL.SourceCurrent != false {
		t.Fatalf("cross-ns denied SourceCurrent = %v, want false", gotNoURL.SourceCurrent)
	}
	if gotNoURL.Sources[0].RepoURL != "" || gotNoURL.Sources[0].Path != "./clusters/prod/apps" || gotNoURL.Sources[0].TargetRevision != "" ||
		gotNoURL.Sources[0].Ref != "" || gotNoURL.Sources[0].AppliedRef != "main" || gotNoURL.Sources[0].Revision != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("cross-ns denied source = %+v, want empty RepoURL/TargetRevision and kept Path/AppliedRef/Revision", gotNoURL.Sources[0])
	}

	// Absent source (same-namespace sourceRef not present in cache) or nil lookup:
	// sourceCurrent=false, repoURL/targetRevision omitted, Kustomization path kept.
	for _, tc := range []struct {
		name   string
		lookup FluxSourceLookup
	}{
		{name: "absent source", lookup: func(resourceid.Ref) (*unstructured.Unstructured, bool) { return nil, false }},
		{name: "nil lookup", lookup: nil},
	} {
		t.Run("kustomization "+tc.name, func(t *testing.T) {
			gotAbsent, unknown := ResolveDeployedSource(ks, tc.lookup)
			if unknown != nil || gotAbsent == nil || len(gotAbsent.Sources) != 1 {
				t.Fatalf("got (%+v, %+v)", gotAbsent, unknown)
			}
			if gotAbsent.SourceCurrent == nil || *gotAbsent.SourceCurrent != false {
				t.Fatalf("SourceCurrent = %v, want false", gotAbsent.SourceCurrent)
			}
			wantSrc := DeploymentSource{
				Path:       "./clusters/prod/apps",
				AppliedRef: "main",
				Revision:   "0123456789abcdef0123456789abcdef01234567",
			}
			if gotAbsent.Sources[0] != wantSrc {
				t.Fatalf("source = %+v, want %+v", gotAbsent.Sources[0], wantSrc)
			}
		})
	}

	// Changed sourceRef / path before reconciliation (generation > observedGeneration):
	// keep revision + syncedAt + current path, omit unreadable new-repo URL, set sourceCurrent=false.
	ksChanged := ks.DeepCopy()
	_ = unstructured.SetNestedField(ksChanged.Object, int64(3), "metadata", "generation")
	_ = unstructured.SetNestedField(ksChanged.Object, "./clusters/other", "spec", "path")
	_ = unstructured.SetNestedField(ksChanged.Object, "new-repo", "spec", "sourceRef", "name")
	gotChanged, _ := ResolveDeployedSource(ksChanged, lookup)
	if gotChanged.SourceCurrent == nil || *gotChanged.SourceCurrent != false {
		t.Fatalf("changed sourceRef SourceCurrent = %v, want false", gotChanged.SourceCurrent)
	}
	if len(gotChanged.Sources) != 1 || gotChanged.Sources[0].RepoURL != "" || gotChanged.Sources[0].Path != "./clusters/other" ||
		gotChanged.Sources[0].TargetRevision != "" || gotChanged.Sources[0].AppliedRef != "main" ||
		gotChanged.Sources[0].Revision != "0123456789abcdef0123456789abcdef01234567" || gotChanged.SyncedAt != "2026-11-28T14:00:00Z" {
		t.Fatalf("changed sourceRef deployment = %+v", gotChanged)
	}

	// In-place URL edit on readable GitRepository while Kustomization is still Ready=True:
	// (a) GitRepository generation drifted, or (b) GitRepository reconciled a new artifact revision.
	// Readable source keeps current repoURL/path/targetRevision qualified by sourceCurrent=false.
	repoEdited := gitRepo.DeepCopy()
	_ = unstructured.SetNestedField(repoEdited.Object, int64(2), "metadata", "generation")
	_ = unstructured.SetNestedField(repoEdited.Object, "https://github.com/acme/repo-b.git", "spec", "url")
	gotEdited, _ := ResolveDeployedSource(ks, func(ref resourceid.Ref) (*unstructured.Unstructured, bool) {
		return repoEdited, true
	})
	if gotEdited.SourceCurrent == nil || *gotEdited.SourceCurrent != false {
		t.Fatalf("in-place URL edit (gen drift) SourceCurrent = %v, want false", gotEdited.SourceCurrent)
	}
	if len(gotEdited.Sources) != 1 || gotEdited.Sources[0].RepoURL != "https://github.com/acme/repo-b.git" || gotEdited.Sources[0].Path != "./clusters/prod/apps" ||
		gotEdited.Sources[0].Revision != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("in-place URL edit (gen drift) deployment = %+v", gotEdited)
	}

	repoNewArtifact := repoEdited.DeepCopy()
	_ = unstructured.SetNestedField(repoNewArtifact.Object, int64(2), "status", "observedGeneration")
	_ = unstructured.SetNestedSlice(repoNewArtifact.Object, []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(2)}}, "status", "conditions")
	_ = unstructured.SetNestedField(repoNewArtifact.Object, "main@sha1:ffffffffffffffffffffffffffffffffffffffff", "status", "artifact", "revision")
	gotNewArt, _ := ResolveDeployedSource(ks, func(ref resourceid.Ref) (*unstructured.Unstructured, bool) {
		return repoNewArtifact, true
	})
	if gotNewArt.SourceCurrent == nil || *gotNewArt.SourceCurrent != false || gotNewArt.Sources[0].RepoURL != "https://github.com/acme/repo-b.git" {
		t.Fatalf("in-place URL edit (artifact mismatch) deployment = %+v", gotNewArt)
	}
}

func TestResolveDeployedSource_FluxHelmRelease(t *testing.T) {
	hr := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "helm.toolkit.fluxcd.io/v2",
			"kind":       "HelmRelease",
			"metadata":   map[string]any{"namespace": "apps", "name": "api", "generation": int64(3)},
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
				"observedGeneration":    int64(3),
				"lastAppliedRevision":   "1.8.2",
				"lastAttemptedRevision": "1.8.2",
				"conditions": []any{
					map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(3)},
				},
				"history": []any{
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
			"metadata":   map[string]any{"namespace": "flux-system", "name": "internal-charts", "generation": int64(1)},
			"spec": map[string]any{
				"url": "oci://registry.example.com/charts?secret=no",
			},
			"status": map[string]any{
				"observedGeneration": int64(1),
				"conditions": []any{
					map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)},
				},
			},
		},
	}

	lookup := func(ref resourceid.Ref) (*unstructured.Unstructured, bool) {
		if ref == resourceid.NewRef("source.toolkit.fluxcd.io", "HelmRepository", "flux-system", "internal-charts") {
			return helmRepo, true
		}
		return nil, false
	}

	got, unknown := ResolveDeployedSource(hr, lookup)
	if unknown != nil || got == nil {
		t.Fatalf("got (%+v, %+v)", got, unknown)
	}
	want := &Deployment{
		Scope:      DeploymentScopeManager,
		Manager:    resourceid.NewRef("helm.toolkit.fluxcd.io", "HelmRelease", "apps", "api"),
		Tool:       DeploymentToolFlux,
		SyncStatus: "Synced",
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

	// Failed upgrade: chart name/version come from deployed history snapshot (not spec),
	// source URL and targetRevision are omitted, and sourceCurrent=false.
	hrFailed := hr.DeepCopy()
	_ = unstructured.SetNestedField(hrFailed.Object, "renamed-chart", "spec", "chart", "spec", "chart")
	_ = unstructured.SetNestedField(hrFailed.Object, "2.x", "spec", "chart", "spec", "version")
	_ = unstructured.SetNestedField(hrFailed.Object, int64(4), "metadata", "generation")
	_ = unstructured.SetNestedField(hrFailed.Object, int64(4), "status", "observedGeneration")
	_ = unstructured.SetNestedField(hrFailed.Object, "1.9.0", "status", "lastAttemptedRevision")
	_ = unstructured.SetNestedSlice(hrFailed.Object, []any{
		map[string]any{"type": "Ready", "status": "False", "reason": "UpgradeFailed", "observedGeneration": int64(4)},
	}, "status", "conditions")
	_ = unstructured.SetNestedSlice(hrFailed.Object, []any{
		map[string]any{
			"version":      int64(4),
			"chartName":    "renamed-chart",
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
	}, "status", "history")

	gotFailed, _ := ResolveDeployedSource(hrFailed, lookup)
	if gotFailed.SourceCurrent == nil || *gotFailed.SourceCurrent != false {
		t.Fatalf("failed upgrade SourceCurrent = %v, want false", gotFailed.SourceCurrent)
	}
	wantFailedSrc := []DeploymentSource{{
		RepoURL:          "oci://registry.example.com/charts",
		Chart:            "api-chart",
		Revision:         "1.8.2",
		ComparedRevision: "1.9.0",
		TargetRevision:   "2.x",
	}}
	if !reflect.DeepEqual(gotFailed.Sources, wantFailedSrc) || gotFailed.SyncedAt != "2026-11-28T13:00:00Z" {
		t.Fatalf("failed upgrade deployment = %+v, want sources=%+v syncedAt=2026-11-28T13:00:00Z", gotFailed, wantFailedSrc)
	}

	// In-place URL edit on readable HelmRepository: source URL kept with sourceCurrent=false.
	repoEdited := helmRepo.DeepCopy()
	_ = unstructured.SetNestedField(repoEdited.Object, int64(2), "metadata", "generation")
	_ = unstructured.SetNestedField(repoEdited.Object, "oci://other-registry.example.com/charts", "spec", "url")
	gotRepoEdited, _ := ResolveDeployedSource(hr, func(ref resourceid.Ref) (*unstructured.Unstructured, bool) {
		return repoEdited, true
	})
	if gotRepoEdited.SourceCurrent == nil || *gotRepoEdited.SourceCurrent != false ||
		len(gotRepoEdited.Sources) != 1 || gotRepoEdited.Sources[0].RepoURL != "oci://other-registry.example.com/charts" ||
		gotRepoEdited.Sources[0].TargetRevision != "1.x" || gotRepoEdited.Sources[0].Chart != "api-chart" {
		t.Fatalf("in-place HelmRepository URL edit deployment = %+v", gotRepoEdited)
	}

	// Absent or unreadable backing source (nil lookup, absent HelmRepository,
	// or readable HelmChart with absent upstream HelmRepository): omit repoURL & targetRevision
	// with sourceCurrent=false; when HelmRepository is readable but status.helmChart is absent,
	// keep repoURL & targetRevision qualified with sourceCurrent=false.
	hrWithChart := hr.DeepCopy()
	_ = unstructured.SetNestedField(hrWithChart.Object, "flux-system/apps-api", "status", "helmChart")
	helmChart := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "source.toolkit.fluxcd.io/v1",
			"kind":       "HelmChart",
			"metadata":   map[string]any{"namespace": "flux-system", "name": "apps-api", "generation": int64(1)},
			"spec": map[string]any{
				"sourceRef": map[string]any{"kind": "HelmRepository", "name": "internal-charts"},
			},
			"status": map[string]any{
				"observedGeneration": int64(1),
				"conditions": []any{
					map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)},
				},
				"artifact": map[string]any{"revision": "1.8.2"},
			},
		},
	}

	unprovenCases := []struct {
		name    string
		obj     *unstructured.Unstructured
		lookup  FluxSourceLookup
		wantSrc DeploymentSource
	}{
		{
			name:   "absent HelmRepository",
			obj:    hr,
			lookup: func(resourceid.Ref) (*unstructured.Unstructured, bool) { return nil, false },
			wantSrc: DeploymentSource{
				Chart:    "api-chart",
				Revision: "1.8.2",
			},
		},
		{
			name:   "nil lookup",
			obj:    hr,
			lookup: nil,
			wantSrc: DeploymentSource{
				Chart:    "api-chart",
				Revision: "1.8.2",
			},
		},
		{
			name: "absent or unreadable status.helmChart when HelmRepository is readable",
			obj:  hrWithChart,
			lookup: func(ref resourceid.Ref) (*unstructured.Unstructured, bool) {
				if ref.Kind == "HelmRepository" {
					return helmRepo, true
				}
				return nil, false
			},
			wantSrc: DeploymentSource{
				RepoURL:        "oci://registry.example.com/charts",
				Chart:          "api-chart",
				Revision:       "1.8.2",
				TargetRevision: "1.x",
			},
		},
		{
			name: "readable HelmChart with absent or unreadable upstream HelmRepository",
			obj:  hrWithChart,
			lookup: func(ref resourceid.Ref) (*unstructured.Unstructured, bool) {
				if ref.Kind == "HelmChart" {
					return helmChart, true
				}
				return nil, false
			},
			wantSrc: DeploymentSource{
				Chart:    "api-chart",
				Revision: "1.8.2",
			},
		},
	}
	for _, tc := range unprovenCases {
		t.Run(tc.name, func(t *testing.T) {
			gotUnproven, unknown := ResolveDeployedSource(tc.obj, tc.lookup)
			if unknown != nil || gotUnproven == nil || len(gotUnproven.Sources) != 1 {
				t.Fatalf("got (%+v, %+v)", gotUnproven, unknown)
			}
			if gotUnproven.SourceCurrent == nil || *gotUnproven.SourceCurrent != false {
				t.Fatalf("SourceCurrent = %v, want false", gotUnproven.SourceCurrent)
			}
			if gotUnproven.Sources[0] != tc.wantSrc {
				t.Fatalf("source = %+v, want %+v", gotUnproven.Sources[0], tc.wantSrc)
			}
		})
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
				RepoURL:          "https://github.com/acme/gitops.git",
				Path:             "apps/api/prod",
				Revision:         "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				ComparedRevision: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				TargetRevision:   "main",
			}},
			SyncedAt: "2026-11-28T10:00:00Z",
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
		if got.SyncStatus != "OutOfSync" || got.SyncedAt != "2026-11-28T10:00:00Z" {
			t.Fatalf("unexpected deployment metadata = %+v", got)
		}
		if len(got.Sources) != 1 || got.Sources[0].Path != "apps/staging" || got.Sources[0].Revision != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || got.Sources[0].ComparedRevision != "" {
			t.Fatalf("Sources = %+v, want deployed path apps/staging and empty ComparedRevision", got.Sources)
		}
	})

	t.Run("multi-source OutOfSync reports deployed history sources and per-source comparedRevision", func(t *testing.T) {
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
		if got.SyncStatus != "OutOfSync" || got.SyncedAt != "2026-11-28T12:00:00Z" {
			t.Fatalf("unexpected multi-source OutOfSync deployment = %+v", got)
		}
		wantSources := []DeploymentSource{
			{RepoURL: "https://charts.example.com", Chart: "payments", Revision: "2.4.1", ComparedRevision: "2.5.0", TargetRevision: "2.4.*"},
			{RepoURL: "https://github.com/acme/values.git", Path: "prod", Revision: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ComparedRevision: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", TargetRevision: "main"},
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
		{
			name: "allowed oci s3 gs ssh git schemes strip userinfo query fragment",
			raw:  "s3://key:secret@my-bucket/manifests?X-Amz-Signature=topsecret#frag",
			want: "s3://my-bucket/manifests",
		},
		{
			name: "gs scheme accepted and redacted",
			raw:  "gs://my-gcs-bucket/releases?token=abc",
			want: "gs://my-gcs-bucket/releases",
		},
		{
			name: "opaque URI with embedded :// rejected",
			raw:  "http:user:s3cr3t@example.com://foo/bar",
			want: "",
		},
		{
			name: "opaque URI with scheme prefix and @ rejected",
			raw:  "http:s3cr3t@example.com:org/repo",
			want: "",
		},
		{
			name: "opaque URI with scheme prefix and port rejected",
			raw:  "http:8080/secret-path",
			want: "",
		},
		{
			name: "opaque mailto URI rejected",
			raw:  "mailto:user:secret@example.com",
			want: "",
		},
		{
			name: "opaque data URI rejected",
			raw:  "data:text/plain;base64,c2VjcmV0",
			want: "",
		},
		{
			name: "unsupported javascript scheme rejected",
			raw:  "javascript://user:secret@example.com/%0aalert(1)",
			want: "",
		},
		{
			name: "unsupported file scheme rejected",
			raw:  "file:///etc/passwd",
			want: "",
		},
		{
			name: "unsupported ftp scheme rejected",
			raw:  "ftp://user:pass@files.example.com/repo",
			want: "",
		},
		{
			name: "hierarchical URL without host rejected",
			raw:  "https:///only/a/path",
			want: "",
		},
		{
			name: "port zero rejected",
			raw:  "https://git.internal:0/org/repo",
			want: "",
		},
		{
			name: "dot-dot path traversal rejected",
			raw:  "https://git.internal/org/../secret",
			want: "",
		},
		{
			name: "control character rejected",
			raw:  "https://git.internal/org/repo\nX-Inject: 1",
			want: "",
		},
		{
			name: "percent-encoded newline in path rejected",
			raw:  "https://github.com/org/repo%0a",
			want: "",
		},
		{
			name: "percent-encoded DEL in path rejected",
			raw:  "https://git.internal/org/repo%7f",
			want: "",
		},
		{
			name: "percent-encoded NUL in path rejected",
			raw:  "https://git.internal/org/repo%00",
			want: "",
		},
		{
			name: "argo host-only OCI repoURL docker hub accepted",
			raw:  "registry-1.docker.io",
			want: "registry-1.docker.io",
		},
		{
			name: "argo host-only OCI repoURL private ECR accepted",
			raw:  "123456789012.dkr.ecr.us-east-1.amazonaws.com",
			want: "123456789012.dkr.ecr.us-east-1.amazonaws.com",
		},
		{
			name: "schemeless single-label word without path still rejected",
			raw:  "not-an-fqdn",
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

func TestSelectDeployedManager_PreInventoryAndDeletedFluxHelmRelease(t *testing.T) {
	fluxHR := resourceid.NewRef("helm.toolkit.fluxcd.io", "HelmRelease", "apps", "api")
	fluxKS := resourceid.NewRef("kustomize.toolkit.fluxcd.io", "Kustomization", "flux-system", "apps")

	// Pre-v2.7 Flux HelmRelease (no status.inventory -> unreadable) plus native Helm annotations written by helm-controller.
	gotRef, gotUnknown := SelectDeployedManager("claimed", &fluxHR, []ManagerClaimSummary{
		{Source: ClaimFluxHelmRelease, Check: "unreadable"},
		{Source: ClaimHelmRelease, Check: "not-recording"},
	})
	if gotUnknown != nil || gotRef != fluxHR {
		t.Fatalf("pre-inventory Flux HelmRelease = (%+v, %+v), want (%+v, nil)", gotRef, gotUnknown, fluxHR)
	}

	// Flux Kustomization with unreadable/unchecked claim is accepted.
	gotKS, gotKSUnknown := SelectDeployedManager("claimed", &fluxKS, []ManagerClaimSummary{
		{Source: ClaimFluxKustomization, Check: "unreadable"},
	})
	if gotKSUnknown != nil || gotKS != fluxKS {
		t.Fatalf("claimed Flux Kustomization = (%+v, %+v), want (%+v, nil)", gotKS, gotKSUnknown, fluxKS)
	}
	set := resourceid.NewRef("fluxcd.controlplane.io", "ResourceSet", "flux-system", "tenants")
	if got, unknown := SelectDeployedManager("claimed", &set, []ManagerClaimSummary{{Source: ClaimFluxResourceSet, Check: "unreadable"}}); unknown != nil || got != set {
		t.Fatalf("claimed ResourceSet = (%+v, %+v), want (%+v, nil)", got, unknown, set)
	}

	// Deleted Flux HelmRelease (missing) plus leftover native Helm annotation -> no_manager (not manager_ambiguous).
	gotDelRef, gotDelUnknown := SelectDeployedManager("claimed", &fluxHR, []ManagerClaimSummary{
		{Source: ClaimFluxHelmRelease, Check: "missing"},
		{Source: ClaimHelmRelease, Check: "not-recording"},
	})
	if gotDelUnknown == nil || gotDelUnknown.Reason != DeploymentUnknownNoManager {
		t.Fatalf("deleted Flux HelmRelease = (%+v, %+v), want reason %q", gotDelRef, gotDelUnknown, DeploymentUnknownNoManager)
	}
}

func TestResolveDeployedSource_FluxHelmReleaseFromGitAndBucket(t *testing.T) {
	for _, tc := range []struct {
		name       string
		sourceKind string
		specChart  string
		srcObj     *unstructured.Unstructured
		wantURL    string
	}{
		{
			name:       "GitRepository chart path",
			sourceKind: "GitRepository",
			specChart:  "./charts/podinfo",
			srcObj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "source.toolkit.fluxcd.io/v1",
				"kind":       "GitRepository",
				"metadata":   map[string]any{"namespace": "flux-system", "name": "podinfo-git", "generation": int64(1)},
				"spec":       map[string]any{"url": "https://github.com/stefanprodan/podinfo.git"},
				"status": map[string]any{
					"observedGeneration": int64(1),
					"conditions":         []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
				},
			}},
			wantURL: "https://github.com/stefanprodan/podinfo.git",
		},
		{
			name:       "Bucket chart path",
			sourceKind: "Bucket",
			specChart:  "charts/podinfo",
			srcObj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "source.toolkit.fluxcd.io/v1",
				"kind":       "Bucket",
				"metadata":   map[string]any{"namespace": "flux-system", "name": "podinfo-bucket", "generation": int64(1)},
				"spec":       map[string]any{"endpoint": "s3.amazonaws.com", "bucketName": "helm-charts"},
				"status": map[string]any{
					"observedGeneration": int64(1),
					"conditions":         []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
				},
			}},
			wantURL: "s3.amazonaws.com/helm-charts",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hr := &unstructured.Unstructured{
				Object: map[string]any{
					"apiVersion": "helm.toolkit.fluxcd.io/v2",
					"kind":       "HelmRelease",
					"metadata":   map[string]any{"namespace": "apps", "name": "podinfo", "generation": int64(1)},
					"spec": map[string]any{
						"chart": map[string]any{
							"spec": map[string]any{
								"chart": tc.specChart,
								"sourceRef": map[string]any{
									"kind":      tc.sourceKind,
									"name":      tc.srcObj.GetName(),
									"namespace": "flux-system",
								},
							},
						},
					},
					"status": map[string]any{
						"observedGeneration":    int64(1),
						"lastAppliedRevision":   "6.5.0",
						"lastAttemptedRevision": "6.5.0",
						"conditions":            []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
						"history": []any{
							map[string]any{
								"version":      int64(1),
								"chartName":    "podinfo",
								"chartVersion": "6.5.0",
								"status":       "deployed",
								"lastDeployed": "2026-11-28T13:00:00Z",
							},
						},
					},
				},
			}
			got, unknown := ResolveDeployedSource(hr, func(ref resourceid.Ref) (*unstructured.Unstructured, bool) {
				if ref.Kind == tc.sourceKind && ref.Name == tc.srcObj.GetName() {
					return tc.srcObj, true
				}
				return nil, false
			})
			if unknown != nil || got == nil || len(got.Sources) != 1 {
				t.Fatalf("got (%+v, %+v)", got, unknown)
			}
			if got.SourceCurrent != nil {
				t.Fatalf("SourceCurrent = %v, want nil (current)", *got.SourceCurrent)
			}
			if got.Sources[0].RepoURL != tc.wantURL || got.Sources[0].Chart != "podinfo" || got.Sources[0].Revision != "6.5.0" {
				t.Fatalf("source = %+v, want RepoURL=%q Chart=podinfo Revision=6.5.0", got.Sources[0], tc.wantURL)
			}
		})
	}
}

func TestFluxSourceObjectURLBucket(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, want string
	}{
		{"single-label host with port", "s3:9000", "s3:9000/platform-assets"},
		{"domain with port", "minio.minio.svc:9000", "minio.minio.svc:9000/platform-assets"},
		{"domain without port", "s3.amazonaws.com", "s3.amazonaws.com/platform-assets"},
		{"schemeless credentials", "user:secret@minio.minio.svc:9000?token=secret#secret", "minio.minio.svc:9000/platform-assets"},
		{"scheme with credentials", "https://user:secret@minio.minio.svc:9000/?token=secret#secret", "https://minio.minio.svc:9000/platform-assets"},
		{"malformed schemeless credentials", "user:9000/secret@minio.minio.svc", ""},
		{"credentials with an unescaped question mark", "user:12345?rest@minio.minio.svc", ""},
		{"credentials with an unescaped slash after a scheme", "https://user:12345/rest@minio.minio.svc", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := &unstructured.Unstructured{Object: map[string]any{
				"kind": "Bucket",
				"spec": map[string]any{"endpoint": tc.endpoint, "bucketName": "platform-assets"},
			}}
			if got := fluxSourceObjectURL(obj); got != tc.want {
				t.Fatalf("fluxSourceObjectURL = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseFluxRevision_RefContainingAt(t *testing.T) {
	ref, rev := parseFluxRevision("release/v1.0@prod@sha1:0123456789abcdef0123456789abcdef01234567")
	if ref != "release/v1.0@prod" || rev != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("parseFluxRevision = (%q, %q), want (%q, %q)", ref, rev, "release/v1.0@prod", "0123456789abcdef0123456789abcdef01234567")
	}
}

func TestResolveDeployedSource_FluxSourceWithQualifier(t *testing.T) {
	ks := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "kustomize.toolkit.fluxcd.io/v1",
			"kind":       "Kustomization",
			"metadata":   map[string]any{"namespace": "flux-system", "name": "apps", "generation": int64(2)},
			"spec": map[string]any{
				"path":      "./clusters/prod/apps",
				"sourceRef": map[string]any{"kind": "GitRepository", "name": "fleet-infra"},
			},
			"status": map[string]any{
				"observedGeneration":    int64(2),
				"lastAppliedRevision":   "main@sha1:1111111111111111111111111111111111111111",
				"lastAttemptedRevision": "main@sha1:1111111111111111111111111111111111111111",
				"conditions":            []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(2)}},
			},
		},
	}
	gitRepoMoved := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "source.toolkit.fluxcd.io/v1",
			"kind":       "GitRepository",
			"metadata":   map[string]any{"namespace": "flux-system", "name": "fleet-infra", "generation": int64(1)},
			"spec": map[string]any{
				"url": "https://github.com/acme/fleet-infra.git",
				"ref": map[string]any{"branch": "main"},
			},
			"status": map[string]any{
				"observedGeneration": int64(1),
				"conditions":         []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}},
				"artifact":           map[string]any{"revision": "main@sha1:2222222222222222222222222222222222222222"},
			},
		},
	}

	t.Run("monorepo lag keeps repoURL, path, targetRevision with sourceCurrent=false", func(t *testing.T) {
		got, unknown := ResolveDeployedSource(ks, func(resourceid.Ref) (*unstructured.Unstructured, bool) {
			return gitRepoMoved, true
		})
		if unknown != nil || got == nil || len(got.Sources) != 1 {
			t.Fatalf("got (%+v, %+v)", got, unknown)
		}
		if got.SourceCurrent == nil || *got.SourceCurrent != false {
			t.Fatalf("SourceCurrent = %v, want false", got.SourceCurrent)
		}
		src := got.Sources[0]
		if src.RepoURL != "https://github.com/acme/fleet-infra.git" || src.Path != "./clusters/prod/apps" || src.TargetRevision != "main" {
			t.Fatalf("monorepo lag stripped readable source fields: %+v", src)
		}
	})

	t.Run("failing reconcile keeps readable repoURL and path with sourceCurrent=false", func(t *testing.T) {
		ksFail := ks.DeepCopy()
		_ = unstructured.SetNestedField(ksFail.Object, "main@sha1:2222222222222222222222222222222222222222", "status", "lastAttemptedRevision")
		_ = unstructured.SetNestedSlice(ksFail.Object, []any{map[string]any{"type": "Ready", "status": "False", "observedGeneration": int64(2)}}, "status", "conditions")
		got, unknown := ResolveDeployedSource(ksFail, func(resourceid.Ref) (*unstructured.Unstructured, bool) {
			return gitRepoMoved, true
		})
		if unknown != nil || got == nil || len(got.Sources) != 1 {
			t.Fatalf("got (%+v, %+v)", got, unknown)
		}
		if got.SourceCurrent == nil || *got.SourceCurrent != false {
			t.Fatalf("SourceCurrent = %v, want false", got.SourceCurrent)
		}
		src := got.Sources[0]
		if src.RepoURL != "https://github.com/acme/fleet-infra.git" || src.Path != "./clusters/prod/apps" || src.TargetRevision != "main" ||
			src.AppliedRef != "main" || src.Ref != "" || src.ComparedRevision != "2222222222222222222222222222222222222222" {
			t.Fatalf("failing reconcile source = %+v, want readable fields + AppliedRef=main + ComparedRevision=2222...", src)
		}
	})

	t.Run("RBAC-denied source keeps Kustomization path and omits repoURL with sourceCurrent=false", func(t *testing.T) {
		got, unknown := ResolveDeployedSource(ks, func(resourceid.Ref) (*unstructured.Unstructured, bool) {
			return nil, false
		})
		if unknown != nil || got == nil || len(got.Sources) != 1 {
			t.Fatalf("got (%+v, %+v)", got, unknown)
		}
		if got.SourceCurrent == nil || *got.SourceCurrent != false {
			t.Fatalf("SourceCurrent = %v, want false", got.SourceCurrent)
		}
		src := got.Sources[0]
		if src.RepoURL != "" || src.TargetRevision != "" || src.Path != "./clusters/prod/apps" {
			t.Fatalf("RBAC-denied source = %+v, want empty RepoURL/TargetRevision and kept Path", src)
		}
	})
}
