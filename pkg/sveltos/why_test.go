package sveltos

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type eksWhyFixture struct {
	Profiles           []map[string]any `json:"profiles"`
	NamespacedProfiles []map[string]any `json:"namespacedProfiles"`
	Summaries          []map[string]any `json:"summaries"`
	Clusters           []map[string]any `json:"clusters"`
	ClusterSets        []map[string]any `json:"clusterSets"`
}

func loadWhyFixture(t *testing.T) (cps, ps, summaries, clusters, clusterSets []*unstructured.Unstructured) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "sveltos-v1.18-eks.json"))
	if err != nil {
		t.Fatalf("read eks fixture: %v", err)
	}
	var b eksWhyFixture
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("unmarshal eks fixture: %v", err)
	}
	toUnstructured := func(in []map[string]any) []*unstructured.Unstructured {
		out := make([]*unstructured.Unstructured, 0, len(in))
		for _, m := range in {
			out = append(out, &unstructured.Unstructured{Object: m})
		}
		return out
	}
	return toUnstructured(b.Profiles), toUnstructured(b.NamespacedProfiles), toUnstructured(b.Summaries), toUnstructured(b.Clusters), toUnstructured(b.ClusterSets)
}

func strPtr(s string) *string { return &s }

func findUnstructured(t *testing.T, items []*unstructured.Unstructured, name string) *unstructured.Unstructured {
	t.Helper()
	for _, u := range items {
		if u.GetName() == name {
			return u
		}
	}
	t.Fatalf("object %q not found in fixture", name)
	return nil
}

func TestExplainTargeting(t *testing.T) {
	cps, _, summaries, clusters, clusterSets := loadWhyFixture(t)
	spokeA := findUnstructured(t, clusters, "spoke-a")
	spokeB := findUnstructured(t, clusters, "spoke-b")
	refA := Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}
	refB := Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-b"}
	baseProfile := func(spec, status map[string]any) *unstructured.Unstructured {
		obj := map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "test"},
		}
		if spec != nil {
			obj["spec"] = spec
		}
		if status != nil {
			obj["status"] = status
		}
		return &unstructured.Unstructured{Object: obj}
	}
	clusterScopeRead := ScopeRead{Complete: true, ClusterComplete: true}
	fleetScopeRead := ScopeRead{Covers: func(ns string) bool { return ns == "fleet" }}

	t.Run("explains prod-only on EKS fixture clause by clause", func(t *testing.T) {
		prod := findUnstructured(t, cps, "prod-only")
		got := ExplainTargeting(TargetingInput{
			Profile:             prod,
			Cluster:             refA,
			Registration:        spokeA,
			SiblingProfilesRead: clusterScopeRead,
		})
		if got.Verdict != VerdictNoMatch || got.Recorded != RecordedNoMatch || got.Reason != "Selector env In [prod] · cluster has env=demo" {
			t.Fatalf("got = %+v", got)
		}
		wantCheck := TargetingCheck{Result: VerdictMatch, Kind: "selector", Key: "region", Text: "Selector region Exists · cluster has region=us-east-1"}
		if !slices.Contains(got.Checks.Items, wantCheck) {
			t.Fatalf("checks %+v missing %+v", got.Checks.Items, wantCheck)
		}
	})

	t.Run("ClusterSet selection, unread scope vs missing set", func(t *testing.T) {
		prof := findUnstructured(t, cps, "tier1-observability")
		gotA := ExplainTargeting(TargetingInput{
			Profile:             prof,
			Cluster:             refA,
			Registration:        spokeA,
			Sets:                clusterSets,
			SiblingProfilesRead: clusterScopeRead,
		})
		if gotA.Verdict != VerdictMatch || gotA.Recorded != RecordedMatch || gotA.Reason != "ClusterSet tier-1 selected this cluster" {
			t.Fatalf("spokeA = %+v", gotA)
		}
		gotB := ExplainTargeting(TargetingInput{
			Profile:             prof,
			Cluster:             refB,
			Registration:        spokeB,
			Sets:                clusterSets,
			SiblingProfilesRead: clusterScopeRead,
		})
		if gotB.Verdict != VerdictNoMatch || gotB.Reason != "ClusterSet tier-1 did not select this cluster" {
			t.Fatalf("spokeB = %+v", gotB)
		}
		gotUnread := ExplainTargeting(TargetingInput{
			Profile:             prof,
			Cluster:             refB,
			SiblingProfilesRead: clusterScopeRead,
		})
		if gotUnread.Verdict != VerdictUnknown || gotUnread.Reason != "Radar couldn't read ClusterSet tier-1" {
			t.Fatalf("unread = %+v", gotUnread)
		}
		gotMissing := ExplainTargeting(TargetingInput{
			Profile:             prof,
			Cluster:             refB,
			SetRead:             clusterScopeRead,
			SiblingProfilesRead: clusterScopeRead,
		})
		if gotMissing.Verdict != VerdictNoMatch || gotMissing.Reason != "ClusterSet tier-1 was not found" {
			t.Fatalf("missing = %+v", gotMissing)
		}
	})

	t.Run("selector operators table", func(t *testing.T) {
		cases := []struct {
			op      string
			key     string
			values  []any
			verdict TargetingVerdict
		}{
			{"In", "env", []any{"demo"}, VerdictMatch},
			{"In", "env", []any{"prod"}, VerdictNoMatch},
			{"NotIn", "env", []any{"prod"}, VerdictMatch},
			{"NotIn", "env", []any{"demo"}, VerdictNoMatch},
			{"NotIn", "missing", []any{"prod"}, VerdictMatch},
			{"Exists", "env", nil, VerdictMatch},
			{"Exists", "missing", nil, VerdictNoMatch},
			{"DoesNotExist", "env", nil, VerdictNoMatch},
			{"DoesNotExist", "missing", nil, VerdictMatch},
		}
		for _, tc := range cases {
			expr := map[string]any{"key": tc.key, "operator": tc.op}
			if tc.values != nil {
				expr["values"] = tc.values
			}
			p := baseProfile(map[string]any{
				"clusterSelector": map[string]any{"matchExpressions": []any{expr}},
			}, nil)
			got := ExplainTargeting(TargetingInput{Profile: p, Cluster: refA, Registration: spokeA, SiblingProfilesRead: clusterScopeRead})
			if got.Verdict != tc.verdict {
				t.Fatalf("op=%s key=%s vals=%v: got %q, want %q (reason=%q)", tc.op, tc.key, tc.values, got.Verdict, tc.verdict, got.Reason)
			}
		}
	})

	t.Run("invalid selector clauses abort whole profile before refs and sets", func(t *testing.T) {
		cases := []struct {
			name        string
			selector    map[string]any
			expectCheck string
		}{
			{
				"unsupported operator",
				map[string]any{"matchExpressions": []any{map[string]any{"key": "env", "operator": "Gt", "values": []any{"1"}}}},
				"Selector env Gt [1] cannot be evaluated",
			},
			{
				"empty key",
				map[string]any{"matchExpressions": []any{map[string]any{"key": "", "operator": "Exists"}}},
				"Selector  Exists cannot be evaluated",
			},
			{
				"In without values",
				map[string]any{"matchExpressions": []any{map[string]any{"key": "env", "operator": "In"}}},
				"Selector env In cannot be evaluated",
			},
			{
				"NotIn without values",
				map[string]any{"matchExpressions": []any{map[string]any{"key": "env", "operator": "NotIn", "values": []any{}}}},
				"Selector env NotIn cannot be evaluated",
			},
			{
				"Exists with values",
				map[string]any{"matchExpressions": []any{map[string]any{"key": "env", "operator": "Exists", "values": []any{"demo"}}}},
				"Selector env Exists [demo] cannot be evaluated",
			},
			{
				"DoesNotExist with values",
				map[string]any{"matchExpressions": []any{map[string]any{"key": "env", "operator": "DoesNotExist", "values": []any{"demo"}}}},
				"Selector env DoesNotExist [demo] cannot be evaluated",
			},
			{
				"invalid label value in matchLabels",
				map[string]any{"matchLabels": map[string]any{"env": "bad value!"}},
				"Selector env In [bad value!] cannot be evaluated",
			},
			{
				"invalid label value in matchExpressions",
				map[string]any{"matchExpressions": []any{map[string]any{"key": "env", "operator": "In", "values": []any{"-leading-dash"}}}},
				"Selector env In [-leading-dash] cannot be evaluated",
			},
			{
				"invalid label key",
				map[string]any{"matchLabels": map[string]any{"bad key!": "demo"}},
				"Selector bad key! In [demo] cannot be evaluated",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				p := baseProfile(map[string]any{"clusterSelector": tc.selector}, nil)
				got := ExplainTargeting(TargetingInput{Profile: p, Cluster: refA, Registration: spokeA, SiblingProfilesRead: clusterScopeRead})
				if got.Verdict != VerdictUnknown || got.Reason != invalidSelectorReason {
					t.Fatalf("got verdict=%q reason=%q, want unknown / %q", got.Verdict, got.Reason, invalidSelectorReason)
				}
				if len(got.Checks.Items) == 0 || got.Checks.Items[0].Text != tc.expectCheck {
					t.Fatalf("checks = %+v, want first check %q", got.Checks.Items, tc.expectCheck)
				}
			})
		}

		// Valid mismatching clause (env=prod) + invalid clause (region In []) -> whole profile is unknown,
		// both without and with an explicit clusterRef or matching ClusterSet.
		mixedSel := map[string]any{
			"matchLabels":      map[string]any{"env": "prod"},
			"matchExpressions": []any{map[string]any{"key": "region", "operator": "In", "values": []any{}}},
		}
		pMixed := baseProfile(map[string]any{"clusterSelector": mixedSel}, nil)
		gotMixed := ExplainTargeting(TargetingInput{Profile: pMixed, Cluster: refA, Registration: spokeA, SiblingProfilesRead: clusterScopeRead})
		if gotMixed.Verdict != VerdictUnknown || gotMixed.Reason != invalidSelectorReason {
			t.Fatalf("mixed invalid selector without ref = %+v, want unknown", gotMixed)
		}

		pMixedWithRefAndSet := baseProfile(map[string]any{
			"clusterSelector": mixedSel,
			"clusterRefs": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
			"setRefs": []any{"tier-1"},
		}, nil)
		gotWithRef := ExplainTargeting(TargetingInput{
			Profile:             pMixedWithRefAndSet,
			Cluster:             refA,
			Registration:        spokeA,
			Sets:                clusterSets,
			SetRead:             clusterScopeRead,
			SiblingProfilesRead: clusterScopeRead,
		})
		if gotWithRef.Verdict != VerdictUnknown || gotWithRef.Reason != invalidSelectorReason || gotWithRef.Disagreement {
			t.Fatalf("mixed invalid selector with explicit ref + set = %+v, want unknown", gotWithRef)
		}
	})

	t.Run("AND across matchLabels and matchExpressions and unread vs absent labels", func(t *testing.T) {
		p := baseProfile(map[string]any{
			"clusterSelector": map[string]any{
				"matchLabels":      map[string]any{"env": "prod"},
				"matchExpressions": []any{map[string]any{"key": "region", "operator": "Exists"}},
			},
		}, nil)
		if got := ExplainTargeting(TargetingInput{Profile: p, Cluster: refA, Registration: spokeA, SiblingProfilesRead: clusterScopeRead}); got.Verdict != VerdictNoMatch {
			t.Fatalf("expected noMatch, got %+v", got)
		}
		if got := ExplainTargeting(TargetingInput{Profile: p, Cluster: refA, SiblingProfilesRead: clusterScopeRead}); got.Verdict != VerdictUnknown {
			t.Fatalf("expected unknown without registration, got %+v", got)
		}
		noLabels := spokeA.DeepCopy()
		noLabels.SetLabels(nil)
		got := ExplainTargeting(TargetingInput{Profile: p, Cluster: refA, Registration: noLabels, SiblingProfilesRead: clusterScopeRead})
		if !strings.Contains(got.Reason, "cluster has no env label") {
			t.Fatalf("expected absent label reason, got %q", got.Reason)
		}
	})

	t.Run("explicit clusterRefs match independently of selector readiness and registration access", func(t *testing.T) {
		if got := ExplainTargeting(TargetingInput{Profile: baseProfile(nil, nil), Cluster: refA, SiblingProfilesRead: clusterScopeRead}); got.Verdict != VerdictNoMatch || got.Reason != "Empty selector matches no clusters" {
			t.Fatalf("empty profile = %+v", got)
		}
		p := baseProfile(map[string]any{
			"clusterRefs": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
			"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}},
		}, nil)
		if got := ExplainTargeting(TargetingInput{Profile: p, Cluster: refA, SiblingProfilesRead: clusterScopeRead}); got.Verdict != VerdictMatch || got.Reason != "Cluster is explicitly referenced" {
			t.Fatalf("explicit match without reg = %+v", got)
		}
		unready := spokeA.DeepCopy()
		unready.Object["status"] = map[string]any{}
		if got := ExplainTargeting(TargetingInput{Profile: p, Cluster: refA, Registration: unready, SiblingProfilesRead: clusterScopeRead}); got.Verdict != VerdictMatch {
			t.Fatalf("explicit match on unready = %+v", got)
		}
		capiSame := Ref{Group: CAPIGroup, Kind: "Cluster", Namespace: "fleet", Name: "spoke-a"}
		if got := ExplainTargeting(TargetingInput{Profile: p, Cluster: capiSame, SiblingProfilesRead: clusterScopeRead}); got.Verdict != VerdictUnknown {
			t.Fatalf("capi ref with selector + unread reg = %+v", got)
		}
		pRefOnly := baseProfile(map[string]any{
			"clusterRefs": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
		}, nil)
		if got := ExplainTargeting(TargetingInput{Profile: pRefOnly, Cluster: capiSame, SiblingProfilesRead: clusterScopeRead}); got.Verdict != VerdictNoMatch {
			t.Fatalf("capi ref not in clusterRefs = %+v", got)
		}
	})

	t.Run("Profile restricts matches, clusterRefs, and Set lookups to Profile namespace", func(t *testing.T) {
		prof := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "Profile",
			"metadata":   map[string]any{"name": "test", "namespace": "fleet"},
			"spec":       map[string]any{"setRefs": []any{"test"}},
		}}
		otherSet := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "Set",
			"metadata":   map[string]any{"name": "test", "namespace": "other"},
			"status": map[string]any{
				"selectedClusterRefs": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				},
			},
		}}
		gotWrongNS := ExplainTargeting(TargetingInput{Profile: prof, Cluster: refA, Sets: []*unstructured.Unstructured{otherSet}, SetRead: fleetScopeRead, SiblingProfilesRead: fleetScopeRead})
		if gotWrongNS.Verdict != VerdictNoMatch || gotWrongNS.Reason != "Set fleet/test was not found" {
			t.Fatalf("wrong-ns set = %+v", gotWrongNS)
		}
		gotUnreadNS := ExplainTargeting(TargetingInput{Profile: prof, Cluster: refA, Sets: []*unstructured.Unstructured{otherSet}, SiblingProfilesRead: fleetScopeRead})
		if gotUnreadNS.Verdict != VerdictUnknown || gotUnreadNS.Reason != "Radar couldn't read Set fleet/test" {
			t.Fatalf("unread-ns set = %+v", gotUnreadNS)
		}
		fleetSet := otherSet.DeepCopy()
		fleetSet.SetNamespace("fleet")
		if got := ExplainTargeting(TargetingInput{Profile: prof, Cluster: refA, Sets: []*unstructured.Unstructured{fleetSet}, SiblingProfilesRead: fleetScopeRead}); got.Verdict != VerdictMatch {
			t.Fatalf("same-ns set = %+v", got)
		}
		outsideRef := Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "other", Name: "spoke-a"}
		profWithOutside := prof.DeepCopy()
		profWithOutside.Object["spec"] = map[string]any{
			"clusterRefs": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "other", "name": "spoke-a"},
			},
		}
		gotOutside := ExplainTargeting(TargetingInput{Profile: profWithOutside, Cluster: outsideRef, Sets: []*unstructured.Unstructured{fleetSet}, SiblingProfilesRead: fleetScopeRead})
		if gotOutside.Verdict != VerdictNoMatch || gotOutside.Reason != "Profile only targets clusters in fleet · this cluster is in other" {
			t.Fatalf("namespace block = %+v", gotOutside)
		}
		for _, refNS := range []string{"", "other"} {
			pForce := prof.DeepCopy()
			pForce.Object["spec"] = map[string]any{
				"clusterRefs": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": refNS, "name": "spoke-a"},
				},
			}
			got := ExplainTargeting(TargetingInput{Profile: pForce, Cluster: refA, SiblingProfilesRead: fleetScopeRead})
			if got.Verdict != VerdictMatch || got.Reason != "Cluster is explicitly referenced" {
				t.Fatalf("forced ns %q = %+v", refNS, got)
			}
		}
	})

	t.Run("reverse dependsOn respects optional autoDeployDependencies and incomplete sibling reads", func(t *testing.T) {
		dep := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "dependent"},
			"spec":       map[string]any{"dependsOn": []any{"test"}},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				},
			},
		}}
		recorded := baseProfile(nil, map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
		})
		gotMatch := ExplainTargeting(TargetingInput{
			Profile:             recorded,
			Cluster:             refA,
			RelatedProfiles:     []*unstructured.Unstructured{dep},
			SiblingProfilesRead: clusterScopeRead,
		})
		if gotMatch.Verdict != VerdictMatch || gotMatch.Recorded != RecordedMatch || gotMatch.Disagreement ||
			!strings.Contains(gotMatch.Reason, "dependent depends on this profile and targets this cluster") {
			t.Fatalf("reverse dependsOn default = %+v", gotMatch)
		}
		// Incomplete sibling read: even with empty RelatedProfiles and recorded match,
		// verdict stays unknown (never a false noMatch or disagreement).
		gotIncompleteSiblings := ExplainTargeting(TargetingInput{
			Profile: recorded,
			Cluster: refA,
		})
		if gotIncompleteSiblings.Verdict != VerdictUnknown || gotIncompleteSiblings.Disagreement ||
			!strings.Contains(gotIncompleteSiblings.Reason, "reverse dependencies") {
			t.Fatalf("incomplete sibling read = %+v, want unknown without disagreement", gotIncompleteSiblings)
		}
		// Unrecorded reverse-dependsOn match surfaces disagreement and --auto-deploy-dependencies=false caveat.
		gotDisagree := ExplainTargeting(TargetingInput{
			Profile:             baseProfile(nil, nil),
			Cluster:             refA,
			RelatedProfiles:     []*unstructured.Unstructured{dep},
			SiblingProfilesRead: clusterScopeRead,
		})
		if gotDisagree.Verdict != VerdictMatch || !gotDisagree.Disagreement ||
			!slices.ContainsFunc(gotDisagree.Checks.Items, func(c TargetingCheck) bool {
				return strings.Contains(c.Text, "--auto-deploy-dependencies=false")
			}) {
			t.Fatalf("unrecorded reverse dependsOn = %+v, want match + disagreement + flag caveat", gotDisagree)
		}
		if got := ExplainTargeting(TargetingInput{
			Profile:             baseProfile(nil, nil),
			Cluster:             refB,
			RelatedProfiles:     []*unstructured.Unstructured{dep},
			SiblingProfilesRead: clusterScopeRead,
		}); got.Verdict != VerdictNoMatch {
			t.Fatalf("other cluster = %+v", got)
		}
		nsDep := dep.DeepCopy()
		nsDep.SetKind("Profile")
		nsDep.SetNamespace("fleet")
		if got := ExplainTargeting(TargetingInput{
			Profile:             baseProfile(nil, nil),
			Cluster:             refA,
			RelatedProfiles:     []*unstructured.Unstructured{nsDep},
			SiblingProfilesRead: clusterScopeRead,
		}); got.Verdict != VerdictNoMatch {
			t.Fatalf("mismatched kind dependent = %+v", got)
		}
	})

	t.Run("terminating profile reports being deleted and is never a disagreement", func(t *testing.T) {
		p := baseProfile(map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}}}, nil)
		_ = unstructured.SetNestedField(p.Object, "2026-12-06T12:00:00Z", "metadata", "deletionTimestamp")
		got := ExplainTargeting(TargetingInput{
			Profile:             p,
			Cluster:             refA,
			Registration:        spokeA,
			SiblingProfilesRead: clusterScopeRead,
		})
		if got.Verdict != VerdictNoMatch || got.Disagreement || !strings.Contains(got.Reason, "being deleted") {
			t.Fatalf("terminating unrecorded profile = %+v, want noMatch 'being deleted' without disagreement", got)
		}
		pRecorded := p.DeepCopy()
		pRecorded.Object["status"] = map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			},
		}
		gotRec := ExplainTargeting(TargetingInput{
			Profile:             pRecorded,
			Cluster:             refA,
			Registration:        spokeA,
			SiblingProfilesRead: clusterScopeRead,
		})
		if gotRec.Verdict != VerdictNoMatch || gotRec.Disagreement || !strings.Contains(gotRec.Reason, "being deleted") {
			t.Fatalf("terminating recorded profile = %+v, want noMatch 'being deleted' without disagreement", gotRec)
		}
	})

	t.Run("readiness, deletion, pause, summaryPaused, and disconnect flags", func(t *testing.T) {
		p := baseProfile(map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}}}, nil)

		unready := spokeA.DeepCopy()
		unready.Object["status"] = map[string]any{}
		if got := ExplainTargeting(TargetingInput{Profile: p, Cluster: refA, Registration: unready, SiblingProfilesRead: clusterScopeRead}); got.Verdict != VerdictNoMatch || got.Reason != "Cluster is not ready" {
			t.Fatalf("unready = %+v", got)
		}

		deleting := spokeA.DeepCopy()
		_ = unstructured.SetNestedField(deleting.Object, "2026-12-05T12:00:00Z", "metadata", "deletionTimestamp")
		if got := ExplainTargeting(TargetingInput{Profile: p, Cluster: refA, Registration: deleting, SiblingProfilesRead: clusterScopeRead}); got.Verdict != VerdictNoMatch || got.Reason != "Cluster is being deleted" {
			t.Fatalf("deleting = %+v", got)
		}

		pausedDown := spokeA.DeepCopy()
		_ = unstructured.SetNestedField(pausedDown.Object, "Down", "status", "connectionStatus")
		_ = unstructured.SetNestedField(pausedDown.Object, true, "spec", "paused")
		pausedSummary := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":        "test-sveltos-spoke-a",
				"namespace":   "fleet",
				"annotations": map[string]any{CAPIPauseAnnotation: ""},
			},
		}}
		got := ExplainTargeting(TargetingInput{
			Profile:             p,
			Cluster:             refA,
			Registration:        pausedDown,
			Summary:             pausedSummary,
			SiblingProfilesRead: clusterScopeRead,
		})
		if got.Verdict != VerdictMatch || !got.ClusterPaused || !got.Disconnected || !got.SummaryPaused {
			t.Fatalf("paused+down+summaryPaused = %+v", got)
		}
		// profile.projectsveltos.io/paused copied onto ClusterSummary does NOT pause the summary.
		profileAnnSummary := pausedSummary.DeepCopy()
		profileAnnSummary.SetAnnotations(map[string]string{PauseAnnotation: "true"})
		gotCopiedAnn := ExplainTargeting(TargetingInput{
			Profile:             p,
			Cluster:             refA,
			Registration:        pausedDown,
			Summary:             profileAnnSummary,
			SiblingProfilesRead: clusterScopeRead,
		})
		if gotCopiedAnn.SummaryPaused {
			t.Fatalf("profile pause annotation on ClusterSummary should not set SummaryPaused: %+v", gotCopiedAnn)
		}
	})

	t.Run("Cluster API v1beta2 initialization, onboarding annotation, and CAPI paused annotation", func(t *testing.T) {
		capiRef := Ref{Group: CAPIGroup, Kind: "Cluster", Namespace: "fleet", Name: "capi"}
		mkCAPI := func(apiVer string, status map[string]any, anns map[string]any) *unstructured.Unstructured {
			meta := map[string]any{
				"name":      "capi",
				"namespace": "fleet",
				"labels":    map[string]any{"env": "demo"},
			}
			if anns != nil {
				meta["annotations"] = anns
			}
			return &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": apiVer,
				"kind":       "Cluster",
				"metadata":   meta,
				"status":     status,
			}}
		}
		p := baseProfile(map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}}}, nil)
		initCond := map[string]any{"conditions": []any{map[string]any{"type": "ControlPlaneInitialized", "status": "True"}}}
		reg := mkCAPI(CAPIGroup+"/v1beta2", initCond, map[string]any{"onboard": "", CAPIPauseAnnotation: ""})

		// Matching CAPI cluster resolves to Match (default --capi-onboard-annotation="")
		// and flags disagreement with a --capi-onboard-annotation caveat when unrecorded.
		gotMatch := ExplainTargeting(TargetingInput{Profile: p, Cluster: capiRef, Registration: reg, SiblingProfilesRead: clusterScopeRead})
		if gotMatch.Verdict != VerdictMatch || !gotMatch.ClusterPaused || !gotMatch.Disagreement ||
			!slices.ContainsFunc(gotMatch.Checks.Items, func(c TargetingCheck) bool {
				return strings.Contains(c.Text, "--capi-onboard-annotation")
			}) {
			t.Fatalf("capi match + disagreement + paused annotation = %+v", gotMatch)
		}
		regInitField := mkCAPI(CAPIGroup+"/v1beta2", map[string]any{"initialization": map[string]any{"controlPlaneInitialized": true}}, nil)
		if got := ExplainTargeting(TargetingInput{Profile: p, Cluster: capiRef, Registration: regInitField, SiblingProfilesRead: clusterScopeRead}); got.Verdict != VerdictMatch || got.ClusterPaused {
			t.Fatalf("capi init field match = %+v", got)
		}
		regUninit := mkCAPI(CAPIGroup+"/v1beta2", map[string]any{}, nil)
		if got := ExplainTargeting(TargetingInput{Profile: p, Cluster: capiRef, Registration: regUninit, SiblingProfilesRead: clusterScopeRead}); got.Verdict != VerdictNoMatch {
			t.Fatalf("capi uninitialized = %+v", got)
		}
		regV1beta1 := mkCAPI(CAPIGroup+"/v1beta1", map[string]any{}, nil)
		if got := ExplainTargeting(TargetingInput{Profile: p, Cluster: capiRef, Registration: regV1beta1, SiblingProfilesRead: clusterScopeRead}); got.Verdict != VerdictUnknown {
			t.Fatalf("capi v1beta1 = %+v", got)
		}
	})

	t.Run("disagreement in both directions, delivery passthrough, and paused notEvaluated", func(t *testing.T) {
		mon := findUnstructured(t, cps, "podinfo-monitoring")
		d := ReadDeliveryWithOptions(mon, summaries, fleetScopeRead, DeliveryOptions{})
		var delB *TargetSummary
		for i := range d.Targets {
			if d.Targets[i].Detail.Ref.Name == "spoke-b" {
				ts := d.Targets[i].Detail.TargetSummary
				delB = &ts
				break
			}
		}
		if delB == nil {
			t.Fatal("expected spoke-b in podinfo-monitoring delivery")
		}
		altered := mon.DeepCopy()
		altered.Object["spec"] = map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}}}
		gotNoMatch := ExplainTargeting(TargetingInput{Profile: altered, Cluster: refB, Registration: spokeB, Delivery: delB, SiblingProfilesRead: clusterScopeRead})
		if gotNoMatch.Verdict != VerdictNoMatch || gotNoMatch.Recorded != RecordedMatch || !gotNoMatch.Disagreement || gotNoMatch.Delivery == nil || gotNoMatch.Delivery.State != StateBlocked {
			t.Fatalf("recorded match / verdict noMatch = %+v", gotNoMatch)
		}

		noStatus := mon.DeepCopy()
		noStatus.Object["status"] = map[string]any{}
		gotMatch := ExplainTargeting(TargetingInput{Profile: noStatus, Cluster: refB, Registration: spokeB, SiblingProfilesRead: clusterScopeRead})
		if gotMatch.Verdict != VerdictMatch || gotMatch.Recorded != RecordedNoMatch || !gotMatch.Disagreement {
			t.Fatalf("recorded noMatch / verdict match = %+v", gotMatch)
		}

		paused := findUnstructured(t, cps, "experimental-flags")
		gotPaused := ExplainTargeting(TargetingInput{Profile: paused, Cluster: refA, Registration: spokeA, SiblingProfilesRead: clusterScopeRead})
		if gotPaused.Verdict != VerdictMatch || gotPaused.Recorded != RecordedNotEvaluated || gotPaused.Disagreement || !gotPaused.ProfilePaused {
			t.Fatalf("paused notEvaluated = %+v", gotPaused)
		}
	})

	t.Run("redacts free-form text in reasons and checks", func(t *testing.T) {
		p := baseProfile(map[string]any{
			"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "secret-token"}},
		}, nil)
		reg := spokeA.DeepCopy()
		reg.SetLabels(map[string]string{"env": "secret-value"})
		got := ExplainTargeting(TargetingInput{
			Profile:             p,
			Cluster:             refA,
			Registration:        reg,
			SiblingProfilesRead: clusterScopeRead,
			Redact: func(s string) string {
				s = strings.ReplaceAll(s, "secret-token", "[REDACTED]")
				return strings.ReplaceAll(s, "secret-value", "[REDACTED]")
			},
		})
		if strings.Contains(got.Reason, "secret-token") || strings.Contains(got.Reason, "secret-value") {
			t.Fatalf("unredacted reason: %q", got.Reason)
		}
		for _, c := range got.Checks.Items {
			if strings.Contains(c.Text, "secret-token") || strings.Contains(c.Text, "secret-value") {
				t.Fatalf("unredacted check: %+v", c)
			}
		}
	})
}

func TestBuildClusterDetailNonTargetingOrderingAndPaging(t *testing.T) {
	spokeA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "labels": map[string]any{"env": "demo"}},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	mkCP := func(name string, spec map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": name, "uid": "uid-" + name},
			"spec":       spec,
		}}
	}
	// 1) Disagreement: selector matches spoke-a, but status.matchingClusters is empty.
	cpDisagree := mkCP("z-disagree", map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}}})
	// 2) Unknown: references an unread ClusterSet.
	cpUnknown := mkCP("m-unknown", map[string]any{"setRefs": []any{"missing-unread"}})
	// 3) No-match: selector does not match.
	cpNoMatch := mkCP("a-nomatch", map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}}})

	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	detail, err := BuildClusterDetail(ClusterDetailInput{
		Context:             "mgmt",
		Target:              Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
		Registration:        spokeA,
		ClusterProfiles:     []*unstructured.Unstructured{cpNoMatch, cpUnknown, cpDisagree},
		ClusterProfilesRead: allRead,
		ProfilesRead:        allRead,
		SummariesRead:       allRead,
		IncludeNonTargeting: true,
		NonTargetingLimit:   2,
	})
	if err != nil {
		t.Fatalf("BuildClusterDetail: %v", err)
	}
	if detail.NonTargeting.Total != 3 || len(detail.NonTargeting.Items) != 2 || (detail.NonTargeting.NextCursor == "") || detail.NonTargeting.NextCursor != "2" {
		t.Fatalf("unexpected pagination: total=%d len=%d hasMore=%v next=%v", detail.NonTargeting.Total, len(detail.NonTargeting.Items), (detail.NonTargeting.NextCursor != ""), detail.NonTargeting.NextCursor)
	}
	if detail.NonTargeting.Items[0].Profile.Name != "z-disagree" || !detail.NonTargeting.Items[0].Explanation.Disagreement {
		t.Fatalf("expected disagreement first, got %+v", detail.NonTargeting.Items[0])
	}
	if detail.NonTargeting.Items[1].Profile.Name != "m-unknown" || detail.NonTargeting.Items[1].Explanation.Verdict != VerdictUnknown {
		t.Fatalf("expected unknown second, got %+v", detail.NonTargeting.Items[1])
	}

	page2, err := BuildClusterDetail(ClusterDetailInput{
		Context:             "mgmt",
		Target:              Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
		Registration:        spokeA,
		ClusterProfiles:     []*unstructured.Unstructured{cpNoMatch, cpUnknown, cpDisagree},
		ClusterProfilesRead: allRead,
		ProfilesRead:        allRead,
		SummariesRead:       allRead,
		IncludeNonTargeting: true,
		NonTargetingOffset:  2,
		NonTargetingLimit:   2,
	})
	if err != nil {
		t.Fatalf("BuildClusterDetail page2: %v", err)
	}
	if len(page2.NonTargeting.Items) != 1 || page2.NonTargeting.Items[0].Profile.Name != "a-nomatch" || (page2.NonTargeting.NextCursor != "") {
		t.Fatalf("unexpected page2: %+v", page2.NonTargeting.Items)
	}

	filtered, err := BuildClusterDetail(ClusterDetailInput{
		Context:             "mgmt",
		Target:              Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
		Registration:        spokeA,
		ClusterProfiles:     []*unstructured.Unstructured{cpNoMatch, cpUnknown, cpDisagree},
		ClusterProfilesRead: allRead,
		ProfilesRead:        allRead,
		SummariesRead:       allRead,
		IncludeNonTargeting: true,
		NonTargetingQuery:   "nomatch",
	})
	if err != nil {
		t.Fatalf("BuildClusterDetail filtered: %v", err)
	}
	if filtered.NonTargeting.Total != 1 || len(filtered.NonTargeting.Items) != 1 || filtered.NonTargeting.Items[0].Profile.Name != "a-nomatch" {
		t.Fatalf("unexpected filtered: %+v", filtered.NonTargeting.Items)
	}
}

func TestBuildClusterDetailNonTargetingLinearDeps1000x10(t *testing.T) {
	const numProfiles = 1000
	const depsPerProfile = 10

	spokeA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "labels": map[string]any{"env": "demo"}},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}

	cps := make([]*unstructured.Unstructured, 0, numProfiles)
	for i := range numProfiles {
		deps := make([]any, 0, depsPerProfile)
		for d := range depsPerProfile {
			deps = append(deps, fmt.Sprintf("cp-%04d", (i+d+1)%numProfiles))
		}
		var status map[string]any
		// Make 10 profiles match spoke-a so their dependsOn edges are indexed.
		if i < 10 {
			status = map[string]any{
				"matchingClusters": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				},
			}
		}
		obj := map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": fmt.Sprintf("cp-%04d", i), "uid": fmt.Sprintf("uid-%04d", i)},
			"spec": map[string]any{
				"dependsOn":       deps,
				"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}},
			},
		}
		if status != nil {
			obj["status"] = status
		}
		cps = append(cps, &unstructured.Unstructured{Object: obj})
	}

	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	detail, visits, err := buildClusterDetail(ClusterDetailInput{
		Context:             "mgmt",
		Target:              Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
		Registration:        spokeA,
		ClusterProfiles:     cps,
		ClusterProfilesRead: allRead,
		ProfilesRead:        allRead,
		SummariesRead:       allRead,
		IncludeNonTargeting: true,
		NonTargetingLimit:   50,
	})
	if err != nil {
		t.Fatalf("buildClusterDetail: %v", err)
	}
	if detail.NonTargeting.Total != numProfiles-10 || len(detail.NonTargeting.Items) != 50 {
		t.Fatalf("nonTargeting total=%d len=%d, want %d/50", detail.NonTargeting.Total, len(detail.NonTargeting.Items), numProfiles-10)
	}
	maxExpectedVisits := numProfiles + numProfiles*depsPerProfile
	if visits > maxExpectedVisits {
		t.Fatalf("sibling visits = %d, exceeds O(profiles + edges) bound %d", visits, maxExpectedVisits)
	}
}

func BenchmarkBuildClusterDetailNonTargeting1000x10(b *testing.B) {
	const numProfiles = 1000
	const depsPerProfile = 10
	spokeA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "labels": map[string]any{"env": "demo"}},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	cps := make([]*unstructured.Unstructured, 0, numProfiles)
	for i := range numProfiles {
		deps := make([]any, 0, depsPerProfile)
		for d := range depsPerProfile {
			deps = append(deps, fmt.Sprintf("cp-%04d", (i+d+1)%numProfiles))
		}
		cps = append(cps, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": fmt.Sprintf("cp-%04d", i), "uid": fmt.Sprintf("uid-%04d", i)},
			"spec": map[string]any{
				"dependsOn":       deps,
				"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}},
			},
		}})
	}
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}
	in := ClusterDetailInput{
		Context:             "mgmt",
		Target:              Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
		Registration:        spokeA,
		ClusterProfiles:     cps,
		ClusterProfilesRead: allRead,
		ProfilesRead:        allRead,
		SummariesRead:       allRead,
		IncludeNonTargeting: true,
		NonTargetingLimit:   50,
	}
	b.ResetTimer()
	for range b.N {
		if _, err := BuildClusterDetail(in); err != nil {
			b.Fatal(err)
		}
	}
}

func TestTargetingBudgetsNeverBreakProfileOrClusterResponses(t *testing.T) {
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}

	t.Run("10 profile explanations against thousands of selector clauses fit within 2 MiB and never serialize null checks", func(t *testing.T) {
		exprs := make([]any, 0, 3000)
		for i := range 3000 {
			exprs = append(exprs, map[string]any{
				"key":      fmt.Sprintf("label.example.io/clause-%04d", i),
				"operator": "In",
				"values":   []any{fmt.Sprintf("expected-value-%04d", i)},
			})
		}
		profile := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "huge-selector", "uid": "uid-huge"},
			"spec": map[string]any{
				"syncMode":        "Continuous",
				"clusterSelector": map[string]any{"matchExpressions": exprs},
			},
		}}
		regs := make([]*unstructured.Unstructured, 0, MaxExplainTargets)
		keys := make([]TargetKey, 0, MaxExplainTargets)
		for i := range MaxExplainTargets {
			name := fmt.Sprintf("spoke-%02d", i)
			regs = append(regs, &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ClusterGroup + "/v1beta1",
				"kind":       "SveltosCluster",
				"metadata":   map[string]any{"name": name, "namespace": "fleet", "labels": map[string]any{"env": "demo"}},
				"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
			}})
			keys = append(keys, TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: name})
		}

		detail, err := BuildProfileDetail(ProfileDetailInput{
			Context:             "mgmt",
			Profile:             profile,
			SummariesRead:       allRead,
			SveltosClusters:     regs,
			ExplainTargets:      keys,
			SiblingProfilesRead: allRead,
			ByteBudget:          DefaultByteBudget,
		})
		if err != nil {
			t.Fatalf("BuildProfileDetail with 10x3000 checks failed: %v", err)
		}
		if detail.Targeting.Total != MaxExplainTargets || !detail.Targeting.Truncated() {
			t.Fatalf("expected TargetingTotal=%d and TargetingTruncated=true, got total=%d trunc=%v", MaxExplainTargets, detail.Targeting.Total, detail.Targeting.Truncated())
		}
		wire, err := json.Marshal(detail)
		if err != nil {
			t.Fatal(err)
		}
		if len(wire) > DefaultByteBudget {
			t.Fatalf("wire size = %d exceeds %d", len(wire), DefaultByteBudget)
		}
		if strings.Contains(string(wire), `"checks":null`) {
			t.Fatalf("checks serialized as null")
		}
		for _, exp := range detail.Targeting.Items {
			if !exp.Checks.Truncated() || exp.Checks.Total < 3000 {
				t.Fatalf("expected truncated checks with ChecksTotal>=3000, got %+v", exp)
			}
		}

		// Under a tight budget just above the base envelope, tail explanations drop while keeping TargetingTotal.
		baseOnly, err := BuildProfileDetail(ProfileDetailInput{
			Context:       "mgmt",
			Profile:       profile,
			SummariesRead: allRead,
			ByteBudget:    DefaultByteBudget,
		})
		if err != nil {
			t.Fatalf("base BuildProfileDetail: %v", err)
		}
		tightBudget := max(MinByteBudget, jsonLen(baseOnly)+400)
		tight, err := BuildProfileDetail(ProfileDetailInput{
			Context:             "mgmt",
			Profile:             profile,
			SummariesRead:       allRead,
			SveltosClusters:     regs,
			ExplainTargets:      keys,
			SiblingProfilesRead: allRead,
			ByteBudget:          tightBudget,
		})
		if err != nil {
			t.Fatalf("BuildProfileDetail under tight budget (%d) failed: %v", tightBudget, err)
		}
		if tight.Targeting.Total != MaxExplainTargets || !tight.Targeting.Truncated() || len(tight.Targeting.Items) >= MaxExplainTargets {
			t.Fatalf("tight TargetingTotal=%d len=%d TargetingTruncated=%v, want %d/<%d/true",
				tight.Targeting.Total, len(tight.Targeting.Items), tight.Targeting.Truncated(), MaxExplainTargets, MaxExplainTargets)
		}
		tightWire, _ := json.Marshal(tight)
		if len(tightWire) > tightBudget {
			t.Fatalf("tight wire len=%d exceeds budget=%d", len(tightWire), tightBudget)
		}
		if strings.Contains(string(tightWire), `"checks":null`) {
			t.Fatalf("tight wire serialized checks:null: %s", string(tightWire))
		}
	})

	t.Run("pinned target filtered out by q plus large explain reserves pin before trimming targeting", func(t *testing.T) {
		pinnedRef := map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"namespace":  "fleet",
			"name":       "pinned-spoke",
		}
		exprs := make([]any, 0, 200)
		for i := range 200 {
			exprs = append(exprs, map[string]any{
				"key":      fmt.Sprintf("label.example.io/clause-%03d", i),
				"operator": "In",
				"values":   []any{fmt.Sprintf("val-%03d", i)},
			})
		}
		profile := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "pin-explain", "uid": "uid-pin-explain"},
			"spec": map[string]any{
				"syncMode":        "Continuous",
				"clusterSelector": map[string]any{"matchExpressions": exprs},
			},
			"status": map[string]any{
				"matchingClusters": []any{pinnedRef},
			},
		}}
		summary := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "pin-explain-sveltos-pinned-spoke",
				"namespace": "fleet",
				"ownerReferences": []any{
					map[string]any{"apiVersion": ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "pin-explain", "uid": "uid-pin-explain"},
				},
			},
			"spec": map[string]any{
				"clusterNamespace": "fleet",
				"clusterName":      "pinned-spoke",
				"clusterType":      "Sveltos",
			},
			"status": map[string]any{
				"featureSummaries": []any{
					map[string]any{"featureID": "Resources", "status": "Provisioned"},
				},
			},
		}}
		pinnedSpoke := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": "pinned-spoke", "namespace": "fleet", "labels": map[string]any{"env": "prod"}},
			"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}}
		explainSpoke := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": "other-spoke", "namespace": "fleet", "labels": map[string]any{"env": "demo"}},
			"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}}
		pinKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "pinned-spoke"}
		explainKey := TargetKey{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "other-spoke"}

		// First measure the response WITH explain and WITHOUT pin, so we can
		// pick a budget that fits envelope+targeting alone but leaves less room
		// than the minimum pinnedTarget row.
		unpinned, err := BuildProfileDetail(ProfileDetailInput{
			Context:             "mgmt",
			Profile:             profile,
			Summaries:           []*unstructured.Unstructured{summary},
			SummariesRead:       allRead,
			SveltosClusters:     []*unstructured.Unstructured{pinnedSpoke, explainSpoke},
			Query:               "no-regular-match",
			ExplainTargets:      []TargetKey{explainKey},
			SiblingProfilesRead: allRead,
			ByteBudget:          DefaultByteBudget,
		})
		if err != nil {
			t.Fatalf("unpinned BuildProfileDetail: %v", err)
		}
		// Pick a budget >= MinByteBudget that fits envelope+unpinned targeting
		// with ~50 bytes left (smaller than pinnedTarget overhead + minimum row).
		tightBudget := max(MinByteBudget, jsonLen(unpinned)+50)
		pinned, err := BuildProfileDetail(ProfileDetailInput{
			Context:             "mgmt",
			Profile:             profile,
			Summaries:           []*unstructured.Unstructured{summary},
			SummariesRead:       allRead,
			SveltosClusters:     []*unstructured.Unstructured{pinnedSpoke, explainSpoke},
			SelectedTarget:      &pinKey,
			Query:               "no-regular-match",
			ExplainTargets:      []TargetKey{explainKey},
			SiblingProfilesRead: allRead,
			ByteBudget:          tightBudget,
		})
		if err != nil {
			t.Fatalf("BuildProfileDetail(target + explain) failed with %v (budget=%d)", err, tightBudget)
		}
		if pinned.SelectedTarget == nil || pinned.SelectedTarget.Membership != MembershipActive || pinned.SelectedTarget.Target == nil || pinned.SelectedTarget.Target.Ref.Name != "pinned-spoke" {
			t.Fatalf("expected SelectedTarget active pinned-spoke, got %+v", pinned.SelectedTarget)
		}
		if !pinned.Targeting.Truncated() {
			t.Fatalf("expected TargetingTruncated=true when reserving space for pinnedTarget")
		}
		wire, _ := json.Marshal(pinned)
		if len(wire) > tightBudget {
			t.Fatalf("pinned+explain wire len=%d exceeds budget=%d", len(wire), tightBudget)
		}
	})

	t.Run("first non-targeting row larger than remaining cluster budget is dropped instead of failing", func(t *testing.T) {
		spokeA := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "labels": map[string]any{"env": "demo"}},
			"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}}
		// Fill most of a 4 KiB budget with recorded targeting rows so remaining space
		// cannot fit even the minimum bounded first non-targeting row.
		var cps []*unstructured.Unstructured
		for i := range 25 {
			cps = append(cps, &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       "ClusterProfile",
				"metadata":   map[string]any{"name": fmt.Sprintf("rec-%02d-with-long-name-padding", i), "uid": fmt.Sprintf("uid-rec-%02d", i)},
				"spec":       map[string]any{"syncMode": "Continuous"},
				"status": map[string]any{
					"matchingClusters": []any{
						map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
					},
				},
			}})
		}
		cps = append(cps, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "oversized-non-targeting-" + strings.Repeat("x", 120), "uid": "uid-nt-big"},
			"spec": map[string]any{
				"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}},
			},
		}})

		detail, err := BuildClusterDetail(ClusterDetailInput{
			Context:             "mgmt",
			Target:              Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
			Registration:        spokeA,
			ClusterProfiles:     cps,
			ClusterProfilesRead: allRead,
			ProfilesRead:        allRead,
			SummariesRead:       allRead,
			IncludeNonTargeting: true,
			ByteBudget:          MinByteBudget,
		})
		if err != nil {
			t.Fatalf("BuildClusterDetail failed when first non-targeting row exceeds budget: %v", err)
		}
		if detail.NonTargeting.Total != 1 || !detail.Partial || len(detail.NonTargeting.Items) != 0 {
			t.Fatalf("expected dropped first non-targeting row (total=1 partial=true len=0), got total=%d partial=%v len=%d",
				detail.NonTargeting.Total, detail.Partial, len(detail.NonTargeting.Items))
		}
		if detail.NonTargeting.NextCursor != "" {
			t.Fatalf("single omitted row should not loop with continuation, got hasMore=%v nextOffset=%v", (detail.NonTargeting.NextCursor != ""), detail.NonTargeting.NextCursor)
		}
		wire, _ := json.Marshal(detail)
		if len(wire)+1 > MinByteBudget {
			t.Fatalf("cluster detail wire len=%d exceeds budget=%d", len(wire)+1, MinByteBudget)
		}
		if strings.Contains(string(wire), `"checks":null`) {
			t.Fatalf("checks serialized as null: %s", string(wire))
		}

		// With a second non-targeting profile behind the oversized first row,
		// page 0 omits the first row and returns a continuation to offset=1.
		cpsWithMore := append(slices.Clone(cps), &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "zzz-small", "uid": "uid-nt-small"},
			"spec": map[string]any{
				"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}},
			},
		}})
		detailMore, err := BuildClusterDetail(ClusterDetailInput{
			Context:             "mgmt",
			Target:              Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
			Registration:        spokeA,
			ClusterProfiles:     cpsWithMore,
			ClusterProfilesRead: allRead,
			ProfilesRead:        allRead,
			SummariesRead:       allRead,
			IncludeNonTargeting: true,
			ByteBudget:          MinByteBudget,
		})
		if err != nil {
			t.Fatalf("BuildClusterDetail with trailing non-targeting row: %v", err)
		}
		if detailMore.NonTargeting.Total != 2 || len(detailMore.NonTargeting.Items) != 0 ||
			!detailMore.Partial || (detailMore.NonTargeting.NextCursor == "") || detailMore.NonTargeting.NextCursor != "1" {
			t.Fatalf("empty page with remaining profiles = total:%d len:%d partial:%v hasMore:%v next:%v, want 2/0/true/true/1",
				detailMore.NonTargeting.Total, len(detailMore.NonTargeting.Items),
				detailMore.Partial, (detailMore.NonTargeting.NextCursor != ""), detailMore.NonTargeting.NextCursor)
		}
		wireMore, _ := json.Marshal(detailMore)
		if len(wireMore)+1 > MinByteBudget {
			t.Fatalf("continuation cluster detail wire len=%d exceeds budget=%d", len(wireMore)+1, MinByteBudget)
		}
	})
}

func TestBuildClusterDetailPrePackingDisagreementsAndLowerBound(t *testing.T) {
	spokeA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata":   map[string]any{"name": "spoke-a", "namespace": "fleet", "labels": map[string]any{"env": "demo"}},
		"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}

	t.Run("201 unrecorded matching profiles report exact total 201 and bounded sample", func(t *testing.T) {
		cps := make([]*unstructured.Unstructured, 0, 201)
		for i := range 201 {
			cps = append(cps, &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       "ClusterProfile",
				"metadata":   map[string]any{"name": fmt.Sprintf("unrec-%03d", i), "uid": fmt.Sprintf("uid-%03d", i)},
				"spec":       map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}}},
			}})
		}
		detail, err := BuildClusterDetail(ClusterDetailInput{
			Context:                      "mgmt",
			Target:                       Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
			Registration:                 spokeA,
			ClusterProfiles:              cps,
			ClusterProfilesRead:          allRead,
			ProfilesRead:                 allRead,
			SummariesRead:                allRead,
			IncludeNonTargeting:          true,
			IncludeTargetingExplanations: true,
			NonTargetingLimit:            MaxTargetsLimit,
		})
		if err != nil {
			t.Fatalf("BuildClusterDetail: %v", err)
		}
		if detail.TargetingDisagreements.Total != 201 || len(detail.TargetingDisagreements.Items) != MaxExplainTargets ||
			!detail.TargetingDisagreements.Truncated() || detail.TargetingDisagreementsTotalIsLowerBound {
			t.Fatalf("got total=%d len=%d trunc=%v lowerBound=%v, want 201/%d/true/false",
				detail.TargetingDisagreements.Total, len(detail.TargetingDisagreements.Items),
				detail.TargetingDisagreements.Truncated(), detail.TargetingDisagreementsTotalIsLowerBound, MaxExplainTargets)
		}
	})

	t.Run("recorded disagreement dropped by packer is still counted and sampled", func(t *testing.T) {
		cps := make([]*unstructured.Unstructured, 0, 31)
		for i := range 30 {
			cps = append(cps, &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": ConfigGroup + "/v1beta1",
				"kind":       "ClusterProfile",
				"metadata":   map[string]any{"name": fmt.Sprintf("aaa-filler-%02d-padding", i), "uid": fmt.Sprintf("uid-f-%02d", i)},
				"spec":       map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}}},
				"status": map[string]any{
					"matchingClusters": []any{
						map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
					},
				},
			}})
		}
		// Sorts last among recorded profiles so packer drops its row under 4 KiB budget.
		cps = append(cps, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "zzz-dropped-disagreement", "uid": "uid-zzz"},
			"spec":       map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}}},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				},
			},
		}})
		detail, err := BuildClusterDetail(ClusterDetailInput{
			Context:                      "mgmt",
			Target:                       Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
			Registration:                 spokeA,
			ClusterProfiles:              cps,
			ClusterProfilesRead:          allRead,
			ProfilesRead:                 allRead,
			SummariesRead:                allRead,
			IncludeTargetingExplanations: true,
			ByteBudget:                   MinByteBudget,
		})
		if err != nil {
			t.Fatalf("BuildClusterDetail: %v", err)
		}
		if !detail.Profiles.Truncated() {
			t.Fatalf("expected ProfilesTruncated=true to exercise dropped-row path, got len=%d/%d", len(detail.Profiles.Items), detail.Profiles.Total)
		}
		for _, p := range detail.Profiles.Items {
			if p.Profile.Name == "zzz-dropped-disagreement" {
				t.Fatalf("expected zzz-dropped-disagreement to be dropped from Profiles")
			}
		}
		if detail.TargetingDisagreements.Total != 1 || len(detail.TargetingDisagreements.Items) != 1 || detail.TargetingDisagreements.Items[0].Profile.Name != "zzz-dropped-disagreement" {
			t.Fatalf("disagreements = %+v (total=%d), want zzz-dropped-disagreement", detail.TargetingDisagreements.Items, detail.TargetingDisagreements.Total)
		}
	})

	t.Run("incomplete input marks TargetingDisagreementsTotalIsLowerBound", func(t *testing.T) {
		detail, err := BuildClusterDetail(ClusterDetailInput{
			Context:                      "mgmt",
			Target:                       Ref{Group: ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"},
			Registration:                 spokeA,
			ClusterProfilesRead:          allRead,
			ProfilesRead:                 ScopeRead{}, // incomplete
			SummariesRead:                allRead,
			IncludeTargetingExplanations: true,
		})
		if err != nil {
			t.Fatalf("BuildClusterDetail: %v", err)
		}
		if !detail.TargetingDisagreementsTotalIsLowerBound {
			t.Fatalf("expected TargetingDisagreementsTotalIsLowerBound=true when ProfilesRead is incomplete")
		}
	})
}

func TestBuildProfileDetailExplainCandidatesExcludesFullMatchingClusters(t *testing.T) {
	matching := make([]any, 0, 100)
	regs := make([]*unstructured.Unstructured, 0, 102)
	for i := range 100 {
		name := fmt.Sprintf("spoke-%03d", i)
		matching = append(matching, map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"namespace":  "fleet",
			"name":       name,
		})
		regs = append(regs, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": name, "namespace": "fleet"},
			"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}})
	}
	for _, extra := range []string{"unmatched-alpha", "unmatched-beta"} {
		regs = append(regs, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": extra, "namespace": "fleet"},
			"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}})
	}
	profile := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "wide-profile", "uid": "uid-wide"},
		"spec":       map[string]any{"syncMode": "Continuous"},
		"status":     map[string]any{"matchingClusters": matching},
	}}
	allRead := ScopeRead{Complete: true, ClusterComplete: true, Covers: func(ns string) bool { return ns != "" }}

	detail, err := BuildProfileDetail(ProfileDetailInput{
		Context:                  "mgmt",
		Profile:                  profile,
		SummariesRead:            allRead,
		SveltosClusters:          regs,
		Limit:                    50,
		IncludeExplainCandidates: true,
		ExplainCandidatesOnly:    true,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail: %v", err)
	}
	// ExplainCandidatesOnly skips building delivery targets while still excluding
	// all 100 recorded matchingClusters (including page-2 targets).
	if len(detail.Targets.Items) != 0 || detail.Targets.Total != 0 {
		t.Fatalf("ExplainCandidatesOnly built targets len=%d total=%d, want 0/0", len(detail.Targets.Items), detail.Targets.Total)
	}
	if detail.ExplainCandidates.Total != 2 || len(detail.ExplainCandidates.Items) != 2 {
		t.Fatalf("ExplainCandidates = %+v (total=%d), want only unmatched-alpha and unmatched-beta", detail.ExplainCandidates.Items, detail.ExplainCandidates.Total)
	}
	if detail.ExplainCandidates.Items[0].Name != "unmatched-alpha" || detail.ExplainCandidates.Items[1].Name != "unmatched-beta" {
		t.Fatalf("ExplainCandidates names = %+v", detail.ExplainCandidates.Items)
	}
	for _, c := range detail.ExplainCandidates.Items {
		if c.UID != "" {
			t.Fatalf("expected names-only candidate without UID, got %+v", c)
		}
	}

	// Bounded selection with unsorted input, q filter, and limit=1 keeps the lexicographically first match.
	unsortedRegs := []*unstructured.Unstructured{
		{Object: map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "metadata": map[string]any{"name": "prod-z", "namespace": "west"}}},
		{Object: map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "metadata": map[string]any{"name": "dev-a", "namespace": "alpha"}}},
		{Object: map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "metadata": map[string]any{"name": "prod-b", "namespace": "east"}}},
		{Object: map[string]any{"apiVersion": ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "metadata": map[string]any{"name": "prod-a", "namespace": "east"}}},
	}
	top1, err := BuildProfileDetail(ProfileDetailInput{
		Context:                  "mgmt",
		Profile:                  profile,
		SveltosClusters:          unsortedRegs,
		Query:                    "prod",
		Limit:                    1,
		IncludeExplainCandidates: true,
		ExplainCandidatesOnly:    true,
	})
	if err != nil {
		t.Fatalf("BuildProfileDetail limit=1: %v", err)
	}
	if top1.ExplainCandidates.Total != 3 || !top1.ExplainCandidates.Truncated() || len(top1.ExplainCandidates.Items) != 1 ||
		top1.ExplainCandidates.Items[0].Namespace != "east" || top1.ExplainCandidates.Items[0].Name != "prod-a" {
		t.Fatalf("limit=1 explainCandidates = %+v (total=%d trunc=%v), want [east/prod-a] total=3 trunc=true",
			top1.ExplainCandidates.Items, top1.ExplainCandidates.Total, top1.ExplainCandidates.Truncated())
	}
}
