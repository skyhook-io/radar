package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	code := codeChangeRow("code-row", string(dep.UID), "app", now, k8s.RunningCodeSide{Digest: "ghcr.io/acme/api@sha256:" + strings.Repeat("b", 64)})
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
