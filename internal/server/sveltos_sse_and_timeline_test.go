package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func TestSveltosClusterReportMessageOnlyGatedInSSEAndRESTTimeline(t *testing.T) {
	t.Run("SSE drops message-only ClusterReport update for Tier 2 and delivers structural update", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		sarClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
			var sar authorizationv1.SubjectAccessReview
			_ = json.NewDecoder(req.Body).Decode(&sar)
			ra := sar.Spec.ResourceAttributes
			allowed := false
			if ra != nil && ra.Group == sveltos.ConfigGroup {
				switch sar.Spec.User {
				case "tier1":
					allowed = ra.Resource == "clusterreports" && ra.Namespace == "fleet"
				case "tier2":
					allowed = ra.Resource == "clustersummaries" && ra.Namespace == "fleet"
				}
			}
			sar.Status.Allowed = allowed
			raw, _ := json.Marshal(sar)
			return jsonHTTPResponse(http.StatusCreated, string(raw)), nil
		})
		k8s.InstallTestConnection("sveltos-sse-msgonly", nil, sarClient, nil)
		adm := admitTestConnection(t, "sveltos-sse-msgonly")
		t.Cleanup(k8s.RetireServingConnection)

		srv := newProxyAuthServer(t)
		tier1Perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		tier1Perms.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "", false)
		tier1Perms.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "fleet", true)
		srv.seedUserPerms("tier1", nil, tier1Perms)

		tier2Perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		tier2Perms.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "", false)
		tier2Perms.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "fleet", false)
		tier2Perms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "", false)
		tier2Perms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", true)
		srv.seedUserPerms("tier2", nil, tier2Perms)

		b := NewSSEBroadcaster()
		go b.run()
		t.Cleanup(func() { close(b.stopCh) })

		tier1Authz := srv.newSSEClientAuthorizer(context.Background(), &auth.User{Username: "tier1"})
		tier2Authz := srv.newSSEClientAuthorizer(context.Background(), &auth.User{Username: "tier2"})
		ch1 := b.subscribeWithAuthorizer([]string{"fleet"}, "full", nil, tier1Authz, false, false)
		ch2 := b.subscribeWithAuthorizer([]string{"fleet"}, "full", nil, tier2Authz, false, false)
		t.Cleanup(func() {
			b.Unsubscribe(ch1)
			b.Unsubscribe(ch2)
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

		msgDiff := k8s.ComputeDiff("ClusterReport", oldRep, msgOnlyRep)
		if !k8s.SveltosReportDiffIsMessageOnly(msgDiff) {
			t.Fatalf("expected message-only diff, got %+v", msgDiff)
		}
		msgChange := k8s.ResourceChange{
			Kind: "ClusterReport", Group: sveltos.ConfigGroup, Resource: "clusterreports",
			Namespace: "fleet", Name: "secret-tmpl--sveltos--spoke-a", Operation: "update", Diff: msgDiff,
		}
		b.broadcastResourceChangeWithAdmission(SSEEvent{
			Event: "k8s_event", Data: resourceChangeEventData(msgChange, sveltos.ConfigGroup),
		}, "fleet", sveltos.ConfigGroup, "clusterreports", "ClusterReport", adm.ID(), true)

		select {
		case <-ch1:
		case <-time.After(time.Second):
			t.Fatal("Tier 1 exact clusterreports viewer missed message-only ClusterReport SSE frame")
		}
		select {
		case ev := <-ch2:
			t.Fatalf("Tier 2 summary-only viewer received message-only ClusterReport SSE frame: %+v", ev)
		case <-time.After(100 * time.Millisecond):
		}

		// Now broadcast a structural action change (Update -> Delete): BOTH Tier 1 and Tier 2 receive it without diff.
		actionRep := oldRep.DeepCopy()
		_ = unstructured.SetNestedSlice(actionRep.Object, []any{
			map[string]any{"action": "Delete", "message": "old-secret-render", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "cfg"}},
		}, "status", "resourceReports")
		actionDiff := k8s.ComputeDiff("ClusterReport", oldRep, actionRep)
		if k8s.SveltosReportDiffIsMessageOnly(actionDiff) {
			t.Fatalf("expected structural diff for action change, got %+v", actionDiff)
		}
		actionChange := k8s.ResourceChange{
			Kind: "ClusterReport", Group: sveltos.ConfigGroup, Resource: "clusterreports",
			Namespace: "fleet", Name: "secret-tmpl--sveltos--spoke-a", Operation: "update", Diff: actionDiff,
		}
		b.broadcastResourceChangeWithAdmission(SSEEvent{
			Event: "k8s_event", Data: resourceChangeEventData(actionChange, sveltos.ConfigGroup),
		}, "fleet", sveltos.ConfigGroup, "clusterreports", "ClusterReport", adm.ID(), false)

		for label, ch := range map[string]chan SSEEvent{"tier1": ch1, "tier2": ch2} {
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
	})

	t.Run("REST timeline does not advance X-Radar-Timeline-Max-Seq for dropped message-only ClusterReport updates", func(t *testing.T) {
		addPackageNamespaces(t, "fleet")
		seedSyncedCNPGWorkspace(t, sveltosEvidenceAPIResources())
		timeline.ResetStore()
		if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 200}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { timeline.ResetStore() })

		store := timeline.GetStore()
		now := time.Now().UTC()
		clusterCtx := k8s.TimelineClusterContext(k8s.Current().ContextName())
		if err := store.Append(context.Background(), timeline.TimelineEvent{
			ID: "prof-1", ClusterContext: clusterCtx, Timestamp: now.Add(-10 * time.Second), Source: timeline.SourceInformer,
			EventType: timeline.EventTypeAdd, Kind: "Profile", APIVersion: sveltos.ConfigGroup + "/v1beta1", Namespace: "fleet", Name: "other-prof",
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.Append(context.Background(), timeline.TimelineEvent{
			ID: "cr-msg-only", ClusterContext: clusterCtx, Timestamp: now.Add(-5 * time.Second), Source: timeline.SourceInformer,
			EventType: timeline.EventTypeUpdate, Kind: "ClusterReport", APIVersion: sveltos.ConfigGroup + "/v1beta1",
			Namespace: "fleet", Name: "secret-tmpl--sveltos--spoke-a",
			Diff: &timeline.DiffInfo{
				Fields:  []timeline.FieldChange{{Path: "status.resourceReports[ConfigMap/apps/cfg].message", OldValue: "[redacted]", NewValue: "[redacted]"}},
				Summary: "ConfigMap/apps/cfg details changed",
			},
		}); err != nil {
			t.Fatal(err)
		}

		allEvents, err := store.Query(context.Background(), timeline.QueryOptions{Limit: 10})
		if err != nil || len(allEvents) != 2 {
			t.Fatalf("seed query = %d (%v)", len(allEvents), err)
		}
		var podSeq, reportSeq int64
		for _, e := range allEvents {
			if e.ID == "prof-1" {
				podSeq = e.Seq
			}
			if e.ID == "cr-msg-only" {
				reportSeq = e.Seq
			}
		}
		if podSeq == 0 || reportSeq <= podSeq {
			t.Fatalf("unexpected seqs prof=%d report=%d", podSeq, reportSeq)
		}

		srv := newProxyAuthServer(t)
		tier2Perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		tier2Perms.SetCanI("list", sveltos.ConfigGroup, "profiles", "", false)
		tier2Perms.SetCanI("list", sveltos.ConfigGroup, "profiles", "fleet", true)
		tier2Perms.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "", false)
		tier2Perms.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "fleet", false)
		tier2Perms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "", false)
		tier2Perms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", true)
		srv.seedUserPerms("tier2-timeline", nil, tier2Perms)

		tier1Perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		tier1Perms.SetCanI("list", sveltos.ConfigGroup, "profiles", "", false)
		tier1Perms.SetCanI("list", sveltos.ConfigGroup, "profiles", "fleet", true)
		tier1Perms.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "", false)
		tier1Perms.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "fleet", true)
		srv.seedUserPerms("tier1-timeline", nil, tier1Perms)

		// Tier 2 full query must stop Max-Seq at podSeq (NOT reportSeq).
		wTier2 := serveSveltosGet(srv.Handler(), "/api/changes?namespaces=fleet", "tier2-timeline", "", "same-origin")
		if wTier2.Code != http.StatusOK {
			t.Fatalf("tier2 changes status = %d %s", wTier2.Code, wTier2.Body.String())
		}
		if gotSeq := wTier2.Header().Get("X-Radar-Timeline-Max-Seq"); gotSeq != strconv.FormatInt(podSeq, 10) {
			t.Fatalf("tier2 full X-Radar-Timeline-Max-Seq = %q, want %d (must not advance to dropped message-only report seq %d)", gotSeq, podSeq, reportSeq)
		}

		// Tier 2 delta query since_seq=podSeq must return empty body and NOT emit Max-Seq.
		wTier2Delta := serveSveltosGet(srv.Handler(), "/api/changes?namespaces=fleet&since_seq="+strconv.FormatInt(podSeq, 10), "tier2-timeline", "", "same-origin")
		if wTier2Delta.Code != http.StatusOK {
			t.Fatalf("tier2 delta status = %d %s", wTier2Delta.Code, wTier2Delta.Body.String())
		}
		if gotSeq := wTier2Delta.Header().Get("X-Radar-Timeline-Max-Seq"); gotSeq != "" {
			t.Fatalf("tier2 delta X-Radar-Timeline-Max-Seq = %q, want empty (must not advance for dropped message-only report)", gotSeq)
		}

		// Tier 1 delta query since_seq=podSeq sees the event and advances Max-Seq to reportSeq.
		wTier1Delta := serveSveltosGet(srv.Handler(), "/api/changes?namespaces=fleet&since_seq="+strconv.FormatInt(podSeq, 10), "tier1-timeline", "", "same-origin")
		if wTier1Delta.Code != http.StatusOK {
			t.Fatalf("tier1 delta status = %d %s", wTier1Delta.Code, wTier1Delta.Body.String())
		}
		if gotSeq := wTier1Delta.Header().Get("X-Radar-Timeline-Max-Seq"); gotSeq != strconv.FormatInt(reportSeq, 10) {
			t.Fatalf("tier1 delta X-Radar-Timeline-Max-Seq = %q, want %d", gotSeq, reportSeq)
		}
	})
}

func TestSveltosSSEMemoCapsTTLBySourcePermissionExpiry(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	var sarAllowed atomic.Bool
	sarAllowed.Store(false)
	var sarCalls atomic.Int32
	sarClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		sarCalls.Add(1)
		var sar authorizationv1.SubjectAccessReview
		_ = json.NewDecoder(req.Body).Decode(&sar)
		sar.Status.Allowed = sarAllowed.Load()
		raw, _ := json.Marshal(sar)
		return jsonHTTPResponse(http.StatusCreated, string(raw)), nil
	})
	k8s.InstallTestConnection("sveltos-sse-expiry", nil, sarClient, nil)
	_ = admitTestConnection(t, "sveltos-sse-expiry")
	t.Cleanup(k8s.RetireServingConnection)

	srv := newProxyAuthServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	perms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", true)
	srv.seedUserPerms("expiring-viewer", nil, perms)
	if cached := srv.permCache.Get("expiring-viewer", nil); cached != nil {
		cached.ExpiresAt = time.Now().Add(80 * time.Millisecond)
	}

	authz := srv.newSSEClientAuthorizer(context.Background(), &auth.User{Username: "expiring-viewer"})
	if allowed, hit := authz.AuthorizeReportCached("fleet", false); !hit || !allowed {
		t.Fatalf("before expiry: cached=(%v, %v), want (true, true)", allowed, hit)
	}
	if sarCalls.Load() != 0 {
		t.Fatalf("cached lookup issued %d SARs, want 0", sarCalls.Load())
	}

	// Wait past the 80ms source permission-cache deadline (far shorter than sseChangeAuthTTL=2m).
	time.Sleep(110 * time.Millisecond)

	// Cached lookup must now miss (SSE memo respected source ExpiresAt) and live re-check sees revoked grant.
	if _, hit := authz.AuthorizeReportCached("fleet", false); hit {
		t.Fatal("SSE memo outlived source permission-cache ExpiresAt")
	}
	if authz.AuthorizeReport("fleet", false) {
		t.Fatal("revoked grant stayed allowed after source permission-cache expiry")
	}
	if sarCalls.Load() == 0 {
		t.Fatal("expected live SAR re-check after source expiry")
	}
}

func TestSveltosSSESaturationWarmFastPathReconnectAndMixedGitOpsBroadcast(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.InstallTestConnection("sveltos-sse-sat-a", nil, nil, nil)
	admA := admitTestConnection(t, "sveltos-sse-sat-a")
	t.Cleanup(k8s.RetireServingConnection)

	b := NewSSEBroadcaster()
	go b.run()
	t.Cleanup(func() { close(b.stopCh) })

	// Saturate all 32 coldReportSem slots with blocked cold report authorizations across 32 distinct namespaces.
	blockCold := make(chan struct{})
	var enteredCold atomic.Int32
	var coldDone sync.WaitGroup
	coldDone.Add(maxColdReportAuthWorkers)

	coldAuthz := sseClientAuthorizer{
		IdentityKey: "cold-flood-user",
		Authorize:   func(_, _, _, _ string) bool { return false },
		AuthorizeReportCached: func(string, bool) (bool, bool) {
			return false, false // cold miss
		},
		AuthorizeReport: func(ns string, _ bool) bool {
			if !strings.HasPrefix(ns, "cold-ns-") {
				return false
			}
			enteredCold.Add(1)
			defer coldDone.Done()
			<-blockCold
			return false
		},
	}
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

	coldCh := b.subscribeWithAuthorizer(nil, "full", nil, coldAuthz, false, false)
	waitForSSEClient(coldCh)

	// Warm viewer with cached allow for ClusterReports in "fleet" and Argo/Flux kinds.
	warmAuthz := sseClientAuthorizer{
		IdentityKey: "warm-viewer",
		Authorize:   func(_, _, _, _ string) bool { return true },
		AuthorizeReportCached: func(ns string, exactOnly bool) (bool, bool) {
			return ns == "fleet" && !exactOnly, true
		},
		AuthorizeReport: func(string, bool) bool {
			t.Error("warm viewer must not invoke cold AuthorizeReport path")
			return true
		},
	}
	warmCh := b.subscribeWithAuthorizer([]string{"fleet", "argocd", "flux-system"}, "full", nil, warmAuthz, false, false)
	waitForSSEClient(warmCh)
	t.Cleanup(func() {
		b.Unsubscribe(warmCh)
	})

	// Readable cold viewer whose ClusterReport authorization misses cache while
	// all 32 slots are wedged by unrelated denied checks.
	readableColdAuthz := sseClientAuthorizer{
		IdentityKey:           "readable-cold-viewer",
		Authorize:             func(_, _, _, _ string) bool { return true },
		AuthorizeReportCached: func(string, bool) (bool, bool) { return false, false },
		AuthorizeReport:       func(ns string, exactOnly bool) bool { return ns == "fleet" && !exactOnly },
	}
	readableColdCh := b.subscribeWithAuthorizer([]string{"fleet"}, "full", nil, readableColdAuthz, false, false)
	waitForSSEClient(readableColdCh)
	t.Cleanup(func() {
		b.Unsubscribe(readableColdCh)
	})

	for i := range maxColdReportAuthWorkers {
		ns := "cold-ns-" + strconv.Itoa(i)
		b.broadcastResourceChangeWithAdmission(SSEEvent{
			Event: "k8s_event",
			Data:  map[string]any{"kind": "ClusterReport", "namespace": ns, "name": "r"},
		}, ns, sveltos.ConfigGroup, "clusterreports", "ClusterReport", admA.ID(), false)
	}
	deadline := time.Now().Add(2 * time.Second)
	for enteredCold.Load() < maxColdReportAuthWorkers && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if enteredCold.Load() < maxColdReportAuthWorkers {
		t.Fatalf("only %d/%d cold workers entered", enteredCold.Load(), maxColdReportAuthWorkers)
	}

	// While all 32 cold slots are wedged:
	// 1) Warm viewer still receives ClusterReport structural update immediately inline.
	b.broadcastResourceChangeWithAdmission(SSEEvent{
		Event: "k8s_event",
		Data:  map[string]any{"kind": "ClusterReport", "group": sveltos.ConfigGroup, "namespace": "fleet", "name": "app--sveltos--spoke-a"},
	}, "fleet", sveltos.ConfigGroup, "clusterreports", "ClusterReport", admA.ID(), false)
	select {
	case ev := <-warmCh:
		if ev.Event != "k8s_event" {
			t.Fatalf("warm viewer got %+v", ev)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("saturated cold report pool dropped warm cached ClusterReport delivery")
	}

	// 2) Real Argo CD Application and Flux Kustomization broadcast frames deliver alongside Sveltos.
	for _, tc := range []struct{ group, resource, kind, ns, name string }{
		{"argoproj.io", "applications", "Application", "argocd", "demo-argo"},
		{"kustomize.toolkit.fluxcd.io", "kustomizations", "Kustomization", "flux-system", "demo-flux"},
	} {
		change := k8s.ResourceChange{
			Kind: tc.kind, Group: tc.group, Resource: tc.resource, Namespace: tc.ns, Name: tc.name, Operation: "add",
		}
		if !streamsChangeFrame(change) {
			t.Fatalf("streamsChangeFrame(%s) = false", tc.kind)
		}
		b.broadcastResourceChangeWithAdmission(SSEEvent{
			Event: "k8s_event", Data: resourceChangeEventData(change, tc.group),
		}, tc.ns, tc.group, tc.resource, tc.kind, admA.ID(), false)
		select {
		case ev := <-warmCh:
			raw, _ := ev.Data.(json.RawMessage)
			var payload map[string]any
			_ = json.Unmarshal(raw, &payload)
			if payload["kind"] != tc.kind || payload["name"] != tc.name {
				t.Fatalf("got %s, want %s/%s", raw, tc.kind, tc.name)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatalf("mixed GitOps broadcast missed %s frame under report saturation", tc.kind)
		}
	}

	// Unblock saturated cold workers and unsubscribe cold flood client before testing reconnect guard.
	b.Unsubscribe(coldCh)
	close(blockCold)
	coldDone.Wait()

	// The cold readable viewer's structural ClusterReport frame queued under
	// saturation must be delivered once a worker slot frees (not permanently dropped).
	select {
	case ev := <-readableColdCh:
		if ev.Event != "k8s_event" {
			t.Fatalf("readable cold viewer got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("readable cold viewer lost ClusterReport update queued during saturation")
	}

	drainDeadline := time.Now().Add(2 * time.Second)
	for len(b.coldReportSem) > 0 && time.Now().Before(drainDeadline) {
		time.Sleep(time.Millisecond)
	}

	// Reconnect guard: an in-flight cold report delivery from admission A must be dropped if admission switches to B.
	blockReconnect := make(chan struct{})
	enteredReconnect := make(chan struct{})
	reconnectCh := b.subscribeWithAuthorizer([]string{"fleet"}, "full", nil, sseClientAuthorizer{
		IdentityKey:           "reconnect-viewer",
		Authorize:             func(_, _, _, _ string) bool { return true },
		AuthorizeReportCached: func(string, bool) (bool, bool) { return false, false },
		AuthorizeReport: func(string, bool) bool {
			close(enteredReconnect)
			<-blockReconnect
			return true
		},
	}, false, false)
	waitForSSEClient(reconnectCh)
	t.Cleanup(func() { b.Unsubscribe(reconnectCh) })

	b.broadcastResourceChangeWithAdmission(SSEEvent{
		Event: "k8s_event",
		Data:  map[string]any{"kind": "ClusterReport", "namespace": "fleet", "name": "stale-admission-report"},
	}, "fleet", sveltos.ConfigGroup, "clusterreports", "ClusterReport", admA.ID(), false)

	<-enteredReconnect
	k8s.RetireServingConnection()
	k8s.InstallTestConnection("sveltos-sse-sat-b", nil, nil, nil)
	_ = admitTestConnection(t, "sveltos-sse-sat-b")
	close(blockReconnect)

	select {
	case ev := <-reconnectCh:
		t.Fatalf("stale admission A report frame delivered after switch to admission B: %+v", ev)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestSveltosDeltaTimelineSkipsWithheldReportBurstToDeliverArgoAndFlux(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	seedSyncedCNPGWorkspace(t, append(sveltosEvidenceAPIResources(),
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

	// Baseline visible event.
	if err := store.Append(context.Background(), timeline.TimelineEvent{
		ID: "base-pod", ClusterContext: clusterCtx, Timestamp: now.Add(-10 * time.Second), Source: timeline.SourceInformer,
		Kind: "Pod", APIVersion: "v1", Namespace: "fleet", Name: "web-0", EventType: timeline.EventTypeAdd,
	}); err != nil {
		t.Fatal(err)
	}
	// A full page (4 > limit=2) of withheld message-only ClusterReport updates.
	for i := 0; i < 4; i++ {
		if err := store.Append(context.Background(), timeline.TimelineEvent{
			ID: fmt.Sprintf("rep-msg-%d", i), ClusterContext: clusterCtx, Timestamp: now.Add(-time.Duration(8-i) * time.Second),
			Source: timeline.SourceInformer, Kind: "ClusterReport", APIVersion: sveltos.ConfigGroup + "/v1beta1",
			Namespace: "fleet", Name: "app--sveltos--spoke-a", EventType: timeline.EventTypeUpdate,
			Diff: &timeline.DiffInfo{
				Summary: "ConfigMap apps/cfg details changed",
				Fields:  []timeline.FieldChange{{Path: "status.resourceReports[ConfigMap apps/cfg].message", OldValue: "(hidden)", NewValue: "(hidden)"}},
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Visible Argo CD Application and Flux Kustomization updates after the withheld burst.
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
	if baseSeq == 0 || fluxSeq <= baseSeq {
		t.Fatalf("unexpected seqs base=%d flux=%d", baseSeq, fluxSeq)
	}

	srv := newProxyAuthServer(t)
	tier2 := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	tier2.SetCanI("list", "", "pods", "fleet", true)
	tier2.SetCanI("list", "argoproj.io", "applications", "fleet", true)
	tier2.SetCanI("list", "kustomize.toolkit.fluxcd.io", "kustomizations", "fleet", true)
	tier2.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "", false)
	tier2.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", true)
	tier2.SetCanI("list", sveltos.ConfigGroup, "clusterreports", "", false)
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
