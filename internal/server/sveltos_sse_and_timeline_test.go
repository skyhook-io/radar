package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func TestSveltosClusterReportSSEUsesCachedPermitAndSkipsMessageOnly(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	var sarCalls atomic.Int32
	sarClient := newInMemoryK8sClient(t, func(_ *http.Request) (*http.Response, error) {
		sarCalls.Add(1)
		return jsonHTTPResponse(http.StatusInternalServerError, `{"message":"should not be called"}`), nil
	})
	k8s.InstallTestConnection("sveltos-sse-cached", nil, sarClient, nil)
	_ = admitTestConnection(t, "sveltos-sse-cached")
	t.Cleanup(k8s.RetireServingConnection)

	srv := newProxyAuthServer(t)
	tier1Perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	tier1Perms.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "fleet", true)
	srv.seedUserPerms("tier1", nil, tier1Perms)

	tier2Perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	tier2Perms.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "fleet", false)
	tier2Perms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", true)
	srv.seedUserPerms("tier2", nil, tier2Perms)

	coldPerms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	srv.seedUserPerms("cold-viewer", nil, coldPerms)

	deniedPerms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	deniedPerms.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "fleet", false)
	deniedPerms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", false)
	srv.seedUserPerms("denied-viewer", nil, deniedPerms)

	warmPerms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	warmPerms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", true)
	srv.seedUserPerms("warm-viewer", nil, warmPerms)
	warm := srv.newSSEClientAuthorizer(context.Background(), &auth.User{Username: "warm-viewer"})
	if allowed, hit := warm.AuthorizeCached(sveltos.ConfigGroup, "clusterreports", "fleet", "list"); !hit || !allowed {
		t.Fatalf("cached summary grant = (%v, %v), want (true, true)", allowed, hit)
	}

	b := NewSSEBroadcaster()
	go b.run()
	t.Cleanup(func() { close(b.stopCh) })

	waitForSSEClient := func(ch chan SSEEvent) {
		t.Helper()
		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			b.mu.RLock()
			_, ok := b.clients[ch]
			b.mu.RUnlock()
			if ok {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("timed out waiting for SSE client registration")
	}

	ch1 := b.subscribeWithAuthorizer([]string{"fleet"}, "full", nil, srv.newSSEClientAuthorizer(context.Background(), &auth.User{Username: "tier1"}), false, false)
	ch2 := b.subscribeWithAuthorizer([]string{"fleet"}, "full", nil, srv.newSSEClientAuthorizer(context.Background(), &auth.User{Username: "tier2"}), false, false)
	chCold := b.subscribeWithAuthorizer([]string{"fleet"}, "full", nil, srv.newSSEClientAuthorizer(context.Background(), &auth.User{Username: "cold-viewer"}), false, false)
	chAuthOff := b.subscribeWithAuthorizer([]string{"fleet"}, "full", nil, srv.newSSEClientAuthorizer(context.Background(), nil), false, false)
	chDenied := b.subscribeWithAuthorizer([]string{"fleet"}, "full", nil, srv.newSSEClientAuthorizer(context.Background(), &auth.User{Username: "denied-viewer"}), false, false)
	for _, ch := range []chan SSEEvent{ch1, ch2, chCold, chAuthOff, chDenied} {
		waitForSSEClient(ch)
	}
	t.Cleanup(func() {
		b.Unsubscribe(ch1)
		b.Unsubscribe(ch2)
		b.Unsubscribe(chCold)
		b.Unsubscribe(chAuthOff)
		b.Unsubscribe(chDenied)
	})

	oldRep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterReport",
		"metadata": map[string]any{"namespace": "fleet", "name": "secret-tmpl--sveltos--spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{"action": "Update", "message": "old-secret-render", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
			},
		},
	}}
	msgOnlyRep := oldRep.DeepCopy()
	_ = unstructured.SetNestedSlice(msgOnlyRep.Object, []any{
		map[string]any{"action": "Update", "message": "new-secret-render", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
	}, "status", "resourceReports")
	if diff := k8s.ComputeDiff("ClusterReport", oldRep, msgOnlyRep); diff != nil {
		t.Fatalf("message-only ClusterReport update must produce nil diff, got %+v", diff)
	}

	// Structural action change delivers text-free invalidation to cached-permit and auth-off clients, not cold misses.
	actionRep := oldRep.DeepCopy()
	_ = unstructured.SetNestedSlice(actionRep.Object, []any{
		map[string]any{"action": "Delete", "message": "old-secret-render", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
	}, "status", "resourceReports")
	actionDiff := k8s.ComputeDiff("ClusterReport", oldRep, actionRep)
	if actionDiff == nil {
		t.Fatal("expected structural diff for action change")
	}
	actionChange := k8s.ResourceChange{
		Kind: "ClusterReport", Group: sveltos.ConfigGroup, Resource: "clusterreports",
		Namespace: "fleet", Name: "secret-tmpl--sveltos--spoke-a", Operation: "update", Diff: actionDiff,
	}
	b.broadcastResourceChange(SSEEvent{
		Event: "k8s_event", Data: resourceChangeEventData(actionChange, sveltos.ConfigGroup),
	}, "fleet", sveltos.ConfigGroup, "clusterreports", "ClusterReport")

	for label, ch := range map[string]chan SSEEvent{"tier1": ch1, "tier2": ch2, "authOff": chAuthOff} {
		select {
		case ev := <-ch:
			raw, _ := ev.Data.(json.RawMessage)
			var payload map[string]any
			_ = json.Unmarshal(raw, &payload)
			if _, hasDiff := payload["diff"]; hasDiff {
				t.Fatalf("%s received diff on ClusterReport SSE frame: %s", label, raw)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s missed structural ClusterReport SSE frame", label)
		}
	}
	select {
	case ev := <-chCold:
		t.Fatalf("cold uncached viewer unexpectedly received ClusterReport SSE frame: %+v", ev)
	case ev := <-chDenied:
		t.Fatalf("denied viewer unexpectedly received ClusterReport SSE frame: %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}

	if got := sarCalls.Load(); got != 0 {
		t.Fatalf("report SSE authorization issued %d fresh SARs, want 0", got)
	}

	// Mixed Argo CD Application and Flux Kustomization frames still deliver normally.
	warmGitOps := b.subscribeWithAuthorizer([]string{"argocd", "flux-system"}, "full", nil, sseClientAuthorizer{
		Authorize: func(_, _, _, _ string) bool { return true },
	}, false, false)
	waitForSSEClient(warmGitOps)
	t.Cleanup(func() { b.Unsubscribe(warmGitOps) })
	for _, tc := range []struct{ group, resource, kind, ns, name, diffPath string }{
		{"argoproj.io", "applications", "Application", "argocd", "demo-argo", "spec.source.targetRevision"},
		{"kustomize.toolkit.fluxcd.io", "kustomizations", "Kustomization", "flux-system", "demo-flux", "spec.path"},
	} {
		change := k8s.ResourceChange{
			Kind: tc.kind, Group: tc.group, Resource: tc.resource, Namespace: tc.ns, Name: tc.name, Operation: "add", Diff: &k8s.DiffInfo{Summary: tc.diffPath},
		}
		if !streamsChangeFrame(change) {
			t.Fatalf("streamsChangeFrame(%s) = false", tc.kind)
		}
		b.broadcastResourceChange(SSEEvent{
			Event: "k8s_event", Data: resourceChangeEventData(change, tc.group),
		}, tc.ns, tc.group, tc.resource, tc.kind)
		select {
		case ev := <-warmGitOps:
			raw, _ := ev.Data.(json.RawMessage)
			var payload map[string]any
			_ = json.Unmarshal(raw, &payload)
			if payload["kind"] != tc.kind || payload["name"] != tc.name || !strings.Contains(string(raw), tc.diffPath) {
				t.Fatalf("got %s, want %s/%s", raw, tc.kind, tc.name)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatalf("mixed GitOps broadcast missed %s frame", tc.kind)
		}
	}
}

func TestSveltosReportTextChurnDoesNotCrowdArgoAndFluxOutOfDelta(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	seedSyncedCNPGWorkspace(t, append(append(SveltosTestAPIResources(), SveltosTestEvidenceAPIResources()...),
		k8s.APIResource{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application", Name: "applications", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
		k8s.APIResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Kind: "Kustomization", Name: "kustomizations", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}},
	))
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 200}); err != nil {
		t.Fatalf("init timeline store: %v", err)
	}
	t.Cleanup(timeline.ResetStore)
	store := timeline.GetStore()
	now := time.Now().UTC()
	clusterCtx := k8s.TimelineClusterContext(k8s.Current().ContextName())

	if err := store.Append(context.Background(), timeline.TimelineEvent{
		ID: "base-pod", ClusterContext: clusterCtx, Timestamp: now.Add(-10 * time.Second), Source: timeline.SourceInformer,
		Kind: "Pod", APIVersion: "v1", Namespace: "fleet", Name: "web-0", EventType: timeline.EventTypeAdd,
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate a burst of ClusterReport text-only edits: ComputeDiff skips them
	// before they ever occupy a timeline row.
	prevRep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterReport",
		"metadata": map[string]any{"namespace": "fleet", "name": "app--sveltos--spoke-a"},
		"status": map[string]any{
			"resourceReports": []any{
				map[string]any{"action": "Update", "message": "v0", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
			},
		},
	}}
	for i := 1; i <= 10; i++ {
		nextRep := prevRep.DeepCopy()
		_ = unstructured.SetNestedSlice(nextRep.Object, []any{
			map[string]any{"action": "Update", "message": fmt.Sprintf("text-churn-%d", i), "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
		}, "status", "resourceReports")
		if d := k8s.ComputeDiff("ClusterReport", prevRep, nextRep); d != nil {
			t.Fatalf("text-only churn #%d unexpectedly produced diff: %+v", i, d)
		}
		prevRep = nextRep
	}

	if err := store.Append(context.Background(), timeline.TimelineEvent{
		ID: "argo-app-1", ClusterContext: clusterCtx, Timestamp: now.Add(-2 * time.Second), Source: timeline.SourceInformer,
		Kind: "Application", APIVersion: "argoproj.io/v1alpha1", Namespace: "fleet", Name: "demo-argo", EventType: timeline.EventTypeUpdate,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(context.Background(), timeline.TimelineEvent{
		ID: "flux-kust-1", ClusterContext: clusterCtx, Timestamp: now.Add(-1 * time.Second), Source: timeline.SourceInformer,
		Kind: "Kustomization", APIVersion: "kustomize.toolkit.fluxcd.io/v1", Namespace: "fleet", Name: "demo-flux", EventType: timeline.EventTypeUpdate,
	}); err != nil {
		t.Fatal(err)
	}

	allRows, err := store.Query(context.Background(), timeline.QueryOptions{Namespaces: []string{"fleet"}, Limit: 20, IncludeManaged: true})
	if err != nil {
		t.Fatal(err)
	}
	var baseSeq, fluxSeq int64
	for _, ev := range allRows {
		if ev.ID == "base-pod" {
			baseSeq = ev.Seq
		}
		if ev.ID == "flux-kust-1" {
			fluxSeq = ev.Seq
		}
	}

	srv := newProxyAuthServer(t)
	tier2 := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	tier2.SetCanI("list", "", "pods", "fleet", true)
	tier2.SetCanI("list", "argoproj.io", "applications", "fleet", true)
	tier2.SetCanI("list", "kustomize.toolkit.fluxcd.io", "kustomizations", "fleet", true)
	tier2.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", true)
	tier2.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "fleet", false)
	srv.seedUserPerms("tier2-delta", nil, tier2)

	w := serveSveltosGet(srv.Handler(), fmt.Sprintf("/api/changes?namespaces=fleet&limit=2&since_seq=%d", baseSeq), "tier2-delta", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("delta status=%d body=%s", w.Code, w.Body.String())
	}
	if gotMax := w.Header().Get("X-Radar-Timeline-Max-Seq"); gotMax != strconv.FormatInt(fluxSeq, 10) {
		t.Fatalf("X-Radar-Timeline-Max-Seq = %q, want %d", gotMax, fluxSeq)
	}
	var got []timeline.TimelineEvent
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "argo-app-1" || got[1].ID != "flux-kust-1" {
		t.Fatalf("delta events = %+v, want [argo-app-1, flux-kust-1]", got)
	}
}
