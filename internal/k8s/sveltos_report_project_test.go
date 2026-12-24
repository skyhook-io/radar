package k8s

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func setupSveltosProjectorCache(t *testing.T, syncGVRs []schema.GroupVersionResource, objs ...runtime.Object) *Connection {
	t.Helper()
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	profGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	repGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterreports"}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cpGVR:   "ClusterProfileList",
		profGVR: "ProfileList",
		sumGVR:  "ClusterSummaryList",
		repGVR:  "ClusterReportList",
	}, objs...)
	verbs := []string{"get", "list", "watch"}
	if err := InitTestDynamicResourceCache(dyn, []APIResource{
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterProfile", Name: "clusterprofiles", Namespaced: false, IsCRD: true, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "Profile", Name: "profiles", Namespaced: true, IsCRD: true, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterSummary", Name: "clustersummaries", Namespaced: true, IsCRD: true, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterReport", Name: "clusterreports", Namespaced: true, IsCRD: true, Verbs: verbs},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(ResetTestDynamicState)

	dc := GetDynamicResourceCache()
	for _, gvr := range syncGVRs {
		if err := dc.EnsureWatching(gvr); err != nil {
			t.Fatalf("EnsureWatching %s: %v", gvr.Resource, err)
		}
		if !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("%s cache did not sync", gvr.Resource)
		}
	}
	return Current()
}

func makeTestClusterReport(ns, name, clusterName, ownerKind, ownerName, ownerUID, cmDiff, errMsg string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterReport",
		"metadata": map[string]any{
			"name":      name,
			"namespace": ns,
			"labels":    map[string]any{"projectsveltos.io/cluster-type": "Sveltos"},
		},
		"spec": map[string]any{
			"clusterNamespace": ns,
			"clusterName":      clusterName,
		},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{
					"action":   "Update",
					"resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg"},
					"message":  "--- old\n+++ new\n-  val: " + cmDiff + "\n",
				},
				map[string]any{
					"action":   "Error",
					"resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "err-cfg"},
					"message":  errMsg,
				},
				map[string]any{
					"action":   "Update",
					"resource": map[string]any{"kind": "Secret", "namespace": "apps", "name": "sec"},
					"message":  "--- old\n+++ new\n-  token: super-secret-val\n",
				},
			},
		},
	}}
	if ownerKind != "" && ownerName != "" {
		u.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: sveltos.ConfigGroup + "/v1beta1",
			Kind:       ownerKind,
			Name:       ownerName,
			UID:        types.UID(ownerUID),
		}})
	}
	return u
}

func makeTestClusterSummary(ns, name, clusterName, ownerKind, ownerName, ownerUID string, embeddedSpec map[string]any) *unstructured.Unstructured {
	spec := map[string]any{
		"clusterNamespace": ns,
		"clusterName":      clusterName,
		"clusterType":      "Sveltos",
	}
	if embeddedSpec != nil {
		spec["clusterProfileSpec"] = embeddedSpec
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"name":      name,
			"namespace": ns,
		},
		"spec": spec,
	}}
	if ownerKind != "" && ownerName != "" {
		u.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: sveltos.ConfigGroup + "/v1beta1",
			Kind:       ownerKind,
			Name:       ownerName,
			UID:        types.UID(ownerUID),
		}})
	}
	return u
}

func marshalJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

func TestSveltosReportProjector_OwnerResolutionAndFallback(t *testing.T) {
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	profGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	allGVRs := []schema.GroupVersionResource{cpGVR, profGVR, sumGVR}

	plainSpec := map[string]any{
		"syncMode":   "DryRun",
		"policyRefs": []any{map[string]any{"kind": "ConfigMap", "namespace": "fleet", "name": "cfg"}},
	}
	secretSpec := map[string]any{
		"syncMode": "DryRun",
		"templateResourceRefs": []any{
			map[string]any{
				"identifier": "DBCreds",
				"resource":   map[string]any{"apiVersion": "v1", "kind": "Secret", "namespace": "fleet", "name": "db-creds"},
			},
		},
	}

	summaryOnlyChecker := ReportAccessChecker{
		Cached: func(_, resource, _, _ string) (bool, bool) {
			if resource == "clustersummaries" {
				return true, true
			}
			return false, false
		},
		Check: func(_ context.Context, _, resource, _, _ string) (bool, bool) {
			return resource == "clustersummaries", true
		},
	}

	t.Run("namespaced Profile owner plain and secret-source", func(t *testing.T) {
		plainProf := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "Profile",
			"metadata":   map[string]any{"name": "app-plain", "namespace": "fleet", "uid": "prof-plain-uid"},
			"spec":       plainSpec,
		}}
		secretProf := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "Profile",
			"metadata":   map[string]any{"name": "app-secret", "namespace": "fleet", "uid": "prof-secret-uid"},
			"spec":       secretSpec,
		}}
		// A plain profile without any matching ClusterSummary stays structure-only: the report may predate it.
		noSumConn := setupSveltosProjectorCache(t, allGVRs, plainProf)
		noSumRep := makeTestClusterReport("fleet", "p--app-plain--sveltos--spoke-a", "spoke-a", "Profile", "app-plain", "prof-plain-uid", "plain-cm-val", "plain-err-msg")
		if gotNoSum, d, _ := NewSveltosReportProjectorWithPolicy(noSumConn, "get", summaryOnlyChecker).ProjectWithPlanOptions(context.Background(), noSumRep); d.Detail == sveltos.PlanDetailFull || strings.Contains(marshalJSON(t, gotNoSum.Object), "plain-cm-val") {
			t.Fatalf("plain Profile with no ClusterSummary: detail=%q, want structure without diff text", d.Detail)
		}

		plainSum := makeTestClusterSummary("fleet", "p--app-plain--sveltos--spoke-a", "spoke-a", "Profile", "app-plain", "prof-plain-uid", plainSpec)
		conn := setupSveltosProjectorCache(t, allGVRs, plainProf, secretProf, plainSum)
		proj := NewSveltosReportProjectorWithPolicy(conn, "get", summaryOnlyChecker)

		plainRep := makeTestClusterReport("fleet", "p--app-plain--sveltos--spoke-a", "spoke-a", "Profile", "app-plain", "prof-plain-uid", "plain-cm-val", "plain-err-msg")
		gotPlain, detail, _ := proj.ProjectWithPlanOptions(context.Background(), plainRep)
		bodyPlain := marshalJSON(t, gotPlain.Object)
		if detail.Detail != sveltos.PlanDetailFull || !strings.Contains(bodyPlain, "plain-cm-val") || !strings.Contains(bodyPlain, "plain-err-msg") {
			t.Fatalf("plain Profile report: detail=%q body=%s, want full with ConfigMap diff", detail.Detail, bodyPlain)
		}
		if strings.Contains(bodyPlain, "super-secret-val") || !strings.Contains(bodyPlain, k8score.SveltosSecretDiffWithheld) {
			t.Fatalf("plain Profile report leaked Secret diff: %s", bodyPlain)
		}

		secretRep := makeTestClusterReport("fleet", "p--app-secret--sveltos--spoke-a", "spoke-a", "Profile", "app-secret", "prof-secret-uid", "secret-cm-val", "secret-err-msg")
		gotSecret, detail, _ := proj.ProjectWithPlanOptions(context.Background(), secretRep)
		bodySecret := marshalJSON(t, gotSecret.Object)
		if detail.Detail != sveltos.PlanDetailFull || !strings.Contains(bodySecret, k8score.SveltosSecretSourceWithheld) {
			t.Fatalf("secret Profile report: detail=%q body=%s, want secretSource withheld", detail.Detail, bodySecret)
		}
		if strings.Contains(bodySecret, "secret-cm-val") || strings.Contains(bodySecret, "secret-err-msg") {
			t.Fatalf("secret Profile report leaked ConfigMap diff or error: %s", bodySecret)
		}
	})

	t.Run("same-name profile with different UID does not count as owner", func(t *testing.T) {
		newCP := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "recreated", "uid": "new-uid"},
			"spec":       plainSpec,
		}}
		// Summary belonging to the new UID must not satisfy the old UID report either.
		newSummary := makeTestClusterSummary("fleet", "recreated-sveltos-spoke-a", "spoke-a", "ClusterProfile", "recreated", "new-uid", plainSpec)
		// Summary belonging to the old UID for spoke-b lets spoke-b fall back cleanly.
		oldSummaryB := makeTestClusterSummary("fleet", "recreated-sveltos-spoke-b", "spoke-b", "ClusterProfile", "recreated", "old-uid", plainSpec)

		conn := setupSveltosProjectorCache(t, allGVRs, newCP, newSummary, oldSummaryB)
		proj := NewSveltosReportProjectorWithPolicy(conn, "get", summaryOnlyChecker)

		staleRepA := makeTestClusterReport("fleet", "recreated--sveltos--spoke-a", "spoke-a", "ClusterProfile", "recreated", "old-uid", "old-diff-a", "old-err-a")
		gotA, detailA, _ := proj.ProjectWithPlanOptions(context.Background(), staleRepA)
		bodyA := marshalJSON(t, gotA.Object)
		if detailA.Detail != sveltos.PlanDetailStructure || strings.Contains(bodyA, "old-diff-a") || strings.Contains(bodyA, "old-err-a") || strings.Contains(bodyA, `"message"`) {
			t.Fatalf("mismatched UID without matching summary: detail=%q body=%s, want structure-only", detailA.Detail, bodyA)
		}

		staleRepB := makeTestClusterReport("fleet", "recreated--sveltos--spoke-b", "spoke-b", "ClusterProfile", "recreated", "old-uid", "old-diff-b", "old-err-b")
		gotB, detailB, _ := proj.ProjectWithPlanOptions(context.Background(), staleRepB)
		bodyB := marshalJSON(t, gotB.Object)
		if detailB.Detail != sveltos.PlanDetailFull || !strings.Contains(bodyB, "old-diff-b") {
			t.Fatalf("mismatched profile UID with matching summary fallback: detail=%q body=%s, want full", detailB.Detail, bodyB)
		}
	})

	t.Run("ClusterSummary fallback strictness", func(t *testing.T) {
		sumMatchingPlain := makeTestClusterSummary("fleet", "gone-plain-sveltos-spoke-a", "spoke-a", "ClusterProfile", "gone-plain", "uid-match", plainSpec)
		sumMatchingNoSpec := makeTestClusterSummary("fleet", "gone-nospec-sveltos-spoke-a", "spoke-a", "ClusterProfile", "gone-nospec", "uid-nospec", nil)
		sumEmptyUID := makeTestClusterSummary("fleet", "gone-empty-sveltos-spoke-a", "spoke-a", "ClusterProfile", "gone-empty", "", plainSpec)
		sumMatchingSecret := makeTestClusterSummary("fleet", "gone-secret-sveltos-spoke-a", "spoke-a", "ClusterProfile", "gone-secret", "uid-secret", secretSpec)

		conn := setupSveltosProjectorCache(t, allGVRs, sumMatchingPlain, sumMatchingNoSpec, sumEmptyUID, sumMatchingSecret)
		proj := NewSveltosReportProjectorWithPolicy(conn, "get", summaryOnlyChecker)

		// Admitted: non-empty matching UID + embedded clusterProfileSpec.
		repMatch := makeTestClusterReport("fleet", "gone-plain--sveltos--spoke-a", "spoke-a", "ClusterProfile", "gone-plain", "uid-match", "fallback-ok-diff", "fallback-ok-err")
		gotMatch, detail, _ := proj.ProjectWithPlanOptions(context.Background(), repMatch)
		bodyMatch := marshalJSON(t, gotMatch.Object)
		if detail.Detail != sveltos.PlanDetailFull || !strings.Contains(bodyMatch, "fallback-ok-diff") {
			t.Fatalf("matching UID + spec fallback: detail=%q body=%s, want full", detail.Detail, bodyMatch)
		}

		// Withheld: matching UID + embedded clusterProfileSpec reading a Secret.
		repSecret := makeTestClusterReport("fleet", "gone-secret--sveltos--spoke-a", "spoke-a", "ClusterProfile", "gone-secret", "uid-secret", "fallback-sec-diff", "fallback-sec-err")
		gotSecret, detail, _ := proj.ProjectWithPlanOptions(context.Background(), repSecret)
		bodySecret := marshalJSON(t, gotSecret.Object)
		if detail.Detail != sveltos.PlanDetailFull || !strings.Contains(bodySecret, k8score.SveltosSecretSourceWithheld) || strings.Contains(bodySecret, "fallback-sec-diff") {
			t.Fatalf("matching UID + secret spec fallback: detail=%q body=%s, want secretSource withheld", detail.Detail, bodySecret)
		}

		// Structure-only: matching UID but spec.clusterProfileSpec absent.
		repNoSpec := makeTestClusterReport("fleet", "gone-nospec--sveltos--spoke-a", "spoke-a", "ClusterProfile", "gone-nospec", "uid-nospec", "nospec-diff", "nospec-err")
		gotNoSpec, detail, _ := proj.ProjectWithPlanOptions(context.Background(), repNoSpec)
		bodyNoSpec := marshalJSON(t, gotNoSpec.Object)
		if detail.Detail != sveltos.PlanDetailStructure || strings.Contains(bodyNoSpec, "nospec-diff") || strings.Contains(bodyNoSpec, `"message"`) {
			t.Fatalf("missing clusterProfileSpec fallback: detail=%q body=%s, want structure-only", detail.Detail, bodyNoSpec)
		}

		// Structure-only: empty owner UID on both report and summary, even with spec.clusterProfileSpec present.
		repEmptyUID := makeTestClusterReport("fleet", "gone-empty--sveltos--spoke-a", "spoke-a", "ClusterProfile", "gone-empty", "", "empty-uid-diff", "empty-uid-err")
		gotEmptyUID, detail, _ := proj.ProjectWithPlanOptions(context.Background(), repEmptyUID)
		bodyEmptyUID := marshalJSON(t, gotEmptyUID.Object)
		if detail.Detail != sveltos.PlanDetailStructure || strings.Contains(bodyEmptyUID, "empty-uid-diff") || strings.Contains(bodyEmptyUID, `"message"`) {
			t.Fatalf("empty UID fallback: detail=%q body=%s, want structure-only", detail.Detail, bodyEmptyUID)
		}

		// Structure-only: report has non-empty UID while summary has empty UID.
		repNonEmptyVsEmptySum := makeTestClusterReport("fleet", "gone-empty--sveltos--spoke-a", "spoke-a", "ClusterProfile", "gone-empty", "some-uid", "empty-sum-uid-diff", "empty-sum-uid-err")
		gotMismatch, detail, _ := proj.ProjectWithPlanOptions(context.Background(), repNonEmptyVsEmptySum)
		bodyMismatch := marshalJSON(t, gotMismatch.Object)
		if detail.Detail != sveltos.PlanDetailStructure || strings.Contains(bodyMismatch, "empty-sum-uid-diff") || strings.Contains(bodyMismatch, `"message"`) {
			t.Fatalf("empty summary UID fallback: detail=%q body=%s, want structure-only", detail.Detail, bodyMismatch)
		}
	})

	t.Run("profile no longer reads Secret but ClusterSummary spec copy still does", func(t *testing.T) {
		editedCP := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "edited-prof", "uid": "edited-uid"},
			"spec":       plainSpec,
		}}
		staleSummary := makeTestClusterSummary("fleet", "edited-prof-sveltos-spoke-a", "spoke-a", "ClusterProfile", "edited-prof", "edited-uid", secretSpec)
		conn := setupSveltosProjectorCache(t, allGVRs, editedCP, staleSummary)
		proj := NewSveltosReportProjectorWithPolicy(conn, "get", summaryOnlyChecker)

		rep := makeTestClusterReport("fleet", "edited-prof--sveltos--spoke-a", "spoke-a", "ClusterProfile", "edited-prof", "edited-uid", "edited-cm-diff", "edited-err-msg")
		got, detail, _ := proj.ProjectWithPlanOptions(context.Background(), rep)
		body := marshalJSON(t, got.Object)
		if detail.Detail != sveltos.PlanDetailFull || !strings.Contains(body, k8score.SveltosSecretSourceWithheld) {
			t.Fatalf("stale secret summary spec: detail=%q body=%s, want secretSource withheld", detail.Detail, body)
		}
		if strings.Contains(body, "edited-cm-diff") || strings.Contains(body, "edited-err-msg") {
			t.Fatalf("stale secret summary spec leaked diff or message: %s", body)
		}
	})

	t.Run("cold profile lookup honors canceled context", func(t *testing.T) {
		cp := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "cold-prof", "uid": "cold-uid"},
			"spec":       plainSpec,
		}}
		// Do not sync clusterprofiles or clustersummaries before calling ProjectWithPlanOptions.
		conn := setupSveltosProjectorCache(t, nil, cp)
		proj := NewSveltosReportProjectorWithPolicy(conn, "get", summaryOnlyChecker)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		rep := makeTestClusterReport("fleet", "cold-prof--sveltos--spoke-a", "spoke-a", "ClusterProfile", "cold-prof", "cold-uid", "cold-diff", "cold-err")
		got, detail, _ := proj.ProjectWithPlanOptions(ctx, rep)
		body := marshalJSON(t, got.Object)
		if detail.Detail != sveltos.PlanDetailStructure || strings.Contains(body, "cold-diff") || strings.Contains(body, `"message"`) {
			t.Fatalf("canceled cold lookup: detail=%q body=%s, want structure-only", detail.Detail, body)
		}
	})
}
