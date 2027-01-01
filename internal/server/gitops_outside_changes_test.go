package server

import (
	"reflect"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	gitopstree "github.com/skyhook-io/radar/pkg/gitops/tree"
	"github.com/skyhook-io/radar/pkg/topology"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var helmOwner = &topology.ResourceRef{Group: "helm.toolkit.fluxcd.io", Kind: "HelmRelease", Namespace: "prod", Name: "api"}

func fluxHelmOwner(drift map[string]any) *unstructured.Unstructured {
	spec := map[string]any{"interval": "10m"}
	if drift != nil {
		spec["driftDetection"] = drift
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
		"metadata": map[string]any{"namespace": "prod", "name": "api"}, "spec": spec,
	}}
}

func withTime(e metav1.ManagedFieldsEntry, at string) metav1.ManagedFieldsEntry {
	parsed, _ := time.Parse(time.RFC3339, at)
	e.Time = &metav1.Time{Time: parsed}
	return e
}

func TestClassifyOutsideObjectSortsWriters(t *testing.T) {
	status := fieldsEntry(t, "kubectl", metav1.ManagedFieldsOperationUpdate, map[string]any{"f:status": map[string]any{"f:replicas": map[string]any{}}})
	status.Subresource = "status"
	obj := evidenceTarget(t, nil, []metav1.ManagedFieldsEntry{
		fieldsEntry(t, "helm-controller", metav1.ManagedFieldsOperationApply, map[string]any{"f:spec": map[string]any{"f:template": map[string]any{}}}),
		withTime(fieldsEntry(t, "kubectl-patch", metav1.ManagedFieldsOperationUpdate, map[string]any{"f:spec": map[string]any{"f:replicas": map[string]any{}}}), "2026-11-09T10:00:00Z"),
		fieldsEntry(t, "kubectl-rollout", metav1.ManagedFieldsOperationUpdate, map[string]any{"f:spec": map[string]any{"f:template": map[string]any{"f:metadata": map[string]any{"f:annotations": map[string]any{"f:kubectl.kubernetes.io/restartedAt": map[string]any{}}}}}}),
		fieldsEntry(t, "node-fetch", metav1.ManagedFieldsOperationUpdate, map[string]any{"f:metadata": map[string]any{"f:labels": map[string]any{"f:k8slens-edit-resource-version": map[string]any{}}}}),
		fieldsEntry(t, "kube-controller-manager", metav1.ManagedFieldsOperationUpdate, map[string]any{"f:metadata": map[string]any{"f:annotations": map[string]any{"f:deployment.kubernetes.io/revision": map[string]any{}}}}),
		status,
	})
	out, harmless, other := classifyOutsideObject(obj, helmOwner, fluxHelmOwner(map[string]any{"mode": "warn"}), nil)
	want := []outsideChange{{Manager: "kubectl-patch", Tool: "kubectl patch", Operation: "Update", Time: "2026-11-09T10:00:00Z", Paths: []string{"spec.replicas"}, Values: map[string]string{"spec.replicas": "3"}, Outcome: "reported"}}
	if !reflect.DeepEqual(out.Changes, want) {
		t.Fatalf("changes = %+v", out.Changes)
	}
	if out.Ref != (outsideRef{Group: "apps", Kind: "Deployment", Namespace: "prod", Name: "api"}) {
		t.Fatalf("ref = %+v", out.Ref)
	}
	if !reflect.DeepEqual(harmless, []string{"kubectl rollout restart", "Lens edit marker"}) || !reflect.DeepEqual(other, []string{"kube-controller-manager"}) {
		t.Fatalf("harmless = %q, other = %q", harmless, other)
	}
}

// kubectl scale writes through the scale subresource; its managedFields entry
// records spec.replicas on the object like any other write.
func TestClassifyOutsideObjectCountsAScaleWrite(t *testing.T) {
	scale := fieldsEntry(t, "kubectl", metav1.ManagedFieldsOperationUpdate, map[string]any{"f:spec": map[string]any{"f:replicas": map[string]any{}}})
	scale.Subresource = "scale"
	hpa := fieldsEntry(t, "kube-controller-manager", metav1.ManagedFieldsOperationUpdate, map[string]any{"f:spec": map[string]any{"f:replicas": map[string]any{}}})
	hpa.Subresource = "scale"
	out, _, _ := classifyOutsideObject(evidenceTarget(t, nil, []metav1.ManagedFieldsEntry{scale}), helmOwner, fluxHelmOwner(nil), nil)
	if len(out.Changes) != 1 || !reflect.DeepEqual(out.Changes[0].Paths, []string{"spec.replicas"}) || out.Changes[0].Manager != "kubectl" {
		t.Fatalf("changes = %+v", out.Changes)
	}
	out, _, other := classifyOutsideObject(evidenceTarget(t, nil, []metav1.ManagedFieldsEntry{hpa}), helmOwner, fluxHelmOwner(nil), nil)
	if len(out.Changes) != 0 || !reflect.DeepEqual(other, []string{"kube-controller-manager"}) {
		t.Fatalf("changes = %+v, other = %q", out.Changes, other)
	}
}

func TestClassifyOutsideObjectCapsPaths(t *testing.T) {
	labels := map[string]any{}
	for _, k := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n"} {
		labels["f:"+k] = map[string]any{}
	}
	obj := evidenceTarget(t, nil, []metav1.ManagedFieldsEntry{fieldsEntry(t, "kubectl-label", metav1.ManagedFieldsOperationUpdate, map[string]any{"f:metadata": map[string]any{"f:labels": labels}})})
	out, _, _ := classifyOutsideObject(obj, helmOwner, fluxHelmOwner(nil), nil)
	if len(out.Changes) != 1 || len(out.Changes[0].Paths) != 12 || out.Changes[0].MorePaths != 2 || out.Changes[0].Outcome != "stays" {
		t.Fatalf("changes = %+v", out.Changes)
	}
}

func TestClassifyOutsideObjectIgnoredByDriftRule(t *testing.T) {
	obj := evidenceTarget(t, nil, []metav1.ManagedFieldsEntry{fieldsEntry(t, "kubectl-scale", metav1.ManagedFieldsOperationUpdate, map[string]any{"f:spec": map[string]any{"f:replicas": map[string]any{}}})})
	owner := fluxHelmOwner(map[string]any{"mode": "enabled", "ignore": []any{map[string]any{"paths": []any{"/spec/replicas"}}}})
	out, _, _ := classifyOutsideObject(obj, helmOwner, owner, nil)
	if len(out.Changes) != 1 || out.Changes[0].Outcome != "ignored" {
		t.Fatalf("changes = %+v", out.Changes)
	}
}

func TestOutsideValueAllowlist(t *testing.T) {
	obj := map[string]any{"spec": map[string]any{"replicas": int64(3), "template": map[string]any{"spec": map[string]any{"containers": []any{
		map[string]any{"name": "engine", "image": "engine:2", "env": []any{map[string]any{"name": "TOKEN", "value": "secret"}},
			"resources": map[string]any{"limits": map[string]any{"memory": "1Gi"}}},
	}}}}, "metadata": map[string]any{"annotations": map[string]any{"x": "y"}}}
	for path, want := range map[string]string{
		"spec.replicas": "3",
		"spec.template.spec.containers[name=engine].image":                   "engine:2",
		"spec.template.spec.containers[name=engine].resources.limits.memory": "1Gi",
	} {
		if got, ok := outsideValue(obj, path); !ok || got != want {
			t.Errorf("outsideValue(%q) = %q, %v; want %q", path, got, ok, want)
		}
	}
	obj["metadata"].(map[string]any)["annotations"].(map[string]any)["team.resources.limits.note"] = "private"
	obj["data"] = map[string]any{"app.resources.requests.yaml": "private", "image": "private"}
	for _, path := range []string{"spec.template.spec.containers[name=engine].env[name=TOKEN].value", `metadata.annotations["x"]`, "spec.template.spec.containers[name=engine]",
		`metadata.annotations["team.resources.limits.note"]`, `data["app.resources.requests.yaml"]`, "data.image"} {
		if got, ok := outsideValue(obj, path); ok {
			t.Errorf("outsideValue(%q) leaked %q", path, got)
		}
	}
}

func TestOutsideOutcome(t *testing.T) {
	yes := true
	no := false
	for _, tc := range []struct {
		policy *gitOpsWritePolicy
		ignore string
		want   string
	}{
		{nil, "", "unknown"},
		{&gitOpsWritePolicy{Tool: "fluxcd", Suspended: &yes, DriftDetection: "enabled"}, "", "suspended"},
		{&gitOpsWritePolicy{Tool: "fluxcd", Suspended: &no, DriftDetection: "enabled", ObjectReconcile: "ignore"}, "", "excluded"},
		{&gitOpsWritePolicy{Tool: "fluxcd", Suspended: &no, ObjectReconcile: "ignore"}, "", "opted-out"},
		{&gitOpsWritePolicy{Tool: "fluxcd", Suspended: &no, ObjectReconcile: "if-not-present"}, "", "unconfirmed"},
		{&gitOpsWritePolicy{Tool: "fluxcd", Suspended: &yes, ObjectReconcile: "if-not-present"}, "", "suspended"},
		{&gitOpsWritePolicy{Tool: "fluxcd", Suspended: &no, DriftDetection: "enabled"}, "effective", "ignored"},
		{&gitOpsWritePolicy{Tool: "fluxcd", Suspended: &no}, "", "may-overwrite"},
		{&gitOpsWritePolicy{Tool: "fluxcd", Suspended: &no, DriftDetection: "enabled"}, "", "reverted"},
		{&gitOpsWritePolicy{Tool: "fluxcd", Suspended: &no, DriftDetection: "warn"}, "", "reported"},
		{&gitOpsWritePolicy{Tool: "fluxcd", Suspended: &no, DriftDetection: "disabled"}, "", "stays"},
	} {
		if got := outsideOutcome(tc.policy, tc.ignore); got != tc.want {
			t.Errorf("outsideOutcome(%+v, %q) = %q, want %q", tc.policy, tc.ignore, got, tc.want)
		}
	}
}

func treeNode(group, kind, ns, name string) gitopstree.Node {
	return gitopstree.Node{Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: group, Kind: kind, Namespace: ns, Name: name}}
}

func fakeResolve(group, kind string) (schema.GroupVersionResource, bool) {
	switch kind {
	case "Deployment", "StatefulSet", "DaemonSet":
		return schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: map[string]string{"Deployment": "deployments", "StatefulSet": "statefulsets", "DaemonSet": "daemonsets"}[kind]}, true
	case "Service", "ConfigMap", "ServiceAccount", "PersistentVolumeClaim", "Secret":
		return schema.GroupVersionResource{Version: "v1", Resource: map[string]string{"Service": "services", "ConfigMap": "configmaps", "ServiceAccount": "serviceaccounts", "PersistentVolumeClaim": "persistentvolumeclaims", "Secret": "secrets"}[kind]}, true
	case "Ingress":
		return schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}, true
	case "CronJob", "Job":
		return schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: map[string]string{"CronJob": "cronjobs", "Job": "jobs"}[kind]}, true
	case "Role", "RoleBinding":
		return schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: map[string]string{"Role": "roles", "RoleBinding": "rolebindings"}[kind]}, true
	}
	if len(kind) > 4 && kind[:4] == "Kind" {
		return schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: kind}, true
	}
	return schema.GroupVersionResource{}, false
}

func kustomizationRoot() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization",
		"metadata": map[string]any{"namespace": "flux-system", "name": "apps"},
	}}
}

func TestOutsideListGroupsFromTree(t *testing.T) {
	source := treeNode("source.toolkit.fluxcd.io", "GitRepository", "flux-system", "repo")
	source.Dependency = true
	tree := &gitopstree.ResourceTree{Nodes: []gitopstree.Node{
		{Role: gitopstree.RoleRoot, Ref: gitopstree.ResourceRef{Group: "kustomize.toolkit.fluxcd.io", Kind: "Kustomization", Namespace: "flux-system", Name: "apps"}},
		treeNode("apps", "Deployment", "team", "a"), treeNode("apps", "Deployment", "team", "b"), treeNode("apps", "Deployment", "other", "c"),
		treeNode("", "Secret", "team", "creds"), treeNode("", "Service", "team", "svc"), treeNode("unknown.io", "Widget", "team", "w"),
		source,
	}}
	groups, cov := outsideListGroups(nil, tree, kustomizationRoot(), fakeResolve)
	var got []string
	for _, g := range groups {
		got = append(got, g.GVR.Resource+"/"+g.Namespace)
	}
	if want := []string{"deployments/other", "deployments/team", "services/team"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("groups = %q, want %q", got, want)
	}
	if !reflect.DeepEqual(cov.Skipped, []string{"secrets"}) || !reflect.DeepEqual(cov.NotChecked, []string{"Widget"}) || cov.LabelScan || cov.Truncated {
		t.Fatalf("coverage = %+v", cov)
	}
}

func TestOutsideListGroupsScansHelmReleaseWithoutInventory(t *testing.T) {
	root := fluxHelmOwner(nil)
	root.Object["spec"].(map[string]any)["targetNamespace"] = "apps"
	groups, cov := outsideListGroups(nil, &gitopstree.ResourceTree{}, root, fakeResolve)
	if !cov.LabelScan || len(groups) != 12 {
		t.Fatalf("groups = %d, coverage = %+v", len(groups), cov)
	}
	for _, g := range groups {
		if g.Namespace != "apps" || g.GVR.Resource == "secrets" {
			t.Fatalf("group = %+v", g)
		}
	}
}

func TestOutsideListGroupsStayInsideTheNamespacePin(t *testing.T) {
	k8s.ForceNamespaceScope = true
	k8s.SetFallbackNamespace("team")
	t.Cleanup(func() {
		k8s.ForceNamespaceScope = false
		k8s.SetFallbackNamespace("")
	})
	tree := &gitopstree.ResourceTree{Nodes: []gitopstree.Node{
		treeNode("apps", "Deployment", "team", "a"), treeNode("apps", "Deployment", "elsewhere", "b"), treeNode("", "Service", "elsewhere", "b"),
	}}
	groups, cov := outsideListGroups(nil, tree, kustomizationRoot(), fakeResolve)
	if len(groups) != 1 || groups[0].Namespace != "team" || !reflect.DeepEqual(cov.OutsidePin, []string{"elsewhere"}) {
		t.Fatalf("groups = %+v, coverage = %+v", groups, cov)
	}
}

func TestOutsideListGroupsSayMembersAreHidden(t *testing.T) {
	if _, cov := outsideListGroups(nil, &gitopstree.ResourceTree{HiddenMembers: true}, kustomizationRoot(), fakeResolve); !cov.HiddenMembers {
		t.Fatalf("coverage = %+v", cov)
	}
}

func TestOutsideListGroupsTruncates(t *testing.T) {
	tree := &gitopstree.ResourceTree{}
	for i := 0; i < 45; i++ {
		tree.Nodes = append(tree.Nodes, treeNode("example.io", "Kind"+string(rune('A'+i/26))+string(rune('a'+i%26)), "team", "x"))
	}
	groups, cov := outsideListGroups(nil, tree, kustomizationRoot(), fakeResolve)
	if len(groups) != 40 || !cov.Truncated {
		t.Fatalf("groups = %d, coverage = %+v", len(groups), cov)
	}
}

func TestFluxMemberSelector(t *testing.T) {
	if got := fluxMemberSelector(fluxHelmOwner(nil)); got != "helm.toolkit.fluxcd.io/name=api,helm.toolkit.fluxcd.io/namespace=prod" {
		t.Fatalf("helm selector = %q", got)
	}
	if got := fluxMemberSelector(kustomizationRoot()); got != "kustomize.toolkit.fluxcd.io/name=apps,kustomize.toolkit.fluxcd.io/namespace=flux-system" {
		t.Fatalf("kustomize selector = %q", got)
	}
}

func TestClassifyOutsideObjectSkipsContainersOthersFill(t *testing.T) {
	obj := evidenceTarget(t, nil, []metav1.ManagedFieldsEntry{
		fieldsEntry(t, "helm-controller", metav1.ManagedFieldsOperationApply, map[string]any{"f:metadata": map[string]any{"f:annotations": map[string]any{"f:team": map[string]any{}}}}),
		fieldsEntry(t, "node-fetch", metav1.ManagedFieldsOperationUpdate, map[string]any{"f:metadata": map[string]any{"f:annotations": map[string]any{}}}),
		fieldsEntry(t, "kubectl-patch", metav1.ManagedFieldsOperationUpdate, map[string]any{"f:spec": map[string]any{"f:template": map[string]any{"f:spec": map[string]any{"f:containers": map[string]any{`k:{"name":"app"}`: map[string]any{".": map[string]any{}}}}}}}),
	})
	out, _, _ := classifyOutsideObject(obj, helmOwner, fluxHelmOwner(nil), nil)
	if len(out.Changes) != 1 || out.Changes[0].Tool != "kubectl patch" || out.Changes[0].Paths[0] != "spec.template.spec.containers[name=app]" {
		t.Fatalf("changes = %+v", out.Changes)
	}
}

func TestClassifyOutsideObjectKeepsAtomicValues(t *testing.T) {
	container := map[string]any{`k:{"name":"app"}`: map[string]any{"f:args": map[string]any{}}}
	obj := evidenceTarget(t, nil, []metav1.ManagedFieldsEntry{
		fieldsEntry(t, "kubectl-edit", metav1.ManagedFieldsOperationUpdate, map[string]any{
			"f:metadata": map[string]any{"f:finalizers": map[string]any{`v:"example.io/keep"`: map[string]any{}}, "f:labels": map[string]any{}},
			"f:spec":     map[string]any{"f:template": map[string]any{"f:spec": map[string]any{"f:containers": container}}},
		}),
	})
	obj.Object["metadata"].(map[string]any)["finalizers"] = []any{"example.io/keep"}
	containers := obj.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)
	containers[1].(map[string]any)["args"] = []any{"--debug"}
	out, _, _ := classifyOutsideObject(obj, helmOwner, fluxHelmOwner(nil), nil)
	want := []string{"metadata.finalizers", "metadata.labels", "spec.template.spec.containers[name=app].args"}
	if len(out.Changes) != 1 || !reflect.DeepEqual(out.Changes[0].Paths, want) {
		t.Fatalf("changes = %+v", out.Changes)
	}
}

func TestClassifyOutsideObjectSplitsIgnoredPaths(t *testing.T) {
	spec := map[string]any{"f:replicas": map[string]any{}, "f:paused": map[string]any{}}
	labels := map[string]any{}
	for _, k := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m"} {
		labels["f:"+k] = map[string]any{}
	}
	obj := evidenceTarget(t, nil, []metav1.ManagedFieldsEntry{fieldsEntry(t, "kubectl-edit", metav1.ManagedFieldsOperationUpdate, map[string]any{"f:spec": spec, "f:metadata": map[string]any{"f:labels": labels}})})
	owner := fluxHelmOwner(map[string]any{"mode": "enabled", "ignore": []any{map[string]any{"paths": []any{"/spec/replicas"}}}})
	out, _, _ := classifyOutsideObject(obj, helmOwner, owner, nil)
	byOutcome := map[string]outsideChange{}
	for _, c := range out.Changes {
		byOutcome[c.Outcome] = c
	}
	if len(out.Changes) != 2 || !reflect.DeepEqual(byOutcome["ignored"].Paths, []string{"spec.replicas"}) {
		t.Fatalf("changes = %+v", out.Changes)
	}
	reverted := byOutcome["reverted"]
	if len(reverted.Paths) != 12 || reverted.MorePaths != 2 {
		t.Fatalf("reverted = %+v", reverted)
	}
}

func TestOutsideListGroupsScansHelmReleaseWithUnreadableInventory(t *testing.T) {
	root := fluxHelmOwner(nil)
	root.Object["status"] = map[string]any{"inventory": map[string]any{"entries": "broken"}}
	if _, cov := outsideListGroups(nil, &gitopstree.ResourceTree{}, root, fakeResolve); !cov.LabelScan {
		t.Fatalf("coverage = %+v", cov)
	}
	root.Object["status"] = map[string]any{"inventory": map[string]any{"entries": []any{}}}
	if _, cov := outsideListGroups(nil, &gitopstree.ResourceTree{}, root, fakeResolve); cov.LabelScan {
		t.Fatalf("readable inventory still label-scanned: %+v", cov)
	}
}

func TestOutsideListGroupsCarryTreeMembers(t *testing.T) {
	tree := &gitopstree.ResourceTree{Nodes: []gitopstree.Node{treeNode("apps", "Deployment", "team", "a")}}
	groups, _ := outsideListGroups(nil, tree, kustomizationRoot(), fakeResolve)
	if len(groups) != 1 || !groups[0].Members["a"] || groups[0].Members["b"] {
		t.Fatalf("groups = %+v", groups)
	}
	root := fluxHelmOwner(nil)
	root.Object["spec"].(map[string]any)["targetNamespace"] = "team"
	groups, _ = outsideListGroups(nil, tree, root, fakeResolve)
	for _, g := range groups {
		if g.Members != nil {
			t.Fatalf("label-scanned group restricted to tree members: %+v", g)
		}
	}
}

func TestOutsideMultiKeyListElementsResolve(t *testing.T) {
	obj := map[string]any{"spec": map[string]any{"ports": []any{
		map[string]any{"port": int64(80), "protocol": "UDP"},
		map[string]any{"port": int64(80), "protocol": "TCP", "targetPort": int64(8080)},
	}}}
	segs, err := parseWriteFieldPath("spec.ports[port=80,protocol=TCP].targetPort")
	if err != nil {
		t.Fatal(err)
	}
	if node, ok := liveNode(obj, segs); !ok || node != int64(8080) {
		t.Fatalf("node = %v, %v", node, ok)
	}
}

func TestClassifyOutsideObjectIgnoresAMultiKeyElementByPointer(t *testing.T) {
	obj := evidenceTarget(t, nil, []metav1.ManagedFieldsEntry{fieldsEntry(t, "kubectl-edit", metav1.ManagedFieldsOperationUpdate, map[string]any{
		"f:spec": map[string]any{"f:template": map[string]any{"f:spec": map[string]any{"f:containers": map[string]any{`k:{"name":"app"}`: map[string]any{
			"f:ports": map[string]any{`k:{"containerPort":80,"protocol":"TCP"}`: map[string]any{".": map[string]any{}, "f:name": map[string]any{}}},
		}}}}},
	})})
	containers := obj.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)
	containers[1].(map[string]any)["ports"] = []any{map[string]any{"containerPort": int64(80), "protocol": "TCP", "name": "http"}}
	owner := fluxHelmOwner(map[string]any{"mode": "enabled", "ignore": []any{map[string]any{"paths": []any{"/spec/template/spec/containers/1/ports/0"}}}})
	out, _, _ := classifyOutsideObject(obj, helmOwner, owner, nil)
	if len(out.Changes) != 1 || out.Changes[0].Outcome != "ignored" {
		t.Fatalf("changes = %+v", out.Changes)
	}
}

func TestOutsideListGroupsSkipRemoteRoots(t *testing.T) {
	for _, root := range []*unstructured.Unstructured{fluxHelmOwner(nil), kustomizationRoot()} {
		root.Object["spec"] = map[string]any{"kubeConfig": map[string]any{"secretRef": map[string]any{"name": "remote"}}}
		tree := &gitopstree.ResourceTree{RemoteDestination: true, Nodes: []gitopstree.Node{treeNode("apps", "Deployment", "team", "a")}}
		groups, cov := outsideListGroups(nil, tree, root, fakeResolve)
		if len(groups) != 0 || !cov.Remote || cov.LabelScan {
			t.Fatalf("%s: groups = %+v, coverage = %+v", root.GetKind(), groups, cov)
		}
	}
}

func TestOutsideListGroupsSayAKustomizationHasNoInventory(t *testing.T) {
	if _, cov := outsideListGroups(nil, &gitopstree.ResourceTree{}, kustomizationRoot(), fakeResolve); !cov.NoInventory {
		t.Fatalf("coverage = %+v", cov)
	}
	root := kustomizationRoot()
	root.Object["status"] = map[string]any{"inventory": map[string]any{"entries": []any{}}}
	if _, cov := outsideListGroups(nil, &gitopstree.ResourceTree{}, root, fakeResolve); cov.NoInventory {
		t.Fatalf("readable inventory reported missing: %+v", cov)
	}
	root.Object["status"] = map[string]any{"inventory": map[string]any{"entries": []any{map[string]any{"id": "broken"}}}}
	if _, cov := outsideListGroups(nil, &gitopstree.ResourceTree{}, root, fakeResolve); !cov.NoInventory {
		t.Error("an entry Radar can't parse read as a complete inventory")
	}
}

func TestFieldsTreeMatchesEveryKeyOfAMultiKeySelector(t *testing.T) {
	tree := newFieldsTree(map[string]any{"f:spec": map[string]any{"f:ports": map[string]any{
		`k:{"port":80,"protocol":"UDP"}`: map[string]any{"f:name": map[string]any{}},
		`k:{"port":80,"protocol":"TCP"}`: map[string]any{".": map[string]any{}, "f:port": map[string]any{}},
	}}})
	segs, err := parseWriteFieldPath("spec.ports[port=80,protocol=TCP].name")
	if err != nil {
		t.Fatal(err)
	}
	if owned, _ := tree.owns(segs); owned {
		t.Fatal("the UDP element's name answered for the TCP element")
	}
}
