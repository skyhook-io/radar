package sveltos

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/pkg/resourceid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/json"
)

func targetingObject(t *testing.T, group, kind, name, body string) *unstructured.Unstructured {
	t.Helper()
	u := &unstructured.Unstructured{Object: map[string]any{}}
	if err := json.Unmarshal([]byte(body), &u.Object); err != nil {
		t.Fatal(err)
	}
	ns, short, namespaced := strings.Cut(name, "/")
	if !namespaced {
		ns, short = "", name
	}
	u.SetAPIVersion(group + "/v1beta1")
	u.SetKind(kind)
	u.SetNamespace(ns)
	u.SetName(short)
	u.SetUID(types.UID(kind + "/" + name))
	return u
}

func registeredCluster(t *testing.T, name, labels, status string) *unstructured.Unstructured {
	return targetingObject(t, ClusterGroup, "SveltosCluster", name, `{"metadata":{"labels":`+labels+`},"status":`+status+`}`)
}

func allNamespaces(kinds ...string) map[string]map[string]bool {
	read := map[string]map[string]bool{}
	for _, kind := range kinds {
		read[kind] = map[string]bool{"": true}
	}
	return read
}

func explained(t *testing.T, page *unstructured.Unstructured, read map[string]map[string]bool, objects ...*unstructured.Unstructured) (matched, notMatching, notes []string) {
	t.Helper()
	targeting := Targeting{Read: read, Sets: map[resourceid.Ref]*unstructured.Unstructured{}}
	profiles, clusters := map[types.UID]*unstructured.Unstructured{}, map[resourceid.Ref]*unstructured.Unstructured{}
	for _, u := range objects {
		switch ref := resourceid.NewRef(resourceid.GroupFromAPIVersion(u.GetAPIVersion()), u.GetKind(), u.GetNamespace(), u.GetName()); u.GetKind() {
		case "Set", "ClusterSet":
			targeting.Sets[ref] = u
		case "Profile", "ClusterProfile":
			profiles[u.GetUID()] = u
		default:
			clusters[ref] = u
		}
	}
	out := ResultsFor(page, nil, map[string]bool{"": true}, profiles, clusters)
	targeting.Explain(out, page, profiles, clusters)
	for _, row := range out.Rows {
		matched = append(matched, fmt.Sprintf("%s: %s | %s", row.Target.Name, row.MatchReason, row.Reason))
	}
	for _, row := range out.NotMatching {
		notMatching = append(notMatching, row.Target.Name+": "+row.Reason)
	}
	return matched, notMatching, out.MatchNotes
}

func TestLabelGaps(t *testing.T) {
	cluster := registeredCluster(t, "fleet/east", `{"team":"red","blank":""}`, `{}`)
	for expression, want := range map[string]string{
		`{"key":"team","operator":"In","values":["red"]}`:           "",
		`{"key":"team","operator":"In","values":["green","blue"]}`:  "Label team is red, needs blue or green.",
		`{"key":"zone","operator":"In","values":["north"]}`:         "Label zone is missing, needs north.",
		`{"key":"blank","operator":"In","values":["north"]}`:        `Label blank is "", needs north.`,
		`{"key":"team","operator":"In","values":[""]}`:              `Label team is red, needs "".`,
		`{"key":"zone","operator":"In","values":["","north"]}`:      `Label zone is missing, needs "" or north.`,
		`{"key":"team","operator":"NotIn","values":["red","blue"]}`: "Label team is red, must not be blue or red.",
		`{"key":"zone","operator":"Exists"}`:                        "Label zone is missing, must be set.",
		`{"key":"team","operator":"DoesNotExist"}`:                  "Label team is red, must not be set.",
		`{"key":"zone","operator":"NotIn","values":["north"]}`:      "",
		`{"key":"zone","operator":"DoesNotExist"}`:                  "",
	} {
		profile := targetingObject(t, ConfigGroup, "ClusterProfile", "web", `{"spec":{"clusterSelector":{"matchExpressions":[`+expression+`]}}}`)
		reqs, err := selectorRequirements(profile)
		if err != nil {
			t.Fatal(expression, err)
		}
		if got := strings.Join(labelGaps(reqs, cluster), " "); got != want {
			t.Errorf("%s: got %q, want %q", expression, got, want)
		}
	}
}

func TestResumeMatches(t *testing.T) {
	page := targetingObject(t, ConfigGroup, "ClusterProfile", "base", `{"spec":{"clusterRefs":[{"name":"north","namespace":"lab"}]},"status":{"matchingClusters":[{"name":"south","namespace":"lab"}]}}`)
	page.SetAnnotations(map[string]string{PauseAnnotation: ""})
	clusters := map[resourceid.Ref]*unstructured.Unstructured{}
	for _, name := range []string{"north", "south"} {
		clusters[resourceid.NewRef(ClusterGroup, "SveltosCluster", "lab", name)] = registeredCluster(t, "lab/"+name, "{}", "{}")
	}
	_, summary, _ := resultFixture(t)
	page.SetUID("new")
	spec := page.Object["spec"].(map[string]any)
	spec["policyRefs"] = []any{map[string]any{"kind": "ConfigMap", "namespace": "lab", "name": "required"}}
	status := page.Object["status"].(map[string]any)
	status["matchingClusters"] = append(status["matchingClusters"].([]any), map[string]any{"namespace": "lab", "name": "east"})
	spec["clusterRefs"] = append(spec["clusterRefs"].([]any), map[string]any{"namespace": "lab", "name": "east"}, map[string]any{"namespace": "lab", "name": "absent"})
	clusters[resourceid.NewRef(ClusterGroup, "SveltosCluster", "lab", "east")] = registeredCluster(t, "lab/east", "{}", "{}")
	summary.SetNamespace("lab")
	snapshot := summary.Object["spec"].(map[string]any)
	snapshot["clusterNamespace"] = "lab"
	snapshot["clusterProfileSpec"] = map[string]any{"policyRefs": spec["policyRefs"]}
	summary.Object["status"] = map[string]any{"pendingFeatures": []any{map[string]any{"featureID": "Resources", "items": []any{
		map[string]any{"kind": "ConfigMap", "namespace": "lab", "name": "required", "change": "Removed"},
		map[string]any{"kind": "HelmChart", "namespace": "lab", "name": "release", "change": "Removed"},
	}}}}
	departing := summary.DeepCopy()
	departing.SetName("old")
	departing.Object["spec"].(map[string]any)["clusterName"] = "south"
	departing.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"helmCharts": []any{"old"}}
	targeting := Targeting{Read: allNamespaces("clusterprofiles", "sveltosclusters")}
	review := func() *ResumePreview {
		return targeting.ResultsFor(page, []*unstructured.Unstructured{summary, departing}, map[string]bool{"": true}, nil, clusters).Resume
	}
	got := review()
	if len(got.ChangedFields) != 0 || len(got.Pending) != 1 || !got.Pending[0].Required || got.Pending[0].Clusters != 1 || len(got.Removals) != 1 || got.Leaving[0].KeepsResources {
		t.Fatalf("%+v", got)
	}
	clusters[summaryCluster(summary)].SetAnnotations(map[string]string{"cluster.x-k8s.io/paused": ""})
	if len(review().Pending) != 1 {
		t.Fatal("SveltosCluster ignores the Cluster API pause annotation")
	}
	departing.SetAnnotations(map[string]string{"cluster.x-k8s.io/paused": ""})
	spec["stopMatchingBehavior"] = "LeavePolicies"
	if held := review(); held.StillPaused != 0 || len(held.Leaving) != 1 || !held.Leaving[0].KeepsResources {
		t.Fatal(held)
	}
	spec["syncMode"] = "OneTime"
	spec["stopMatchingBehavior"] = "LeavePolicies"
	if review().Leaving[0].KeepsResources {
		t.Fatal("existing summary withdraws policies")
	}
	spec["stopMatchingBehavior"] = "WithdrawPolicies"
	departing.Object["spec"].(map[string]any)["clusterProfileSpec"] = map[string]any{"stopMatchingBehavior": "LeavePolicies"}
	if !review().Leaving[0].KeepsResources {
		t.Fatal("existing summary leaves policies")
	}
	if len(got.Leaving) != 1 || got.Leaving[0].Name != "south" || len(got.Joining) != 1 || got.Joining[0].Name != "north" || got.MatchesIncomplete {
		t.Fatal(got)
	}
}

func TestExplainProfile(t *testing.T) {
	const ready, east, west = `{"ready":true}`, `{"namespace":"fleet","name":"east"}`, `{"namespace":"fleet","name":"west"}`
	const pending = "Sveltos hasn’t recorded a result yet."
	read := allNamespaces("clusterprofiles", "profiles", "sveltosclusters", "sets", "clustersets")
	clusters := []*unstructured.Unstructured{
		registeredCluster(t, "fleet/east", `{"env":"prod","tier":"1"}`, ready),
		registeredCluster(t, "fleet/west", `{"env":"prod"}`, ready),
		registeredCluster(t, "lab/new", `{"env":"prod","tier":"1"}`, `{}`),
	}
	one := func(status string) *unstructured.Unstructured {
		return targetingObject(t, ClusterGroup, "ClusterSet", "one", `{"spec":{"maxReplicas":1,"clusterSelector":{"matchLabels":{"env":"prod"}}},"status":`+status+`}`)
	}
	full := one(`{"matchingClusterRefs":[` + east + `,` + west + `],"selectedClusterRefs":[` + east + `]}`)
	for _, tc := range []struct {
		name, body                  string
		extra                       []*unstructured.Unstructured
		matched, notMatching, notes []string
	}{
		{name: "labels are the only way in", body: `{"spec":{"clusterSelector":{"matchLabels":{"env":"prod","tier":"1"}}},"status":{"matchingClusters":[` + east + `]}}`,
			matched:     []string{"east:  | " + pending},
			notMatching: []string{"new: Labels match, but the cluster isn’t ready.", "west: Label tier is missing, needs 1."}},
		{name: "several ways in", body: `{"spec":{"clusterSelector":{"matchLabels":{"tier":"1"}},"clusterRefs":[{"namespace":"fleet","name":"ghost"}],"setRefs":["one","gone"]},
			"status":{"matchingClusters":[` + east + `,{"namespace":"fleet","name":"ghost"}]}}`, extra: []*unstructured.Unstructured{full},
			matched: []string{"east: Matched by labels and ClusterSet one. | " + pending, "ghost: Matched by name. | No SveltosCluster with this name in fleet."},
			notMatching: []string{"new: Labels match, but the cluster isn’t ready.",
				"west: Label tier is missing, needs 1. ClusterSet one matches it, but is at its limit of 1."},
			notes: []string{"ClusterSet gone doesn’t exist."}},
		{name: "ready before unready with missing labels", body: `{"spec":{"clusterSelector":{"matchLabels":{"tier":"1"}},"setRefs":["one"]},"status":{"matchingClusters":[` + east + `]}}`,
			extra:   []*unstructured.Unstructured{full, registeredCluster(t, "lab/aaa", `{}`, `{}`)},
			matched: []string{"east: Matched by labels and ClusterSet one. | " + pending},
			notMatching: []string{"new: Labels match, but the cluster isn’t ready.",
				"west: Label tier is missing, needs 1. ClusterSet one matches it, but is at its limit of 1.",
				"aaa: Label tier is missing, needs 1. ClusterSet one: label env is missing, needs prod. The cluster isn’t ready."}},
		{name: "a full set ranks ahead of a cluster that also needs readiness", body: `{"spec":{"clusterSelector":{"matchLabels":{"name":"east"}},"setRefs":["one"]},"status":{"matchingClusters":[` + east + `]}}`,
			extra:       []*unstructured.Unstructured{full},
			matched:     []string{"east: Matched by ClusterSet one. | " + pending},
			notMatching: []string{"west: Label name is missing, needs east. ClusterSet one matches it, but is at its limit of 1.", "new: Label name is missing, needs east. The cluster isn’t ready."}},
		{name: "set lists an unready cluster", body: `{"spec":{"setRefs":["one"]}}`,
			extra:       []*unstructured.Unstructured{targetingObject(t, ClusterGroup, "ClusterSet", "one", `{"spec":{"maxReplicas":1,"clusterRefs":[{"namespace":"lab","name":"new"}]},"status":{"selectedClusterRefs":[`+east+`]}}`)},
			notMatching: []string{"east: Matches now, but Sveltos hasn’t added it.", "new: ClusterSet one matches it, but is at its limit of 1.", "west: ClusterSet one doesn’t list this cluster."}},
		{name: "set without maxReplicas", body: `{"spec":{"setRefs":["one"]}}`,
			extra: []*unstructured.Unstructured{targetingObject(t, ClusterGroup, "ClusterSet", "one", `{"spec":{"clusterRefs":[`+east+`]},"status":{"matchingClusterRefs":[`+east+`]}}`)},
			notMatching: []string{"east: ClusterSet one selects no clusters because maxReplicas is 0 or missing.",
				"new: ClusterSet one doesn’t list this cluster.", "west: ClusterSet one doesn’t list this cluster."}},
		{name: "listed by name while paused", body: `{"metadata":{"annotations":{"` + PauseAnnotation + `":"true"}},"spec":{"clusterRefs":[` + east + `]}}`,
			notMatching: []string{"east: Matches now, but Sveltos hasn’t added it. The profile is paused."}},
		{name: "set with room left", body: `{"spec":{"setRefs":["one"]}}`, extra: []*unstructured.Unstructured{one(`{}`)},
			notMatching: []string{"east: ClusterSet one hasn’t selected it.", "new: The cluster isn’t ready.", "west: ClusterSet one hasn’t selected it."}},
		{name: "required by another profile", body: `{"spec":{},"status":{"matchingClusters":[` + west + `]}}`,
			extra:   []*unstructured.Unstructured{targetingObject(t, ConfigGroup, "ClusterProfile", "app", `{"spec":{"dependsOn":["page"]},"status":{"matchingClusters":[`+west+`]}}`)},
			matched: []string{"west: Required by ClusterProfile app. | " + pending}},
		{name: "paused with an old list", body: `{"metadata":{"annotations":{"` + PauseAnnotation + `":"true"}},"spec":{"clusterSelector":{"matchLabels":{"tier":"1"}}},"status":{"matchingClusters":[` + west + `]}}`,
			matched:     []string{"west: No longer matches, but Sveltos hasn’t removed it. Label tier is missing, needs 1. | " + pending},
			notMatching: []string{"east: Matches now, but Sveltos hasn’t added it. The profile is paused.", "new: Labels match, but the cluster isn’t ready."}},
		{name: "invalid selector", body: `{"spec":{"clusterSelector":{"matchLabels":{"env":"not a label!"}},"clusterRefs":[` + east + `]}}`,
			notes: []string{"The cluster selector isn’t valid, so Sveltos can’t evaluate this profile. Check its labels, operators and values."}},
		{name: "nothing configured", body: `{"spec":{"clusterSelector":{}}}`, notes: []string{"This profile has no cluster selector, sets or listed clusters."}},
		{name: "being deleted", body: `{"metadata":{"deletionTimestamp":"2026-01-02T03:04:05Z"},"spec":{"clusterSelector":{"matchLabels":{"tier":"1"}}}}`, notes: []string{"The profile is being deleted."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := targetingObject(t, ConfigGroup, "ClusterProfile", "page", tc.body)
			matched, notMatching, notes := explained(t, page, read, slices.Concat(clusters, tc.extra)...)
			if !slices.Equal(matched, tc.matched) || !slices.Equal(notMatching, tc.notMatching) || !slices.Equal(notes, tc.notes) {
				t.Errorf("matched %q\nnot matching %q\nnotes %q", matched, notMatching, notes)
			}
		})
	}
}

func TestExplainPartialReads(t *testing.T) {
	page := targetingObject(t, ConfigGroup, "ClusterProfile", "page", `{"spec":{"clusterSelector":{"matchLabels":{"tier":"1"}},"setRefs":["one"],"clusterRefs":[{"namespace":"fleet","name":"east"}]},
		"status":{"matchingClusters":[{"namespace":"fleet","name":"east"},{"namespace":"lab","name":"new"}]}}`)
	read := allNamespaces("clusterprofiles")
	read["sveltosclusters"] = map[string]bool{"lab": true}
	matched, notMatching, notes := explained(t, page, read, registeredCluster(t, "lab/new", `{}`, `{"ready":true}`), registeredCluster(t, "lab/old", `{}`, `{"ready":true}`))
	for _, row := range matched {
		if strings.Contains(row, "No longer") || strings.Contains(row, "No SveltosCluster") {
			t.Errorf("claims something it couldn’t read: %s", row)
		}
	}
	if !slices.Equal(notMatching, []string{"old: Label tier is missing, needs 1."}) ||
		!slices.Equal(notes, []string{"Radar can’t read ClusterSet one.", "Radar couldn’t check all clusters."}) {
		t.Errorf("not matching %q\nnotes %q", notMatching, notes)
	}
}

func TestExplainNamespacedProfile(t *testing.T) {
	page := targetingObject(t, ConfigGroup, "Profile", "lab/page", `{"spec":{"clusterRefs":[{"namespace":"fleet","name":"east"}]},"status":{"matchingClusters":[{"namespace":"lab","name":"east"}]}}`)
	matched, notMatching, notes := explained(t, page, allNamespaces("profiles", "sveltosclusters", "sets"), registeredCluster(t, "lab/new", `{}`, `{"ready":true}`))
	if !slices.Equal(matched, []string{"east: Matched by name. | No SveltosCluster with this name in lab."}) || notMatching != nil ||
		!slices.Equal(notes, []string{"A Profile only reaches clusters in its own namespace (lab)."}) {
		t.Errorf("matched %q\nnot matching %q\nnotes %q", matched, notMatching, notes)
	}
}

func TestExplainCluster(t *testing.T) {
	page := registeredCluster(t, "fleet/east", `{"env":"prod"}`, `{"ready":true,"connectionStatus":"Down"}`)
	matching := `"status":{"matchingClusters":[{"namespace":"fleet","name":"east"}]}`
	objects := []*unstructured.Unstructured{targetingObject(t, ClusterGroup, "ClusterSet", "one", `{"spec":{"maxReplicas":3},"status":{"matchingClusterRefs":[{"namespace":"fleet","name":"east"}]}}`)}
	for name, body := range map[string]string{
		"app":     `{"spec":{"clusterSelector":{"matchLabels":{"env":"prod"}},"dependsOn":["base"]},` + matching + `}`,
		"base":    `{"spec":{},` + matching + `}`,
		"invalid": `{"spec":{"clusterSelector":{"matchLabels":{"env":"not a label!"}}}}`,
		"far":     `{"spec":{"clusterSelector":{"matchLabels":{"tier":"1","zone":"north"}}}}`,
		"near":    `{"spec":{"clusterSelector":{"matchLabels":{"env":"dev"}}}}`,
		"set":     `{"spec":{"setRefs":["one","gone"]}}`,
		"named":   `{"spec":{"clusterRefs":[{"namespace":"fleet","name":"west"}]}}`,
		"unused":  `{"spec":{}}`,
	} {
		objects = append(objects, targetingObject(t, ConfigGroup, "ClusterProfile", name, body))
	}
	matched, notMatching, notes := explained(t, page, allNamespaces("clusterprofiles", "profiles", "sets", "clustersets"), objects...)
	stopped := targetingObject(t, ConfigGroup, "ClusterProfile", "broken", `{"spec":{"clusterSelector":{"matchLabels":{"env":"bad!"}}},`+matching+`}`)
	rows, _, _ := explained(t, page, allNamespaces("clusterprofiles", "profiles"), stopped)
	if len(rows) != 1 || !strings.Contains(rows[0], "can’t evaluate this profile") {
		t.Fatal(rows)
	}
	if want := []string{"app:  | Sveltos hasn’t recorded a result yet.", "base: Required by ClusterProfile app. | Sveltos hasn’t recorded a result yet."}; !slices.Equal(matched, want) {
		t.Errorf("matched %q", matched)
	}
	if want := []string{
		"set: ClusterSet one matches it, but skips it while its connection is down. ClusterSet gone doesn’t exist.",
		"near: Label env is prod, needs dev.",
		"far: Label tier is missing, needs 1. Label zone is missing, needs north.",
		"invalid: The cluster selector isn’t valid, so Sveltos can’t evaluate this profile. Check its labels, operators and values.",
		"named: This cluster isn’t listed.",
		"unused: This profile selects no clusters by itself.",
	}; !slices.Equal(notMatching, want) || notes != nil {
		t.Errorf("not matching %q\nnotes %q", notMatching, notes)
	}
}

func TestNotReady(t *testing.T) {
	now := metav1.Now()
	for _, tc := range []struct {
		kind, status, want string
		deleted            bool
	}{
		{kind: "SveltosCluster", status: `{"ready":true,"connectionStatus":"Down"}`},
		{kind: "SveltosCluster", status: `{}`, want: "the cluster isn’t ready."},
		{kind: "SveltosCluster", status: `{"ready":true}`, deleted: true, want: "the cluster is being deleted."},
		{kind: "Cluster", status: `{"initialization":{"controlPlaneInitialized":true}}`},
		{kind: "Cluster", status: `{"conditions":[{"type":"ControlPlaneInitialized","status":"True"}]}`},
		{kind: "Cluster", status: `{"ready":true}`, want: "the cluster isn’t ready."},
	} {
		cluster := targetingObject(t, clusterGroups[tc.kind], tc.kind, "fleet/east", `{"status":`+tc.status+`}`)
		if tc.deleted {
			cluster.SetDeletionTimestamp(&now)
		}
		if got := notReady(cluster); got != tc.want {
			t.Errorf("%s %s: got %q, want %q", tc.kind, tc.status, got, tc.want)
		}
	}
}

func TestExplainFormerMatch(t *testing.T) {
	page := targetingObject(t, ConfigGroup, "ClusterProfile", "page", `{"spec":{"clusterSelector":{"matchLabels":{"tier":"1"}}}}`)
	out := &Results{Rows: []Result{{Target: resourceid.NewRef(ClusterGroup, "SveltosCluster", "fleet", "east"), OutsideMatch: true}, {Target: resourceid.NewRef(ClusterGroup, "SveltosCluster", "fleet", "gone"), OutsideMatch: true}}}
	clusters := map[resourceid.Ref]*unstructured.Unstructured{out.Rows[0].Target: registeredCluster(t, "fleet/east", `{}`, `{"ready":true}`)}
	Targeting{Read: allNamespaces("clusterprofiles", "sveltosclusters")}.Explain(out, page, nil, clusters)
	if out.Rows[0].MatchReason != "Label tier is missing, needs 1." || out.Rows[1].MatchReason != "" || len(out.NotMatching) != 0 {
		t.Fatalf("%+v", out)
	}
	page.Object["spec"] = map[string]any{"setRefs": []any{"one"}}
	Targeting{Read: allNamespaces("clusterprofiles", "sveltosclusters")}.Explain(out, page, nil, clusters)
	if out.Rows[0].MatchReason != "Radar can’t read ClusterSet one." || len(out.NotMatching) != 0 {
		t.Fatalf("%+v", out)
	}
}

func TestExplainUnrecordedDependency(t *testing.T) {
	const east = `{"matchingClusters":[{"namespace":"lab","name":"east"}]}`
	cluster := registeredCluster(t, "lab/east", `{}`, `{"ready":true}`)
	base := targetingObject(t, ConfigGroup, "Profile", "lab/base", `{}`)
	app := targetingObject(t, ConfigGroup, "Profile", "lab/app", `{"spec":{"dependsOn":["base"]},"status":`+east+`}`)
	elsewhere := targetingObject(t, ConfigGroup, "Profile", "fleet/other", `{"spec":{"dependsOn":["base"]},"status":`+east+`}`)
	const reason = "base: Required by Profile app, but Sveltos hasn’t added it. Automatic dependency deployment may be off."
	read := allNamespaces("profiles", "clusterprofiles", "sveltosclusters", "sets")
	if _, missing, _ := explained(t, cluster, read, base, app, elsewhere); !slices.Equal(missing, []string{reason}) {
		t.Error(missing)
	}
	if _, missing, _ := explained(t, base, read, app, elsewhere, cluster); !slices.Equal(missing, []string{strings.Replace(reason, "base", "east", 1)}) {
		t.Error(missing)
	}
}

func TestExplainCoverage(t *testing.T) {
	cluster := registeredCluster(t, "lab/east", `{}`, `{"ready":true}`)
	read := allNamespaces("profiles", "sveltosclusters")
	page := targetingObject(t, ConfigGroup, "ClusterProfile", "base", `{"spec":{"setRefs":["one"]}}`)
	if _, missing, notes := explained(t, page, read, cluster); missing != nil || !slices.Equal(notes, []string{"Radar can’t read ClusterSet one."}) {
		t.Error(missing, notes)
	}
	if _, missing, notes := explained(t, cluster, read, page); !slices.Equal(missing, []string{"base: Radar can’t read ClusterSet one."}) || !slices.Equal(notes, []string{"Radar couldn’t check all profiles."}) {
		t.Error(missing, notes)
	}
	page = targetingObject(t, ConfigGroup, "ClusterProfile", "base", `{"spec":{"clusterSelector":{"matchLabels":{"env":"prod"}}},"status":{"matchingClusters":[{"namespace":"lab","name":"east"}]}}`)
	read["clusters"] = map[string]bool{}
	if matched, _, notes := explained(t, page, read, cluster); !slices.Equal(matched, []string{"east:  | Sveltos hasn’t recorded a result yet."}) || !slices.Equal(notes, []string{"Radar couldn’t check all clusters."}) {
		t.Error(matched, notes)
	}
}

func TestClusterAPIOnboarding(t *testing.T) {
	cluster := targetingObject(t, clusterGroups["Cluster"], "Cluster", "lab/east", `{"metadata":{"labels":{"env":"prod"}},"status":{"initialization":{"controlPlaneInitialized":true}}}`)
	read := allNamespaces("clusterprofiles", "clusters")
	for env, want := range map[string]bool{"prod": true, "dev": false} {
		page := targetingObject(t, ConfigGroup, "ClusterProfile", "base", `{"spec":{"clusterSelector":{"matchLabels":{"env":"`+env+`"}},"clusterRefs":[{"kind":"Cluster","namespace":"lab","name":"east"}]}}`)
		_, missing, _ := explained(t, page, read, cluster)
		if len(missing) != 1 || strings.Contains(missing[0], "onboarding annotation") != want {
			t.Fatal(env, missing)
		}
	}
}

func TestClassifierAttribution(t *testing.T) {
	owner := targetingObject(t, ClusterGroup, "Classifier", "region", `{"spec":{"classifierLabels":[{"key":"area","value":"north"},{"key":"zone","value":"one"}]}}`)
	holder := targetingObject(t, ClusterGroup, "Classifier", "base", `{"spec":{"classifierLabels":[{"key":"zone","value":"two"}]}}`)
	cluster := registeredCluster(t, "blue/edge", `{"area":"west","zone":"two"}`, `{}`)
	report := targetingObject(t, ClusterGroup, "ClassifierReport", "blue/result", `{"spec":{"clusterType":"Sveltos","clusterNamespace":"blue","clusterName":"edge","classifierName":"region","match":true},"status":{"deploymentStatus":"Provisioned","managedLabels":["area"],"unmanagedLabels":[{"key":"zone","failureMessage":"classifier base currently manages this label"}]}}`)
	local := targetingObject(t, ClusterGroup, "ClassifierReport", "projectsveltos/local", `{"spec":{"clusterName":"","clusterNamespace":"","classifierName":"region"}}`)
	if result := Classify(owner, []*unstructured.Unstructured{local}, nil, nil, false); len(result.Clusters) > 0 || result.ReportsIncomplete {
		t.Fatal("agent copy counted")
	}
	reports := []*unstructured.Unstructured{report}
	clusters := IndexObjects([]*unstructured.Unstructured{cluster})
	result := Classify(owner, reports, nil, clusters, false)
	if len(result.Clusters) != 1 || !result.OwnersIncomplete {
		t.Fatalf("unexpected reports: %+v", result)
	}
	row := result.Clusters[0]
	if len(row.Labels) != 2 || row.Labels[0].Current == nil || *row.Labels[0].Current != "west" || row.Labels[0].State == "Managed" || row.Labels[0].Requested == nil || *row.Labels[0].Requested != "north" || row.Labels[1].Holder != nil || row.Labels[1].State != "Blocked" || row.Labels[1].Requested == nil || *row.Labels[1].Requested != "one" {
		t.Fatalf("label claims: %+v", row)
	}
	cluster = cluster.DeepCopy()
	cluster.SetLabels(map[string]string{"area": "north", "zone": "two"})
	clusters[objectRef(cluster)] = cluster
	partial := Classify(owner, reports, nil, clusters, false).Clusters[0]
	if partial.VerifiedLabels != 1 || partial.State != "Label held" || len(partial.Labels) != 1 {
		t.Fatalf("partial assignment: %+v", partial)
	}
	held := report.DeepCopy()
	held.SetName("other")
	held.Object["spec"].(map[string]any)["classifierName"] = holder.GetName()
	held.Object["status"] = map[string]any{"managedLabels": []any{"zone"}}
	reverse := Classify(cluster, append(reports, held), IndexObjects([]*unstructured.Unstructured{owner, holder}), nil, false)
	if reverse.OwnersIncomplete || len(reverse.Labels) != 2 || reverse.Labels[0].Owner.Name != "region" || reverse.Labels[1].Owner.Name != "base" || len(reverse.Labels[1].Requests) != 1 || reverse.Labels[1].Requests[0].Value != "one" {
		t.Fatalf("reverse: %+v", reverse)
	}
	leaving := owner.DeepCopy()
	now := metav1.Now()
	leaving.SetDeletionTimestamp(&now)
	if result := Classify(cluster, append(reports, held), IndexObjects([]*unstructured.Unstructured{leaving, holder}), nil, false); result.OwnersIncomplete || len(result.Labels) != 1 || result.Labels[0].Owner.Name != "base" {
		t.Fatalf("classifier being deleted: %+v", result)
	}
	cluster.SetLabels(map[string]string{"area": "north", "zone": "manual"})
	conflict := Classify(owner, reports, IndexObjects([]*unstructured.Unstructured{holder}), clusters, false).Clusters[0].Labels[0]
	if conflict.Holder == nil || conflict.Current == nil || *conflict.Current != "manual" {
		t.Fatalf("changed contested label: %+v", conflict)
	}
	contested := Classify(cluster, reports, IndexObjects([]*unstructured.Unstructured{owner, holder}), nil, false).Labels[0]
	if contested.Key != "zone" || contested.Expected == nil || *contested.Expected != "two" || contested.Current == nil || *contested.Current != "manual" {
		t.Fatalf("conflict without holder report: %+v", contested)
	}
	hidden := Classify(owner, reports, nil, nil, false)
	if !hidden.ClustersIncomplete || len(hidden.Clusters) != 1 || !hidden.Clusters[0].Unchecked || hidden.Clusters[0].Cluster.Name != "edge" || hidden.Clusters[0].Labels[0].Current != nil {
		t.Fatalf("hidden cluster: %+v", hidden)
	}
	count := CountClassifications([]*unstructured.Unstructured{owner}, append(reports, report), clusters, true)["region"]
	if count.Matched != 1 || count.Problems != 1 || !count.Incomplete {
		t.Fatalf("counts: %+v", count)
	}
}

func TestClassificationEvidence(t *testing.T) {
	c := registeredCluster(t, "blue/edge", `{"tier":"gold"}`, `{}`)
	for _, tc := range []struct{ kind, spec, status, state string }{
		{"Classifier", `,"match":false`, `{"deploymentStatus":"Provisioning","failureMessage":"cannot proceed deploying. Either cluster is paused or not ready."}`, "Not evaluated"},
		{"Classifier", `,"match":true`, `{"deploymentStatus":"Provisioning","managedLabels":["tier"],"failureMessage":"cannot proceed deploying. Either cluster is paused or not ready."}`, "Not evaluated"},
		{"Classifier", `,"match":false`, `{"deploymentStatus":"Provisioned"}`, "No match reported"},
		{"Classifier", `,"match":true`, `{"deploymentStatus":"Provisioned","managedLabels":["tier"],"agentFailureMessage":"timeout"}`, "Failed"},
		{"ManagementClusterClassifier", "", "{}", "Matched"},
	} {
		page := targetingObject(t, ClusterGroup, tc.kind, "test", `{"spec":{"classifierLabels":[{"key":"tier","value":"gold"}]},"status":{"failureMessage":"cannot list namespaces"}}`)
		report := targetingObject(t, ClusterGroup, tc.kind+"Report", "blue/hash", `{"spec":{"classifierName":"test","clusterName":"edge","clusterNamespace":"blue","clusterType":"Sveltos"`+tc.spec+`},"status":`+tc.status+`}`)
		result := Classify(page, []*unstructured.Unstructured{report}, nil, IndexObjects([]*unstructured.Unstructured{c}), false)
		if len(result.Clusters) != 1 || result.Clusters[0].State != tc.state || (result.Failure != "") != (tc.kind == "ManagementClusterClassifier") {
			t.Errorf("%s: %+v", tc.state, result)
		}
		if stale := strings.Contains(tc.spec, "true"); stale != strings.HasPrefix(result.Clusters[0].Reason, "The last result matched") || stale != (result.Clusters[0].VerifiedLabels == 1) {
			t.Errorf("last match for %s: %+v", tc.state, result.Clusters[0])
		}
		if tc.kind == "ManagementClusterClassifier" {
			for _, reports := range [][]*unstructured.Unstructured{nil, {report}} {
				counts := CountClassifications([]*unstructured.Unstructured{page}, reports, IndexObjects([]*unstructured.Unstructured{c}), false)["test"]
				if !counts.Failed || counts.Problems != 0 || counts.Matched != len(reports) {
					t.Fatalf("management failure: %+v", counts)
				}
			}
		} else {
			counts := CountClassifications([]*unstructured.Unstructured{page}, []*unstructured.Unstructured{report}, nil, false)["test"]
			if (counts.Problems > 0) != (tc.state == "Failed") || (counts.Matched > 0) != strings.Contains(tc.spec, "true") {
				t.Errorf("attention for %s: %+v", tc.state, counts)
			}
		}
	}
}

func TestClassificationStoppedMatching(t *testing.T) {
	page := targetingObject(t, ClusterGroup, "Classifier", "region", `{"spec":{"classifierLabels":[{"key":"region","value":"eu"},{"key":"tier","value":"gold"}]}}`)
	report := targetingObject(t, ClusterGroup, "ClassifierReport", "blue/region", `{"spec":{"classifierName":"region","clusterName":"edge","clusterNamespace":"blue","clusterType":"Sveltos","match":false},"status":{"deploymentStatus":"Provisioned","managedLabels":["region"],"unmanagedLabels":[{"key":"tier","failureMessage":"classifier other currently manage this"}]}}`)
	c := registeredCluster(t, "blue/edge", `{}`, `{}`)
	clusters := IndexObjects([]*unstructured.Unstructured{c})
	row := Classify(page, []*unstructured.Unstructured{report}, nil, clusters, false).Clusters[0]
	if row.State != "No match reported" || len(row.Labels) != 0 {
		t.Fatalf("classifier page: %+v", row)
	}
	if labels := Classify(c, []*unstructured.Unstructured{report}, IndexObjects([]*unstructured.Unstructured{page}), nil, false).Labels; len(labels) != 0 {
		t.Fatalf("cluster page: %+v", labels)
	}
	if count := CountClassifications([]*unstructured.Unstructured{page}, []*unstructured.Unstructured{report}, clusters, false)["region"]; count.Matched != 0 || count.Problems != 0 {
		t.Fatalf("counts: %+v", count)
	}
}

func TestSveltosReportLimit(t *testing.T) {
	page := targetingObject(t, ClusterGroup, "Classifier", "base", `{}`)
	var reports, clusters []*unstructured.Unstructured
	for n := 0; n <= detailLimit; n++ {
		name := fmt.Sprintf("edge-%03d", n)
		status := `{"deploymentStatus":"Provisioned"}`
		if n == detailLimit {
			status = `{"deploymentStatus":"Failed","failureMessage":"cannot reach cluster"}`
		}
		reports = append(reports, targetingObject(t, ClusterGroup, "ClassifierReport", "blue/"+name, `{"spec":{"classifierName":"base","clusterName":"`+name+`","clusterNamespace":"blue","clusterType":"Sveltos","match":false},"status":`+status+`}`))
		clusters = append(clusters, registeredCluster(t, "blue/"+name, `{}`, `{}`))
	}
	out := Classify(page, reports, nil, IndexObjects(clusters), false)
	if out.OmittedClusters != 1 || len(out.Clusters) != detailLimit || out.Clusters[0].Reason != "cannot reach cluster" {
		t.Fatal("failure lost beyond the report limit")
	}
}

func TestSveltosSelection(t *testing.T) {
	page := targetingObject(t, ClusterGroup, "Set", "blue/wave", `{"spec":{"clusterSelector":{"matchLabels":{"tier":"edge"}},"clusterRefs":[{"name":"a"}]},"status":{"matchingClusterRefs":[{"name":"a"},{"name":"b"},{"name":"c"}],"selectedClusterRefs":[{"name":"a"}]}}`)
	p := targetingObject(t, ConfigGroup, "Profile", "blue/apps", `{"spec":{"setRefs":["wave"]}}`)
	a := registeredCluster(t, "blue/a", `{}`, `{}`)
	b := registeredCluster(t, "blue/b", `{"tier":"edge"}`, `{}`)
	c := registeredCluster(t, "blue/c", `{"tier":"edge"}`, `{"connectionStatus":"Down"}`)
	clusters := IndexObjects([]*unstructured.Unstructured{a, b, c})
	out := ExplainSelection(page, clusters, []*unstructured.Unstructured{p}, nil, false, false)
	if len(out.Profiles) != 1 || len(out.Clusters) != 3 || !strings.Contains(out.LimitReason, "maxReplicas") {
		t.Fatalf("missing limit: %+v", out)
	}
	page.Object["spec"].(map[string]any)["maxReplicas"] = int64(1)
	out = ExplainSelection(page, clusters, nil, nil, false, true)
	if !out.ProfilesIncomplete || out.Selected != 1 || out.Clusters[0].State != "Selected" || !strings.Contains(out.LimitReason, "limit") || !strings.Contains(out.Clusters[2].Reason, "connection") {
		t.Fatalf("limited: %+v", out)
	}
	delete(clusters, objectRef(a))
	out = ExplainSelection(page, clusters, nil, nil, true, false)
	if out.Selected != 1 || out.Blocker != "" || len(out.Clusters) != 3 || out.Clusters[0].Cluster.Name != "a" || !strings.Contains(out.LimitReason, "limit") {
		t.Fatalf("unreadable: %+v", out)
	}
	read := ReadCoverage{"sveltosclusters": {"blue": true}}
	out = ExplainSelection(page, clusters, nil, read, false, false)
	if out.Blocker == "" || out.Selected != 1 || out.ClustersIncomplete {
		t.Fatalf("deleted: %+v", out)
	}
}

func TestRepeatedSelectionUsesCapacity(t *testing.T) {
	page := targetingObject(t, ClusterGroup, "Set", "blue/wave", `{"spec":{"clusterSelector":{"matchLabels":{"tier":"edge"}},"clusterRefs":[{"name":"a"}]},"status":{"matchingClusterRefs":[{"name":"a"},{"name":"a"},{"name":"b"}],"selectedClusterRefs":[{"name":"a"},{"name":"a"}]}}`)
	page.Object["spec"].(map[string]any)["maxReplicas"] = int64(2)
	a := registeredCluster(t, "blue/a", `{"tier":"edge"}`, `{}`)
	b := registeredCluster(t, "blue/b", `{"tier":"edge"}`, `{}`)
	out := ExplainSelection(page, IndexObjects([]*unstructured.Unstructured{a, b}), nil, nil, false, false)
	if out.Selected != 2 || len(out.Clusters) != 2 || !strings.Contains(out.LimitReason, "Repeated") || !strings.Contains(parseSet(page).exclusion(objectRef(b), b), "limit of 2") {
		t.Fatalf("duplicate selection: %+v", out)
	}
}

func TestSetSelectionEvidence(t *testing.T) {
	page := targetingObject(t, ClusterGroup, "ClusterSet", "wave", `{"spec":{"maxReplicas":2,"clusterSelector":{"matchLabels":{"tier":"edge"}},"clusterRefs":[{"kind":"Cluster","namespace":"blue","name":"gone"}]},"status":{"selectedClusterRefs":[{"name":"old","namespace":"blue"}]}}`)
	unready := registeredCluster(t, "blue/new", `{"tier":"edge"}`, `{"ready":false}`)
	paused := registeredCluster(t, "blue/pause", `{"tier":"edge"}`, `{"ready":true}`)
	paused.Object["spec"] = map[string]any{"paused": true}
	rows := ExplainSelection(page, IndexObjects([]*unstructured.Unstructured{paused, unready}), nil, allNamespaces("clusters", "sveltosclusters"), false, false)
	if rows.Blocker != "" || len(rows.Clusters) != 4 || rows.Clusters[0].Cluster.Name != "old" || rows.Clusters[2].State != "Waiting" || rows.Clusters[3].State != "Waiting" {
		t.Fatalf("selector-only deletion or missing Cluster API reference blocked selection: %+v", rows.Clusters)
	}
	if rows.Clusters[3].Reason != "Labels match, but Sveltos hasn’t added it." || !strings.Contains(rows.Clusters[2].Reason, "isn’t ready") {
		t.Fatal(rows.Clusters)
	}
	profile := profileRules{sets: []setRules{parseSet(page)}}
	_, gaps, _ := profile.check(objectRef(paused), paused)
	if len(gaps) != 1 || gaps[0] != "ClusterSet wave hasn’t selected it." {
		t.Fatal(gaps)
	}
}

func TestClassifierEmptyLabelAndReportScope(t *testing.T) {
	owner := targetingObject(t, ClusterGroup, "Classifier", "flag", `{"spec":{"classifierLabels":[{"key":"active","value":""}]}}`)
	cluster := registeredCluster(t, "blue/edge", `{"active":""}`, `{}`)
	report := targetingObject(t, ClusterGroup, "ClassifierReport", "blue/item", `{"spec":{"classifierName":"flag","clusterName":"edge","clusterNamespace":"blue","clusterType":"Sveltos","match":true},"status":{"deploymentStatus":"Provisioned","managedLabels":["active"]}}`)
	reports := []*unstructured.Unstructured{report}
	indexed := IndexObjects([]*unstructured.Unstructured{owner})
	facts := Classify(cluster, reports, indexed, nil, false)
	if len(facts.Labels) != 1 || facts.Labels[0].Current == nil || facts.Labels[0].Expected != nil {
		t.Fatal(facts)
	}
	cluster.SetLabels(nil)
	facts = Classify(cluster, reports, indexed, nil, false)
	if len(facts.Labels) != 1 || facts.Labels[0].Current != nil || facts.Labels[0].Expected == nil || *facts.Labels[0].Expected != "" {
		t.Fatal(facts)
	}
	report.SetNamespace("other")
	result := Classify(owner, reports, nil, IndexObjects([]*unstructured.Unstructured{cluster}), false)
	if len(result.Clusters) != 0 || !result.ReportsIncomplete {
		t.Fatal(result)
	}
}
