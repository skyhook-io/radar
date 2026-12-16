package k8s

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/timeline"

	"k8s.io/client-go/rest"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// writeServerKubeconfig writes a one-context kubeconfig pointing at server.
func writeServerKubeconfig(t *testing.T, dir, filename, ctxName, server string) string {
	t.Helper()
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters[ctxName+"-cluster"] = &clientcmdapi.Cluster{Server: server, InsecureSkipTLSVerify: true}
	cfg.AuthInfos[ctxName+"-user"] = &clientcmdapi.AuthInfo{Token: "fake-token"}
	cfg.Contexts[ctxName] = &clientcmdapi.Context{Cluster: ctxName + "-cluster", AuthInfo: ctxName + "-user"}
	cfg.CurrentContext = ctxName
	path := filepath.Join(dir, filename)
	if err := clientcmd.WriteToFile(*cfg, path); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}
	return path
}

// setupCheckedSwitch registers a "current" and a "target" context, marks the
// session connected to "current", and returns a helper reporting whether
// teardown began (admission retired when connected, or the prior operation was
// cancelled when disconnected).
func setupCheckedSwitch(t *testing.T, targetServer string, connected bool) (targetPath string, tornDown func() bool) {
	t.Helper()
	ResetTestState()
	t.Cleanup(ResetTestState)

	dir := t.TempDir()
	current := writeServerKubeconfig(t, dir, "current.yaml", "current", "https://current.invalid")
	targetPath = writeServerKubeconfig(t, dir, "target.yaml", "target", targetServer)
	registry, configs, mtimes := loadFixture(t, []string{current, targetPath})

	clientMu.Lock()
	prevRegistry, prevConfigs, prevMtimes := contextRegistry, perFileConfigs, perFileMtimes
	prevPaths, prevMode, prevStarted, prevName := kubeconfigPaths, kubeconfigMode, initializationStarted, contextName
	contextRegistry = registry
	perFileConfigs = configs
	perFileMtimes = mtimes
	kubeconfigPaths = []string{current, targetPath}
	kubeconfigMode = "multi-dir"
	initializationStarted = true
	contextName = "current"
	clientMu.Unlock()
	t.Cleanup(func() {
		clientMu.Lock()
		contextRegistry, perFileConfigs, perFileMtimes = prevRegistry, prevConfigs, prevMtimes
		kubeconfigPaths, kubeconfigMode, initializationStarted, contextName = prevPaths, prevMode, prevStarted, prevName
		clientMu.Unlock()
	})

	state := StateDisconnected
	if connected {
		state = StateConnected
	}
	PublishTestConnectionStatus(ConnectionStatus{State: state, Context: "current"})

	if connected {
		admission, err := CaptureServingConnection()
		if err != nil {
			t.Fatalf("capture serving connection: %v", err)
		}
		return targetPath, func() bool {
			select {
			case <-admission.Done():
				return true
			default:
				return false
			}
		}
	}
	operation := OperationContext()
	return targetPath, func() bool { return operation.Err() != nil }
}

func unreachableServer(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()
	return url
}

func TestCheckedSwitchRefusesUnreachableTargetBeforeTeardown(t *testing.T) {
	_, tornDown := setupCheckedSwitch(t, unreachableServer(t), true)

	err := PerformCheckedContextSwitch(context.Background(), "target")
	if !errors.Is(err, ErrContextSwitchPreflight) {
		t.Fatalf("expected ErrContextSwitchPreflight, got %v", err)
	}
	var probeErr *ContextProbeError
	if !errors.As(err, &probeErr) || probeErr.Context != "target" {
		t.Fatalf("expected a ContextProbeError for target, got %v", err)
	}
	if got := ClassifyError(probeErr.Err); got != "network" {
		t.Fatalf("errorType = %q, want network", got)
	}
	if tornDown() {
		t.Fatal("admission retired for a switch whose target was unreachable")
	}
	if got := GetContextName(); got != "current" {
		t.Fatalf("active context = %q, want current", got)
	}
	if got := GetConnectionStatus().State; got != StateConnected {
		t.Fatalf("connection state = %q, want connected", got)
	}
}

func TestCheckedSwitchClassifiesRejectedCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Unauthorized","code":401}`))
	}))
	t.Cleanup(server.Close)
	_, tornDown := setupCheckedSwitch(t, server.URL, true)

	err := PerformCheckedContextSwitch(context.Background(), "target")
	var probeErr *ContextProbeError
	if !errors.As(err, &probeErr) {
		t.Fatalf("expected a ContextProbeError, got %v", err)
	}
	if got := ClassifyError(probeErr.Err); got != "auth-rejected" {
		t.Fatalf("errorType = %q, want auth-rejected", got)
	}
	if tornDown() {
		t.Fatal("admission retired for a switch whose credentials were rejected")
	}
}

// With no working cluster to protect, a switch goes straight to the existing
// path: no extra check, so recovery and retry behave exactly as before.
func TestCheckedSwitchSkipsCheckWhenDisconnected(t *testing.T) {
	_, tornDown := setupCheckedSwitch(t, unreachableServer(t), false)

	err := PerformCheckedContextSwitch(context.Background(), "target")
	if err == nil {
		t.Fatal("expected the switch to an unreachable target to fail")
	}
	if errors.Is(err, ErrContextSwitchPreflight) {
		t.Fatalf("disconnected switch was refused by the pre-teardown check: %v", err)
	}
	if !tornDown() {
		t.Fatal("expected the existing switch path, which tears down before connecting")
	}
}

func TestCheckedSwitchAbandonsWhenTargetSourceChanged(t *testing.T) {
	targetPath, tornDown := setupCheckedSwitch(t, "https://target.invalid", true)
	prepared, err := prepareContext("target")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	// The name now resolves to a different server than the one that was checked.
	writeServerKubeconfig(t, filepath.Dir(targetPath), filepath.Base(targetPath), "target", "https://elsewhere.invalid")

	err = performContextSwitch("target", 0, false, &checkedSwitch{ctx: context.Background(), prepared: prepared})
	if !errors.Is(err, ErrContextSwitchPreflight) {
		t.Fatalf("expected ErrContextSwitchPreflight, got %v", err)
	}
	if tornDown() {
		t.Fatal("admission retired although the checked target changed")
	}
}

func TestCheckedSwitchAbandonsWhenRequestCancelled(t *testing.T) {
	_, tornDown := setupCheckedSwitch(t, "https://target.invalid", true)
	prepared, err := prepareContext("target")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err = performContextSwitch("target", 0, false, &checkedSwitch{ctx: ctx, prepared: prepared})
	if !errors.Is(err, ErrContextSwitchPreflight) {
		t.Fatalf("expected ErrContextSwitchPreflight, got %v", err)
	}
	if tornDown() {
		t.Fatal("admission retired after the person stopped waiting")
	}
}

func TestContextSourceFingerprintFollowsServerAndCredentials(t *testing.T) {
	dir := t.TempDir()
	path := writeServerKubeconfig(t, dir, "k.yaml", "ctx", "https://one.invalid")
	fingerprint := func() string {
		t.Helper()
		rules := &clientcmd.ClientConfigLoadingRules{ExplicitPath: path}
		raw, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: "ctx"}).RawConfig()
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		return contextSourceFingerprint(path, "ctx", raw, raw.Contexts["ctx"])
	}
	first := fingerprint()
	if again := fingerprint(); again != first {
		t.Fatal("fingerprint changed without a kubeconfig change")
	}
	writeServerKubeconfig(t, dir, "k.yaml", "ctx", "https://two.invalid")
	if fingerprint() == first {
		t.Fatal("fingerprint did not change when the server changed")
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove: %v", err)
	}
}

// An auth provider that refreshes a token during the check writes it back to
// the kubeconfig; that must not read as the context changing.
func TestContextSourceFingerprintIgnoresRefreshedCredentials(t *testing.T) {
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters["c"] = &clientcmdapi.Cluster{Server: "https://one.invalid"}
	cfg.AuthInfos["u"] = &clientcmdapi.AuthInfo{
		Token:        "old",
		AuthProvider: &clientcmdapi.AuthProviderConfig{Name: "oidc", Config: map[string]string{"id-token": "old"}},
	}
	cfg.Contexts["ctx"] = &clientcmdapi.Context{Cluster: "c", AuthInfo: "u"}
	before := contextSourceFingerprint("/k", "ctx", *cfg, cfg.Contexts["ctx"])

	cfg.AuthInfos["u"].AuthProvider.Config["id-token"] = "new"
	cfg.AuthInfos["u"].AuthProvider.Config["refresh-token"] = "new"
	if after := contextSourceFingerprint("/k", "ctx", *cfg, cfg.Contexts["ctx"]); after != before {
		t.Fatal("a refreshed token changed the fingerprint")
	}

	cfg.AuthInfos["u"].AuthProvider.Config["idp-issuer-url"] = "https://other.invalid"
	if after := contextSourceFingerprint("/k", "ctx", *cfg, cfg.Contexts["ctx"]); after == before {
		t.Fatal("a different OIDC issuer did not change the fingerprint")
	}
	delete(cfg.AuthInfos["u"].AuthProvider.Config, "idp-issuer-url")

	cfg.AuthInfos["u"].Token = "rotated"
	if after := contextSourceFingerprint("/k", "ctx", *cfg, cfg.Contexts["ctx"]); after == before {
		t.Fatal("a rotated static token did not change the fingerprint")
	}
	cfg.AuthInfos["u"].Token = "old"

	cfg.AuthInfos["u"].AuthProvider.Name = "other"
	if after := contextSourceFingerprint("/k", "ctx", *cfg, cfg.Contexts["ctx"]); after == before {
		t.Fatal("a different auth provider did not change the fingerprint")
	}
}

// versionOnlyServer answers /version like an API server and refuses
// everything else, so subsystem init finds nothing it may read.
func versionOnlyServer(t *testing.T, versionHits *atomic.Int32) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/version" {
			versionHits.Add(1)
			_, _ = w.Write([]byte(`{"major":"1","minor":"30","gitVersion":"v1.30.0"}`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestCheckedSwitchToReachableTargetCompletes(t *testing.T) {
	var versionHits atomic.Int32
	_, tornDown := setupCheckedSwitch(t, versionOnlyServer(t, &versionHits), true)

	done := make(chan error, 1)
	go func() { done <- PerformCheckedContextSwitch(context.Background(), "target") }()
	var err error
	select {
	case err = <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("checked switch to a reachable target did not finish")
	}
	if errors.Is(err, ErrContextSwitchPreflight) {
		t.Fatalf("reachable target was refused: %v", err)
	}
	if !tornDown() {
		t.Fatal("the previous admission did not retire")
	}
	if got := GetContextName(); got != "target" {
		t.Fatalf("active context = %q, want target", got)
	}
	if err != nil {
		t.Fatalf("switch failed after the check passed: %v", err)
	}
	status := GetConnectionStatus()
	if status.State != StateConnected || status.Context != "target" {
		t.Fatalf("connection = %s/%s, want connected/target", status.State, status.Context)
	}
	// The pre-teardown check already proved the target answers; the switch
	// must not probe it a second time.
	if got := versionHits.Load(); got != 1 {
		t.Fatalf("target /version probed %d times, want 1", got)
	}
}

func TestRescopeAdmissionEffect(t *testing.T) {
	var hits atomic.Int32
	setupCheckedSwitch(t, versionOnlyServer(t, &hits), false)
	if err := PerformCheckedContextSwitch(t.Context(), "target"); err != nil {
		t.Fatal(err)
	}
	ForceNamespaceScope = true
	var effects []AdmissionEvent
	RegisterAdmissionEffect(func(event AdmissionEvent) { effects = append(effects, event) })
	previous := ServingConnectionID()
	for range 2 {
		if err := PerformNamespaceRescope("target", "pinned"); err != nil {
			t.Fatal(err)
		}
	}
	if want := (AdmissionEvent{Reason: AdmissionRescope, Context: "target"}); len(effects) != 1 || effects[0] != want {
		t.Fatalf("rescope effects = %+v, want [%+v]", effects, want)
	}
	if id := ServingConnectionID(); id == "" || id == previous || GetNamespaceScopeTarget() != "pinned" {
		t.Fatalf("after rescope ID = %q (previous %q), pin = %q", id, previous, GetNamespaceScopeTarget())
	}
}

func TestCheckedSwitchNamesAStuckCredentialPlugin(t *testing.T) {
	ResetTestState()
	t.Cleanup(ResetTestState)
	prepared := &preparedContext{usesExec: true, config: &rest.Config{Host: "https://target.invalid"}}
	stuck := fmt.Errorf("auth plugin timeout: %w", context.DeadlineExceeded)

	setRuntimeAuthEndpointProbe(func(context.Context, *rest.Config) error { return nil })
	if !credentialPluginStuck(context.Background(), prepared, stuck) {
		t.Fatal("plugin timeout with a reachable endpoint should read as a stuck plugin")
	}
	probeErr := &ContextProbeError{Context: "target", Err: stuck, PluginStuck: true}
	if got := probeErr.Classification(); got != "auth-plugin-stuck" {
		t.Fatalf("classification = %q, want auth-plugin-stuck", got)
	}

	setRuntimeAuthEndpointProbe(func(context.Context, *rest.Config) error { return errors.New("dial tcp: i/o timeout") })
	if credentialPluginStuck(context.Background(), prepared, stuck) {
		t.Fatal("an unreachable endpoint is a network problem, not a stuck plugin")
	}

	setRuntimeAuthEndpointProbe(func(context.Context, *rest.Config) error { return nil })
	if credentialPluginStuck(context.Background(), &preparedContext{usesExec: false, config: prepared.config}, stuck) {
		t.Fatal("a context without an exec plugin can't have a stuck plugin")
	}
	if credentialPluginStuck(context.Background(), prepared, errors.New("cluster unreachable: connection refused")) {
		t.Fatal("only a timeout inside the plugin counts")
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if credentialPluginStuck(cancelled, prepared, stuck) {
		t.Fatal("a request the person abandoned says nothing about the plugin")
	}
}

func TestCAPISwitchDiscardsOnlyBeforeCandidateInstall(t *testing.T) {
	var versionHits atomic.Int32
	apiURL := versionOnlyServer(t, &versionHits)
	_, tornDown := setupCheckedSwitch(t, apiURL, true)
	management := Current()
	path := writeServerKubeconfig(t, t.TempDir(), "workload.yaml", "workload", apiURL)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	merge := func() (string, string) {
		t.Helper()
		name, source, created, err := MergeAndSwitchContext(data, "workload", "workload-binding")
		if err != nil || !created {
			t.Fatalf("merge = %q, %q, created %t, error %v", name, source, created, err)
		}
		t.Cleanup(func() { _ = os.Remove(source) })
		return name, source
	}

	ForceNamespaceScope = true
	name, refusedPath := merge()
	err = PerformContextSwitch(name)
	if !errors.Is(err, ErrContextSwitchPreflight) || tornDown() ||
		Current() != management || management.PortForwards().Closed() || versionHits.Load() != 0 {
		t.Fatalf("refusal changed the management connection: %v", err)
	}
	if !DiscardFailedMergedContext(refusedPath, true) {
		t.Fatal("preflight refusal left the newly registered source")
	}
	if _, err := os.Stat(refusedPath); !os.IsNotExist(err) {
		t.Fatalf("discarded source still exists: %v", err)
	}

	ForceNamespaceScope = false
	name, selectedPath := merge()
	initErr := errors.New("timeline unavailable")
	RegisterTimelineInit(func(*timeline.StoreBinding) error { return initErr })
	t.Cleanup(func() { RegisterTimelineInit(nil) })
	err = PerformContextSwitch(name)
	candidate := Current()
	source, inFileName, found := GetContextSource(name)
	if !errors.Is(err, initErr) || !tornDown() || candidate == management ||
		!candidate.PortForwards().Closed() || candidate.Config().Host != apiURL ||
		candidate.ContextBinding() != "workload-binding" || source != selectedPath || inFileName != "workload" ||
		!found || candidate.ID() != "" || GetConnectionStatus().Context != name {
		t.Fatalf("failed open did not retain a closed CAPI candidate: status=%+v error=%v", GetConnectionStatus(), err)
	}
	if DiscardFailedMergedContext(selectedPath, true) {
		t.Fatal("discard removed the selected source after installation")
	}
	RegisterTimelineInit(nil)
	if err := RetryCurrentConnection(); err != nil {
		t.Fatalf("retry from retained CAPI source: %v", err)
	}
	if current := Current(); current == candidate || current.ContextBinding() != candidate.ContextBinding() ||
		current.Config().Host != apiURL || current.ID() == "" {
		t.Fatal("Retry did not admit a fresh candidate for the selected CAPI source")
	}
	ResetAllSubsystems()
}
