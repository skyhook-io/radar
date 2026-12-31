package k8s

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/transport"

	"github.com/skyhook-io/radar/pkg/k8score"
)

type sharedKubernetesClients struct {
	config      *rest.Config
	dynamicAuth bool
	clientset   *kubernetes.Clientset
	discovery   *discovery.DiscoveryClient
	dynamic     dynamic.Interface
	// The informer cache and its list probes use their own clients: each
	// client-go client carries its own rate limiter, and informer LIST/WATCH
	// bursts must not queue request handlers behind them.
	informerClientset kubernetes.Interface
	informerDynamic   dynamic.Interface
	generation        uint64
}

const (
	runtimeAuthProbeCooldown                = 30 * time.Second
	runtimeAuthInconclusiveProbeCooldown    = 5 * time.Second
	runtimeAuthInconclusiveProbeCooldownMax = 5 * time.Minute
	// Must fit a full TLS handshake + response on high-RTT links: the
	// confirmation probe has already proven the failure within its own 5s
	// budget, and a shorter endpoint budget would let slow-but-healthy
	// networks veto every demotion as "inconclusive" forever.
	runtimeAuthEndpointProbeTimeout = 5 * time.Second

	// Published instead of the raw probe error, which broadcasts to every SSE
	// client and can embed credential material on exec-plugin failure paths.
	runtimeAuthLostMessage     = "Kubernetes credentials for this context are no longer valid; re-authenticate to reconnect"
	runtimeAuthRejectedMessage = "The cluster could not authenticate this request (HTTP 401)"
	// A wedged exec plugin gets its own auth-shaped type so recovery owns it
	// without the UI suggesting that the credentials are known to be invalid.
	runtimeAuthPluginStuckMessage = "The credential plugin for this context stopped responding; Kubernetes requests cannot be authenticated until it recovers"
)

var (
	// Client bundles and typed caches each need a unique ID, even when a
	// rescope reuses the bundle to construct a different cache.
	clusterBuildSequence    atomic.Uint64
	discoveryRequestTimeout = 32 * time.Second

	runtimeAuthChecksMu sync.Mutex
	runtimeAuthChecks   = make(map[uint64]struct{})
	// Cooldown for the single generation that can currently report (older
	// generations are rejected by runtimeAuthCandidateIsCurrent, so one
	// scalar pair suffices where a per-generation map would only accrete
	// garbage).
	runtimeAuthCooldownGeneration uint64
	runtimeAuthProbeNotBefore     time.Time
	runtimeAuthInconclusiveStreak int
	runtimeAuthProbe              = TestClusterConnection
	runtimeAuthEndpointProbe      = defaultRuntimeAuthEndpointProbe
)

func newSharedKubernetesClients(config *rest.Config) (*sharedKubernetesClients, error) {
	generation := clusterBuildSequence.Add(1)
	dynamicAuth := config.ExecProvider != nil || config.AuthProvider != nil
	observedConfig, err := observeRuntimeAuthConfig(config, generation)
	if err != nil {
		return nil, fmt.Errorf("failed to configure Kubernetes auth observer: %w", err)
	}

	clientConfig := rest.CopyConfig(observedConfig)
	if clientConfig.UserAgent == "" {
		clientConfig.UserAgent = rest.DefaultKubernetesUserAgent()
	}
	serverURL, _, err := rest.DefaultServerUrlFor(clientConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to parse Kubernetes server URL: %w", err)
	}
	// Informer LISTs share this transport; without a per-request deadline a
	// LIST that stalls without a TCP reset freezes that kind's cache.
	clientConfig.Wrap(k8score.WrapRequestDeadlines(serverURL.Path))
	clientConfig.Wrap(k8score.WrapSingleAttemptWrite)
	httpClient, err := rest.HTTPClientFor(clientConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create Kubernetes HTTP client: %w", err)
	}

	// Struct copy matters: preserve a separate client struct so discovery's
	// 32s timeout never lands on the shared client used by watches and streams.
	observedClient := *httpClient
	observedDiscoveryClient := observedClient
	if observedDiscoveryClient.Timeout == 0 {
		observedDiscoveryClient.Timeout = discoveryRequestTimeout
	}

	clientset, err := kubernetes.NewForConfigAndClient(clientConfig, &observedClient)
	if err != nil {
		return nil, fmt.Errorf("failed to create k8s clientset: %w", err)
	}
	discoveryClient, err := discovery.NewDiscoveryClientForConfigAndClient(clientConfig, &observedDiscoveryClient)
	if err != nil {
		return nil, fmt.Errorf("failed to create discovery client: %w", err)
	}
	dynamicClient, err := dynamic.NewForConfigAndClient(dynamicWriteConfig(clientConfig), &observedClient)
	if err != nil {
		return nil, fmt.Errorf("failed to create dynamic client: %w", err)
	}

	informerClientset, err := kubernetes.NewForConfigAndClient(clientConfig, &observedClient)
	if err != nil {
		return nil, fmt.Errorf("failed to create informer clientset: %w", err)
	}
	informerDynamic, err := dynamic.NewForConfigAndClient(clientConfig, &observedClient)
	if err != nil {
		return nil, fmt.Errorf("failed to create informer dynamic client: %w", err)
	}

	return &sharedKubernetesClients{
		config:            observedConfig,
		dynamicAuth:       dynamicAuth,
		clientset:         clientset,
		discovery:         discoveryClient,
		dynamic:           dynamicClient,
		informerClientset: informerClientset,
		informerDynamic:   informerDynamic,
		generation:        generation,
	}, nil
}

// observeRuntimeAuthConfig returns a copy of config whose WrapTransport
// installs a generation-aware runtimeAuthRoundTripper outside client-go's
// exec / auth-provider credential round tripper. Every client derived from the
// canonical connection config (shared clients, impersonated per-user clients,
// and Helm's RESTClientGetter) inherits this observer, while user-token configs
// built from rest.AnonymousClientConfig drop it.
func observeRuntimeAuthConfig(config *rest.Config, generation uint64) (*rest.Config, error) {
	observed := rest.CopyConfig(config)
	if observed.ExecProvider == nil && observed.AuthProvider == nil {
		observed.Wrap(func(rt http.RoundTripper) http.RoundTripper {
			return &runtimeAuthRoundTripper{
				next:       rt,
				generation: generation,
			}
		})
		return observed, nil
	}

	// client-go's Config.TransportConfig wraps ExecProvider and AuthProvider
	// AFTER Config.WrapTransport, which would place a plain observed.Wrap(...)
	// inside the exec round tripper — missing pre-flight plugin failures and
	// firing confirmation probes before exec's maybeRefreshCreds rotates an
	// expired cached token on a transient 401. Materialize the credential
	// transport first and wrap runtimeAuthRoundTripper outside it.
	baseCopy := rest.CopyConfig(observed)
	baseCopy.Impersonate = rest.ImpersonationConfig{}
	baseCopy.UserAgent = ""
	baseTC, err := baseCopy.TransportConfig()
	if err != nil {
		return nil, err
	}
	baseHTTPTransport, err := transport.New(baseTC)
	if err != nil {
		return nil, err
	}

	configuredTransport := observed.Transport
	observed.ExecProvider = nil
	observed.AuthProvider = nil
	observed.AuthConfigPersister = nil
	observed.WrapTransport = func(rt http.RoundTripper) http.RoundTripper {
		var authed http.RoundTripper
		switch {
		case isStandardHTTPTransport(rt), configuredTransport != nil && rt == configuredTransport:
			authed = baseHTTPTransport
		default:
			if baseTC.TLS.GetCertHolder != nil && baseTC.TLS.GetCertHolder.GetCert != nil {
				if tlsCfg, err := utilnet.TLSClientConfig(rt); err == nil && tlsCfg != nil && tlsCfg.GetClientCertificate == nil {
					getCert := baseTC.TLS.GetCertHolder.GetCert
					tlsCfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
						return getCert()
					}
				}
			}
			if baseTC.WrapTransport != nil {
				authed = baseTC.WrapTransport(rt)
			} else {
				authed = rt
			}
		}
		return &runtimeAuthRoundTripper{
			next:       authed,
			generation: generation,
		}
	}
	return observed, nil
}

func isStandardHTTPTransport(rt http.RoundTripper) bool {
	for {
		wrapper, ok := rt.(utilnet.RoundTripperWrapper)
		if !ok {
			break
		}
		rt = wrapper.WrappedRoundTripper()
	}
	_, ok := rt.(*http.Transport)
	return ok
}

type runtimeAuthRoundTripper struct {
	next       http.RoundTripper
	generation uint64
}

// isAuthClassification reports whether a classification is authentication-shaped.
func isAuthClassification(classification string) bool {
	return classification == "auth" || classification == "auth-rejected" || classification == "auth-plugin-stuck"
}

func (rt *runtimeAuthRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := rt.next.RoundTrip(req)
	// Two distinct shapes of credential loss: transport errors carry exec
	// plugin failures (client-go surfaces them before any request is sent),
	// while an expired-but-presentable token comes back as a plain 401
	// response — at this layer it is not an error. 403 is deliberately not a
	// candidate: RBAC denial is not credential loss.
	if err != nil && isAuthClassification(ClassifyError(err)) {
		reportRuntimeAuthFailure(rt.generation, err)
	} else if resp != nil && resp.StatusCode == http.StatusUnauthorized {
		// This synthetic message must keep classifying as auth-shaped
		// (isAuthRejectedMessage matches "unauthorized") or the report gate
		// below drops it silently.
		reportRuntimeAuthFailure(rt.generation, errors.New("Kubernetes API returned HTTP 401 Unauthorized"))
	}
	return resp, err
}

func reportRuntimeAuthFailure(generation uint64, candidate error) {
	if candidate == nil || !isAuthClassification(ClassifyError(candidate)) || !runtimeAuthCandidateIsCurrent(generation) {
		return
	}

	operationGeneration := currentOperationGen()
	runtimeAuthChecksMu.Lock()
	if _, exists := runtimeAuthChecks[generation]; exists {
		runtimeAuthChecksMu.Unlock()
		return
	}
	if runtimeAuthCooldownGeneration == generation && time.Now().Before(runtimeAuthProbeNotBefore) {
		runtimeAuthChecksMu.Unlock()
		return
	}
	runtimeAuthChecks[generation] = struct{}{}
	runtimeAuthChecksMu.Unlock()

	go confirmRuntimeAuthFailure(generation, operationGeneration)
}

func confirmRuntimeAuthFailure(generation, operationGeneration uint64) {
	defer func() {
		runtimeAuthChecksMu.Lock()
		delete(runtimeAuthChecks, generation)
		runtimeAuthChecksMu.Unlock()
	}()

	if !runtimeAuthCandidateIsCurrent(generation) || currentOperationGen() != operationGeneration {
		return
	}

	ctx, cancel, current := newOperationContextForGeneration(operationGeneration, connectionTestOperationTimeout())
	if !current {
		return
	}
	probe := getRuntimeAuthProbe()
	err := probe(ctx)
	cancel()
	classification := ClassifyError(err)
	// A hung exec plugin never produces an auth-classified error — the fresh
	// probe times out inside the plugin instead ("auth plugin timeout", the
	// exec-specific deadline branch). With the endpoint still reachable that
	// IS a credential-system failure: without this, a wedged plugin keeps the
	// UI "connected" while every request hangs behind client-go's shared
	// plugin mutex.
	hungPlugin := classification == "timeout" && err != nil && UsesExecAuth() &&
		strings.Contains(err.Error(), "auth plugin timeout")
	if !isAuthClassification(classification) && !hungPlugin {
		setRuntimeAuthCooldown(generation, runtimeAuthCooldown(err), true)
		if err == nil {
			log.Printf("[k8s] Runtime authentication candidate dismissed for context %q: credentials accepted by a fresh probe",
				SanitizeForLog(GetContextName()))
		} else {
			log.Printf("[k8s] Runtime authentication candidate dismissed for context %q: confirmation classified %q",
				SanitizeForLog(GetContextName()), classification)
		}
		return
	}

	// Second gate: the anonymous endpoint probe separates "credentials died"
	// from "machine is offline" — an unreachable IdP makes some exec plugin
	// failures classify as auth, and demoting on those would tear down a
	// healthy session over a VPN blip.
	endpointConfig := GetConfig()
	endpointCtx, endpointCancel, current := newOperationContextForGeneration(operationGeneration, runtimeAuthEndpointProbeTimeout)
	if !current {
		return
	}
	endpointErr := getRuntimeAuthEndpointProbe()(endpointCtx, endpointConfig)
	endpointCancel()
	if endpointErr != nil {
		// Escalating cooldown: an offline laptop otherwise re-runs the exec
		// plugin every ~5s indefinitely, and a MITM that 401s credentialed
		// requests while dropping the anonymous probe could pin that loop
		// forever.
		setRuntimeAuthCooldown(generation, nextInconclusiveCooldown(), false)
		log.Printf("[k8s] Runtime authentication candidate inconclusive for context %q: API endpoint is unreachable: %v",
			SanitizeForLog(GetContextName()), SanitizeForLog(endpointErr.Error()))
		return
	}

	contextOpMu.Lock()
	defer contextOpMu.Unlock()

	// Deliberately the WEAKER state check here (no activeContextOperations
	// gate, unlike candidate intake): a queued context operation is blocked on
	// contextOpMu right now and cannot abort a demotion that already holds the
	// lock — the generation and operation-epoch re-checks are what invalidate
	// a stale demotion.
	if !runtimeAuthStateIsCurrent(generation) || currentOperationGen() != operationGeneration {
		return
	}
	// A hung plugin's classification is "timeout". Publish a distinct auth-shaped
	// type so recovery ownership engages without showing generic re-auth guidance.
	demotedType := classification
	if hungPlugin {
		demotedType = "auth-plugin-stuck"
	}
	if !transitionConnectedToRuntimeAuthFailure(demotedType) {
		return
	}
	// Demotion is a conclusive outcome: the next episode's inconclusive
	// probes must restart from the short cooldown, not inherit this
	// episode's escalated one.
	resetInconclusiveStreak()

	// Connection-change observers run under contextOpMu during demotion and
	// must not start another synchronous context operation.
	currentContext := GetContextName()
	// The raw error stays in the log only — exec-plugin failures can embed
	// credential material (a malformed plugin's stdout is quoted verbatim by
	// client-go), and the published status broadcasts to every SSE client.
	demotionErr := err
	if unwrapped := errors.Unwrap(err); unwrapped != nil {
		demotionErr = unwrapped
	}
	log.Printf("[k8s] Runtime Kubernetes authentication lost for context %q (%s); stopping cluster-backed work",
		SanitizeForLog(currentContext), SanitizeForLog(demotionErr.Error()))
	CancelOngoingOperations()
	ResetAllSubsystems()
	startRuntimeAuthRecovery()
}

func setRuntimeAuthCooldown(generation uint64, cooldown time.Duration, conclusive bool) {
	runtimeAuthChecksMu.Lock()
	runtimeAuthCooldownGeneration = generation
	runtimeAuthProbeNotBefore = time.Now().Add(cooldown)
	if conclusive {
		runtimeAuthInconclusiveStreak = 0
	}
	runtimeAuthChecksMu.Unlock()
}

func nextInconclusiveCooldown() time.Duration {
	runtimeAuthChecksMu.Lock()
	defer runtimeAuthChecksMu.Unlock()
	cooldown := min(runtimeAuthInconclusiveProbeCooldown<<runtimeAuthInconclusiveStreak, runtimeAuthInconclusiveProbeCooldownMax)
	if runtimeAuthInconclusiveStreak < 30 {
		runtimeAuthInconclusiveStreak++
	}
	return cooldown
}

func resetInconclusiveStreak() {
	runtimeAuthChecksMu.Lock()
	runtimeAuthInconclusiveStreak = 0
	runtimeAuthChecksMu.Unlock()
}

func runtimeAuthCooldown(err error) time.Duration {
	classification := ClassifyError(err)
	if err == nil || classification == "rbac" {
		return runtimeAuthProbeCooldown
	}
	return runtimeAuthInconclusiveProbeCooldown
}

// runtimeAuthCandidateIsCurrent gates candidate INTAKE: a queued or in-flight
// context operation either explains the auth failures or is about to replace
// the client, so new candidates are refused while one is pending. Demotion
// commit uses the weaker runtimeAuthStateIsCurrent instead — see
// confirmRuntimeAuthFailure.
func runtimeAuthCandidateIsCurrent(generation uint64) bool {
	if activeContextOperations.Load() != 0 {
		return false
	}
	return runtimeAuthStateIsCurrent(generation)
}

func runtimeAuthStateIsCurrent(generation uint64) bool {
	clientMu.RLock()
	isInCluster := isInClusterLocked()
	// In-cluster SA tokens are refreshed from disk by client-go, so
	// credential loss there is transient by construction — demotion is a
	// kubeconfig-mode concern only.
	isCurrent := !isInCluster && installedConn.Load().ClientGeneration() == generation
	clientMu.RUnlock()
	return isCurrent && GetConnectionStatus().State == StateConnected
}

func getRuntimeAuthProbe() func(context.Context) error {
	runtimeAuthChecksMu.Lock()
	defer runtimeAuthChecksMu.Unlock()
	return runtimeAuthProbe
}

func setRuntimeAuthProbe(probe func(context.Context) error) {
	runtimeAuthChecksMu.Lock()
	defer runtimeAuthChecksMu.Unlock()
	runtimeAuthProbe = probe
}

func getRuntimeAuthEndpointProbe() func(context.Context, *rest.Config) error {
	runtimeAuthChecksMu.Lock()
	defer runtimeAuthChecksMu.Unlock()
	return runtimeAuthEndpointProbe
}

func setRuntimeAuthEndpointProbe(probe func(context.Context, *rest.Config) error) {
	runtimeAuthChecksMu.Lock()
	defer runtimeAuthChecksMu.Unlock()
	runtimeAuthEndpointProbe = probe
}

// errProbeSetup marks a probe that never sent a request (an unreadable CA or
// token file, say): it says nothing about whether the endpoint answers.
var errProbeSetup = errors.New("endpoint probe setup failed")

func defaultRuntimeAuthEndpointProbe(ctx context.Context, config *rest.Config) error {
	probeConfig, err := endpointProbeConfig(config)
	if err != nil {
		return err
	}
	_, err = probeEndpoint(ctx, probeConfig)
	return err
}

// endpointProbeConfig is a credential-free config for config's API endpoint:
// the URL the serving client resolves (a scheme-less host is HTTP unless TLS
// settings make it HTTPS), its trust settings and proxy, nothing else. Built
// field by field rather than with rest.CopyConfig, which writes through the
// ExecProvider it shares with the original.
func endpointProbeConfig(config *rest.Config) (*rest.Config, error) {
	if config == nil {
		return nil, fmt.Errorf("%w: Kubernetes config is not initialized", errProbeSetup)
	}
	if strings.TrimSpace(config.Host) == "" {
		return nil, fmt.Errorf("%w: Kubernetes API host is empty", errProbeSetup)
	}
	endpoint, _, err := rest.DefaultServerUrlFor(config)
	if err != nil || endpoint.Hostname() == "" {
		return nil, fmt.Errorf("%w: invalid Kubernetes API host %q", errProbeSetup, config.Host)
	}
	endpoint.User = nil
	return &rest.Config{
		Host:    strings.TrimRight(endpoint.String(), "/"),
		Proxy:   config.Proxy,
		Timeout: runtimeAuthEndpointProbeTimeout,
		TLSClientConfig: rest.TLSClientConfig{
			Insecure:   config.Insecure,
			ServerName: config.ServerName,
			CAFile:     config.CAFile,
			CAData:     config.CAData,
			NextProtos: config.NextProtos,
		},
	}, nil
}

// probeEndpoint sends GET /version using probeConfig (credential-free for auth
// recovery and kubeconfig reachability; ServiceAccount bearer token over
// verified HTTPS for in-cluster reachability) and returns the HTTP status, or
// 0 when the endpoint answered with a TLS alert.
func probeEndpoint(ctx context.Context, probeConfig *rest.Config) (int, error) {
	httpClient, err := rest.HTTPClientFor(probeConfig)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errProbeSetup, err)
	}
	// Any response — 401, or a 30x from an auth proxy fronting the apiserver —
	// proves reachability. Following the redirect instead could chase a dead
	// login portal and misread a reachable endpoint as unreachable.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeConfig.Host+"/version", nil)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errProbeSetup, err)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		// A TLS alert IS a response from the endpoint: an mTLS-terminating
		// proxy (Teleport, nginx with client verification) rejects a probe
		// without a client certificate at the handshake, and treating that as
		// unreachable would veto every demotion behind such a proxy forever.
		if strings.Contains(strings.ToLower(err.Error()), "remote error: tls:") {
			return 0, nil
		}
		return 0, err
	}
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

// The published Error stays fixed for each auth variant; raw probe errors can
// embed credential material and this status broadcasts to every SSE client.
func transitionConnectedToRuntimeAuthFailure(classification string) bool {
	connectionStatusMu.Lock()
	if connectionStatus.State != StateConnected {
		connectionStatusMu.Unlock()
		return false
	}
	message := runtimeAuthLostMessage
	switch classification {
	case "auth-plugin-stuck":
		message = runtimeAuthPluginStuckMessage
	case "auth-rejected":
		message = runtimeAuthRejectedMessage
	}
	status := ConnectionStatus{
		State:       StateDisconnected,
		Context:     connectionStatus.Context,
		ClusterName: connectionStatus.ClusterName,
		Error:       message,
		ErrorType:   classification,
	}
	status.DisconnectedAt = outageStart(connectionStatus, status, time.Now())
	// Demotion is this connection's point of no return: retire its ID here.
	set := retireServingLocked()
	connectionStatus = status
	connectionStatusMu.Unlock()
	if set != nil {
		safeReset("integrations", func() { _ = set.Close() })
	}

	runtimeAuthRecoveryOwed.Store(true)
	notifyConnectionChange(status)
	return true
}
