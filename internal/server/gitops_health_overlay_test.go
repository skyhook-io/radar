package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/argocd"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/connections"
	"github.com/skyhook-io/radar/pkg/argoapi"
	gitopsinsights "github.com/skyhook-io/radar/pkg/gitops/insights"
	gitopstree "github.com/skyhook-io/radar/pkg/gitops/tree"
)

func overlayApp(health string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"name": "app", "namespace": "argocd"},
		"status":     map[string]any{"health": map[string]any{"status": health}, "resourceHealthSource": "appTree"},
	}}
}

func overlayTree(mode gitopstree.HealthMode, remote bool) *gitopstree.ResourceTree {
	return &gitopstree.ResourceTree{
		HealthMode:        mode,
		RemoteDestination: remote,
		Nodes: []gitopstree.Node{
			{Role: gitopstree.RoleRoot, Ref: gitopstree.ResourceRef{Group: "argoproj.io", Kind: "Application", Namespace: "argocd", Name: "app"}, Health: "Degraded"},
			{Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "external-secrets.io", Kind: "ClusterSecretStore", Name: "platform"}},
			{Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "prod", Name: "web"}, Health: "Progressing", HealthSource: gitopstree.HealthSourceRadar, TopologyStatus: "degraded"},
			{Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "prod", Name: "api"}, Health: "Healthy", HealthSource: gitopstree.HealthSourceController, TopologyStatus: "healthy"},
			{Role: gitopstree.RoleDeclared, Ref: gitopstree.ResourceRef{Kind: "ConfigMap", Namespace: "prod", Name: "vars"}},
			{Role: gitopstree.RoleGenerated, Ref: gitopstree.ResourceRef{Kind: "Pod", Namespace: "prod", Name: "web-1"}},
		},
	}
}

func fakeProblems(calls *[]string) func(group, kind, namespace, name string) []gitopsinsights.ResourceProblem {
	return func(group, kind, namespace, name string) []gitopsinsights.ResourceProblem {
		*calls = append(*calls, kind+"/"+name)
		switch name {
		case "platform":
			return []gitopsinsights.ResourceProblem{
				{Reason: "Ready: InvalidProviderConfig", Message: "no route to host", Category: "condition_false", Severity: "warning"},
			}
		case "web", "api":
			return []gitopsinsights.ResourceProblem{{Reason: "CrashLoopBackOff", Message: "back-off", Severity: "critical"}}
		}
		return nil
	}
}

func TestOverlayRadarHealth_FillsOnlyEmptyDeclaredNodes(t *testing.T) {
	tree := overlayTree(gitopstree.HealthModeAppTree, false)
	var calls []string
	overlayRadarHealth(tree, overlayApp("Degraded"), fakeProblems(&calls))

	css := tree.Nodes[1]
	if css.Health != "Degraded" || css.HealthSource != gitopstree.HealthSourceRadar || css.HealthReason != "Ready: InvalidProviderConfig" || css.HealthMessage != "no route to host" || css.HealthSeverity != "warning" || css.TopologyStatus != "unhealthy" {
		t.Errorf("ClusterSecretStore should carry the engine's finding as Radar-sourced Degraded, got %+v", css)
	}
	if dep := tree.Nodes[2]; dep.Health != "Degraded" || dep.HealthReason != "CrashLoopBackOff" || dep.HealthSeverity != "critical" || dep.TopologyStatus != "unhealthy" {
		t.Errorf("Radar's topology read (Progressing) must give way to the engine's classified finding, got %+v", dep)
	}
	if api := tree.Nodes[3]; api.Health != "Healthy" || api.HealthSource != gitopstree.HealthSourceController || api.HealthReason != "" {
		t.Errorf("controller-sourced health is final; the engine must not overwrite it, got %+v", api)
	}
	if cm := tree.Nodes[4]; cm.Health != "" || cm.HealthSource != "" {
		t.Errorf("a node the engine has nothing on must stay without health, got %+v", cm)
	}
	for _, c := range calls {
		if c == "Pod/web-1" || c == "Deployment/api" {
			t.Errorf("generated nodes and controller-assessed nodes must not be looked up; saw %q", c)
		}
	}
}

func TestOverlayRadarHealth_SkipsInlineModeRemoteDestinationAndHealthyApp(t *testing.T) {
	cases := []struct {
		name string
		tree *gitopstree.ResourceTree
		app  *unstructured.Unstructured
	}{
		{"inline mode", overlayTree(gitopstree.HealthModeInline, false), overlayApp("Degraded")},
		{"remote destination", overlayTree(gitopstree.HealthModeAppTree, true), overlayApp("Degraded")},
		{"healthy app", overlayTree(gitopstree.HealthModeAppTree, false), overlayApp("Healthy")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			overlayRadarHealth(tc.tree, tc.app, fakeProblems(&calls))
			if len(calls) != 0 {
				t.Errorf("engine must not be consulted, got calls %v", calls)
			}
			if tc.tree.Nodes[1].Health != "" {
				t.Errorf("no health may be overlaid, got %+v", tc.tree.Nodes[1])
			}
		})
	}
}

func apiHealthFetch(h *argoapi.ApplicationHealth, calls *int) func(context.Context, string, string) (*argoapi.ApplicationHealth, error) {
	return func(context.Context, string, string) (*argoapi.ApplicationHealth, error) {
		*calls++
		return h, nil
	}
}

func TestOverlayArgoAPIHealth_AppliesVerdictsAndClearsRadarFill(t *testing.T) {
	tree := overlayTree(gitopstree.HealthModeAppTree, false)
	app := overlayApp("Degraded")
	app.SetUID("app-uid")
	health := &argoapi.ApplicationHealth{UID: "app-uid", ResourceHealthSource: "appTree", Resources: []argoapi.ResourceHealth{
		{Group: "external-secrets.io", Kind: "ClusterSecretStore", Name: "platform", Health: "Degraded", Message: "no route to host"},
		{Kind: "ConfigMap", Namespace: "prod", Name: "vars"}, // Argo has no check
	}}
	var calls int
	if !overlayArgoAPIHealth(context.Background(), tree, app, apiHealthFetch(health, &calls)) {
		t.Fatal("expected the API answer to be applied")
	}
	if !tree.HealthFromAPI {
		t.Error("HealthFromAPI must be set")
	}
	css := tree.Nodes[1]
	if css.Health != "Degraded" || css.HealthSource != gitopstree.HealthSourceControllerAPI || css.HealthMessage != "no route to host" || css.TopologyStatus != "unhealthy" {
		t.Errorf("ClusterSecretStore = %+v, want Argo's Degraded verdict from the API", css)
	}
	if dep := tree.Nodes[2]; dep.Health != "" || dep.HealthSource != "" || dep.TopologyStatus != "unknown" {
		t.Errorf("Radar's topology fill must be cleared when Argo has no verdict for the kind, got %+v", dep)
	}
	if pod := tree.Nodes[5]; pod.Role != gitopstree.RoleGenerated {
		t.Errorf("generated nodes untouched, got %+v", pod)
	}
}

// A nested GitOps object's health read from its own CR stays when Argo has no
// verdict for it; an API verdict still wins.
func TestOverlayArgoAPIHealth_KeepsNestedObjectsOwnHealth(t *testing.T) {
	tree := overlayTree(gitopstree.HealthModeAppTree, false)
	for _, i := range []int{1, 2} {
		tree.Nodes[i].Health, tree.Nodes[i].HealthSource, tree.Nodes[i].OwnStatus = "Suspended", gitopstree.HealthSourceController, true
	}
	app := overlayApp("Degraded")
	app.SetUID("app-uid")
	health := &argoapi.ApplicationHealth{UID: "app-uid", Resources: []argoapi.ResourceHealth{
		{Group: "external-secrets.io", Kind: "ClusterSecretStore", Name: "platform", Health: "Degraded"},
	}}
	var calls int
	if !overlayArgoAPIHealth(context.Background(), tree, app, apiHealthFetch(health, &calls)) {
		t.Fatal("expected the API answer to be applied")
	}
	if n := tree.Nodes[1]; n.Health != "Degraded" || n.HealthSource != gitopstree.HealthSourceControllerAPI {
		t.Errorf("API verdict must win, got %+v", n)
	}
	if n := tree.Nodes[2]; n.Health != "Suspended" || n.HealthSource != gitopstree.HealthSourceController {
		t.Errorf("own health must stay without an API verdict, got %+v", n)
	}
}

// TestOverlayArgoAPIHealth_HealthlessAnswerIsStillArgos: a tree in which
// Argo has no check for anything is an answer — every node is cleared,
// including a value the CR still carried from before, and no Radar read
// runs on top.
func TestOverlayArgoAPIHealth_HealthlessAnswerIsStillArgos(t *testing.T) {
	tree := overlayTree(gitopstree.HealthModeAppTree, false)
	tree.Nodes[1].Health, tree.Nodes[1].HealthSource = "Degraded", gitopstree.HealthSourceController // stale inline value
	app := overlayApp("Degraded")
	app.SetUID("app-uid")
	var calls int
	if !overlayArgoAPIHealth(context.Background(), tree, app, apiHealthFetch(&argoapi.ApplicationHealth{UID: "app-uid", Resources: []argoapi.ResourceHealth{{Kind: "Namespace", Name: "x"}}}, &calls)) {
		t.Fatal("a healthless answer with identity must be applied")
	}
	if !tree.HealthFromAPI {
		t.Error("HealthFromAPI must be set")
	}
	for _, n := range tree.Nodes {
		if n.Role == gitopstree.RoleDeclared && n.Health != "" {
			t.Errorf("declared node must be cleared to Argo's (empty) verdict, got %+v", n)
		}
	}
}

func TestOverlayArgoAPIHealth_Refusals(t *testing.T) {
	answer := &argoapi.ApplicationHealth{UID: "app-uid", Resources: []argoapi.ResourceHealth{{Kind: "ClusterSecretStore", Group: "external-secrets.io", Name: "platform", Health: "Degraded"}}}
	cases := []struct {
		name   string
		tree   *gitopstree.ResourceTree
		uid    string
		health *argoapi.ApplicationHealth
		calls  int
	}{
		{"inline mode never asks", overlayTree(gitopstree.HealthModeInline, false), "app-uid", answer, 0},
		{"remote destination never asks", overlayTree(gitopstree.HealthModeAppTree, true), "app-uid", answer, 0},
		{"no answer", overlayTree(gitopstree.HealthModeAppTree, false), "app-uid", nil, 1},
		{"another install's app", overlayTree(gitopstree.HealthModeAppTree, false), "other-uid", answer, 1},
		{"answer without identity", overlayTree(gitopstree.HealthModeAppTree, false), "app-uid", &argoapi.ApplicationHealth{Resources: answer.Resources}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := overlayApp("Degraded")
			app.SetUID(types.UID(tc.uid))
			var calls int
			if overlayArgoAPIHealth(context.Background(), tc.tree, app, apiHealthFetch(tc.health, &calls)) {
				t.Fatal("must not apply")
			}
			if calls != tc.calls {
				t.Errorf("fetch calls = %d, want %d", calls, tc.calls)
			}
			if tc.tree.HealthFromAPI || tc.tree.Nodes[1].Health != "" {
				t.Errorf("nothing may be applied, got %+v", tc.tree.Nodes[1])
			}
		})
	}
}

func TestOverlayArgoAPIHealth_ReportsWhyTheServerDidNotAnswer(t *testing.T) {
	app := overlayApp("Degraded")
	app.SetUID(types.UID("app-uid"))
	tree := overlayTree(gitopstree.HealthModeAppTree, false)
	failing := func(context.Context, string, string) (*argoapi.ApplicationHealth, error) {
		return nil, errors.New("the token isn't accepted for this application")
	}
	if overlayArgoAPIHealth(context.Background(), tree, app, failing) {
		t.Fatal("a failed fetch must not count as Argo's answer")
	}
	if tree.HealthAPIError != "the token isn't accepted for this application" || tree.HealthFromAPI {
		t.Fatalf("tree = fromAPI %v, error %q; want the failure carried for the notice", tree.HealthFromAPI, tree.HealthAPIError)
	}

	quiet := func(context.Context, string, string) (*argoapi.ApplicationHealth, error) { return nil, nil }
	tree = overlayTree(gitopstree.HealthModeAppTree, false)
	if overlayArgoAPIHealth(context.Background(), tree, app, quiet) || tree.HealthAPIError != "" {
		t.Fatalf("no answer and nothing configured must stay silent, got error %q", tree.HealthAPIError)
	}

	other := &argoapi.ApplicationHealth{UID: "someone-else", Resources: []argoapi.ResourceHealth{{Kind: "Deployment", Name: "web", Health: "Degraded"}}}
	tree = overlayTree(gitopstree.HealthModeAppTree, false)
	var calls int
	if overlayArgoAPIHealth(context.Background(), tree, app, apiHealthFetch(other, &calls)) || tree.HealthAPIError == "" {
		t.Fatalf("an answer about another Application must be refused and explained, got error %q", tree.HealthAPIError)
	}
}

func TestArgoAPIHealthFailure_SpeaksToTheUser(t *testing.T) {
	cases := []struct {
		err      error
		tokenSet bool
		want     string
	}{
		{fmt.Errorf("x: %w", argocd.ErrTokenRequiresURL), true, "an Argo CD token requires an explicit server URL — set the server URL in Settings → Argo CD, or remove the token"},
		{fmt.Errorf("x: %w", argocd.ErrTokenInvalid), true, "the token isn't accepted for this application"},
		{fmt.Errorf("x: %w", argoapi.ErrUnauthorized), false, "it requires a token"},
		{fmt.Errorf("x: %w", argoapi.ErrNotFound), true, "it doesn't know this application"},
		{fmt.Errorf("x: %w", context.DeadlineExceeded), true, "the request timed out"},
		{fmt.Errorf("x (retry throttled): %w", argocd.ErrUnreachable), true, "the server couldn't be reached"},
		{fmt.Errorf("x: %w", argocd.ErrConnecting), true, "the connection is still being set up"},
		{fmt.Errorf("%w: Argo CD at u: %w", argocd.ErrUnreachable, argoapi.ErrNotFound), true, "the server couldn't be reached"},
		{errors.New("something else"), true, "it didn't answer"},
	}
	for _, tc := range cases {
		if got := argoAPIHealthFailure(tc.err, tc.tokenSet); got != tc.want {
			t.Errorf("argoAPIHealthFailure(%v, %v) = %q, want %q", tc.err, tc.tokenSet, got, tc.want)
		}
	}
}

func TestArgoAPIHealth_SavedSettingsFailureNamesSettings(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"saved settings need review", &connections.SettingsError{Kind: config.IntegrationArgoCD, Err: errors.New("cluster connection changed")}, "Review this cluster's saved connection in Settings → Argo CD"},
		{"saved token without URL", &connections.SettingsError{Kind: config.IntegrationArgoCD, Err: argocd.ErrTokenRequiresURL}, "An Argo CD token requires an explicit server URL. Set the URL in Settings → Argo CD or remove the token"},
		{"launch configuration invalid", &connections.SettingsError{Kind: config.IntegrationArgoCD, Launch: true, Err: errors.New("Argo CD environment configuration requires a token")}, "Argo CD configuration for this launch is invalid. Check Radar's logs"},
		{"launch token without URL", &connections.SettingsError{Kind: config.IntegrationArgoCD, Launch: true, Err: argocd.ErrTokenRequiresURL}, "An Argo CD token requires an explicit server URL. Set RADAR_ARGOCD_URL or Helm argocd.url, or remove the token"},
		{"env token without URL", argocd.ErrTokenRequiresURL, "An Argo CD token requires an explicit server URL. Set RADAR_ARGOCD_URL or Helm argocd.url, or remove the token"},
		{"startup configuration error", errors.New("cluster disconnected"), "Argo CD startup configuration is invalid. Ask the operator to check Radar's logs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serverWithTestIntegrations(t, connectionruntime.Settings{ArgoError: tc.err})
			health, err := argoAPIHealth(context.Background(), currentTestIntegrations(), "argocd", "web")
			got := ""
			if err != nil {
				got = err.Error()
			}
			if health != nil || got != tc.want {
				t.Fatalf("health %v, error %q; want error %q", health, got, tc.want)
			}
		})
	}
}

func fetchTestArgoAPIHealth(ctx context.Context, namespace, name string) (*argoapi.ApplicationHealth, error) {
	return argoAPIHealth(ctx, currentTestIntegrations(), namespace, name)
}

// hungArgoServer accepts requests and never answers until the test ends.
func hungArgoServer(t *testing.T) *httptest.Server {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		currentTestIntegrations().ArgoCD.SetConfig("", "", false, true) // stop any probe before the server goes
		close(release)
		srv.Close()
	})
	return srv
}

// While Radar connects to argocd-server the page gets an answer at once:
// the notice says so, and the page is told to ask again.
func TestArgoAPIHealth_SaysItIsStillConnecting(t *testing.T) {
	setupArgoCDTest(t)
	srv := hungArgoServer(t)
	currentTestIntegrations().ArgoCD.SetConfig(srv.URL, "argo-secret", false, true)

	app := overlayApp("Degraded")
	tree := overlayTree(gitopstree.HealthModeAppTree, false)
	start := time.Now()
	if overlayArgoAPIHealth(context.Background(), tree, app, fetchTestArgoAPIHealth) {
		t.Fatal("no answer yet must not count as Argo's answer")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("the page waited %s for the connect", elapsed)
	}
	if !tree.HealthAPIPending || tree.HealthAPIError != "the connection is still being set up" {
		t.Fatalf("tree = pending %v, error %q; want pending with the connecting notice", tree.HealthAPIPending, tree.HealthAPIError)
	}
}

// A connect that failed and is being retried shows the failure as one, with
// the page asking again so it recovers when the retry connects.
func TestOverlayArgoAPIHealth_RetryingShowsTheFailureAndAsksAgain(t *testing.T) {
	app := overlayApp("Degraded")
	tree := overlayTree(gitopstree.HealthModeAppTree, false)
	retrying := func(context.Context, string, string) (*argoapi.ApplicationHealth, error) {
		return nil, &argoHealthPending{notice: "the server couldn't be reached", retrying: true}
	}
	if overlayArgoAPIHealth(context.Background(), tree, app, retrying) {
		t.Fatal("no answer must not count as Argo's answer")
	}
	if !tree.HealthAPIRetrying || tree.HealthAPIPending || tree.HealthAPIError != "the server couldn't be reached" {
		t.Fatalf("tree = retrying %v, pending %v, error %q; want retrying with the failure", tree.HealthAPIRetrying, tree.HealthAPIPending, tree.HealthAPIError)
	}
}

// End to end through the manager: a configured server that refuses
// connections first answers "connecting", then, once that connect failed,
// the failure with the page told to keep asking while Radar retries.
func TestArgoAPIHealth_RetryingAfterAFailedConnect(t *testing.T) {
	setupArgoCDTest(t)
	currentTestIntegrations().ArgoCD.SetConfig("http://127.0.0.1:1", "argo-secret", false, true)
	app := overlayApp("Degraded")

	tree := overlayTree(gitopstree.HealthModeAppTree, false)
	overlayArgoAPIHealth(context.Background(), tree, app, fetchTestArgoAPIHealth)
	if !tree.HealthAPIPending {
		t.Fatalf("first load: pending %v, error %q; want pending", tree.HealthAPIPending, tree.HealthAPIError)
	}
	deadline := time.Now().Add(10 * time.Second)
	for currentTestIntegrations().ArgoCD.LastProbeError() == nil {
		if time.Now().After(deadline) {
			t.Fatal("the background connect never failed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	tree = overlayTree(gitopstree.HealthModeAppTree, false)
	overlayArgoAPIHealth(context.Background(), tree, app, fetchTestArgoAPIHealth)
	if !tree.HealthAPIRetrying || tree.HealthAPIPending || tree.HealthAPIError != "the server couldn't be reached" {
		t.Fatalf("after the failure: retrying %v, pending %v, error %q; want retrying with the failure", tree.HealthAPIRetrying, tree.HealthAPIPending, tree.HealthAPIError)
	}
}

// Nothing configured: the page still asks again while discovery runs, but
// says nothing about a connection the user never set up.
func TestOverlayArgoAPIHealth_PendingWithoutConfigurationIsQuiet(t *testing.T) {
	app := overlayApp("Degraded")
	tree := overlayTree(gitopstree.HealthModeAppTree, false)
	pending := func(context.Context, string, string) (*argoapi.ApplicationHealth, error) {
		return nil, &argoHealthPending{}
	}
	if overlayArgoAPIHealth(context.Background(), tree, app, pending) {
		t.Fatal("no answer yet must not count as Argo's answer")
	}
	if !tree.HealthAPIPending || tree.HealthAPIError != "" {
		t.Fatalf("tree = pending %v, error %q; want pending and no notice", tree.HealthAPIPending, tree.HealthAPIError)
	}
}

// A timed-out read is cached for other viewers. If another app's read clears
// the shared failure meanwhile, a page served that cached timeout must still
// be told to ask again, or it would never fetch the recovered health.
func TestArgoAPIHealth_CachedTimeoutKeepsThePageAsking(t *testing.T) {
	setupArgoCDTest(t)
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Version":"v3.5.2"}`))
	})
	mux.HandleFunc("/api/v1/session/userinfo", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"loggedIn":true,"username":"admin"}`))
	})
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/slow") {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		currentTestIntegrations().ArgoCD.SetConfig("", "", false, true)
		close(release)
		srv.Close()
	})
	connectArgo(t, srv.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := fetchTestArgoAPIHealth(ctx, "argocd", "slow"); err == nil {
		t.Fatal("the slow app's read must fail")
	}
	// Another app's server answer clears the shared failure flag.
	_, _ = fetchTestArgoAPIHealth(context.Background(), "argocd", "fast")
	if currentTestIntegrations().ArgoCD.Retrying() {
		t.Fatal("setup: another app's answer should have cleared the shared failure")
	}

	_, err := fetchTestArgoAPIHealth(context.Background(), "argocd", "slow")
	var pending *argoHealthPending
	if !errors.As(err, &pending) || !pending.retrying {
		t.Fatalf("cached timeout = %v; want the page told to ask again", err)
	}
}
