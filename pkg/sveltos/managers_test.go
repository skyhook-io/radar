package sveltos

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestEvaluateManagersFromFixture(t *testing.T) {
	cps, ps, summaries, registrations, _, _, _ := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())
	spokeA := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}
	spokeB := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"}

	tests := []struct {
		name         string
		target       TargetKey
		namespace    string
		release      string
		wantEvidence map[string]ManagerEvidence
		wantMessage  string
	}{
		{
			name:         "winner and conflict ordered provisioned before conflict",
			target:       spokeA,
			namespace:    "podinfo",
			release:      "podinfo",
			wantEvidence: map[string]ManagerEvidence{"podinfo": EvidenceProvisioned, "podinfo-rival": EvidenceConflict},
			wantMessage:  "ClusterSummary podinfo-sveltos-spoke-a managing it",
		},
		{
			name:         "release namespace is part of identity",
			target:       spokeA,
			namespace:    "wrong",
			release:      "podinfo",
			wantEvidence: map[string]ManagerEvidence{},
		},
		{
			name:         "dry run preview on spoke-a",
			target:       spokeA,
			namespace:    "podinfo",
			release:      "podinfo-preview",
			wantEvidence: map[string]ManagerEvidence{"podinfo-upgrade-preview": EvidenceDryRun},
			wantMessage:  dryRunMessage,
		},
		{
			name:         "release failure on spoke-b",
			target:       spokeB,
			namespace:    "podinfo",
			release:      "podinfo",
			wantEvidence: map[string]ManagerEvidence{"podinfo": EvidenceFailed},
			wantMessage:  `chart "podinfo" matching 99.0.0 not found in podinfo index. (try 'helm repo update'): no chart version found for podinfo-99.0.0`,
		},
		{
			name:         "dry run preview on spoke-b",
			target:       spokeB,
			namespace:    "podinfo",
			release:      "podinfo-preview",
			wantEvidence: map[string]ManagerEvidence{"podinfo-upgrade-preview": EvidenceDryRun},
			wantMessage:  dryRunMessage,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := EvaluateManagers(ManagersInput{
				SveltosClusters: registrations, SveltosClustersRead: fleetRead,
				Kind:            "HelmRelease",
				Group:           "helm.sh",
				Namespace:       tc.namespace,
				Name:            tc.release,
				Helm:            true,
				Targets:         []TargetKey{tc.target},
				Summaries:       summaries,
				ClusterProfiles: cps,
				Profiles:        ps,
			})
			if got == nil {
				t.Fatal("EvaluateManagers must return non-nil slice")
			}
			if len(got) != len(tc.wantEvidence) {
				t.Fatalf("got %d managers (%+v), want %d", len(got), got, len(tc.wantEvidence))
			}
			foundMsg := tc.wantMessage == ""
			for _, m := range got {
				if want := tc.wantEvidence[m.Profile.Name]; m.Evidence != want {
					t.Fatalf("profile %s evidence = %q, want %q", m.Profile.Name, m.Evidence, want)
				}
				if m.Message == tc.wantMessage {
					foundMsg = true
				}
			}
			if !foundMsg {
				t.Fatalf("message %q missing in %+v", tc.wantMessage, got)
			}
			if len(got) > 1 && got[len(got)-1].Evidence != EvidenceConflict {
				t.Fatalf("winning manager must sort ahead of conflict: %+v", got)
			}
		})
	}
}

func TestEvaluateManagersReleaseFailureMessageAndPerReleaseIsolation(t *testing.T) {
	spokeA := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}
	fleetRead := ScopeReadFromCoverage(fleetCoverage())
	registrations := []*unstructured.Unstructured{makeReadySveltosCluster("fleet", "spoke-a", true, false)}
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "p", "uid": "p-uid"},
	}}
	makeSummary := func(charts []any, releases []any, feature map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "p-sveltos-spoke-a",
				"namespace": "fleet",
				"ownerReferences": []any{
					map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "p", "uid": "p-uid"},
				},
			},
			"spec": map[string]any{
				"clusterName":      "spoke-a",
				"clusterNamespace": "fleet",
				"clusterType":      "Sveltos",
				"clusterProfileSpec": map[string]any{
					"helmCharts": charts,
				},
			},
			"status": map[string]any{
				"featureSummaries":     []any{feature},
				"helmReleaseSummaries": releases,
			},
		}}
	}

	singleChart := []any{map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo"}}
	twoCharts := []any{
		map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo"},
		map[string]any{"releaseNamespace": "cache", "releaseName": "redis"},
	}

	tests := []struct {
		name         string
		charts       []any
		releases     []any
		feature      map[string]any
		ns, rel      string
		wantEvidence ManagerEvidence
		wantMessage  string
	}{
		{
			name:         "failed falls back to feature message on single chart",
			charts:       singleChart,
			releases:     []any{map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo", "status": "Managing"}},
			feature:      map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "feature failure"},
			ns:           "podinfo",
			rel:          "podinfo",
			wantEvidence: EvidenceFailed,
			wantMessage:  "feature failure",
		},
		{
			name:         "conflict prefers release failure over conflict message",
			charts:       singleChart,
			releases:     []any{map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo", "status": "Conflict", "conflictMessage": "release conflict", "failureMessage": "release failure"}},
			feature:      map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "feature failure"},
			ns:           "podinfo",
			rel:          "podinfo",
			wantEvidence: EvidenceConflict,
			wantMessage:  "release failure",
		},
		{
			name:         "conflict falls back to feature message",
			charts:       singleChart,
			releases:     []any{map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo", "status": "Conflict"}},
			feature:      map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "feature failure"},
			ns:           "podinfo",
			rel:          "podinfo",
			wantEvidence: EvidenceConflict,
			wantMessage:  "feature failure",
		},
		{
			name:   "healthy sibling of failed chart stays managing with empty message",
			charts: twoCharts,
			releases: []any{
				map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo", "status": "Managing"},
				map[string]any{"releaseNamespace": "cache", "releaseName": "redis", "status": "Managing", "failureMessage": "redis failed"},
			},
			feature:      map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "redis failed"},
			ns:           "podinfo",
			rel:          "podinfo",
			wantEvidence: EvidenceManaging,
			wantMessage:  "",
		},
		{
			name:   "failed sibling gets failed evidence",
			charts: twoCharts,
			releases: []any{
				map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo", "status": "Managing"},
				map[string]any{"releaseNamespace": "cache", "releaseName": "redis", "status": "Managing", "failureMessage": "redis failed"},
			},
			feature:      map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "redis failed"},
			ns:           "cache",
			rel:          "redis",
			wantEvidence: EvidenceFailed,
			wantMessage:  "redis failed",
		},
		{
			name:   "feature message naming release blames that release",
			charts: twoCharts,
			releases: []any{
				map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo", "status": "Managing"},
				map[string]any{"releaseNamespace": "cache", "releaseName": "redis", "status": "Managing"},
			},
			feature:      map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "chart=x, releaseNamespace=cache, releaseName=redis: boom"},
			ns:           "cache",
			rel:          "redis",
			wantEvidence: EvidenceFailed,
			wantMessage:  "chart=x, releaseNamespace=cache, releaseName=redis: boom",
		},
		{
			name:   "feature message naming another release leaves sibling managing",
			charts: twoCharts,
			releases: []any{
				map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo", "status": "Managing"},
				map[string]any{"releaseNamespace": "cache", "releaseName": "redis", "status": "Managing"},
			},
			feature:      map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "chart=x, releaseNamespace=cache, releaseName=redis: boom"},
			ns:           "podinfo",
			rel:          "podinfo",
			wantEvidence: EvidenceManaging,
			wantMessage:  "",
		},
		{
			name:   "whole-name boundary prevents redis matching redis-canary",
			charts: twoCharts,
			releases: []any{
				map[string]any{"releaseNamespace": "cache", "releaseName": "redis", "status": "Managing"},
				map[string]any{"releaseNamespace": "cache", "releaseName": "redis-canary", "status": "Managing"},
			},
			feature:      map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "failed to upgrade releaseNamespace=cache, releaseName=redis-canary: timeout"},
			ns:           "cache",
			rel:          "redis",
			wantEvidence: EvidenceManaging,
			wantMessage:  "",
		},
		{
			name:   "release fields inside longer identifiers leave release managing",
			charts: twoCharts,
			releases: []any{
				map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo", "status": "Managing"},
				map[string]any{"releaseNamespace": "cache", "releaseName": "redis", "status": "Managing"},
			},
			feature:      map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "other-releaseNamespace=cache, releaseName=redis: releaseNamespace=cache, releaseName=redis/other"},
			ns:           "cache",
			rel:          "redis",
			wantEvidence: EvidenceManaging,
		},
		{
			name:         "no configured chart does not blame stale release entry",
			charts:       nil,
			releases:     []any{map[string]any{"releaseNamespace": "cache", "releaseName": "redis", "status": "Managing"}},
			feature:      map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "boom"},
			ns:           "cache",
			rel:          "redis",
			wantEvidence: EvidenceManaging,
			wantMessage:  "",
		},
		{
			name:         "retrying failure counts as failed",
			charts:       singleChart,
			releases:     []any{map[string]any{"releaseNamespace": "podinfo", "releaseName": "podinfo", "status": "Managing"}},
			feature:      map[string]any{"featureID": "Helm", "status": "Provisioning", "failureMessage": "repo timeout", "consecutiveFailures": float64(4)},
			ns:           "podinfo",
			rel:          "podinfo",
			wantEvidence: EvidenceFailed,
			wantMessage:  "repo timeout",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sum := makeSummary(tc.charts, tc.releases, tc.feature)
			got, _ := EvaluateManagers(ManagersInput{
				SveltosClusters: registrations, SveltosClustersRead: fleetRead,
				Kind:            "HelmRelease",
				Group:           "helm.sh",
				Namespace:       tc.ns,
				Name:            tc.rel,
				Helm:            true,
				Targets:         []TargetKey{spokeA},
				Summaries:       []*unstructured.Unstructured{sum},
				ClusterProfiles: []*unstructured.Unstructured{profile},
			})
			if len(got) != 1 || got[0].Evidence != tc.wantEvidence || got[0].Message != tc.wantMessage {
				t.Fatalf("got %+v, want evidence=%q message=%q", got, tc.wantEvidence, tc.wantMessage)
			}
		})
	}
}

func TestEvaluateManagersAnnotatedObjectUIDJoinPauseAndGVKDisambiguation(t *testing.T) {
	cps, ps, summaries, registrations, _, _, _ := loadFixture(t, "sveltos-v1.18-eks.json")
	fleetRead := ScopeReadFromCoverage(fleetCoverage())
	spokeA := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}
	spokeB := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"}

	t.Run("ClusterProfile annotated object", func(t *testing.T) {
		got, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "ConfigMap",
			Group:           "",
			Namespace:       "platform-baseline",
			Name:            "platform-settings",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeA,
			OwnerKind:       "ClusterProfile",
			OwnerName:       "baseline",
			Summaries:       summaries,
			ClusterProfiles: cps,
			Profiles:        ps,
		})
		if len(got) != 1 || got[0].Profile.Name != "baseline" || got[0].Evidence != EvidenceManaging {
			t.Fatalf("annotated ClusterProfile = %+v", got)
		}
	})

	t.Run("namespaced Profile annotated object and UID mismatch rejection", func(t *testing.T) {
		got, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "ConfigMap",
			Group:           "",
			Namespace:       "platform-baseline",
			Name:            "platform-settings",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeA,
			OwnerKind:       "Profile",
			OwnerName:       "team-a",
			Summaries:       summaries,
			ClusterProfiles: cps,
			Profiles:        ps,
		})
		if len(got) != 1 || got[0].Profile.Name != "team-a" || got[0].Profile.Namespace != "fleet" {
			t.Fatalf("annotated Profile = %+v", got)
		}

		// Annotation pointing at another spoke does not match.
		wrongSpoke, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "ConfigMap",
			Group:           "",
			Namespace:       "platform-baseline",
			Name:            "platform-settings",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeB,
			OwnerKind:       "Profile",
			OwnerName:       "team-a",
			Summaries:       summaries,
			ClusterProfiles: cps,
			Profiles:        ps,
		})
		if len(wrongSpoke) != 0 {
			t.Fatalf("expected no match for wrong spoke, got %+v", wrongSpoke)
		}

		// Recreated profile with a different UID must not inherit the old summary.
		replaced := findByName(t, ps, "team-a")
		replaced.SetUID("replacement-uid")
		gotReplaced, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "ConfigMap",
			Group:           "",
			Namespace:       "platform-baseline",
			Name:            "platform-settings",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeA,
			OwnerKind:       "Profile",
			OwnerName:       "team-a",
			Summaries:       summaries,
			ClusterProfiles: cps,
			Profiles:        []*unstructured.Unstructured{replaced},
		})
		if len(gotReplaced) != 0 {
			t.Fatalf("recreated profile inherited summary: %+v", gotReplaced)
		}

		// Helm-only profile is never attributed to an annotated object.
		helmOnly, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "ConfigMap",
			Group:           "",
			Namespace:       "platform-baseline",
			Name:            "platform-settings",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeA,
			OwnerKind:       "ClusterProfile",
			OwnerName:       "podinfo",
			Summaries:       summaries,
			ClusterProfiles: cps,
			Profiles:        ps,
		})
		if len(helmOnly) != 0 {
			t.Fatalf("Helm-only profile attributed to annotated object: %+v", helmOnly)
		}
	})

	t.Run("pause annotation presence (empty string) and reconciliationSuspended", func(t *testing.T) {
		pEmptyAnn := findByName(t, cps, "baseline")
		pEmptyAnn.SetAnnotations(map[string]string{PauseAnnotation: ""})
		got, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "ConfigMap",
			Namespace:       "platform-baseline",
			Name:            "platform-settings",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeA,
			OwnerKind:       "ClusterProfile",
			OwnerName:       "baseline",
			Summaries:       summaries,
			ClusterProfiles: []*unstructured.Unstructured{pEmptyAnn},
		})
		if len(got) != 1 || got[0].Evidence != EvidencePaused {
			t.Fatalf("empty pause annotation should yield paused, got %+v", got)
		}

		pSusp := findByName(t, cps, "baseline")
		_ = unstructured.SetNestedField(pSusp.Object, true, "status", "reconciliationSuspended")
		gotSusp, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "ConfigMap",
			Namespace:       "platform-baseline",
			Name:            "platform-settings",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeA,
			OwnerKind:       "ClusterProfile",
			OwnerName:       "baseline",
			Summaries:       summaries,
			ClusterProfiles: []*unstructured.Unstructured{pSusp},
		})
		if len(gotSusp) != 1 || gotSusp[0].Evidence != EvidencePaused {
			t.Fatalf("reconciliationSuspended should yield paused, got %+v", gotSusp)
		}
	})

	t.Run("deployedGVKs disambiguates Resources vs Kustomize and Removed is skipped", func(t *testing.T) {
		profile := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "both", "uid": "both-uid"},
		}}
		sum := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "both-sveltos-spoke-a",
				"namespace": "fleet",
				"ownerReferences": []any{
					map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "both", "uid": "both-uid"},
				},
			},
			"spec": map[string]any{
				"clusterName":      "spoke-a",
				"clusterNamespace": "fleet",
				"clusterType":      "Sveltos",
			},
			"status": map[string]any{
				"featureSummaries": []any{
					map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "resources failed"},
					map[string]any{"featureID": "Kustomize", "status": "Removed"},
				},
				"deployedGVKs": []any{
					map[string]any{"featureID": "Resources", "deployedGroupVersionKind": []any{"ConfigMap.v1."}},
					map[string]any{"featureID": "Kustomize", "deployedGroupVersionKind": []any{"Deployment.v1.apps"}},
				},
			},
		}}

		// ConfigMap uniquely maps to Resources -> Failed.
		gotCM, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "ConfigMap",
			Group:           "",
			Name:            "cm",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeA,
			OwnerKind:       "ClusterProfile",
			OwnerName:       "both",
			Summaries:       []*unstructured.Unstructured{sum},
			ClusterProfiles: []*unstructured.Unstructured{profile},
		})
		if len(gotCM) != 1 || gotCM[0].Evidence != EvidenceFailed || gotCM[0].Message != "resources failed" {
			t.Fatalf("ConfigMap disambiguation = %+v", gotCM)
		}

		// apps/Deployment uniquely maps to Kustomize (Removed) -> skipped.
		gotDep, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "Deployment",
			Group:           "apps",
			Name:            "app",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeA,
			OwnerKind:       "ClusterProfile",
			OwnerName:       "both",
			Summaries:       []*unstructured.Unstructured{sum},
			ClusterProfiles: []*unstructured.Unstructured{profile},
		})
		if len(gotDep) != 0 {
			t.Fatalf("Removed feature should be skipped, got %+v", gotDep)
		}

		// Unknown GVK (neither matched uniquely) stays managing.
		gotOther, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "Service",
			Group:           "",
			Name:            "svc",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeA,
			OwnerKind:       "ClusterProfile",
			OwnerName:       "both",
			Summaries:       []*unstructured.Unstructured{sum},
			ClusterProfiles: []*unstructured.Unstructured{profile},
		})
		if len(gotOther) != 1 || gotOther[0].Evidence != EvidenceManaging {
			t.Fatalf("ambiguous feature should stay managing, got %+v", gotOther)
		}

		// Two matching Resources entries in deployedGVKs stay ambiguous (managing).
		sumDupResources := sum.DeepCopy()
		_ = unstructured.SetNestedSlice(sumDupResources.Object, []any{
			map[string]any{"featureID": "Resources", "deployedGroupVersionKind": []any{"ConfigMap.v1."}},
			map[string]any{"featureID": "Resources", "deployedGroupVersionKind": []any{"ConfigMap.v1."}},
			map[string]any{"featureID": "Kustomize", "deployedGroupVersionKind": []any{"Deployment.v1.apps"}},
		}, "status", "deployedGVKs")
		gotDupRes, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "ConfigMap",
			Group:           "",
			Name:            "cm",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeA,
			OwnerKind:       "ClusterProfile",
			OwnerName:       "both",
			Summaries:       []*unstructured.Unstructured{sumDupResources},
			ClusterProfiles: []*unstructured.Unstructured{profile},
		})
		if len(gotDupRes) != 1 || gotDupRes[0].Evidence != EvidenceManaging {
			t.Fatalf("two matching Resources entries should be ambiguous (managing), got %+v", gotDupRes)
		}

		// Matching both Resources and Kustomize stays ambiguous (managing).
		sumBothMatch := sum.DeepCopy()
		_ = unstructured.SetNestedSlice(sumBothMatch.Object, []any{
			map[string]any{"featureID": "Resources", "deployedGroupVersionKind": []any{"ConfigMap.v1."}},
			map[string]any{"featureID": "Kustomize", "deployedGroupVersionKind": []any{"ConfigMap.v1."}},
		}, "status", "deployedGVKs")
		gotBothMatch, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "ConfigMap",
			Group:           "",
			Name:            "cm",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeA,
			OwnerKind:       "ClusterProfile",
			OwnerName:       "both",
			Summaries:       []*unstructured.Unstructured{sumBothMatch},
			ClusterProfiles: []*unstructured.Unstructured{profile},
		})
		if len(gotBothMatch) != 1 || gotBothMatch[0].Evidence != EvidenceManaging {
			t.Fatalf("Resources + Kustomize matching same GVK should be ambiguous (managing), got %+v", gotBothMatch)
		}

		// Removing feature or deletionTimestamp yields removing.
		sumRemoving := sum.DeepCopy()
		_ = unstructured.SetNestedSlice(sumRemoving.Object, []any{
			map[string]any{"featureID": "Resources", "status": "AgentRemoving"},
		}, "status", "featureSummaries")
		gotRem, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "ConfigMap",
			Name:            "cm",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeA,
			OwnerKind:       "ClusterProfile",
			OwnerName:       "both",
			Summaries:       []*unstructured.Unstructured{sumRemoving},
			ClusterProfiles: []*unstructured.Unstructured{profile},
		})
		if len(gotRem) != 1 || gotRem[0].Evidence != EvidenceRemoving {
			t.Fatalf("AgentRemoving should yield removing, got %+v", gotRem)
		}

		sumTerm := sum.DeepCopy()
		_ = unstructured.SetNestedField(sumTerm.Object, "2026-12-05T22:00:00Z", "metadata", "deletionTimestamp")
		_ = unstructured.SetNestedSlice(sumTerm.Object, []any{
			map[string]any{"featureID": "Resources", "status": "Provisioned"},
		}, "status", "featureSummaries")
		gotTerm, _ := EvaluateManagers(ManagersInput{
			SveltosClusters: registrations, SveltosClustersRead: fleetRead,
			Kind:            "ConfigMap",
			Name:            "cm",
			Targets:         []TargetKey{spokeA},
			AnnotatedTarget: &spokeA,
			OwnerKind:       "ClusterProfile",
			OwnerName:       "both",
			Summaries:       []*unstructured.Unstructured{sumTerm},
			ClusterProfiles: []*unstructured.Unstructured{profile},
		})
		if len(gotTerm) != 1 || gotTerm[0].Evidence != EvidenceRemoving {
			t.Fatalf("deletionTimestamp should yield removing, got %+v", gotTerm)
		}
	})
}

func TestEvaluateManagers_ReleaseFailureOverridesProvisionedAndRedactsClipsMessage(t *testing.T) {
	spokeA := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}
	fleetRead := ScopeReadFromCoverage(fleetCoverage())
	registrations := []*unstructured.Unstructured{makeReadySveltosCluster("fleet", "spoke-a", true, false)}
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "helm-app", "uid": "cp-helm"},
		"spec":       map[string]any{"syncMode": "Continuous"},
	}}
	longSecret := "helm upgrade failed: password=super-secret-value " + strings.Repeat("x", maxDiagnosticBytes+200)
	sum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "helm-app-sveltos-spoke-a", "uid": "sum-1",
			"ownerReferences": []any{map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "helm-app", "uid": "cp-helm",
			}},
		},
		"spec": map[string]any{
			"clusterNamespace": "fleet", "clusterName": "spoke-a", "clusterType": "Sveltos",
			"clusterProfileSpec": map[string]any{
				"syncMode": "Continuous",
				"helmCharts": []any{
					map[string]any{"releaseNamespace": "apps", "releaseName": "api", "chartName": "api"},
					map[string]any{"releaseNamespace": "apps", "releaseName": "ok", "chartName": "ok"},
				},
			},
		},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Helm", "status": "Provisioned"},
			},
			"helmReleaseSummaries": []any{
				map[string]any{"releaseNamespace": "apps", "releaseName": "api", "status": "Managing", "failureMessage": longSecret},
				map[string]any{"releaseNamespace": "apps", "releaseName": "ok", "status": "Managing"},
			},
		},
	}}
	redact := func(s string) string {
		return strings.ReplaceAll(s, "super-secret-value", "[REDACTED]")
	}

	gotFailed, _ := EvaluateManagers(ManagersInput{
		SveltosClusters: registrations, SveltosClustersRead: fleetRead,
		Helm:            true,
		Namespace:       "apps",
		Name:            "api",
		Targets:         []TargetKey{spokeA},
		Summaries:       []*unstructured.Unstructured{sum},
		ClusterProfiles: []*unstructured.Unstructured{profile},
		Redact:          redact,
	})
	if len(gotFailed) != 1 || gotFailed[0].Evidence != EvidenceFailed {
		t.Fatalf("release failure under Provisioned Helm feature = %+v, want EvidenceFailed", gotFailed)
	}
	if strings.Contains(gotFailed[0].Message, "super-secret-value") || !strings.Contains(gotFailed[0].Message, "[REDACTED]") {
		t.Fatalf("manager message was not redacted: %q", gotFailed[0].Message)
	}
	if len(gotFailed[0].Message) > maxDiagnosticBytes {
		t.Fatalf("manager message length = %d, want <= %d", len(gotFailed[0].Message), maxDiagnosticBytes)
	}

	gotOK, _ := EvaluateManagers(ManagersInput{
		SveltosClusters: registrations, SveltosClustersRead: fleetRead,
		Helm:            true,
		Namespace:       "apps",
		Name:            "ok",
		Targets:         []TargetKey{spokeA},
		Summaries:       []*unstructured.Unstructured{sum},
		ClusterProfiles: []*unstructured.Unstructured{profile},
		Redact:          redact,
	})
	if len(gotOK) != 1 || gotOK[0].Evidence != EvidenceProvisioned {
		t.Fatalf("healthy sibling under Provisioned Helm feature = %+v, want EvidenceProvisioned", gotOK)
	}
}

func TestEvaluateManagersGuardsRecreatedDeletedAndUnreadableRegistrations(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	target := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "prod"}

	regB := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "prod", "uid": "uid-B",
			"creationTimestamp": "2026-12-08T12:00:00Z",
		},
		"status": map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "app", "uid": "cp-1", "creationTimestamp": "2026-12-08T09:00:00Z"},
		"spec":     map[string]any{"syncMode": "Continuous"},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod", "uid": "uid-B"},
			},
		},
	}}
	sumOld := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterSummary",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "app-sveltos-prod", "uid": "sum-1",
			"creationTimestamp": "2026-12-08T10:00:00Z",
			"ownerReferences":   []any{map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-1"}},
		},
		"spec": map[string]any{"clusterNamespace": "fleet", "clusterName": "prod", "clusterType": "Sveltos"},
		"status": map[string]any{
			"featureSummaries":     []any{map[string]any{"featureID": "Helm", "status": "Provisioned", "lastAppliedTime": "2026-12-08T10:05:00Z"}},
			"helmReleaseSummaries": []any{map[string]any{"releaseNamespace": "apps", "releaseName": "api", "status": "Managing"}},
		},
	}}

	// 1. Reused summary predating recreated registration B is withheld and marked partial.
	gotPredating, partialPredating := EvaluateManagers(ManagersInput{
		Helm: true, Namespace: "apps", Name: "api", Targets: []TargetKey{target},
		Summaries: []*unstructured.Unstructured{sumOld}, ClusterProfiles: []*unstructured.Unstructured{cp},
		SveltosClusters: []*unstructured.Unstructured{regB}, SveltosClustersRead: allRead,
	})
	if len(gotPredating) != 0 || !partialPredating {
		t.Fatalf("predating summary = (%+v, partial=%v), want empty + partial=true", gotPredating, partialPredating)
	}

	// 2. Profile recording stale UID against live registration B is withheld and marked partial.
	cpStale := cp.DeepCopy()
	cpStale.Object["status"].(map[string]any)["matchingClusters"].([]any)[0].(map[string]any)["uid"] = "uid-A"
	sumFresh := sumOld.DeepCopy()
	sumFresh.Object["status"].(map[string]any)["featureSummaries"].([]any)[0].(map[string]any)["lastAppliedTime"] = "2026-12-08T12:05:00Z"
	gotMismatch, partialMismatch := EvaluateManagers(ManagersInput{
		Helm: true, Namespace: "apps", Name: "api", Targets: []TargetKey{target},
		Summaries: []*unstructured.Unstructured{sumFresh}, ClusterProfiles: []*unstructured.Unstructured{cpStale},
		SveltosClusters: []*unstructured.Unstructured{regB}, SveltosClustersRead: allRead,
	})
	if len(gotMismatch) != 0 || !partialMismatch {
		t.Fatalf("UID mismatch = (%+v, partial=%v), want empty + partial=true", gotMismatch, partialMismatch)
	}

	// 3. Uncovered registration read withholds match and marks partial.
	gotUnreadable, partialUnreadable := EvaluateManagers(ManagersInput{
		Helm: true, Namespace: "apps", Name: "api", Targets: []TargetKey{target},
		Summaries: []*unstructured.Unstructured{sumFresh}, ClusterProfiles: []*unstructured.Unstructured{cp},
	})
	if len(gotUnreadable) != 0 || !partialUnreadable {
		t.Fatalf("unreadable registration = (%+v, partial=%v), want empty + partial=true", gotUnreadable, partialUnreadable)
	}

	// 4. Covered absence (deleted registration) withholds stale summary without claiming partial.
	gotDeleted, partialDeleted := EvaluateManagers(ManagersInput{
		Helm: true, Namespace: "apps", Name: "api", Targets: []TargetKey{target},
		Summaries: []*unstructured.Unstructured{sumFresh}, ClusterProfiles: []*unstructured.Unstructured{cp},
		SveltosClustersRead: allRead,
	})
	if len(gotDeleted) != 0 || partialDeleted {
		t.Fatalf("deleted registration = (%+v, partial=%v), want empty + partial=false", gotDeleted, partialDeleted)
	}

	// 5. Post-recreation reconciled summary on current registration B returns EvidenceProvisioned.
	gotCurrent, partialCurrent := EvaluateManagers(ManagersInput{
		Helm: true, Namespace: "apps", Name: "api", Targets: []TargetKey{target},
		Summaries: []*unstructured.Unstructured{sumFresh}, ClusterProfiles: []*unstructured.Unstructured{cp},
		SveltosClusters: []*unstructured.Unstructured{regB}, SveltosClustersRead: allRead,
	})
	if len(gotCurrent) != 1 || gotCurrent[0].Evidence != EvidenceProvisioned || partialCurrent {
		t.Fatalf("current registration = (%+v, partial=%v), want provisioned + partial=false", gotCurrent, partialCurrent)
	}
}
