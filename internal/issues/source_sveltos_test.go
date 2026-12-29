package issues

import (
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/sveltos"
)

func TestSveltosGroupedAccess(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	p := &fakeProvider{dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{}, kinds: map[schema.GroupVersionResource]string{gvr: "ClusterSummary"}, namespaced: map[schema.GroupVersionResource]bool{gvr: true}}
	for _, name := range []string{"east", "west"} {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"clusterName": name}, "status": map[string]any{"failureMessage": "cannot evaluate selector"}}}
		u.SetKind("ClusterSummary")
		u.SetAPIVersion(gvr.GroupVersion().String())
		u.SetNamespace("team")
		u.SetName("summary-" + name)
		u.SetOwnerReferences([]metav1.OwnerReference{{Kind: "ClusterProfile", Name: "restricted", APIVersion: u.GetAPIVersion()}})
		p.dynamic[gvr] = append(p.dynamic[gvr], u)
	}
	f := Filters{Grouped: true, Kinds: []string{"ClusterProfile"}}
	rows := Compose(p, f)
	if len(rows) != 1 || rows[0].Kind != "ClusterProfile" || rows[0].Name != "restricted" || rows[0].Namespace != "" || rows[0].Count != 2 || len(rows[0].Members) != 2 || !strings.Contains(rows[0].Cause, "west") || rows[0].Cause == "" || rows[0].Action == "" {
		t.Fatalf("grouped: %+v", rows)
	}
	for range 2 {
		if got := Compose(p, f); !strings.HasPrefix(got[0].Message, "east: ") {
			t.Fatalf("quoted target depends on list order: %s", got[0].Message)
		}
		slices.Reverse(p.dynamic[gvr])
	}
	conflict := p.dynamic[gvr][0].DeepCopy()
	conflict.SetName("third")
	conflict.Object["status"] = map[string]any{"failureMessage": "The Sveltos profile currently deploying this resource is ClusterProfile other"}
	p.dynamic[gvr] = append(p.dynamic[gvr], conflict)
	mixed := Compose(p, f)
	if len(mixed) != 2 || mixed[0].ID == mixed[1].ID || mixed[0].Cause == "" || mixed[1].Cause == "" || strings.HasSuffix(mixed[1].Message, ": ") {
		t.Fatalf("mixed causes: %+v", mixed)
	}
	p.dynamic[gvr] = p.dynamic[gvr][:2]
	f.CanReadClusterScoped = func(kind, group string) bool { return false }
	if got := Compose(p, f); len(got) != 0 {
		t.Fatalf("unreadable owner matched: %+v", got)
	}
	f.Kinds = []string{"ClusterSummary"}
	rows = Compose(p, f)
	if len(rows) != 2 || rows[0].ID == rows[1].ID || rows[0].Owner.Kind != "" || strings.Contains(rows[0].Message, "restricted") {
		t.Fatalf("summary only: %+v", rows)
	}
}

func TestSveltosRetry(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	feature := map[string]any{"featureID": "Helm", "status": "Failed", "failureMessage": "no chart found", "consecutiveFailures": int64(2)}
	u := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"featureSummaries": []any{feature}}}}
	u.SetName("run")
	u.SetNamespace("team")
	u.SetOwnerReferences([]metav1.OwnerReference{{Kind: "Profile", Name: "app", APIVersion: gvr.GroupVersion().String()}})
	var id string
	for _, tc := range []struct {
		state string
		count int64
		want  Severity
	}{
		{"Failed", 2, SeverityWarning}, {"Provisioning", 2, SeverityWarning}, {"Failed", 3, SeverityCritical}, {"Provisioning", 3, SeverityCritical}, {"FailedNonRetriable", 1, SeverityCritical},
	} {
		feature["status"], feature["consecutiveFailures"] = tc.state, tc.count
		rows := composeAll(gvr, "ClusterSummary", u)["run"]
		if len(rows) != 1 || rows[0].Severity != tc.want || rows[0].Owner.Namespace != "team" || !strings.Contains(rows[0].Message, "no chart found") || id != "" && rows[0].ID != id {
			t.Fatalf("%+v: %+v", tc, rows)
		}
		id = rows[0].ID
	}
	u.Object["status"].(map[string]any)["helmReleaseSummaries"] = []any{map[string]any{"failureMessage": "release error"}}
	feature["status"], feature["consecutiveFailures"] = "Failed", int64(1)
	first := composeAll(gvr, "ClusterSummary", u)["run"]
	if len(first) != 1 || !strings.Contains(first[0].Message, "Helm: no chart found") {
		t.Fatalf("early Helm failure: %+v", first)
	}
	feature["failureMessage"] = `error executing template "opaque-sentinel {{.Missing}}": missing key`
	rows := composeAll(gvr, "ClusterSummary", u)["run"]
	if len(rows) != 1 || strings.Contains(rows[0].Message, "opaque-sentinel") || !strings.Contains(rows[0].Message, "error executing template") {
		t.Fatalf("template: %+v", rows)
	}
	feature["failureMessage"] = "chart=shop: failed to unmarshal patch 'a:\n  opaque-sentinel': invalid YAML"
	rows = composeAll(gvr, "ClusterSummary", u)["run"]
	if len(rows) != 1 || !strings.Contains(rows[0].Message, "Helm: chart=shop: failed to unmarshal patch (input hidden)") || strings.Contains(rows[0].Message, "opaque-sentinel") {
		t.Fatalf("patch: %+v", rows)
	}
	gvr.Group = "example.org"
	if len(composeAll(gvr, "ClusterSummary", u)) > 0 {
		t.Fatal("matched an unrelated summary")
	}
}

func TestSveltosProfileSetup(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
	global := gvr
	global.Resource = "clusterprofiles"
	p := &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{},
		kinds:      map[schema.GroupVersionResource]string{gvr: "Profile", global: "ClusterProfile"},
		namespaced: map[schema.GroupVersionResource]bool{gvr: true, global: false},
	}
	for resource, kind := range p.kinds {
		u := &unstructured.Unstructured{}
		u.SetKind(kind)
		u.SetAPIVersion(resource.GroupVersion().String())
		u.SetName("logging")
		if resource == gvr {
			u.SetNamespace("orchard")
		}
		ref := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": u.GetNamespace(), "name": "east"}
		message := "global only"
		if resource == gvr {
			message = "permission denied: failed to unmarshal patch 'private'"
		}
		u.Object["status"] = map[string]any{"matchingClusters": []any{ref}, "failedClusters": []any{map[string]any{"clusterRef": ref, "failureMessage": message}}}
		p.dynamic[resource] = []*unstructured.Unstructured{u}
	}
	f := Filters{Namespaces: []string{"orchard"}, CanReadClusterScoped: func(string, string) bool { return false }}
	rows := Compose(p, f)
	if len(rows) != 1 || rows[0].Kind != "Profile" || rows[0].Reason != "SveltosProfileFailed" || !strings.Contains(rows[0].Cause, "update the ClusterSummary for SveltosCluster orchard/east") || !strings.Contains(rows[0].Message, "orchard/east") || !strings.Contains(rows[0].Message, "permission denied") || strings.Contains(rows[0].Message, "global only") || strings.Contains(rows[0].Message, "private") {
		t.Fatalf("%+v", rows)
	}
	p.dynamic[gvr][0].SetAnnotations(map[string]string{sveltos.PauseAnnotation: ""})
	if rows := Compose(p, f); len(rows) != 0 {
		t.Fatalf("paused: %+v", rows)
	}
}
