package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/summarycontext"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/ownership/ownershiptest"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/topology"
)

func TestAgentListAndSearchBoundSlowOwnershipAuthorization(t *testing.T) {
	t.Cleanup(summarycontext.SetTestEnrichmentBudget(300 * time.Millisecond))

	withOwnershipDiscovery(t)
	objects := []runtime.Object{}
	for i := range 80 {
		ns := fmt.Sprintf("ownership-budget-%03d", i)
		objects = append(objects, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}},
			&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "budget-pod", UID: types.UID(ns)}, Status: corev1.PodStatus{Phase: corev1.PodFailed}})
	}
	useTestResourceCache(t, fake.NewClientset(objects...))
	var gets atomic.Int32
	fakeSARServer(t, func(a authv1.ResourceAttributes) bool {
		if a.Verb == "get" && a.Resource == "pods" {
			gets.Add(1)
			time.Sleep(30 * time.Millisecond)
		}
		return true
	})
	for _, path := range []string{"/api/ai/resources/pods", "/api/search?q=budget-pod&limit=100&globalNs=1"} {
		env := newAuthTestServer(t)
		env.srv.seedUserPerms("budget-reader", nil, &auth.UserPermissions{})
		gets.Store(0)
		start := time.Now()
		resp := env.authGet(t, path, "budget-reader", "")
		var body json.RawMessage
		err := json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: status=%d error=%v", path, resp.StatusCode, err)
		}
		if time.Since(start) > 1800*time.Millisecond || gets.Load() >= 60 {
			t.Fatalf("unbounded ownership work: elapsed=%s gets=%d", time.Since(start), gets.Load())
		}
		var rows []struct {
			Summary *resourcecontext.ResourceSummaryContext `json:"summaryContext"`
		}
		if path == "/api/ai/resources/pods" {
			err = json.Unmarshal(body, &rows)
		} else {
			var result struct {
				Hits json.RawMessage `json:"hits"`
			}
			err = json.Unmarshal(body, &result)
			if err == nil {
				err = json.Unmarshal(result.Hits, &rows)
			}
		}
		if err != nil || len(rows) != 80 {
			t.Fatalf("%s: rows=%d err=%v body=%s", path, len(rows), err, body)
		}
		budgetNotes := 0
		for _, row := range rows {
			if row.Summary == nil || row.Summary.Health == "" {
				t.Fatalf("lost cheap health: %+v", row)
			}
			for _, o := range row.Summary.Omitted {
				if o.Field == "managedBy" && o.Reason == resourcecontext.OmittedBudgetExceeded {
					budgetNotes++
				}
			}
		}
		if budgetNotes == 0 {
			t.Fatal("no row reports the expired ownership budget")
		}
	}
}

func TestAgentOwnershipSummaryAndDetailStopAtDeniedAncestor(t *testing.T) {
	withOwnershipDiscovery(t)
	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
	perms.SetCanI("get", "", "pods", "default", true)
	perms.SetCanI("get", "apps", "replicasets", "default", true)
	perms.SetCanI("get", "apps", "deployments", "default", false)
	env.srv.seedUserPerms("limited-agent", nil, perms)
	resp := env.authGet(t, "/api/ai/resources/pods?namespace=default", "limited-agent", "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list status %d", resp.StatusCode)
	}
	var rows []struct {
		Name    string                                  `json:"name"`
		Summary *resourcecontext.ResourceSummaryContext `json:"summaryContext"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.Name != "nginx-abc-xyz" {
			continue
		}
		found = true
		if row.Summary == nil || row.Summary.ManagedBy == nil || row.Summary.ManagedBy.Kind != "ReplicaSet" {
			t.Fatalf("summary %+v, want readable ReplicaSet", row.Summary)
		}
		if len(row.Summary.Omitted) != 1 || row.Summary.Omitted[0].Reason != resourcecontext.OmittedRBACDenied {
			t.Fatalf("summary coverage %+v", row.Summary.Omitted)
		}
	}
	if !found {
		t.Fatal("missing Pod row")
	}
	resp = env.authGet(t, "/api/ai/resources/pods/default/nginx-abc-xyz", "limited-agent", "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get status %d", resp.StatusCode)
	}
	var detail struct {
		Context *resourcecontext.ResourceContext `json:"resourceContext"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&detail); err != nil {
		t.Fatal(err)
	}
	if detail.Context == nil || len(detail.Context.ManagedBy) != 1 || detail.Context.ManagedBy[0].Kind != "ReplicaSet" {
		t.Fatalf("detail %+v", detail.Context)
	}
}

func TestAgentOwnershipNamespaceGetWithoutList(t *testing.T) {
	withOwnershipDiscovery(t)
	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
	perms.SetCanI("get", "", "secrets", "default", true)
	perms.SetCanI("list", "", "secrets", "default", false)
	env.srv.seedUserPerms("secret-reader", nil, perms)
	resp := env.authGet(t, "/api/ai/resources/secrets/default/nginx-tls", "secret-reader", "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var body struct {
		Context *resourcecontext.ResourceContext `json:"resourceContext"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Context == nil {
		t.Fatal("missing context")
	}
	for _, note := range body.Context.Omitted {
		if note.Field == "managedBy" && note.Reason == resourcecontext.OmittedRBACDenied {
			t.Fatal("namespace-wide get was refused by a list gate")
		}
	}
}

// withOwnershipDiscovery serves the fixture's kinds as Kubernetes does, with
// delete, so the garbage collector's kinds are the ones searched for
// dependents. It also marks the relationship graph for a rebuild on the next
// read, as Radar's first update cycle does, since a GET answers nothing
// without one.
func withOwnershipDiscovery(t *testing.T) {
	t.Helper()
	verbs := metav1.Verbs{"create", "delete", "get", "list", "patch", "update", "watch"}
	fd := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{}}
	fd.Resources = []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "pods", Kind: "Pod", Namespaced: true, Verbs: verbs},
			{Name: "configmaps", Kind: "ConfigMap", Namespaced: true, Verbs: verbs},
			{Name: "secrets", Kind: "Secret", Namespaced: true, Verbs: verbs},
			{Name: "services", Kind: "Service", Namespaced: true, Verbs: verbs},
			{Name: "limitranges", Kind: "LimitRange", Namespaced: true, Verbs: verbs},
			{Name: "namespaces", Kind: "Namespace", Verbs: verbs},
			{Name: "nodes", Kind: "Node", Verbs: verbs},
			{Name: "persistentvolumes", Kind: "PersistentVolume", Verbs: verbs},
			{Name: "persistentvolumeclaims", Kind: "PersistentVolumeClaim", Namespaced: true, Verbs: verbs},
		}},
		{GroupVersion: "storage.k8s.io/v1", APIResources: []metav1.APIResource{
			{Name: "storageclasses", Kind: "StorageClass", Verbs: verbs},
		}},
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{
			{Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: verbs},
			{Name: "replicasets", Kind: "ReplicaSet", Namespaced: true, Verbs: verbs},
		}},
		{GroupVersion: "rbac.authorization.k8s.io/v1", APIResources: []metav1.APIResource{
			{Name: "roles", Kind: "Role", Namespaced: true, Verbs: verbs},
			{Name: "rolebindings", Kind: "RoleBinding", Namespaced: true, Verbs: verbs},
		}},
	}
	restore, err := k8s.SetTestResourceDiscovery(fd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
}

func relationshipsOf(t *testing.T, resp *http.Response) *topology.Relationships {
	t.Helper()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var body struct {
		Relationships *topology.Relationships `json:"relationships"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Relationships == nil || body.Relationships.Ownership == nil {
		t.Fatalf("relationships %+v carry no ownership answer", body.Relationships)
	}
	return body.Relationships
}

func ownershipRefNames(refs []topology.ResourceRef) []string {
	var out []string
	for _, r := range refs {
		out = append(out, r.Kind+" "+r.Namespace+"/"+r.Name)
	}
	return out
}

func TestResourceGetAnswersOwnershipFromOwnerReferences(t *testing.T) {
	withOwnershipDiscovery(t)
	get := func(path string) *topology.Relationships {
		resp, err := http.Get(testServer.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		return relationshipsOf(t, resp)
	}

	pod := get("/api/resources/pods/default/nginx-abc-xyz")
	if pod.Owner == nil || pod.Owner.Kind != "ReplicaSet" || pod.Owner.Name != "nginx-abc" || pod.Owner.Group != "apps" {
		t.Errorf("Pod owner = %+v, want its ReplicaSet", pod.Owner)
	}
	if pod.Deployment == nil || pod.Deployment.Name != "nginx" {
		t.Errorf("Pod deployment = %+v, want the ReplicaSet's Deployment", pod.Deployment)
	}

	rs := get("/api/resources/replicasets/default/nginx-abc?group=apps")
	if rs.Owner == nil || rs.Owner.Kind != "Deployment" || rs.Owner.Name != "nginx" {
		t.Errorf("ReplicaSet owner = %+v", rs.Owner)
	}
	if got := ownershipRefNames(rs.Children); len(got) != 1 || got[0] != "Pod default/nginx-abc-xyz" {
		t.Errorf("ReplicaSet children = %v, want its Pod", got)
	}
	if !rs.Ownership.Children.Complete || rs.Ownership.Children.Narrowed {
		t.Errorf("ReplicaSet children coverage = %+v; every kind is collected and readable", rs.Ownership.Children)
	}

	deploy := get("/api/resources/deployments/default/nginx?group=apps")
	if deploy.Owner != nil || deploy.Ownership.PrimaryOwnerState != "" {
		t.Errorf("Deployment owner = %+v (%q); it has no owner reference", deploy.Owner, deploy.Ownership.PrimaryOwnerState)
	}
	if got := ownershipRefNames(deploy.Children); len(got) != 1 || got[0] != "ReplicaSet default/nginx-abc" {
		t.Errorf("Deployment children = %v, want its ReplicaSet", got)
	}
}

func TestDrawerWithoutCapturedObjectSendsNoRelationships(t *testing.T) {
	if rel := testServerSrv.relationshipsFor(httptest.NewRequest(http.MethodGet, "/", nil), nil); rel != nil {
		t.Fatalf("relationships = %+v; want none without a captured object", rel)
	}
}

func TestDrawerDoesNotRequireABroadcasterGraph(t *testing.T) {
	withOwnershipDiscovery(t)
	obj, err := k8s.FetchResource(k8s.GetResourceCache(), "deployments", "default", "nginx")
	if err != nil {
		t.Fatal(err)
	}
	obj = k8s.WithTypeMeta(obj)
	s := &Server{}
	rel := s.relationshipsFor(httptest.NewRequest(http.MethodGet, "/", nil), obj)
	if rel == nil || rel.Ownership == nil || len(rel.Children) != 1 || rel.Children[0].Name != "nginx-abc" {
		t.Fatalf("family answer without a broadcaster = %+v", rel)
	}
}

// With authentication, children are always the ones the user may read, so
// they are marked narrowed, whether or not the user may read every kind the
// GET gate checks there.
func TestResourceGetOwnershipForAUserWhoMayReadLess(t *testing.T) {
	withOwnershipDiscovery(t)
	env := newAuthTestServer(t)
	for _, tc := range []struct {
		user     string
		secrets  bool
		narrowed bool
	}{
		{"alice", true, true},
		{"bob", false, true},
	} {
		env.srv.seedUserPerms(tc.user, nil, &auth.UserPermissions{AllowedNamespaces: []string{"default"}})
		perms := env.srv.permCache.Get(tc.user, nil)
		perms.SetCanI("list", "", "secrets", "default", tc.secrets)
		perms.SetCanI("list", "", "limitranges", "default", true)
		perms.SetCanI("list", "*", "*", "", false)

		rel := relationshipsOf(t, env.authGet(t, "/api/resources/replicasets/default/nginx-abc?group=apps", tc.user, ""))
		if got := ownershipRefNames(rel.Children); len(got) != 1 || got[0] != "Pod default/nginx-abc-xyz" {
			t.Errorf("%s: children = %v, want the Pod", tc.user, got)
		}
		if rel.Ownership.Children.Narrowed != tc.narrowed {
			t.Errorf("%s: narrowed = %v, want %v", tc.user, rel.Ownership.Children.Narrowed, tc.narrowed)
		}
		if rel.Owner == nil || rel.Owner.Name != "nginx" {
			t.Errorf("%s: owner = %+v", tc.user, rel.Owner)
		}
	}
}

// Related Resources reads by the rules the per-user relationship graph and a
// resource GET apply, so ownership answers can't name what either withholds:
// Calico policies, Secrets and Trivy reports the user may not list in their
// namespace, kinds
// outside the user's namespaces, and cluster-scoped kinds the user may not
// list.
func TestRelationshipAccessFollowsTheGraphFilter(t *testing.T) {
	env := newAuthTestServer(t)
	env.srv.seedUserPerms("alice", nil, &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}})
	perms := env.srv.permCache.Get("alice", nil)
	perms.SetCanI("list", "projectcalico.org", "networkpolicies", "alpha", false)
	perms.SetCanI("list", "crd.projectcalico.org", "networkpolicies", "alpha", true)
	perms.SetCanI("list", "", "secrets", "alpha", false)
	perms.SetCanI("list", "", "limitranges", "alpha", true)
	perms.SetCanI("list", "aquasecurity.github.io", "exposedsecretreports", "alpha", false)
	perms.SetCanI("list", "aquasecurity.github.io", "vulnerabilityreports", "alpha", true)
	perms.SetCanI("list", "", "nodes", "", false)
	perms.SetCanI("list", "", "persistentvolumes", "", true)
	perms.SetCanI("list", "*", "*", "", false)
	gc := []string{"delete", "get", "list", "watch"}
	catalog := ownership.NewCatalog([]ownership.ServedResource{
		{Group: "projectcalico.org", Version: "v3", Kind: "NetworkPolicy", Resource: "networkpolicies", Namespaced: true, Verbs: gc},
		{Group: "crd.projectcalico.org", Version: "v1", Kind: "NetworkPolicy", Resource: "networkpolicies", Namespaced: true, Verbs: gc},
		{Group: "aggregated.io", Version: "v1", Kind: "Foo", Resource: "foos", Namespaced: true, Verbs: gc},
		{Group: "aggregated.io", Version: "v1", Kind: "Foo", Resource: "otherfoos", Namespaced: true, Verbs: gc},
		{Group: "aquasecurity.github.io", Version: "v1alpha1", Kind: "ExposedSecretReport", Resource: "exposedsecretreports", Namespaced: true, Verbs: gc},
		{Group: "aquasecurity.github.io", Version: "v1alpha1", Kind: "VulnerabilityReport", Resource: "vulnerabilityreports", Namespaced: true, Verbs: gc},
	}, true)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "alice"}))
	a := env.srv.ownershipAccess(r, catalog)
	for _, tc := range []struct {
		kind      resourceid.GroupKind
		namespace string
		want      ownership.Decision
	}{
		{resourceid.GroupKind{Group: "projectcalico.org", Kind: "NetworkPolicy"}, "alpha", ownership.Denied},
		{resourceid.GroupKind{Group: "crd.projectcalico.org", Kind: "NetworkPolicy"}, "alpha", ownership.Allowed},
		{resourceid.GroupKind{Kind: "Secret"}, "alpha", ownership.Denied},
		// A resource GET checks Trivy's reports per kind, so ownership does too.
		{resourceid.GroupKind{Group: "aquasecurity.github.io", Kind: "ExposedSecretReport"}, "alpha", ownership.Denied},
		{resourceid.GroupKind{Group: "aquasecurity.github.io", Kind: "VulnerabilityReport"}, "alpha", ownership.Allowed},
		{resourceid.GroupKind{Kind: "ConfigMap"}, "alpha", ownership.Allowed},
		{resourceid.GroupKind{Kind: "ConfigMap"}, "beta", ownership.Denied},
		{resourceid.GroupKind{Kind: "Node"}, "", ownership.Denied},
		{resourceid.GroupKind{Kind: "PersistentVolume"}, "", ownership.Allowed},
		// No served resource names it, so the read says why, not access.
		{resourceid.GroupKind{Group: "example.io", Kind: "Unknown"}, "alpha", ownership.Allowed},
		// No one grant decides a kind two resources serve.
		{resourceid.GroupKind{Group: "aggregated.io", Kind: "Foo"}, "alpha", ownership.Undecided},
		{resourceid.GroupKind{Group: "aggregated.io", Kind: "Foo"}, "", ownership.Undecided},
	} {
		if got := a.CanRead(tc.kind, tc.namespace); got != tc.want {
			t.Errorf("CanRead(%v, %q) = %v, want %v", tc.kind, tc.namespace, got, tc.want)
		}
	}
	if ns, all := a.Namespaces(); all || len(ns) != 1 || ns[0] != "alpha" {
		t.Errorf("Namespaces = %v %v", ns, all)
	}
	// A resource GET checks LimitRanges per namespace, so ownership does too.
	env.srv.seedUserPerms("gina", nil, &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}})
	gina := env.srv.permCache.Get("gina", nil)
	gina.SetCanI("list", "", "secrets", "alpha", true)
	gina.SetCanI("list", "", "limitranges", "alpha", false)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	limited := env.srv.ownershipAccess(req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "gina"})), catalog)
	if got := limited.CanRead(resourceid.GroupKind{Kind: "LimitRange"}, "alpha"); got != ownership.Denied {
		t.Errorf("gina: CanRead(LimitRange, alpha) = %v; gina may not list LimitRanges there", got)
	}

	// In any namespace: an ordinary kind wherever namespace access reaches; a
	// kind checked per namespace by a cluster-wide grant, and otherwise
	// undecided rather than checked namespace by namespace.
	user := func(name string, grants map[string]bool) ownership.Access {
		env.srv.seedUserPerms(name, nil, &auth.UserPermissions{})
		perms := env.srv.permCache.Get(name, nil)
		perms.SetCanI("list", "", "secrets", "", false)
		perms.SetCanI("list", "", "limitranges", "", true)
		for _, ns := range allNamespaceNames() {
			perms.SetCanI("list", "", "secrets", ns, grants[ns])
		}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		return env.srv.ownershipAccess(r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: name})), catalog)
	}
	if len(allNamespaceNames()) < 2 {
		t.Fatalf("the fixture's namespaces = %v; want at least two", allNamespaceNames())
	}
	somewhere := user("bob", map[string]bool{allNamespaceNames()[0]: true})
	nowhere := user("erin", nil)
	for _, tc := range []struct {
		name string
		a    ownership.Access
		kind resourceid.GroupKind
		want ownership.Decision
	}{
		{"alice", a, resourceid.GroupKind{Kind: "ConfigMap"}, ownership.Allowed},
		{"alice", a, resourceid.GroupKind{Kind: "Secret"}, ownership.Undecided},
		{"bob", somewhere, resourceid.GroupKind{Kind: "ConfigMap"}, ownership.Allowed},
		{"bob", somewhere, resourceid.GroupKind{Kind: "Secret"}, ownership.Undecided},
		{"bob", somewhere, resourceid.GroupKind{Kind: "LimitRange"}, ownership.Allowed},
		{"erin", nowhere, resourceid.GroupKind{Kind: "Secret"}, ownership.Undecided},
	} {
		if got := tc.a.CanRead(tc.kind, ""); got != tc.want {
			t.Errorf("%s: Read(%v) in any namespace = %v, want %v", tc.name, tc.kind, got, tc.want)
		}
	}
}

// A recorded member of a kind no served resource names, as when its CRD was
// removed, is one Radar can't check, not one the user may not see.
func TestRelationshipAccessCountsAnUnservedMemberAsUnknown(t *testing.T) {
	env := newAuthTestServer(t)
	env.srv.seedUserPerms("ivo", nil, &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}})
	b := ownershiptest.NewBuilder()
	cm := b.Add("", "ConfigMap", "alpha", "settings")
	gone := resourceid.Ref{Group: "gone.example.io", Kind: "Widget", Namespace: "alpha", Name: "w"}
	app := b.Manager(ownership.ArgoApplication, "alpha", "shop", ownership.MembersRecorded, "alpha", cm.Ref, gone)
	s, err := ownershiptest.Scan(b.World()).Begin()
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "ivo"}))
	got := ownership.NewView(s, env.srv.ownershipAccess(r, s.Catalog())).Members(app.Ref)
	if got.Withheld != 0 || got.Unknown != 1 || len(got.Members) != 1 {
		t.Fatalf("members = %d listed, %d withheld, %d unknown; want 1, 0, 1", len(got.Members), got.Withheld, got.Unknown)
	}
	if !slices.ContainsFunc(got.Gaps, func(g ownership.Gap) bool { return g.Kind == gone.GroupKind() && g.Reason == readreason.KindUnknown }) {
		t.Fatalf("gaps = %+v; want the unserved kind named as unknown", got.Gaps)
	}
}

func TestDrawerFamiliesUseRequestAccess(t *testing.T) {
	withOwnershipDiscovery(t)
	class := "fast"
	objects := []runtime.Object{
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "visible"}, Spec: corev1.PodSpec{NodeName: "node", Volumes: []corev1.Volume{{Name: "secret", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "hidden-secret"}}}}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "beta", Name: "hidden-pod"}, Spec: corev1.PodSpec{NodeName: "node"}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "claim"}, Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "hidden-volume", StorageClassName: &class}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "beta", Name: "hidden-claim"}, Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: &class}},
		&corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "hidden-volume"}, Spec: corev1.PersistentVolumeSpec{StorageClassName: class}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "hidden-secret"}},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: class}},
	}
	useTestResourceCache(t, fake.NewClientset(objects...))
	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}}
	perms.SetCanI("list", "*", "*", "", false)
	perms.SetCanI("list", "", "nodes", "", true)
	perms.SetCanI("list", "", "secrets", "alpha", false)
	perms.SetCanI("list", "", "persistentvolumes", "", false)
	perms.SetCanI("list", "storage.k8s.io", "storageclasses", "", false)
	env.srv.seedUserPerms("drawer", nil, perms)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "drawer"}))
	answer := func(obj runtime.Object) *topology.Relationships {
		obj = k8s.WithTypeMeta(obj)
		rel := env.srv.relationshipsFor(r, obj)
		if rel == nil {
			t.Fatal("missing family answer")
		}
		data, err := json.Marshal(rel)
		if err != nil {
			t.Fatal(err)
		}
		// hidden-secret is named by the subject's own spec, so it appears only
		// marked denied.
		named := `{"kind":"Secret","namespace":"alpha","name":"hidden-secret","state":"denied"}`
		if strings.Count(string(data), "hidden-secret") != strings.Count(string(data), named) {
			t.Fatalf("hidden-secret appears unmarked in %s", data)
		}
		for _, hidden := range []string{"hidden-pod", "hidden-claim", "hidden-volume", `"name":"fast"`} {
			if hidden == `"name":"fast"` && obj.GetObjectKind().GroupVersionKind().Kind == "StorageClass" {
				continue
			}
			if strings.Contains(string(data), hidden) {
				t.Fatalf("hidden reference %s in %s", hidden, data)
			}
		}
		return rel
	}
	if rel := answer(objects[0]); len(rel.Pods) != 1 || rel.Pods[0].Name != "visible" {
		t.Fatalf("Node pods = %+v", rel.Pods)
	}
	answer(objects[1])
	answer(objects[3])
	perms.SetCanI("list", "", "nodes", "", false)
	// The Pod's spec names its Node, so it is listed, marked.
	if rel := answer(objects[1]); rel.Node == nil || *rel.Node != (topology.ResourceRef{Kind: "Node", Name: "node", State: topology.ResourceStateDenied}) {
		t.Fatalf("denied Node = %+v", rel.Node)
	}
	perms.SetCanI("list", "storage.k8s.io", "storageclasses", "", true)
	if rel := answer(objects[7]); len(rel.Consumers) != 1 || rel.Consumers[0].Kind != "PersistentVolumeClaim" || rel.Consumers[0].Namespace != "alpha" {
		t.Fatalf("StorageClass consumers = %+v", rel.Consumers)
	}
	perms.SetCanI("list", "", "secrets", "alpha", true)
	objects[1] = k8s.WithTypeMeta(objects[1])
	rel := env.srv.relationshipsFor(r, objects[1])
	if rel == nil || !slices.ContainsFunc(rel.ConfigRefs, func(ref topology.ResourceRef) bool { return ref.Kind == "Secret" && ref.Name == "hidden-secret" }) {
		t.Fatalf("allowed Secret missing: %+v", rel)
	}
}

// A user who may open an object but not list its kind there gets no related
// resources, and the drawer says why: the list was denied, or couldn't be
// checked.
func TestDrawerSaysWhyAGetOnlySubjectHasNoRelationships(t *testing.T) {
	withOwnershipDiscovery(t)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "tls"}}
	useTestResourceCache(t, fake.NewClientset(secret))
	env := newAuthTestServer(t)
	secret = k8s.WithTypeMeta(secret)
	for _, tc := range []struct {
		user    string
		decided bool
		reason  readreason.Code
	}{
		{"list-denied", true, readreason.UserForbidden},
		{"list-unchecked", false, readreason.UserPermissionCheckFailed},
	} {
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}}
		perms.SetCanI("get", "", "secrets", "alpha", true)
		if tc.decided {
			perms.SetCanI("list", "", "secrets", "alpha", false)
		}
		env.srv.seedUserPerms(tc.user, nil, perms)
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: tc.user}))
		rel := env.srv.relationshipsFor(r, secret)
		if rel == nil || rel.Ownership == nil || rel.Ownership.UnavailableReason != string(tc.reason) {
			t.Fatalf("%s: relationships = %+v, want ownership unavailable for %s", tc.user, rel, tc.reason)
		}
	}
}

// A resource read gates Roles and RoleBindings per namespace, so Related
// Resources does too: namespace access alone doesn't show a Role a resource
// owns.
func TestDrawerWithholdsRolesWithoutRoleAccess(t *testing.T) {
	withOwnershipDiscovery(t)
	owner := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "operator", UID: "operator-uid"}}
	controller := true
	ref := []metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: "operator", UID: "operator-uid", Controller: &controller}}
	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "operator-role", OwnerReferences: ref}}
	binding := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "operator-binding", OwnerReferences: ref}, RoleRef: rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: "operator-role"}}
	useTestResourceCache(t, fake.NewClientset(owner, role, binding))
	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}}
	perms.SetCanI("list", "*", "*", "", false)
	perms.SetCanI("list", "rbac.authorization.k8s.io", "roles", "alpha", false)
	perms.SetCanI("list", "rbac.authorization.k8s.io", "rolebindings", "alpha", false)
	env.srv.seedUserPerms("viewer", nil, perms)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "viewer"}))
	owner = k8s.WithTypeMeta(owner)
	answer := func() string {
		rel := env.srv.relationshipsFor(r, owner)
		if rel == nil {
			t.Fatal("missing family answer")
		}
		data, err := json.Marshal(rel)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if data := answer(); strings.Contains(data, "operator-role") || strings.Contains(data, "operator-binding") {
		t.Fatalf("Role or RoleBinding shown without access: %s", data)
	}
	perms.SetCanI("list", "rbac.authorization.k8s.io", "roles", "alpha", true)
	perms.SetCanI("list", "rbac.authorization.k8s.io", "rolebindings", "alpha", true)
	if data := answer(); !strings.Contains(data, "operator-role") || !strings.Contains(data, "operator-binding") {
		t.Fatalf("readable Role and RoleBinding missing: %s", data)
	}
}
