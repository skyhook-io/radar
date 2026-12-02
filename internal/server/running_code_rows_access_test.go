package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

// RunningCodeChanged rows hold what Pods run, so every surface that serves
// timeline rows keeps them from a caller who can read the workload but not get
// its Pods, as /source does.
func TestRunningCodeRowsRequireGetPods(t *testing.T) {
	dep, rs, pod := makeTestDeploymentAndPod("prod", "api", "ghcr.io/acme/api:v1", "ghcr.io/acme/api@sha256:"+strings.Repeat("a", 64), "")
	initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod), nil)
	store := useMemoryTimeline(t)
	now := time.Now().Add(-time.Minute)
	code := codeChangeRow("code-row", string(dep.UID), "app", now, k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: "ghcr.io/acme/api@sha256:" + strings.Repeat("b", 64)}})
	code.Diff.Summary = "app: running-code-marker"
	plain := timeline.TimelineEvent{
		ID: "plain-row", Timestamp: now.Add(-time.Second), Source: timeline.SourceInformer, ClusterContext: k8s.ActiveClusterContext(),
		Kind: "Deployment", APIVersion: "apps/v1", Namespace: "prod", Name: "api", UID: string(dep.UID), EventType: timeline.EventTypeUpdate,
		Diff: &timeline.DiffInfo{Summary: "replicas plain-marker", Fields: []timeline.FieldChange{{Path: "spec.replicas", OldValue: 1, NewValue: 2}}},
	}
	for _, e := range []timeline.TimelineEvent{plain, code} {
		if err := store.Append(context.Background(), e); err != nil {
			t.Fatalf("append: %v", err)
		}
	}

	env := newAuthTestServer(t)
	for user, pods := range map[string]bool{"deploy-only": false, "pod-reader": true} {
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"prod"}}
		for _, verb := range []string{"get", "list"} {
			perms.SetCanI(verb, "apps", "deployments", "prod", true)
			perms.SetCanI(verb, "apps", "replicasets", "prod", true)
			perms.SetCanI(verb, "", "events", "prod", true)
			perms.SetCanI(verb, "", "pods", "prod", pods)
		}
		env.srv.seedUserPerms(user, nil, perms)
	}

	paths := map[string]string{
		"changes":               "/api/changes?namespaces=prod&include_managed=true",
		"timeline events":       fmt.Sprintf("/api/timeline/events?namespaces=prod&includeManaged=true&from=%d&to=%d", now.Add(-time.Hour).UnixMilli(), time.Now().Add(time.Minute).UnixMilli()),
		"timeline events delta": fmt.Sprintf("/api/timeline/events?namespaces=prod&since=%d:0", timeline.ObservationStart().UnixNano()),
		"workload history":      "/api/workloads/deployments/prod/api/history",
		"dashboard":             "/api/dashboard?namespaces=prod",
		"issues":                "/api/issues?namespaces=prod",
		"debug events diagnose": "/api/debug/events/diagnose?kind=Deployment&namespace=prod&name=api",
	}
	for name, path := range paths {
		t.Run(name, func(t *testing.T) {
			read := func(user string) string {
				resp := env.authGet(t, path, user, "")
				body := readBody(t, resp)
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("%s: status %d: %s", user, resp.StatusCode, body)
				}
				return body
			}
			withPods := read("pod-reader")
			if !strings.Contains(withPods, "running-code-marker") {
				t.Fatalf("pod-reader: running-code row missing: %s", withPods)
			}
			without := read("deploy-only")
			if strings.Contains(without, "running-code-marker") || strings.Contains(without, "code-row") {
				t.Fatalf("deploy-only: running-code row served: %s", without)
			}
			if name != "dashboard" && !strings.Contains(without, "plain-marker") {
				t.Fatalf("deploy-only: the workload's own change is missing: %s", without)
			}
		})
	}

	t.Run("issue correlation", func(t *testing.T) {
		for username, wantPods := range map[string]bool{"deploy-only": false, "pod-reader": true} {
			req := httptest.NewRequest(http.MethodGet, "/api/issues/resource/deployments/prod/api", nil)
			req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: username}))
			if got := env.srv.correlationAccess(req, nil).Viewer.CanReadPods("prod"); got != wantPods {
				t.Fatalf("%s: correlationAccess Viewer.CanReadPods = %v, want %v", username, got, wantPods)
			}
			related := []issues.Issue{{
				ID:        "iss-1",
				Kind:      "Deployment",
				Group:     "apps",
				Namespace: "prod",
				Name:      "api",
				Severity:  issuesapi.SeverityCritical,
				FirstSeen: now.Add(5 * time.Second),
			}}
			status, _, err := env.srv.correlateResourceIssue(req, related, "iss-1", nil)
			if err != nil || status != "" {
				t.Fatalf("%s: correlateResourceIssue status=%q err=%v", username, status, err)
			}
			if !wantPods {
				for _, c := range related[0].CorrelatedChanges {
					if strings.Contains(c.Summary, "running-code-marker") || c.EventID == "code-row" {
						t.Fatalf("%s: running-code change leaked into correlation: %+v", username, c)
					}
				}
			}
		}
	})
}

func TestDebugEventsDiagnose_RunningCodeRequiresGetPods(t *testing.T) {
	dep, rs, pod := makeTestDeploymentAndPod("prod", "api", "ghcr.io/acme/api:v1", "ghcr.io/acme/api@sha256:"+strings.Repeat("a", 64), "")
	initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod), nil)
	store := useMemoryTimeline(t)
	now := time.Now().Add(-time.Minute)
	code := codeChangeRow("code-only", string(dep.UID), "app", now, k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: "ghcr.io/acme/api@sha256:" + strings.Repeat("b", 64)}})
	code.Owner = &timeline.OwnerInfo{Kind: "Application", Name: "my-app"}
	code.Diff.Summary = "app: secret-commit-digest"
	if err := store.Append(context.Background(), code); err != nil {
		t.Fatalf("append: %v", err)
	}

	env := newAuthTestServer(t)
	for user, pods := range map[string]bool{"deploy-only": false, "pod-reader": true} {
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"prod"}}
		for _, verb := range []string{"get", "list"} {
			perms.SetCanI(verb, "apps", "deployments", "prod", true)
			perms.SetCanI(verb, "apps", "replicasets", "prod", true)
			perms.SetCanI(verb, "", "pods", "prod", pods)
		}
		env.srv.seedUserPerms(user, nil, perms)
	}

	path := "/api/debug/events/diagnose?kind=Deployment&namespace=prod&name=api"
	decode := func(t *testing.T, body string) timeline.DiagnoseResponse {
		t.Helper()
		var out timeline.DiagnoseResponse
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatalf("unmarshal diagnose response: %v\nbody: %s", err, body)
		}
		return out
	}

	// Pod-denied user sees neither the RunningCodeChanged row nor recommendations derived from it.
	resp := env.authGet(t, path, "deploy-only", "")
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("deploy-only status %d: %s", resp.StatusCode, body)
	}
	denied := decode(t, body)
	if len(denied.TimelineEvents) != 0 {
		t.Fatalf("deploy-only received RunningCodeChanged rows: %+v", denied.TimelineEvents)
	}
	for _, rec := range denied.Recommendations {
		if strings.Contains(rec, "managed resource") {
			t.Fatalf("deploy-only recommendation leaked filtered RunningCodeChanged row: %v", denied.Recommendations)
		}
	}
	if len(denied.Recommendations) == 0 || !strings.Contains(denied.Recommendations[0], "No events found") {
		t.Fatalf("deploy-only expected empty-timeline recommendation, got %v", denied.Recommendations)
	}

	// Pod-allowed user sees the row and its derived recommendation.
	resp = env.authGet(t, path, "pod-reader", "")
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pod-reader status %d: %s", resp.StatusCode, body)
	}
	allowed := decode(t, body)
	if len(allowed.TimelineEvents) != 1 || allowed.TimelineEvents[0].ID != "code-only" {
		t.Fatalf("pod-reader timeline events = %+v, want [code-only]", allowed.TimelineEvents)
	}

	// Auth off returns the RunningCodeChanged row unchanged.
	noAuthSrv := &Server{}
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	noAuthSrv.handleDebugEventsDiagnose(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("auth-off status %d: %s", rec.Code, rec.Body.String())
	}
	open := decode(t, rec.Body.String())
	if len(open.TimelineEvents) != 1 || open.TimelineEvents[0].ID != "code-only" {
		t.Fatalf("auth-off timeline events = %+v, want [code-only]", open.TimelineEvents)
	}
}

func TestRebuiltRunningCodeRowsRequireGetReplicaSets(t *testing.T) {
	dep, rs, pod := makeTestDeploymentAndPod("prod", "api", "ghcr.io/acme/api:v2", "ghcr.io/acme/api@sha256:"+strings.Repeat("b", 64), "")
	initWorkloadSourceCaches(t, append(testNamespaces("prod"), dep, rs, pod), nil)
	store := useMemoryTimeline(t)
	now := time.Now().Add(-time.Minute)

	live := codeChangeRow("live-code-row", string(dep.UID), "app", now, k8s.RunningCodeNewSide{RunningCodeSide: k8s.RunningCodeSide{Digest: "ghcr.io/acme/api@sha256:" + strings.Repeat("b", 64)}})
	live.Diff.Summary = "app: live-code-marker"

	rebuilt := codeChangeRow("rebuilt-code-row", string(dep.UID), "app", now.Add(-10*time.Second), k8s.RunningCodeNewSide{
		RunningCodeSide: k8s.RunningCodeSide{Image: "ghcr.io/acme/api:v2"},
		Reconstructed:   true,
	})
	rebuilt.Source = timeline.SourceHistorical
	rebuilt.Message = "app: rebuilt-code-marker (from ReplicaSet history)"
	rebuilt.Diff.Summary = rebuilt.Message

	for _, e := range []timeline.TimelineEvent{rebuilt, live} {
		if err := store.Append(context.Background(), e); err != nil {
			t.Fatalf("append %s: %v", e.ID, err)
		}
	}

	env := newAuthTestServer(t)
	for user, canRS := range map[string]bool{"no-rs": false, "with-rs": true} {
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"prod"}}
		for _, verb := range []string{"get", "list"} {
			perms.SetCanI(verb, "apps", "deployments", "prod", true)
			perms.SetCanI(verb, "", "pods", "prod", true)
			perms.SetCanI(verb, "", "events", "prod", true)
			perms.SetCanI(verb, "apps", "replicasets", "prod", canRS)
		}
		env.srv.seedUserPerms(user, nil, perms)
	}

	paths := map[string]string{
		"changes":               "/api/changes?namespaces=prod&include_managed=true",
		"timeline events":       fmt.Sprintf("/api/timeline/events?namespaces=prod&includeManaged=true&from=%d&to=%d", now.Add(-time.Hour).UnixMilli(), time.Now().Add(time.Minute).UnixMilli()),
		"timeline events delta": fmt.Sprintf("/api/timeline/events?namespaces=prod&since=%d:0", timeline.ObservationStart().UnixNano()),
		"workload history":      "/api/workloads/deployments/prod/api/history",
		"dashboard":             "/api/dashboard?namespaces=prod",
		"issues":                "/api/issues?namespaces=prod",
		"debug events diagnose": "/api/debug/events/diagnose?kind=Deployment&namespace=prod&name=api",
	}
	for name, path := range paths {
		t.Run(name, func(t *testing.T) {
			read := func(user string) string {
				resp := env.authGet(t, path, user, "")
				body := readBody(t, resp)
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("%s: status %d: %s", user, resp.StatusCode, body)
				}
				return body
			}
			withRS := read("with-rs")
			if name == "issues" {
				if strings.Contains(withRS, "rebuilt-code-marker") || strings.Contains(withRS, "rebuilt-code-row") {
					t.Fatalf("with-rs: rebuilt row must be excluded from issues recent_changes: %s", withRS)
				}
			} else if !strings.Contains(withRS, "rebuilt-code-marker") {
				t.Fatalf("with-rs: rebuilt row missing: %s", withRS)
			}
			if !strings.Contains(withRS, "live-code-marker") {
				t.Fatalf("with-rs: live row missing: %s", withRS)
			}
			withoutRS := read("no-rs")
			if strings.Contains(withoutRS, "rebuilt-code-marker") || strings.Contains(withoutRS, "rebuilt-code-row") {
				t.Fatalf("no-rs: rebuilt row served without get replicasets: %s", withoutRS)
			}
			if !strings.Contains(withoutRS, "live-code-marker") {
				t.Fatalf("no-rs: live running-code row unexpectedly dropped: %s", withoutRS)
			}
		})
	}
}

func TestDropUnreadableRunningCode_ClusterWideShortCircuitAndNamespaced(t *testing.T) {
	now := time.Now().Add(-time.Minute)
	makeLive := func(id, ns string) timeline.TimelineEvent {
		e := codeChangeRow(id, "dep-"+ns, "app", now, k8s.RunningCodeNewSide{
			RunningCodeSide: k8s.RunningCodeSide{Digest: "ghcr.io/acme/api@sha256:" + strings.Repeat("b", 64)},
		})
		e.Namespace = ns
		return e
	}
	makeRebuilt := func(id, ns string) timeline.TimelineEvent {
		e := codeChangeRow(id, "dep-"+ns, "app", now.Add(-time.Second), k8s.RunningCodeNewSide{
			RunningCodeSide: k8s.RunningCodeSide{Image: "ghcr.io/acme/api:v2"},
			Reconstructed:   true,
		})
		e.Namespace = ns
		e.Source = timeline.SourceHistorical
		return e
	}

	events := []timeline.TimelineEvent{
		makeLive("live-a", "ns-a"),
		makeRebuilt("rebuilt-a", "ns-a"),
		makeLive("live-b", "ns-b"),
		makeRebuilt("rebuilt-b", "ns-b"),
		makeLive("live-c", "ns-c"),
		makeRebuilt("rebuilt-c", "ns-c"),
		makeLive("empty-ns", ""),
	}

	t.Run("cluster-wide reader triggers no per-namespace SARs", func(t *testing.T) {
		s, user, reviews := accessReviewServer(t, func(attr authv1.ResourceAttributes) bool {
			return attr.Verb == "get" &&
				((attr.Group == "" && attr.Resource == "pods") || (attr.Group == "apps" && attr.Resource == "replicasets"))
		})
		ctx := auth.ContextWithUser(context.Background(), user)
		in := append([]timeline.TimelineEvent(nil), events...)
		got := s.dropUnreadableRunningCode(ctx, in)
		if len(got) != 6 {
			t.Fatalf("got %d events, want 6 (all non-empty namespaces kept, empty namespace dropped)", len(got))
		}
		for _, attr := range *reviews {
			if attr.Namespace != "" {
				t.Fatalf("unexpected per-namespace SAR for cluster-wide reader: %+v", attr)
			}
		}
		if len(*reviews) != 2 {
			t.Fatalf("SAR count = %d, want 2 cluster-wide checks (pods + replicasets); got %+v", len(*reviews), *reviews)
		}
	})

	t.Run("namespaced reader checks per namespace after cluster-wide denial", func(t *testing.T) {
		s, user, reviews := accessReviewServer(t, func(attr authv1.ResourceAttributes) bool {
			if attr.Verb != "get" {
				return false
			}
			switch {
			case attr.Group == "" && attr.Resource == "pods":
				return attr.Namespace == "ns-a" || attr.Namespace == "ns-b"
			case attr.Group == "apps" && attr.Resource == "replicasets":
				return attr.Namespace == "ns-a"
			default:
				return false
			}
		})
		ctx := auth.ContextWithUser(context.Background(), user)
		in := append([]timeline.TimelineEvent(nil), events...)
		got := s.dropUnreadableRunningCode(ctx, in)
		gotIDs := make([]string, len(got))
		for i, e := range got {
			gotIDs[i] = e.ID
		}
		want := "live-a,rebuilt-a,live-b"
		if strings.Join(gotIDs, ",") != want {
			t.Fatalf("kept IDs = %v, want [%s]", gotIDs, want)
		}
		for _, attr := range *reviews {
			if attr.Group == "apps" && attr.Resource == "replicasets" && attr.Namespace == "ns-c" {
				t.Fatalf("unexpected replicasets SAR for pod-denied namespace ns-c: %+v", attr)
			}
		}
	})
}
