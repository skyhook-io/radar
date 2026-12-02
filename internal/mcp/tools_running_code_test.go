package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
	"github.com/skyhook-io/radar/internal/timeline"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

type runningCodeTestContainer struct {
	name, image, imageID string
	env                  []corev1.EnvVar
}

func makeRunningCodeTestWorkload(ns, name, nodeName string, containers []runningCodeTestContainer) (*appsv1.Deployment, *appsv1.ReplicaSet, *corev1.Pod) {
	dep, rs, pod := makeMCPTestDeploymentAndPod(ns, name, "unused", "", nodeName)
	pod.Spec.Containers = nil
	pod.Status.ContainerStatuses = nil
	for _, c := range containers {
		pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: c.name, Image: c.image, Env: c.env})
		pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{
			Name:    c.name,
			Image:   c.image,
			ImageID: c.imageID,
			State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		})
	}
	rs.Spec.Template.Spec.Containers = pod.Spec.Containers
	return dep, rs, pod
}

type runningCodeTestResult struct {
	RunningCode     *mcpRunningCode    `json:"runningCode"`
	ConfigRevision  *mcpConfigRevision `json:"configRevision"`
	Source          *mcpWorkloadSource `json:"source"`
	ResourceContext json.RawMessage    `json:"resourceContext"`
}

func getRunningCode(t *testing.T, ctx context.Context, in getResourceInput) (runningCodeTestResult, string) {
	t.Helper()
	res, _, err := handleGetResource(ctx, nil, in)
	if err != nil {
		t.Fatalf("handleGetResource(%+v): %v", in, err)
	}
	body := extractText(t, res)
	var got runningCodeTestResult
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		// context=none on a bare resource returns the resource object itself.
		return runningCodeTestResult{}, body
	}
	return got, body
}

func runningCodeEntryByName(t *testing.T, rc *mcpRunningCode, name string) mcpRunningCodeEntry {
	t.Helper()
	if rc == nil {
		t.Fatal("runningCode missing")
	}
	for _, e := range rc.Containers {
		if e.Name == name {
			return e
		}
	}
	t.Fatalf("runningCode has no %q entry: %+v", name, rc.Containers)
	return mcpRunningCodeEntry{}
}

func TestGetResourceRunningCode_CacheOnlyStates(t *testing.T) {
	var requests atomic.Int64
	var counting atomic.Bool
	host := newMCPSourceTestRegistry(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if counting.Load() {
				requests.Add(1)
			}
			next.ServeHTTP(w, r)
		})
	})
	appRef := pushMCPTestOCIImage(t, host, "acme/rc-app", "v1", map[string]string{
		"org.opencontainers.image.source":   "https://github.com/koala-tests/radar-source-fixtures",
		"org.opencontainers.image.revision": "8d2a797c0ffee8d2a797c0ffee8d2a797c0ffee0",
	})
	webRef := pushMCPTestOCIImage(t, host, "acme/rc-web", "sha-3bddd44abcdef", map[string]string{
		"org.opencontainers.image.source": "https://github.com/acme/web",
	})
	libRef := pushMCPTestOCIImage(t, host, "acme/rc-lib", "v1", map[string]string{
		"org.opencontainers.image.revision": "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
	})
	proxyRef := pushMCPTestOCIImage(t, host, "acme/rc-proxy", "v1", nil)
	counting.Store(true)

	dep, rs, pod := makeRunningCodeTestWorkload("prod", "shop", "node-1", []runningCodeTestContainer{
		{name: "app", image: host + "/acme/rc-app:v1", imageID: appRef},
		{name: "web", image: host + "/acme/rc-web:sha-3bddd44abcdef", imageID: webRef},
		{name: "lib", image: host + "/acme/rc-lib:v1", imageID: libRef, env: []corev1.EnvVar{
			{Name: "DD_GIT_REPOSITORY_URL", Value: "https://github.com/acme/lib"},
		}},
		{name: "proxy", image: host + "/acme/rc-proxy:v1", imageID: proxyRef},
	})
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Status:     corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: "amd64"}},
	}
	argoApp := makeMCPTestArgoApp("argocd", "shop-prod", "rc-argo-uid", "prod", "shop", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod, node}, []runtime.Object{argoApp})

	ctx := context.WithValue(t.Context(), runtimeLocalCallerKey{}, true)
	in := getResourceInput{Kind: "Deployment", Namespace: "prod", Name: "shop"}

	// Cold cache: nothing read from the registry yet.
	cold, coldBody := getRunningCode(t, ctx, in)
	if n := requests.Load(); n != 0 {
		t.Fatalf("default get_resource contacted the registry %d times", n)
	}
	t.Logf("cold runningCode: %s", mustJSON(t, cold.RunningCode))
	wantMore := "get_resource kind=Deployment namespace=prod name=shop include=source"
	if cold.RunningCode == nil || cold.RunningCode.More != wantMore {
		t.Fatalf("runningCode missing or bad more hint on default read (want %q): %s", wantMore, coldBody)
	}
	if e := runningCodeEntryByName(t, cold.RunningCode, "app"); e.State != "not_read" || e.Commit != "" || e.Unverified != nil {
		t.Fatalf("cold app = %+v, want not_read", e)
	}
	if e := runningCodeEntryByName(t, cold.RunningCode, "web"); e.State != "not_read" || e.Unverified != nil {
		t.Fatalf("cold web = %+v, want not_read before the registry is read", e)
	}
	if e := runningCodeEntryByName(t, cold.RunningCode, "proxy"); e.State != "not_read" {
		t.Fatalf("cold proxy = %+v, want not_read", e)
	}
	if cold.ConfigRevision == nil || cold.ConfigRevision.Revision != "bbbbbbb" ||
		cold.ConfigRevision.Manager != resourceid.NewRef("argoproj.io", "Application", "argocd", "shop-prod") {
		t.Fatalf("configRevision = %+v, want Application argocd/shop-prod at bbbbbbb", cold.ConfigRevision)
	}
	if strings.Contains(mustJSON(t, cold.RunningCode), "bbbbbbb") {
		t.Fatal("the GitOps config revision must not appear inside runningCode")
	}

	// include=source reads the registry and fills the cache; it returns the
	// full source block instead of runningCode while keeping configRevision.
	full, _ := getRunningCode(t, ctx, getResourceInput{Kind: "Deployment", Namespace: "prod", Name: "shop", Include: "source"})
	if full.Source == nil || full.RunningCode != nil {
		t.Fatalf("include=source = source:%v runningCode:%v, want source without runningCode", full.Source != nil, full.RunningCode)
	}
	if full.ConfigRevision == nil || *full.ConfigRevision != *cold.ConfigRevision {
		t.Fatalf("include=source configRevision = %+v, want %+v", full.ConfigRevision, cold.ConfigRevision)
	}
	afterFull := requests.Load()
	if afterFull == 0 {
		t.Fatal("include=source should have read the registry")
	}

	warm, _ := getRunningCode(t, ctx, in)
	if n := requests.Load(); n != afterFull {
		t.Fatalf("default get_resource contacted the registry %d times after a warm cache", n-afterFull)
	}
	t.Logf("warm runningCode: %s", mustJSON(t, warm.RunningCode))
	want := map[string]mcpRunningCodeEntry{
		"app": {Name: "app", Repo: "github.com/koala-tests/radar-source-fixtures", Commit: "8d2a797", From: imagesource.OriginOCILabel},
		"web": {Name: "web", Repo: "github.com/acme/web", Unverified: &mcpUnverifiedCommit{Value: "3bddd44abcdef", Reason: "tag_only"}},
		// The repository comes from the Pod's env and the revision from an
		// inheritable label, so the pairing is unverified.
		"lib":   {Name: "lib", Repo: "github.com/acme/lib", Unverified: &mcpUnverifiedCommit{Value: "eeeeeee", Reason: imagesource.SuspectUnpaired}},
		"proxy": {Name: "proxy", State: "unknown", Reason: images.SourceUnknownNoMetadata},
	}
	if len(warm.RunningCode.Containers) != len(want) {
		t.Fatalf("warm containers = %+v", warm.RunningCode.Containers)
	}
	for name, w := range want {
		got := runningCodeEntryByName(t, warm.RunningCode, name)
		if mustJSON(t, got) != mustJSON(t, w) {
			t.Errorf("warm %s = %s, want %s", name, mustJSON(t, got), mustJSON(t, w))
		}
	}

	// context=none stays a bare read.
	bare, bareBody := getRunningCode(t, ctx, getResourceInput{Kind: "Deployment", Namespace: "prod", Name: "shop", Context: "none"})
	if bare.RunningCode != nil || strings.Contains(bareBody, "runningCode") || strings.Contains(bareBody, "configRevision") {
		t.Fatalf("context=none carried runningCode: %s", bareBody)
	}
	if n := requests.Load(); n != afterFull {
		t.Fatalf("registry contacted by later default reads: %d", n-afterFull)
	}
}

func TestGetResourceRunningCode_AbsentWhenNotApplicable(t *testing.T) {
	dep, rs, pod := makeMCPTestDeploymentAndPod("team", "api", "registry.invalid/acme/api:v1", "registry.invalid/acme/api@sha256:"+strings.Repeat("a", 64), "")
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "team", Name: "cfg", UID: "rc-cm-uid"}, Data: map[string]string{"k": "v"}}
	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod, cm}, nil)

	ctx := context.WithValue(t.Context(), runtimeLocalCallerKey{}, true)
	got, body := getRunningCode(t, ctx, getResourceInput{Kind: "ConfigMap", Namespace: "team", Name: "cfg"})
	if got.ResourceContext == nil {
		t.Fatalf("expected the default shape for a ConfigMap: %s", body)
	}
	if strings.Contains(body, "runningCode") || strings.Contains(body, "configRevision") {
		t.Fatalf("non-workload carried runningCode: %s", body)
	}

	getPermCache().Invalidate()
	t.Cleanup(getPermCache().Invalidate)
	userCtx := withRestrictedUser(t, "rc-no-pods", []string{"team"})
	userCtx = server.WithWorkloadSourcePolicy(userCtx, server.WorkloadSourcePolicy{AuthEnabled: true})
	perms := getPermCache().Get("rc-no-pods", nil)
	perms.SetCanI("get", "apps", "deployments", "team", true)
	perms.SetCanI("list", "", "pods", "team", true)
	perms.SetCanI("get", "", "pods", "team", false)
	denied, deniedBody := getRunningCode(t, userCtx, getResourceInput{Kind: "Deployment", Namespace: "team", Name: "api"})
	if denied.ResourceContext == nil {
		t.Fatalf("gate denial must not fail or reshape get_resource: %s", deniedBody)
	}
	if strings.Contains(deniedBody, "runningCode") || strings.Contains(deniedBody, "sourceError") {
		t.Fatalf("caller without get pods saw runningCode or an error: %s", deniedBody)
	}
	perms.SetCanI("get", "", "pods", "team", true)
	allowed, allowedBody := getRunningCode(t, userCtx, getResourceInput{Kind: "Deployment", Namespace: "team", Name: "api"})
	if allowed.RunningCode == nil {
		t.Fatalf("the same caller with get pods should see runningCode: %s", allowedBody)
	}

	noUser := server.WithWorkloadSourcePolicy(t.Context(), server.WorkloadSourcePolicy{AuthEnabled: true})
	result := map[string]any{}
	attachRunningCode(noUser, nil, result, "Deployment", "apps", "team", "api", dep.UID)
	if len(result) != 0 {
		t.Fatalf("attachRunningCode without a cache = %+v, want nothing", result)
	}
}

func TestProjectMCPRunningCode_RolloutAndKinds(t *testing.T) {
	rev := func(v string) imagesource.Evidence {
		return imagesource.Evidence{Revision: &imagesource.Fact{Value: v, Origin: imagesource.OriginProvenance}}
	}
	resp := &server.WorkloadSourceResponse{Images: []images.ImageSource{
		{Container: "app", Kind: images.ContainerKindContainer, Pods: 3, Digest: "sha256:1", Platform: "linux/amd64", Source: rev("1111111" + strings.Repeat("a", 33)), NewestPodAt: "2026-11-29T10:00:00Z"},
		{Container: "app", Kind: images.ContainerKindContainer, Pods: 1, Digest: "sha256:1", Platform: "linux/arm64", Source: rev("1111111" + strings.Repeat("a", 33)), NewestPodAt: "2026-11-29T10:05:00Z"},
		{Container: "app", Kind: images.ContainerKindContainer, Pods: 2, Digest: "sha256:2", Source: rev("2222222" + strings.Repeat("b", 33)), NewestPodAt: "2026-11-30T09:00:00Z"},
		{Container: "mesh", Kind: images.ContainerKindSidecar, Pods: 6, Unknown: &images.SourceUnknown{Reason: images.SourceUnknownAuthRequired}},
		{Container: "migrate", Kind: images.ContainerKindInit, Pods: 6, Source: rev("3333333" + strings.Repeat("c", 33))},
		{Container: "debug", Kind: images.ContainerKindEphemeral, Pods: 1, Source: rev("4444444" + strings.Repeat("d", 33))},
	}}
	got := projectMCPRunningCode(resp)
	want := []mcpRunningCodeEntry{
		{Name: "app", Commit: "1111111", From: imagesource.OriginProvenance, Pods: 4},
		{Name: "app", Commit: "2222222", From: imagesource.OriginProvenance, Pods: 2, Newest: true},
		{Name: "mesh", State: "unknown", Reason: images.SourceUnknownAuthRequired},
	}
	if mustJSON(t, got.Containers) != mustJSON(t, want) {
		t.Fatalf("containers = %s, want %s", mustJSON(t, got.Containers), mustJSON(t, want))
	}

	tag := imagesource.Evidence{RevisionCandidate: &imagesource.Fact{Value: "3bddd44", Origin: imagesource.OriginImageTag}}
	arches := projectMCPRunningCode(&server.WorkloadSourceResponse{Images: []images.ImageSource{
		{Container: "web", Kind: images.ContainerKindContainer, Pods: 2, Digest: "sha256:9", Platform: "linux/amd64", Source: tag},
		{Container: "web", Kind: images.ContainerKindContainer, Pods: 1, Digest: "sha256:9", Platform: "linux/arm64", Source: tag},
	}})
	if len(arches.Containers) != 1 || arches.Containers[0].Pods != 0 {
		t.Fatalf("one tag-only answer on two platforms = %s, want one entry without pods", mustJSON(t, arches.Containers))
	}

	repoOnly := imagesource.Evidence{Repository: &imagesource.Fact{Value: "https://github.com/acme/web", Origin: imagesource.OriginOCILabel}}
	reasons := projectMCPRunningCode(&server.WorkloadSourceResponse{Images: []images.ImageSource{
		{Container: "a", Kind: images.ContainerKindContainer, Pods: 1, Digest: "sha256:a", Source: repoOnly},
		{Container: "b", Kind: images.ContainerKindContainer, Pods: 1, Digest: "sha256:b", Source: repoOnly, Provenance: images.ProvenanceUnreadable},
	}})
	if reasons.Containers[0].Reason != "no_commit_recorded" || reasons.Containers[1].Reason != "provenance_unreadable" {
		t.Fatalf("repo-only reasons = %s", mustJSON(t, reasons.Containers))
	}

	many := &server.WorkloadSourceResponse{}
	for i := range 12 {
		many.Images = append(many.Images, images.ImageSource{Container: string(rune('a' + i)), Kind: images.ContainerKindContainer, Pods: 1})
	}
	if capped := projectMCPRunningCode(many); len(capped.Containers) != mcpRunningCodeMaxEntries || capped.Omitted != 2 {
		t.Fatalf("cap = %d entries, %d omitted", len(capped.Containers), capped.Omitted)
	}
}

func TestProjectMCPRunningCode_SinceAndSetBy(t *testing.T) {
	rev := func(v string) imagesource.Evidence {
		return imagesource.Evidence{Revision: &imagesource.Fact{Value: v, Origin: imagesource.OriginOCILabel}}
	}
	resp := &server.WorkloadSourceResponse{
		Images: []images.ImageSource{
			// One digest on two platforms: the same since.
			{Container: "app", Kind: images.ContainerKindContainer, Pods: 2, Digest: "r@sha256:1", Platform: "linux/amd64", Source: rev("1111111" + strings.Repeat("a", 33)), RunningSince: "2026-11-30T09:02:00Z"},
			{Container: "app", Kind: images.ContainerKindContainer, Pods: 1, Digest: "r@sha256:1", Platform: "linux/arm64", Source: rev("1111111" + strings.Repeat("a", 33)), RunningSince: "2026-11-30T09:02:00Z"},
			// One commit in two digests started at different times: no single since.
			{Container: "worker", Kind: images.ContainerKindContainer, Pods: 1, Digest: "w@sha256:1", Source: rev("2222222" + strings.Repeat("b", 33)), RunningSince: "2026-11-29T08:00:00Z"},
			{Container: "worker", Kind: images.ContainerKindContainer, Pods: 1, Digest: "w@sha256:2", Source: rev("2222222" + strings.Repeat("b", 33)), RunningSince: "2026-11-30T08:00:00Z"},
			{Container: "mesh", Kind: images.ContainerKindSidecar, Pods: 3, Digest: "m@sha256:1", Source: rev("3333333" + strings.Repeat("c", 33))},
		},
		ImageSetBy: map[string]k8s.RunningCodeSetter{"app": {Manager: "argocd-controller"}},
	}
	want := []mcpRunningCodeEntry{
		{Name: "app", Commit: "1111111", From: imagesource.OriginOCILabel, Since: "2026-11-30T09:02:00Z", SetBy: "argocd-controller"},
		{Name: "worker", Commit: "2222222", From: imagesource.OriginOCILabel},
		{Name: "mesh", Commit: "3333333", From: imagesource.OriginOCILabel},
	}
	if got := projectMCPRunningCode(resp); mustJSON(t, got.Containers) != mustJSON(t, want) {
		t.Fatalf("containers = %s, want %s", mustJSON(t, got.Containers), mustJSON(t, want))
	}
}

func TestGetResourceRunningCode_SetByOnlyOnCurrentTemplateCohort(t *testing.T) {
	isController := true
	oldImg := "registry.invalid/acme/api:v1"
	newImg := "registry.invalid/acme/api:v2"
	oldDigest := "registry.invalid/acme/api@sha256:" + strings.Repeat("1", 64)
	newDigest := "registry.invalid/acme/api@sha256:" + strings.Repeat("2", 64)

	setAt := metav1.NewTime(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "api",
			UID:       "rc-rollout-dep-uid",
			ManagedFields: []metav1.ManagedFieldsEntry{{
				Manager:    "kubectl-set-image",
				Operation:  metav1.ManagedFieldsOperationUpdate,
				Time:       &setAt,
				FieldsType: "FieldsV1",
				FieldsV1:   &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"app\"}":{"f:image":{}}}}}}}`)},
			}},
		},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "api"}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: newImg}}},
			},
		},
	}
	oldRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "api-old",
			UID:       "rc-rollout-rs-old",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "api", UID: dep.UID, Controller: &isController,
			}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: oldImg}}}},
		},
	}
	newRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "prod",
			Name:      "api-new",
			UID:       "rc-rollout-rs-new",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "api", UID: dep.UID, Controller: &isController,
			}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: newImg}}}},
		},
	}
	oldPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:         "prod",
			Name:              "api-old-1",
			UID:               "rc-rollout-pod-old",
			CreationTimestamp: metav1.NewTime(time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: oldRS.Name, UID: oldRS.UID, Controller: &isController,
			}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:  "app",
				Image: oldImg,
				Env:   []corev1.EnvVar{{Name: "DD_GIT_COMMIT_SHA", Value: strings.Repeat("a", 40)}},
			}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:    "app",
				Image:   oldImg,
				ImageID: oldDigest,
				State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			}},
		},
	}
	newPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:         "prod",
			Name:              "api-new-1",
			UID:               "rc-rollout-pod-new",
			CreationTimestamp: metav1.NewTime(time.Date(2026, 12, 1, 9, 1, 0, 0, time.UTC)),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: newRS.Name, UID: newRS.UID, Controller: &isController,
			}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:  "app",
				Image: newImg,
				Env:   []corev1.EnvVar{{Name: "DD_GIT_COMMIT_SHA", Value: strings.Repeat("b", 40)}},
			}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:    "app",
				Image:   newImg,
				ImageID: newDigest,
				State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			}},
		},
	}

	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, oldRS, newRS, oldPod, newPod}, nil)
	ctx := context.WithValue(t.Context(), runtimeLocalCallerKey{}, true)
	got, raw := getRunningCode(t, ctx, getResourceInput{Kind: "Deployment", Namespace: "prod", Name: "api"})
	if got.RunningCode == nil || len(got.RunningCode.Containers) != 2 {
		t.Fatalf("expected 2 mid-rollout slots, got %s", raw)
	}
	byCommit := map[string]mcpRunningCodeEntry{}
	for _, c := range got.RunningCode.Containers {
		byCommit[c.Commit] = c
	}
	oldEntry, okOld := byCommit["aaaaaaa"]
	newEntry, okNew := byCommit["bbbbbbb"]
	if !okOld || !okNew {
		t.Fatalf("expected commits aaaaaaa and bbbbbbb, got %+v", got.RunningCode.Containers)
	}
	if oldEntry.SetBy != "" {
		t.Fatalf("older cohort inherited setBy=%q, want empty (%+v)", oldEntry.SetBy, oldEntry)
	}
	if newEntry.SetBy != "kubectl-set-image" || !newEntry.Newest {
		t.Fatalf("newest template-matching cohort = %+v, want setBy=kubectl-set-image and newest=true", newEntry)
	}
}

func TestProjectMCPRunningCode_SetByCohortMatching(t *testing.T) {
	rev := func(ch string) imagesource.Evidence {
		return imagesource.Evidence{Revision: &imagesource.Fact{Value: strings.Repeat(ch, 40), Origin: imagesource.OriginProvenance}}
	}

	t.Run("mutable tag two slots attaches setBy only to newest", func(t *testing.T) {
		got := projectMCPRunningCode(&server.WorkloadSourceResponse{
			Images: []images.ImageSource{
				{Container: "app", Kind: images.ContainerKindContainer, Image: "ghcr.io/acme/api:latest", Digest: "ghcr.io/acme/api@sha256:1", Pods: 2, NewestPodAt: "2026-12-01T08:00:00Z", Source: rev("a")},
				{Container: "app", Kind: images.ContainerKindContainer, Image: "ghcr.io/acme/api:latest", Digest: "ghcr.io/acme/api@sha256:2", Pods: 1, NewestPodAt: "2026-12-01T09:00:00Z", Source: rev("b")},
			},
			TemplateImages: map[string]string{"app": "ghcr.io/acme/api:latest"},
			ImageSetBy:     map[string]k8s.RunningCodeSetter{"app": {Manager: "argocd-controller"}},
		})
		if len(got.Containers) != 2 {
			t.Fatalf("containers = %+v", got.Containers)
		}
		if got.Containers[0].SetBy != "" {
			t.Fatalf("older mutable-tag cohort got setBy=%q, want empty", got.Containers[0].SetBy)
		}
		if got.Containers[1].SetBy != "argocd-controller" || !got.Containers[1].Newest {
			t.Fatalf("newest mutable-tag cohort = %+v, want setBy=argocd-controller and newest=true", got.Containers[1])
		}
	})

	t.Run("sole surviving old cohort does not inherit new template setBy", func(t *testing.T) {
		got := projectMCPRunningCode(&server.WorkloadSourceResponse{
			Images: []images.ImageSource{
				{Container: "app", Kind: images.ContainerKindContainer, Image: "ghcr.io/acme/api:v1", Digest: "ghcr.io/acme/api@sha256:1", Pods: 2, Source: rev("a")},
			},
			TemplateImages: map[string]string{"app": "ghcr.io/acme/api:v2"},
			ImageSetBy:     map[string]k8s.RunningCodeSetter{"app": {Manager: "kubectl-set-image"}},
		})
		if len(got.Containers) != 1 || got.Containers[0].SetBy != "" {
			t.Fatalf("sole old cohort = %+v, want empty setBy", got.Containers)
		}
	})

	t.Run("matches webhook-pinned digests and Docker Hub canonical forms", func(t *testing.T) {
		shaA := "sha256:" + strings.Repeat("a", 64)
		shaB := "sha256:" + strings.Repeat("b", 64)
		cases := []struct {
			name     string
			podImage string
			digest   string
			tmpl     string
			wantSet  bool
		}{
			{"webhook pinned digest", "ghcr.io/acme/api:v2@" + shaA, "ghcr.io/acme/api@" + shaA, "ghcr.io/acme/api:v2", true},
			{"docker hub short vs docker.io/library", "docker.io/library/nginx:1.25", "docker.io/library/nginx@" + shaA, "nginx:1.25", true},
			{"docker hub short vs index.docker.io/library", "index.docker.io/library/nginx:1.25", "index.docker.io/library/nginx@" + shaA, "nginx:1.25", true},
			{"docker hub canonical vs short template + webhook digest", "index.docker.io/library/nginx:1.25@" + shaA, "index.docker.io/library/nginx@" + shaA, "nginx:1.25", true},
			{"docker hub org short name", "docker.io/acme/web:1.0", "docker.io/acme/web@" + shaA, "acme/web:1.0", true},
			{"implicit latest tag", "docker.io/library/nginx:latest", "docker.io/library/nginx@" + shaA, "nginx", true},
			{"template pinned different digest does not match", "nginx:1.25@" + shaA, "docker.io/library/nginx@" + shaA, "nginx:1.25@" + shaB, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := projectMCPRunningCode(&server.WorkloadSourceResponse{
					Images: []images.ImageSource{
						{Container: "app", Kind: images.ContainerKindContainer, Image: tc.podImage, Digest: tc.digest, Pods: 1, Source: rev("a")},
					},
					TemplateImages: map[string]string{"app": tc.tmpl},
					ImageSetBy:     map[string]k8s.RunningCodeSetter{"app": {Manager: "argocd-controller"}},
				})
				want := ""
				if tc.wantSet {
					want = "argocd-controller"
				}
				if len(got.Containers) != 1 || got.Containers[0].SetBy != want {
					t.Fatalf("setBy = %q, want %q (pod=%q tmpl=%q)", got.Containers[0].SetBy, want, tc.podImage, tc.tmpl)
				}
			})
		}
	})
}

func TestProjectMCPConfigRevision(t *testing.T) {
	mgr := resourceid.NewRef("argoproj.io", "Application", "argocd", "shop")
	cases := []struct {
		name string
		dep  *gitops.Deployment
		want *mcpConfigRevision
	}{
		{"no deployment", nil, nil},
		{"nothing recorded", &gitops.Deployment{Manager: mgr, Sources: []gitops.DeploymentSource{}}, nil},
		{"sha shortened", &gitops.Deployment{Manager: mgr, Sources: []gitops.DeploymentSource{{Revision: strings.Repeat("c", 40)}}}, &mcpConfigRevision{Manager: mgr, Revision: "ccccccc"}},
		{"chart version kept", &gitops.Deployment{Manager: mgr, Sources: []gitops.DeploymentSource{{Chart: "api", Revision: "1.4.2"}}}, &mcpConfigRevision{Manager: mgr, Revision: "1.4.2"}},
		{"multi-source agree", &gitops.Deployment{Manager: mgr, Sources: []gitops.DeploymentSource{{Revision: "abcdef1" + strings.Repeat("0", 33)}, {Ref: "values"}, {Revision: "abcdef1" + strings.Repeat("0", 33)}}}, &mcpConfigRevision{Manager: mgr, Revision: "abcdef1"}},
		{"multi-source differ", &gitops.Deployment{Manager: mgr, Sources: []gitops.DeploymentSource{{Revision: "abcdef1" + strings.Repeat("0", 33)}, {Revision: "1.4.2"}}}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := projectMCPConfigRevision(tc.dep); mustJSON(t, got) != mustJSON(t, tc.want) {
				t.Fatalf("got %s, want %s", mustJSON(t, got), mustJSON(t, tc.want))
			}
		})
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestGetResourceRunningCode_SinceAndSetBy(t *testing.T) {
	digestRef := "registry.invalid/acme/api@sha256:" + strings.Repeat("a", 64)
	dep, rs, pod := makeRunningCodeTestWorkload("prod", "api", "", []runningCodeTestContainer{
		{name: "app", image: digestRef, imageID: digestRef},
	})
	dep.Spec.Template.Spec.Containers = pod.Spec.Containers
	created := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	rs.CreationTimestamp = metav1.NewTime(created)
	setAt := metav1.NewTime(created.Add(-time.Minute))
	dep.ManagedFields = []metav1.ManagedFieldsEntry{{
		Manager: "argocd-controller", Operation: metav1.ManagedFieldsOperationUpdate, Time: &setAt, FieldsType: "FieldsV1",
		FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"app\"}":{"f:image":{}}}}}}}`)},
	}}
	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)

	served := dep.DeepCopy()
	served.APIVersion, served.Kind = "apps/v1", "Deployment"
	body, err := json.Marshal(served)
	if err != nil {
		t.Fatal(err)
	}
	var gets atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/apps/v1/namespaces/prod/deployments/api" {
			http.NotFound(w, r)
			return
		}
		gets.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(api.Close)
	cfg := &rest.Config{Host: api.URL}
	prevCfg := k8s.SetTestConfig(cfg)
	prevClient := k8s.SetTestClient(kubernetes.NewForConfigOrDie(cfg))
	t.Cleanup(func() {
		k8s.SetTestClient(prevClient)
		k8s.SetTestConfig(prevCfg)
	})

	ctx := context.WithValue(t.Context(), runtimeLocalCallerKey{}, true)
	got, raw := getRunningCode(t, ctx, getResourceInput{Kind: "Deployment", Namespace: "prod", Name: "api"})
	t.Logf("runningCode: %s", mustJSON(t, got.RunningCode))
	e := runningCodeEntryByName(t, got.RunningCode, "app")
	if e.Since != "2026-11-29T08:00:00Z" || e.SetBy != "argocd-controller" {
		t.Fatalf("app = %+v, want since from the ReplicaSet and setBy argocd-controller (%s)", e, raw)
	}
	if gets.Load() != 0 {
		t.Fatalf("workload GETs = %d, want 0", gets.Load())
	}

	full, fullRaw := getRunningCode(t, ctx, getResourceInput{Kind: "Deployment", Namespace: "prod", Name: "api", Include: "source"})
	if full.Source == nil || len(full.Source.Images) != 1 {
		t.Fatalf("include=source missing image row: %s", fullRaw)
	}
	row := full.Source.Images[0]
	if row.RunningSince != "2026-11-29T08:00:00Z" || row.RunningSinceFrom != images.RunningSinceReplicaSet {
		t.Fatalf("include=source row = %+v, want runningSince from ReplicaSet", row)
	}
	if full.Source.ImageSetBy["app"] != "argocd-controller" {
		t.Fatalf("include=source imageSetBy = %+v, want app=argocd-controller", full.Source.ImageSetBy)
	}
}

func TestDiagnoseRunningCode(t *testing.T) {
	digestRef := "registry.invalid/acme/api@sha256:" + strings.Repeat("b", 64)
	dep, rs, pod := makeRunningCodeTestWorkload("prod", "api", "", []runningCodeTestContainer{
		{name: "app", image: digestRef, imageID: digestRef},
	})
	rs.CreationTimestamp = metav1.NewTime(time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC))
	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)
	local := context.WithValue(t.Context(), runtimeLocalCallerKey{}, true)

	diagnose := func(t *testing.T, ctx context.Context, kind, name string) diagnoseResponse {
		t.Helper()
		res, _, err := handleDiagnose(ctx, nil, diagnoseInput{diagnoseCommonInput: diagnoseCommonInput{Kind: kind, Namespace: "prod", Name: name}})
		if err != nil {
			t.Fatalf("diagnose %s/%s: %v", kind, name, err)
		}
		var got diagnoseResponse
		if err := json.Unmarshal([]byte(extractText(t, res)), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	t.Run("a Deployment carries its own running code", func(t *testing.T) {
		got := diagnose(t, local, "deployment", "api")
		if got.RunningCode == nil || got.RunningCode.Workload != nil {
			t.Fatalf("runningCode = %s, want present without a workload name", mustJSON(t, got.RunningCode))
		}
		wantMore := "get_resource kind=Deployment namespace=prod name=api include=source"
		if got.RunningCode.More != wantMore {
			t.Fatalf("more = %q, want %q", got.RunningCode.More, wantMore)
		}
		if strings.Contains(mustJSON(t, got.RunningCode), `"scope"`) {
			t.Fatalf("workload diagnose should not emit pod-owner scope: %s", mustJSON(t, got.RunningCode))
		}
		if e := runningCodeEntryByName(t, got.RunningCode, "app"); e.Since != "2026-11-29T08:00:00Z" {
			t.Fatalf("app = %+v", e)
		}
	})

	t.Run("a Pod carries its Deployment's, named", func(t *testing.T) {
		got := diagnose(t, local, "pod", pod.Name)
		rawRC := mustJSON(t, got.RunningCode)
		t.Logf("runningCode: %s", rawRC)
		want := resourceid.NewRef("apps", "Deployment", "prod", "api")
		if got.RunningCode == nil || got.RunningCode.Workload == nil || *got.RunningCode.Workload != want {
			t.Fatalf("runningCode = %s, want the Deployment's", rawRC)
		}
		wantMore := "get_resource kind=Deployment namespace=prod name=api include=source"
		if got.RunningCode.More != wantMore {
			t.Fatalf("more = %q, want %q", got.RunningCode.More, wantMore)
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(rawRC), &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded["scope"] != "owning_workload_cohorts" {
			t.Fatalf("scope = %v, want owning_workload_cohorts (%s)", decoded["scope"], rawRC)
		}
	})

	t.Run("a caller who cannot get the Pod's ReplicaSet gets none", func(t *testing.T) {
		getPermCache().Invalidate()
		t.Cleanup(getPermCache().Invalidate)
		ctx := withRestrictedUser(t, "no-replicasets", []string{"prod"})
		perms := getPermCache().Get("no-replicasets", nil)
		perms.SetCanI("get", "", "pods", "prod", true)
		perms.SetCanI("list", "", "pods", "prod", true)
		perms.SetCanI("get", "apps", "deployments", "prod", true)
		perms.SetCanI("get", "apps", "replicasets", "prod", false)
		got := diagnose(t, ctx, "pod", pod.Name)
		if got.RunningCode != nil || got.ConfigRevision != nil {
			t.Fatalf("runningCode = %s, want omitted", mustJSON(t, got.RunningCode))
		}
	})

	t.Run("a caller who cannot get the Deployment gets none", func(t *testing.T) {
		getPermCache().Invalidate()
		t.Cleanup(getPermCache().Invalidate)
		ctx := withRestrictedUser(t, "pod-only", []string{"prod"})
		perms := getPermCache().Get("pod-only", nil)
		perms.SetCanI("get", "", "pods", "prod", true)
		perms.SetCanI("list", "", "pods", "prod", true)
		perms.SetCanI("get", "apps", "deployments", "prod", false)
		got := diagnose(t, ctx, "pod", pod.Name)
		if got.RunningCode != nil || got.ConfigRevision != nil {
			t.Fatalf("runningCode = %s, want omitted", mustJSON(t, got.RunningCode))
		}
	})
}

// MCP serves timeline rows and recent changes from the same store; a caller
// who can read the workload but not get its Pods gets no running-code row.
func TestRunningCodeRowsRequireGetPodsOverMCP(t *testing.T) {
	dep, rs, pod := makeRunningCodeTestWorkload("prod", "api", "", []runningCodeTestContainer{
		{name: "app", image: "registry.invalid/acme/api:v1", imageID: "registry.invalid/acme/api@sha256:" + strings.Repeat("b", 64)},
	})
	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)
	getPermCache().Invalidate()
	t.Cleanup(getPermCache().Invalidate)
	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	store := timeline.GetStore()
	now := time.Now().Add(-time.Minute)
	plainEvent := timeline.TimelineEvent{
		ID: "plain", Timestamp: now.Add(-time.Second), Source: timeline.SourceInformer, ClusterContext: k8s.ActiveClusterContext(),
		Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: string(dep.UID), EventType: timeline.EventTypeUpdate,
		Diff: &timeline.DiffInfo{Summary: "replicas plain-marker", Fields: []timeline.FieldChange{{Path: "spec.replicas", OldValue: 1, NewValue: 2}}},
	}
	codeEvent := timeline.TimelineEvent{
		ID: "code", Timestamp: now, Source: timeline.SourceInformer, ClusterContext: k8s.ActiveClusterContext(),
		Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: string(dep.UID), EventType: timeline.EventTypeUpdate,
		Reason: timeline.ReasonRunningCodeChanged,
		Diff: &timeline.DiffInfo{
			Summary: "app: running-code-marker",
			Fields: []timeline.FieldChange{{
				Path:     "running.app",
				OldValue: []k8s.RunningCodeSide{{Digest: "registry.invalid/acme/api@sha256:" + strings.Repeat("a", 64)}},
				NewValue: k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: "registry.invalid/acme/api@sha256:" + strings.Repeat("b", 64)}},
			}},
		},
	}
	for _, e := range []timeline.TimelineEvent{plainEvent, codeEvent} {
		if err := store.Append(context.Background(), e); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	for user, pods := range map[string]bool{"deploy-only": false, "pod-reader": true} {
		ctx := withRestrictedUser(t, user, []string{"prod"})
		perms := getPermCache().Get(user, nil)
		for _, verb := range []string{"get", "list"} {
			perms.SetCanI(verb, "apps", "deployments", "prod", true)
			perms.SetCanI(verb, "", "pods", "prod", pods)
		}
		if got := recentChangeViewer(ctx).CanReadPods("prod"); got != pods {
			t.Fatalf("%s: recent-change viewer CanReadPods = %v, want %v", user, got, pods)
		}
		changesRes, _, err := handleGetChanges(ctx, nil, getChangesInput{Namespace: "prod"})
		if err != nil {
			t.Fatalf("%s: handleGetChanges: %v", user, err)
		}
		changesBody := extractText(t, changesRes)
		if strings.Contains(changesBody, "running-code-marker") != pods {
			t.Fatalf("%s: get_changes running-code present=%v, want %v: %s", user, !pods, pods, changesBody)
		}
		if !strings.Contains(changesBody, "plain-marker") {
			t.Fatalf("%s: get_changes missing workload change: %s", user, changesBody)
		}
		_, resBody := getRunningCode(t, ctx, getResourceInput{Kind: "Deployment", Namespace: "prod", Name: "api", Include: "changes"})
		if strings.Contains(resBody, "running-code-marker") != pods {
			t.Fatalf("%s: get_resource include=changes running-code present=%v, want %v: %s", user, !pods, pods, resBody)
		}
		if !strings.Contains(resBody, "plain-marker") {
			t.Fatalf("%s: get_resource include=changes missing workload change: %s", user, resBody)
		}
	}
}

func TestRebuiltRunningCodeRowsRequireGetReplicaSetsOverMCP(t *testing.T) {
	dep, rs, pod := makeRunningCodeTestWorkload("prod", "api", "", []runningCodeTestContainer{
		{name: "app", image: "registry.invalid/acme/api:v2", imageID: "registry.invalid/acme/api@sha256:" + strings.Repeat("b", 64)},
	})
	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)
	getPermCache().Invalidate()
	t.Cleanup(getPermCache().Invalidate)
	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	store := timeline.GetStore()
	now := time.Now().Add(-time.Minute)

	liveEvent := timeline.TimelineEvent{
		ID: "live-code", Timestamp: now, Source: timeline.SourceInformer, ClusterContext: k8s.ActiveClusterContext(),
		Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: string(dep.UID), EventType: timeline.EventTypeUpdate,
		Reason: timeline.ReasonRunningCodeChanged,
		Diff: &timeline.DiffInfo{
			Summary: "app: live-code-marker",
			Fields: []timeline.FieldChange{{
				Path:     "running.app",
				OldValue: []k8s.RunningCodeSide{{Digest: "registry.invalid/acme/api@sha256:" + strings.Repeat("a", 64)}},
				NewValue: k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: "registry.invalid/acme/api@sha256:" + strings.Repeat("b", 64)}},
			}},
		},
	}
	rebuiltEvent := timeline.TimelineEvent{
		ID: "rebuilt-code", Timestamp: now.Add(-10 * time.Second), Source: timeline.SourceHistorical, ClusterContext: k8s.ActiveClusterContext(),
		Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: string(dep.UID), EventType: timeline.EventTypeUpdate,
		Reason:  timeline.ReasonRunningCodeChanged,
		Message: "app: rebuilt-code-marker (from ReplicaSet history)",
		Diff: &timeline.DiffInfo{
			Summary: "app: rebuilt-code-marker (from ReplicaSet history)",
			Fields: []timeline.FieldChange{{
				Path:     "running.app",
				OldValue: []k8s.RunningCodeSide{{Image: "registry.invalid/acme/api:v1"}},
				NewValue: k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Image: "registry.invalid/acme/api:v2"}, Reconstructed: true},
			}},
		},
	}
	for _, e := range []timeline.TimelineEvent{rebuiltEvent, liveEvent} {
		if err := store.Append(context.Background(), e); err != nil {
			t.Fatalf("append %s: %v", e.ID, err)
		}
	}

	for user, canRS := range map[string]bool{"no-rs": false, "with-rs": true} {
		ctx := withRestrictedUser(t, user, []string{"prod"})
		perms := getPermCache().Get(user, nil)
		for _, verb := range []string{"get", "list"} {
			perms.SetCanI(verb, "apps", "deployments", "prod", true)
			perms.SetCanI(verb, "", "pods", "prod", true)
			perms.SetCanI(verb, "apps", "replicasets", "prod", canRS)
		}

		changesRes, _, err := handleGetChanges(ctx, nil, getChangesInput{Namespace: "prod"})
		if err != nil {
			t.Fatalf("%s: handleGetChanges: %v", user, err)
		}
		changesBody := extractText(t, changesRes)
		if strings.Contains(changesBody, "rebuilt-code-marker") {
			t.Fatalf("%s: get_changes must exclude rebuilt row: %s", user, changesBody)
		}
		if !strings.Contains(changesBody, "live-code-marker") {
			t.Fatalf("%s: get_changes missing live running-code row: %s", user, changesBody)
		}

		_, resBody := getRunningCode(t, ctx, getResourceInput{Kind: "Deployment", Namespace: "prod", Name: "api", Include: "changes"})
		if strings.Contains(resBody, "rebuilt-code-marker") {
			t.Fatalf("%s: get_resource include=changes must exclude rebuilt row: %s", user, resBody)
		}
		if !strings.Contains(resBody, "live-code-marker") {
			t.Fatalf("%s: get_resource include=changes missing live running-code row: %s", user, resBody)
		}
	}

	// Even when the only row for a container is a non-approximate rebuilt row
	// whose digest matches the running Pod, MCP runningCode.since stays empty.
	timeline.ResetStore()
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	rebuiltMatchingDigest := timeline.TimelineEvent{
		ID: "rebuilt-matching-digest", Timestamp: now, Source: timeline.SourceHistorical, ClusterContext: k8s.ActiveClusterContext(),
		Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: string(dep.UID), EventType: timeline.EventTypeUpdate,
		Reason: timeline.ReasonRunningCodeChanged,
		Diff: &timeline.DiffInfo{
			Fields: []timeline.FieldChange{{
				Path:     "running.app",
				OldValue: []k8s.RunningCodeSide{{Digest: "registry.invalid/acme/api@sha256:" + strings.Repeat("a", 64)}},
				NewValue: k8s.RunningCodeNewSide{
					RunningCodeSide: k8s.RunningCodeSide{
						Image:  "registry.invalid/acme/api:v2",
						Digest: "registry.invalid/acme/api@sha256:" + strings.Repeat("b", 64),
					},
					Reconstructed: true,
				},
			}},
		},
	}
	if err := timeline.GetStore().Append(context.Background(), rebuiltMatchingDigest); err != nil {
		t.Fatalf("append rebuiltMatchingDigest: %v", err)
	}
	ctx := withRestrictedUser(t, "with-rs-since", []string{"prod"})
	perms := getPermCache().Get("with-rs-since", nil)
	for _, verb := range []string{"get", "list"} {
		perms.SetCanI(verb, "apps", "deployments", "prod", true)
		perms.SetCanI(verb, "", "pods", "prod", true)
		perms.SetCanI(verb, "apps", "replicasets", "prod", true)
	}
	got, body := getRunningCode(t, ctx, getResourceInput{Kind: "Deployment", Namespace: "prod", Name: "api"})
	if got.RunningCode == nil || len(got.RunningCode.Containers) != 1 {
		t.Fatalf("runningCode = %+v, body = %s", got.RunningCode, body)
	}
	if got.RunningCode.Containers[0].Since != "" {
		t.Fatalf("runningCode.since = %q, want empty for rebuilt-only row", got.RunningCode.Containers[0].Since)
	}
}

func TestMCPRunningCodeCompactCommitNewestAndNotRead(t *testing.T) {
	// compactCommit / shortCommitRevision shorten only 40- or 64-char hex SHAs.
	sha40 := "8d2a797" + strings.Repeat("a", 33)
	sha64 := "9f1b2c3" + strings.Repeat("b", 57)
	fluxRev := "main@sha1:" + sha40
	cases := []struct {
		in, wantCompact, wantShort string
	}{
		{sha40, "8d2a797", "8d2a797"},
		{sha64, "9f1b2c3", "9f1b2c3"},
		{"20260412", "20260412", ""},
		{"3bddd44abcdef", "3bddd44abcdef", ""},
		{fluxRev, fluxRev, ""},
	}
	for _, tc := range cases {
		if got := compactCommit(tc.in); got != tc.wantCompact {
			t.Errorf("compactCommit(%q) = %q, want %q", tc.in, got, tc.wantCompact)
		}
		if got := shortCommitRevision(tc.in); got != tc.wantShort {
			t.Errorf("shortCommitRevision(%q) = %q, want %q", tc.in, got, tc.wantShort)
		}
	}

	// newest: true is set only when every slot has a start time and one is strictly newest.
	rev := func(v string) imagesource.Evidence {
		return imagesource.Evidence{Revision: &imagesource.Fact{Value: v, Origin: imagesource.OriginProvenance}}
	}
	missingTime := projectMCPRunningCode(&server.WorkloadSourceResponse{Images: []images.ImageSource{
		{Container: "app", Kind: images.ContainerKindContainer, Pods: 2, Digest: "sha256:1", Source: rev(sha40), NewestPodAt: "2026-11-30T09:00:00Z"},
		{Container: "app", Kind: images.ContainerKindContainer, Pods: 1, Digest: "sha256:2", Source: rev(sha64), NewestPodAt: ""},
	}})
	for _, c := range missingTime.Containers {
		if c.Newest {
			t.Fatalf("missing start time on a sibling slot must not mark any slot newest: %+v", missingTime.Containers)
		}
	}

	// not_read takes precedence over a tag-derived revisionCandidate.
	cand := imagesource.Evidence{RevisionCandidate: &imagesource.Fact{Value: "20260412", Origin: imagesource.OriginImageTag}}
	coldEntry := runningCodeEntry(images.ImageSource{
		Container: "web",
		Kind:      images.ContainerKindContainer,
		Source:    cand,
		Unknown:   &images.SourceUnknown{Reason: images.SourceUnknownNotRead},
	})
	if coldEntry.State != runningCodeStateNotRead || coldEntry.Unverified != nil {
		t.Fatalf("cold tag candidate = %+v, want state=not_read and no unverified", coldEntry)
	}
	warmEntry := runningCodeEntry(images.ImageSource{
		Container: "web",
		Kind:      images.ContainerKindContainer,
		Source:    cand,
		Unknown:   &images.SourceUnknown{Reason: images.SourceUnknownNoMetadata},
	})
	if warmEntry.State != "" || warmEntry.Unverified == nil || warmEntry.Unverified.Value != "20260412" || warmEntry.Unverified.Reason != runningCodeTagOnly {
		t.Fatalf("warm tag candidate = %+v, want unverified tag_only 20260412", warmEntry)
	}
}

func TestRunningCodeMoreHint(t *testing.T) {
	cases := []struct {
		name string
		ref  resourceid.Ref
		want string
	}{
		{
			name: "built-in apps workload omits group",
			ref:  resourceid.NewRef("apps", "Deployment", "prod", "api"),
			want: "get_resource kind=Deployment namespace=prod name=api include=source",
		},
		{
			name: "CRD workload includes group",
			ref:  resourceid.NewRef("argoproj.io", "Rollout", "prod", "web"),
			want: "get_resource kind=Rollout group=argoproj.io namespace=prod name=web include=source",
		},
		{
			name: "empty ref falls back to generic hint",
			ref:  resourceid.Ref{},
			want: "get_resource include=source",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := runningCodeMoreHint(tc.ref); got != tc.want {
				t.Fatalf("runningCodeMoreHint(%+v) = %q, want %q", tc.ref, got, tc.want)
			}
		})
	}
}

func TestRunningCodeEntry_ActionableFailureKeptWithTagCandidate(t *testing.T) {
	cand := imagesource.Evidence{RevisionCandidate: &imagesource.Fact{Value: "3bddd44", Origin: imagesource.OriginImageTag}}
	cases := []struct {
		name           string
		img            images.ImageSource
		wantState      string
		wantReason     string
		wantUnverified bool
	}{
		{
			name:           "registry_auth_required stays visible alongside tag_only",
			img:            images.ImageSource{Container: "api", Kind: images.ContainerKindContainer, Source: cand, Unknown: &images.SourceUnknown{Reason: images.SourceUnknownAuthRequired}},
			wantState:      runningCodeStateUnknown,
			wantReason:     images.SourceUnknownAuthRequired,
			wantUnverified: true,
		},
		{
			name:           "image_identity_unknown stays visible alongside tag_only",
			img:            images.ImageSource{Container: "api", Kind: images.ContainerKindContainer, Source: cand, Unknown: &images.SourceUnknown{Reason: images.SourceUnknownIdentityUnknown}},
			wantState:      runningCodeStateUnknown,
			wantReason:     images.SourceUnknownIdentityUnknown,
			wantUnverified: true,
		},
		{
			name:           "rate_limited stays visible alongside tag_only",
			img:            images.ImageSource{Container: "api", Kind: images.ContainerKindContainer, Source: cand, Unknown: &images.SourceUnknown{Reason: images.SourceUnknownRateLimited}},
			wantState:      runningCodeStateUnknown,
			wantReason:     images.SourceUnknownRateLimited,
			wantUnverified: true,
		},
		{
			name:           "unreadable provenance stays visible alongside tag_only",
			img:            images.ImageSource{Container: "api", Kind: images.ContainerKindContainer, Source: cand, Provenance: images.ProvenanceUnreadable},
			wantState:      runningCodeStateUnknown,
			wantReason:     runningCodeReasonProvenanceUnreadable,
			wantUnverified: true,
		},
		{
			name:           "no_source_metadata leaves tag_only without error state",
			img:            images.ImageSource{Container: "api", Kind: images.ContainerKindContainer, Source: cand, Unknown: &images.SourceUnknown{Reason: images.SourceUnknownNoMetadata}},
			wantState:      "",
			wantReason:     "",
			wantUnverified: true,
		},
		{
			name:           "not_read precedence hides tag_only",
			img:            images.ImageSource{Container: "api", Kind: images.ContainerKindContainer, Source: cand, Unknown: &images.SourceUnknown{Reason: images.SourceUnknownNotRead}},
			wantState:      runningCodeStateNotRead,
			wantReason:     "",
			wantUnverified: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runningCodeEntry(tc.img)
			if got.State != tc.wantState || got.Reason != tc.wantReason {
				t.Fatalf("entry state/reason = (%q, %q), want (%q, %q) (entry=%+v)", got.State, got.Reason, tc.wantState, tc.wantReason, got)
			}
			if tc.wantUnverified {
				if got.Unverified == nil || got.Unverified.Value != "3bddd44" || got.Unverified.Reason != runningCodeTagOnly {
					t.Fatalf("entry unverified = %+v, want {3bddd44, tag_only}", got.Unverified)
				}
			} else if got.Unverified != nil {
				t.Fatalf("entry unverified = %+v, want nil", got.Unverified)
			}
		})
	}
}

func TestRunningCodeEntry_NoBuildTimestampMovesToUnverified(t *testing.T) {
	img := images.ImageSource{
		Container: "api",
		Kind:      images.ContainerKindContainer,
		Source: imagesource.Evidence{
			Repository: &imagesource.Fact{Value: "https://github.com/acme/api", Origin: imagesource.OriginOCILabel},
			Revision:   &imagesource.Fact{Value: "abcdef1234567890abcdef1234567890abcdef12", Origin: imagesource.OriginOCILabel, Suspect: imagesource.SuspectNoBuildTimestamp},
		},
	}
	got := runningCodeEntry(img)
	if got.Commit != "" {
		t.Fatalf("commit = %q, want empty when revision has no_build_timestamp", got.Commit)
	}
	if got.Unverified == nil || got.Unverified.Value != "abcdef1" || got.Unverified.Reason != imagesource.SuspectNoBuildTimestamp {
		t.Fatalf("unverified = %+v, want {abcdef1, no_build_timestamp}", got.Unverified)
	}
	if got.Repo != "github.com/acme/api" {
		t.Fatalf("repo = %q, want github.com/acme/api", got.Repo)
	}
}

func TestRunningCodeChangesCoverageLimitedWithoutGetPods(t *testing.T) {
	dep, rs, pod := makeMCPTestDeploymentAndPod("prod", "api", "ghcr.io/acme/api:v1", "ghcr.io/acme/api@sha256:"+strings.Repeat("a", 64), "")
	initMCPWorkloadSourceCaches(t, []runtime.Object{dep, rs, pod}, nil)

	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 100}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	t.Cleanup(timeline.ResetStore)

	k8s.SetTestClient(newMCPSARClient(t, func(attr authv1.ResourceAttributes) (allowed, fail bool) {
		if attr.Resource == "pods" && attr.Verb == "get" {
			return false, false
		}
		return true, false
	}))
	invalidateTestPermCache()
	t.Cleanup(invalidateTestPermCache)

	deniedCtx := pkgauth.ContextWithUser(t.Context(), &pkgauth.User{Username: "no-get-pods"})

	res, _, err := handleGetResource(deniedCtx, nil, getResourceInput{
		Kind:      "Deployment",
		Namespace: "prod",
		Name:      "api",
		Include:   "changes",
	})
	if err != nil {
		t.Fatalf("get_resource include=changes: %v", err)
	}
	var gotRes struct {
		RecentChangesCoverageLimited bool `json:"recentChangesCoverageLimited"`
	}
	if err := json.Unmarshal([]byte(extractText(t, res)), &gotRes); err != nil {
		t.Fatalf("unmarshal get_resource: %v", err)
	}
	if !gotRes.RecentChangesCoverageLimited {
		t.Fatal("get_resource include=changes: recentChangesCoverageLimited = false, want true without get pods")
	}

	diagRes, _, err := handleDiagnose(deniedCtx, nil, diagnoseInput{
		Kind:      "Deployment",
		Namespace: "prod",
		Name:      "api",
	})
	if err != nil {
		t.Fatalf("diagnose: %v", err)
	}
	var gotDiag struct {
		RecentChangesCoverageLimited bool `json:"recentChangesCoverageLimited"`
	}
	if err := json.Unmarshal([]byte(extractText(t, diagRes)), &gotDiag); err != nil {
		t.Fatalf("unmarshal diagnose: %v", err)
	}
	if !gotDiag.RecentChangesCoverageLimited {
		t.Fatal("diagnose: recentChangesCoverageLimited = false, want true without get pods")
	}

	// Control: a caller with get pods gets recentChangesCoverageLimited=false.
	k8s.SetTestClient(newMCPSARClient(t, func(authv1.ResourceAttributes) (allowed, fail bool) {
		return true, false
	}))
	invalidateTestPermCache()
	allowedCtx := pkgauth.ContextWithUser(t.Context(), &pkgauth.User{Username: "with-get-pods"})
	resAllowed, _, err := handleGetResource(allowedCtx, nil, getResourceInput{
		Kind: "Deployment", Namespace: "prod", Name: "api", Include: "changes",
	})
	if err != nil {
		t.Fatalf("allowed get_resource: %v", err)
	}
	var gotAllowed struct {
		RecentChangesCoverageLimited bool `json:"recentChangesCoverageLimited"`
	}
	if err := json.Unmarshal([]byte(extractText(t, resAllowed)), &gotAllowed); err != nil {
		t.Fatalf("unmarshal allowed get_resource: %v", err)
	}
	if gotAllowed.RecentChangesCoverageLimited {
		t.Fatal("get_resource include=changes: recentChangesCoverageLimited = true, want false with get pods")
	}
}
