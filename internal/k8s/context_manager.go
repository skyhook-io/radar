package k8s

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/errorlog"
	"github.com/skyhook-io/radar/internal/timeline"
)

// ContextSwitchTimeout is now defined in deadlines.go as a package variable
// so operators can override it via flag/env without recompiling. The default
// value (30 * time.Second) is preserved for backwards compatibility.

// ConnectionTestTimeout is the maximum time allowed for non-exec-auth
// connection tests. This is a short timeout for quick fail detection.
const ConnectionTestTimeout = 5 * time.Second
const execAuthConnectionProbeHTTPTimeout = 10 * time.Second
const connectionProbeTimeoutHeadroom = time.Second

// ContextSwitchCallback is called when the context is switched
type ContextSwitchCallback func(newContext string)

// ContextSwitchProgressCallback is called with progress updates during context switch
type ContextSwitchProgressCallback func(message string)

type TimelineReinitFunc func(*timeline.StoreBinding) error

var (
	beforeContextSwitchCallbacks   []ContextSwitchCallback
	contextSwitchCallbacks         []func(string, string)
	contextSwitchProgressCallbacks []ContextSwitchProgressCallback
	contextSwitchMu                sync.RWMutex
	timelineReinitFunc             TimelineReinitFunc

	// contextOpMu serializes connection teardown and candidate installation
	// through admission (or failure). The generation also detects operations
	// superseded outside this gate, such as by an in-cluster Retry probe.
	contextOpMu sync.RWMutex
	// Incremented BEFORE contextOpMu is acquired — that ordering is the
	// mechanism: it makes a queued-but-blocked operation visible to runtime
	// auth-loss candidate intake, which a try-lock could never see.
	activeContextOperations atomic.Int32

	// operationCtx is canceled at the start of every context switch and retry.
	// API calls that should not survive a context switch (RBAC checks, capability
	// probes) derive their context from this instead of context.Background().
	operationCtx    context.Context
	operationCancel context.CancelFunc
	operationMu     sync.Mutex
	// operationGen bumps on every CancelOngoingOperations (i.e. at the start of
	// every context switch / rescope, and on runtime auth-loss demotion). An
	// operation captures the generation it owns; if a newer operation has since
	// started, the older one must not publish a superseded admission.
	operationGen uint64
)

func init() {
	operationCtx, operationCancel = context.WithCancel(context.Background())
}

// CancelOngoingOperations cancels any in-flight API calls from previous
// operations (capabilities checks, RBAC checks, etc.) and creates a fresh
// operation context. Called at the start of context switch and retry, and by
// runtime auth-loss demotion.
func CancelOngoingOperations() (context.Context, uint64) {
	operationMu.Lock()
	defer operationMu.Unlock()
	operationCancel()
	operationCtx, operationCancel = context.WithCancel(context.Background())
	operationGen++
	return operationCtx, operationGen
}

// currentOperationGen returns the generation of the most recently started
// operation. Compare against a captured generation to detect supersession.
func currentOperationGen() uint64 {
	operationMu.Lock()
	defer operationMu.Unlock()
	return operationGen
}

// NewOperationContext returns a context derived from the current operation
// context with the given timeout. Use this instead of context.Background()
// for API calls that should be canceled on context switch.
func NewOperationContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	operationMu.Lock()
	parent := operationCtx
	operationMu.Unlock()
	return context.WithTimeout(parent, timeout)
}

func newOperationContextForGeneration(generation uint64, timeout time.Duration) (context.Context, context.CancelFunc, bool) {
	operationMu.Lock()
	defer operationMu.Unlock()
	if operationGen != generation {
		return nil, nil, false
	}
	ctx, cancel := context.WithTimeout(operationCtx, timeout)
	return ctx, cancel, true
}

func ContextOperationInProgress() bool { return activeContextOperations.Load() != 0 }

// OperationContext returns the current operation context. Callers that need
// WithCancel semantics (instead of WithTimeout) should derive from this.
func OperationContext() context.Context {
	operationMu.Lock()
	defer operationMu.Unlock()
	return operationCtx
}

// OnBeforeContextSwitch registers a callback fired at the very start of
// PerformContextSwitch, BEFORE the client is repointed at the new cluster — for
// teardown that must happen against the old context (e.g. cancelling in-flight
// AI investigations so their agent can't touch the new cluster). Runtime
// auth-loss demotion also fires it as a quiesce-in-place: no switch follows and
// the argument is the CURRENT context, so callbacks must not infer "changed"
// by comparing it against the active context name.
func OnBeforeContextSwitch(callback ContextSwitchCallback) {
	contextSwitchMu.Lock()
	defer contextSwitchMu.Unlock()
	beforeContextSwitchCallbacks = append(beforeContextSwitchCallbacks, callback)
}

// OnContextSwitch registers a callback to be called when the context is switched
func OnContextSwitch(callback ContextSwitchCallback) {
	OnContextSwitchComplete(func(name, _ string) { callback(name) })
}

// OnContextSwitchComplete includes the operation ID for a tracked user switch.
func OnContextSwitchComplete(callback func(name, switchID string)) {
	contextSwitchMu.Lock()
	defer contextSwitchMu.Unlock()
	contextSwitchCallbacks = append(contextSwitchCallbacks, callback)
}

// OnContextSwitchProgress registers a callback for progress updates during context switch
func OnContextSwitchProgress(callback ContextSwitchProgressCallback) {
	contextSwitchMu.Lock()
	defer contextSwitchMu.Unlock()
	contextSwitchProgressCallbacks = append(contextSwitchProgressCallbacks, callback)
}

// notifyBeforeContextSwitch fires before-switch callbacks (old context still active).
func notifyBeforeContextSwitch(newContext string) {
	contextSwitchMu.RLock()
	callbacks := make([]ContextSwitchCallback, len(beforeContextSwitchCallbacks))
	copy(callbacks, beforeContextSwitchCallbacks)
	contextSwitchMu.RUnlock()
	for _, callback := range callbacks {
		callback(newContext)
	}
}

// reportProgress notifies all registered progress callbacks
func reportProgress(message string) {
	contextSwitchMu.RLock()
	callbacks := make([]ContextSwitchProgressCallback, len(contextSwitchProgressCallbacks))
	copy(callbacks, contextSwitchProgressCallbacks)
	contextSwitchMu.RUnlock()

	for _, callback := range callbacks {
		callback(message)
	}
}

// RegisterTimelineInit sets how a build initializes its timeline store. The
// app registers it so internal/k8s needn't know the configured store type.
func RegisterTimelineInit(reinit TimelineReinitFunc) {
	contextSwitchMu.Lock()
	defer contextSwitchMu.Unlock()
	timelineReinitFunc = reinit
}

// TestClusterConnection tests connectivity to the current cluster.
// Returns an error if the cluster is unreachable within the timeout.
//
// The API call runs in a goroutine with a select on ctx.Done() to guarantee
// prompt return. client-go's exec credential plugins don't propagate
// per-request context cancellation, so Do(ctx) alone can block indefinitely
// while the plugin retries expired credentials.
func TestClusterConnection(ctx context.Context) error {
	config := GetConfig()
	if config == nil {
		return fmt.Errorf("K8s config not initialized")
	}
	return testConnection(ctx, config, UsesExecAuth())
}

// testConnection runs TestClusterConnection's probe against any config, so a
// context can be checked before it becomes the active one.
func testConnection(ctx context.Context, config *rest.Config, usesExec bool) error {
	// Create a copy of the config with a short timeout
	// rest.CopyConfig properly copies all fields including TLS settings
	testConfig := rest.CopyConfig(config)
	testConfig.Timeout = connectionProbeHTTPTimeout(ctx)

	// Create a temporary client with the short-timeout config
	testClient, err := kubernetes.NewForConfig(testConfig)
	if err != nil {
		return fmt.Errorf("failed to create test client: %w", err)
	}

	// Run the API call in a goroutine so we can select on ctx.Done().
	// This guarantees we return when the context expires even if the exec
	// credential plugin is blocking (it doesn't respect request context).
	resultCh := make(chan error, 1)
	go func() {
		_, err := testClient.Discovery().RESTClient().Get().AbsPath("/version").Do(ctx).Raw()
		resultCh <- err
	}()

	select {
	case err := <-resultCh:
		if err != nil {
			return fmt.Errorf("cluster unreachable: %w", err)
		}
		return nil
	case <-ctx.Done():
		if !usesExec {
			return fmt.Errorf("cluster unreachable: %w", ctx.Err())
		}
		return fmt.Errorf("auth plugin timeout: %w", ctx.Err())
	}
}

func connectionTestOperationTimeout() time.Duration {
	return connectionTestTimeoutFor(UsesExecAuth())
}

func connectionTestTimeoutFor(usesExec bool) time.Duration {
	if usesExec {
		return execAuthConnectionProbeHTTPTimeout + connectionProbeTimeoutHeadroom
	}
	return ConnectionTestTimeout
}

func localProbeTimeout(usesExec bool) time.Duration {
	if localProbeTimeoutOverride > 0 {
		return localProbeTimeoutOverride
	}
	return connectionTestTimeoutFor(usesExec)
}

func connectionProbeHTTPTimeout(ctx context.Context) time.Duration {
	timeout := ConnectionTestTimeout
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining > connectionProbeTimeoutHeadroom {
			timeout = remaining - connectionProbeTimeoutHeadroom
		} else if remaining > 0 {
			timeout = remaining
		}
	}
	if timeout <= 0 {
		return ConnectionTestTimeout
	}
	return timeout
}

// ErrContextSwitchPreflight is returned by PerformContextSwitch when the switch
// is rejected BEFORE any teardown (e.g. --namespace-scope with no usable target
// for the new context). Callers must treat it as "request rejected, still
// connected to the current cluster" and NOT mark the connection disconnected.
var ErrContextSwitchPreflight = errors.New("context switch preflight rejected")

// ErrReconnectSuperseded is returned by PerformContextSwitchIfOperationCurrent
// when another operation started after the caller captured its generation.
var ErrReconnectSuperseded = errors.New("reconnect superseded by a newer operation")

func PerformContextSwitch(newContext string) error {
	return performContextSwitch(newContext, 0, false, nil)
}

var contextOperationsBlocked atomic.Pointer[error]

// BlockClusterAccess keeps Radar off the cluster for the life of the process:
// it drops the clients a successful kubeconfig load built, leaving the same
// no-client state a failed load leaves, and makes every later context switch
// and reconnect fail with err before any teardown, as a preflight rejection.
// Radar Desktop calls it when its settings fail the startup check that the
// CLI exits on. The kubeconfig's context metadata stays, so the window can
// still name the context. Settings are read at startup, so nothing lifts it.
func BlockClusterAccess(err error) {
	contextOperationsBlocked.Store(&err)
	dropClusterClients()
}

func dropClusterClients() {
	clientMu.Lock()
	previous := Current()
	installedConn.Store(installedConnectionLocked(nil, &sharedKubernetesClients{generation: clusterBuildSequence.Add(1)}))
	clientMu.Unlock()

	RetireServingConnection()
	previous.Close()
}

func contextOperationsBlockedErr() error {
	if p := contextOperationsBlocked.Load(); p != nil {
		return *p
	}
	return nil
}

// ContextProbeError is a failed reachability check of the context Radar was
// about to switch to. The switch was refused before any teardown, so the
// current cluster is untouched.
type ContextProbeError struct {
	Context string
	Err     error
	// PluginStuck: the exec credential plugin never returned while the API
	// endpoint itself answered, so the fix is the credential command, not
	// the network.
	PluginStuck bool
}

func (e *ContextProbeError) Error() string {
	return fmt.Sprintf("cannot connect to %q: %v", e.Context, e.Err)
}

func (e *ContextProbeError) Unwrap() error { return e.Err }

// Classification is the connection errorType for this failure.
func (e *ContextProbeError) Classification() string {
	if e.PluginStuck {
		return "auth-plugin-stuck"
	}
	return ClassifyError(e.Err)
}

// credentialPluginStuck applies the runtime check's rule for a hung plugin to
// a switch target: the probe ran out of time inside the exec plugin, and an
// anonymous request shows the endpoint is reachable. An offline machine fails
// that request too and keeps its network classification.
func credentialPluginStuck(ctx context.Context, prepared *preparedContext, probeErr error) bool {
	if !prepared.usesExec || ctx.Err() != nil || !strings.Contains(probeErr.Error(), "auth plugin timeout") {
		return false
	}
	endpointCtx, cancel := context.WithTimeout(ctx, runtimeAuthEndpointProbeTimeout)
	defer cancel()
	return getRuntimeAuthEndpointProbe()(endpointCtx, prepared.config) == nil
}

// checkedSwitch carries a context that was prepared and found reachable
// before the switch took contextOpMu.
type checkedSwitch struct {
	ctx        context.Context
	prepared   *preparedContext
	tracker    *ContextSwitchTracker
	localRetry bool
}

// PerformCheckedContextSwitch is the switch a person asks for. While the
// current cluster is connected, it first checks that the new context answers,
// and refuses the switch before tearing anything down when it does not. The
// check runs outside contextOpMu and under ctx, so a slow or abandoned check
// never holds up another operation. Disconnected sessions switch as before:
// there is no working cluster to protect.
func PerformCheckedContextSwitch(ctx context.Context, newContext string) error {
	return performCheckedContextSwitch(ctx, newContext, nil)
}

func performCheckedContextSwitch(ctx context.Context, newContext string, tracker *ContextSwitchTracker) error {
	checked := &checkedSwitch{ctx: ctx, tracker: tracker}
	if !shouldCheckBeforeSwitch(newContext) {
		return performContextSwitch(newContext, 0, false, checked)
	}
	observedOperationGen := currentOperationGen()
	prepared, err := prepareContext(newContext)
	if err != nil {
		// A context that can't even be loaded is refused by the switch's own
		// preflight, with its existing wording.
		return performContextSwitch(newContext, 0, false, checked)
	}
	timeout := connectionTestTimeoutFor(prepared.usesExec)
	if tracker != nil {
		timeout = localProbeTimeout(prepared.usesExec)
		tracker.recordProbeTimeout(ctx, timeout)
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	probeErr := testConnection(probeCtx, prepared.config, prepared.usesExec)
	cancel()
	if probeErr != nil {
		log.Printf("[ops] Context switch to %q refused before teardown: %v", newContext, probeErr)
		errorlog.Record("context-switch", "warning",
			"target=%q unreachable, switch refused before teardown: %v", newContext, probeErr)
		return fmt.Errorf("%w: %w", ErrContextSwitchPreflight, &ContextProbeError{
			Context:     newContext,
			Err:         probeErr,
			PluginStuck: credentialPluginStuck(ctx, prepared, probeErr),
		})
	}
	checked.prepared = prepared
	return performContextSwitch(newContext, observedOperationGen, true, checked)
}

func shouldCheckBeforeSwitch(newContext string) bool {
	if IsInCluster() || newContext == GetContextName() {
		return false
	}
	return GetConnectionStatus().State == StateConnected
}

// RetryCurrentConnection reconnects the active context. In-cluster mode has no
// kubeconfig source to reload, so it verifies connectivity before rebuilding
// caches around the existing client configuration.
func RetryCurrentConnection() error {
	return retryCurrentConnection(nil)
}

// RetryLocalConnection gives the local picker ownership of a manual retry's
// lifetime. It can yield to a new selection after the previous sessions closed.
func RetryLocalConnection(ctx context.Context) error {
	return retryCurrentConnection(&checkedSwitch{ctx: ctx, localRetry: true})
}

func retryCurrentConnection(retry *checkedSwitch) error {
	if err := contextOperationsBlockedErr(); err != nil {
		return fmt.Errorf("%w: %w", ErrContextSwitchPreflight, err)
	}
	if !IsInCluster() {
		var contextName string
		var generation uint64
		var stopped bool
		if !CaptureClusterReads(func() {
			contextName = GetContextName()
			generation = currentOperationGen()
			stopped = GetConnectionStatus().ErrorType == switchStoppedErrorType
		}) || stopped {
			return ErrReconnectSuperseded
		}
		if contextName == "" {
			return errors.New("no context configured")
		}
		if retry == nil {
			retry = &checkedSwitch{ctx: context.Background()}
		}
		return performContextSwitch(contextName, generation, true, retry)
	}

	contextName := GetContextName()
	if contextName == "" {
		return errors.New("no context configured")
	}
	// In-cluster recovery can be blocked in cache initialization while
	// holding contextOpMu. A manual retry must interrupt it before probing.
	_, observedOperationGen := CancelOngoingOperations()
	probeCtx, probeCancel, ok := newOperationContextForGeneration(
		observedOperationGen,
		connectionTestOperationTimeout(),
	)
	if !ok {
		return ErrReconnectSuperseded
	}
	probeErr := getRuntimeAuthProbe()(probeCtx)
	probeCancel()
	if currentOperationGen() != observedOperationGen {
		return ErrReconnectSuperseded
	}
	var err error
	if probeErr != nil {
		err = fmt.Errorf("cluster connection failed: %w", probeErr)
	} else {
		err = getRuntimeAuthReconnect()(contextName, observedOperationGen)
	}
	if err != nil && !errors.Is(err, ErrReconnectSuperseded) {
		contextOpMu.Lock()
		defer contextOpMu.Unlock()
		if currentOperationGen() != observedOperationGen {
			return ErrReconnectSuperseded
		}
		SetConnectionStatus(ConnectionStatus{State: StateDisconnected, Context: contextName, Error: err.Error(), ErrorType: ClassifyError(err)})
	}
	return err
}

// PerformContextSwitchIfOperationCurrent is the conditional variant used by
// automatic recovery: it aborts with ErrReconnectSuperseded — before any
// teardown — if any other operation (user switch, rescope, retry) started
// since observedOperationGen was captured. The check runs under contextOpMu,
// which closes the TOCTOU a check-then-switch caller would have: a user
// switch that started mid-probe bumps the generation before this can.
func PerformContextSwitchIfOperationCurrent(newContext string, observedOperationGen uint64) error {
	return performContextSwitch(newContext, observedOperationGen, true, nil)
}

func performContextSwitch(newContext string, observedOperationGen uint64, requireOperationCurrent bool, checked *checkedSwitch) (switchErr error) {
	switchStart := time.Now()
	log.Printf("[ops] Context switch START → %q", newContext)

	// Serialize against any other in-flight switch / rescope so their teardown +
	// init can't interleave on the shared cache. A queued request waits here.
	activeContextOperations.Add(1)
	contextOpMu.Lock()
	defer func() {
		activeContextOperations.Add(-1)
		contextOpMu.Unlock()
	}()

	if requireOperationCurrent && currentOperationGen() != observedOperationGen {
		return ErrReconnectSuperseded
	}
	if err := contextOperationsBlockedErr(); err != nil {
		return fmt.Errorf("%w: %w", ErrContextSwitchPreflight, err)
	}
	if IsInCluster() {
		return fmt.Errorf("%w: context switching is unavailable in in-cluster mode", ErrContextSwitchPreflight)
	}

	contexts, err := GetAvailableContexts()
	if err != nil {
		return fmt.Errorf("%w: target context is unavailable", ErrContextSwitchPreflight)
	}
	targetAvailable := false
	for _, context := range contexts {
		if context.Name == newContext {
			targetAvailable = true
			break
		}
	}
	if !targetAvailable {
		return fmt.Errorf("%w: context %q is no longer available", ErrContextSwitchPreflight, newContext)
	}
	if err := validateContextSwitchTarget(newContext); err != nil {
		reason := kubeconfigDiagnosticError(err)
		log.Printf("[ops] Context switch preflight rejected target %q: %s (%v)", newContext, reason, err)
		errorlog.Record("context-switch", "warning",
			"preflight target=%q rejected before teardown: %s", newContext, reason)
		return fmt.Errorf("%w: context %q cannot be loaded from its current source: %s", ErrContextSwitchPreflight, newContext, reason)
	}

	// Under --namespace-scope, validate the new context has a usable scope target
	// BEFORE tearing anything down. Otherwise a switch to a context with no
	// namespace (and no saved pick) would reset and repoint the client, then fail
	// at requireNamespaceScopeTarget below — leaving us on the new context with no
	// informer caches until a full reconnect succeeds. This is a preflight failure
	// (nothing torn down yet) so the caller must keep the current connection intact.
	if ForceNamespaceScope && ProspectiveNamespaceScopeTarget(newContext) == "" {
		return fmt.Errorf("%w: --namespace-scope requires --namespace, a namespace on context %q, or a saved namespace pick", ErrContextSwitchPreflight, newContext)
	}

	// A checked switch probed its target before taking the lock. Don't act on
	// it if the person gave up waiting, or if the name now resolves to
	// something else: a CAPI merge or a kubeconfig edit doesn't bump the
	// operation generation.
	if checked != nil && checked.ctx.Err() != nil {
		if checked.localRetry {
			return ErrReconnectSuperseded
		}
		return fmt.Errorf("%w: switch to %q was cancelled", ErrContextSwitchPreflight, newContext)
	}
	if checked != nil && checked.prepared != nil {
		fingerprint, err := currentContextSourceFingerprint(newContext)
		if err != nil || fingerprint != checked.prepared.fingerprint {
			return fmt.Errorf("%w: the kubeconfig for %q changed while Radar was checking it, try again", ErrContextSwitchPreflight, newContext)
		}
	}

	var prepared *preparedContext
	if checked != nil {
		prepared = checked.prepared
	}
	if prepared == nil {
		prepared, err = prepareContext(newContext)
		if err != nil {
			elapsed := time.Since(switchStart).Truncate(time.Millisecond)
			log.Printf("[ops] Context switch FAILED preparing clients: %v (%v since switch start)", err, elapsed)
			errorlog.Record("context-switch", "error",
				"stage=SwitchContext target=%q elapsed=%v: %s", newContext, elapsed, kubeconfigDiagnosticError(err))
			// Nothing has been torn down yet: the current connection still serves.
			return fmt.Errorf("%w: failed to switch context: %w", ErrContextSwitchPreflight, err)
		}
	}

	scopeOverride := savedNamespaceScopePreference(newContext)
	localRetry := checked != nil && checked.localRetry
	progress := reportProgress
	var tracker *ContextSwitchTracker
	if checked != nil {
		tracker = checked.tracker
	}
	if tracker != nil {
		if !tracker.commit(checked.ctx) {
			return context.Canceled
		}
		progress = func(message string) {
			tracker.progress(message)
			if status := GetConnectionStatus(); status.State == StateConnecting && status.Context == newContext {
				UpdateConnectionProgress(message)
			}
			reportProgress(message)
		}
	}
	var build *Connection
	defer func() {
		if tracker != nil {
			if p := recover(); p != nil {
				switchErr = contextSwitchPanic(p)
			}
		}
		retryInterrupted := localRetry && checked.ctx.Err() != nil
		if switchErr != nil && (retryInterrupted || (tracker != nil && !tracker.setCanStop(checked.ctx, false))) {
			CancelOngoingOperations()
			// Drop clients immediately, but stop the informers owned by the
			// connection they belonged to.
			dropClusterClients()
			msg := "Cluster switch stopped. The previous connection was closed. Choose a cluster to connect."
			if retryInterrupted {
				switchErr = ErrReconnectSuperseded
				msg = "Connection retry stopped for a new cluster selection. Choose a cluster to connect."
			}
			SetConnectionStatus(ConnectionStatus{State: StateDisconnected, Context: newContext, ErrorType: switchStoppedErrorType, Error: msg})
			return
		}
		if switchErr != nil {
			build.Close()
			if checked != nil || !requireOperationCurrent {
				SetConnectionStatus(ConnectionStatus{State: StateDisconnected, Context: GetContextName(), Error: switchErr.Error(), ErrorType: ClassifyError(switchErr)})
			}
		}
	}()
	// Fire before-switch callbacks while the OLD context is still active, so
	// teardown (e.g. cancelling in-flight AI investigations) can't leak onto the
	// cluster we're about to connect to. After the preflight above — a failed
	// preflight leaves the current connection (and its runs) intact.
	notifyBeforeContextSwitch(newContext)

	// Cancel any in-flight API calls from the previous context (RBAC checks,
	// capability probes, etc.) so they don't serialize through the old exec
	// plugin and block the new context's connectivity test.
	operation, _ := CancelOngoingOperations()

	progress("Stopping caches...")
	t := time.Now()
	ResetAllSubsystems()
	logTiming("   [ops] ResetAllSubsystems: %v", time.Since(t))

	progress("Connecting to cluster...")
	t = time.Now()
	log.Printf("Switching K8s client to context %q...", newContext)
	build = installPreparedContext(prepared, scopeOverride)
	logTiming("   [ops] SwitchContext: %v", time.Since(t))
	if tracker != nil {
		SetConnectionStatus(ConnectionStatus{State: StateConnecting, Context: newContext, ClusterName: build.ClusterName(), ProgressMsg: "Loading cluster data…"})
	}
	if err := requireNamespaceScopeTarget(newContext); err != nil {
		return err
	}

	// A checked switch already probed this candidate's config.
	if checked == nil || checked.prepared == nil {
		progress("Testing cluster connectivity...")
		t = time.Now()
		log.Println("Testing cluster connectivity...")
		timeout := connectionTestOperationTimeout()
		if tracker != nil || localRetry {
			timeout = localProbeTimeout(UsesExecAuth())
		}
		if tracker != nil {
			tracker.recordProbeTimeout(checked.ctx, timeout)
		}
		connCtx, connCancel := context.WithTimeout(operation, timeout)
		defer connCancel()
		if tracker != nil && !tracker.setCanStop(checked.ctx, true) {
			return context.Canceled
		}
		if tracker != nil || localRetry {
			stop := context.AfterFunc(checked.ctx, connCancel)
			defer stop()
		}
		if err := TestClusterConnection(connCtx); err != nil {
			if (tracker != nil && !tracker.setCanStop(checked.ctx, false)) || (localRetry && checked.ctx.Err() != nil) {
				return context.Canceled
			}
			elapsed := time.Since(switchStart).Truncate(time.Millisecond)
			log.Printf("[ops] Context switch FAILED at connectivity test: %v (%v since switch start)", err, elapsed)
			errorlog.Record("context-switch", "error",
				"stage=TestClusterConnection target=%q elapsed=%v: %v", newContext, elapsed, err)
			return fmt.Errorf("cluster connection failed: %w", err)
		}
		if tracker != nil && !tracker.setCanStop(checked.ctx, false) {
			return context.Canceled
		}
		log.Printf("[ops] Cluster connectivity verified (%v)", time.Since(t))
	}

	t = time.Now()
	var initCtx context.Context
	var initCancel context.CancelFunc
	var discoveryWait time.Duration
	if tracker != nil || localRetry {
		// Once the target answers, informer readiness uses the same first-paint
		// backstop as startup. A cluster replacement still cancels this work.
		initCtx, initCancel = context.WithCancel(operation)
		// A stuck exec plugin can outlive the discovery client HTTP timeout.
		// Start this wait budget only once the typed cache is ready.
		discoveryWait = FirstPaintBackstop
		stop := context.AfterFunc(checked.ctx, initCancel)
		defer stop()
	} else {
		initCtx, initCancel = context.WithTimeout(operation, ContextSwitchTimeout)
	}
	defer initCancel()
	err = openCandidate(operation, build, func() error {
		if err := build.initAllSubsystems(initCtx, progress, discoveryWait, tracker); err != nil {
			if (tracker != nil && !tracker.setCanStop(checked.ctx, false)) || (localRetry && checked.ctx.Err() != nil) {
				return context.Canceled
			}
			elapsed := time.Since(switchStart).Truncate(time.Millisecond)
			log.Printf("[ops] Context switch FAILED at subsystem init: %v (%v since switch start)", err, elapsed)
			errorlog.Record("context-switch", "error",
				"stage=InitAllSubsystems target=%q elapsed=%v: %v", newContext, elapsed, err)
			return fmt.Errorf("subsystem init failed: %w", err)
		}
		logTiming("   [ops] InitAllSubsystems: %v", time.Since(t))
		return nil
	}, func() error {
		progress("Building topology...")
		var switchID string
		if (tracker != nil || localRetry) && checked.ctx.Err() != nil {
			return context.Canceled
		}
		if tracker != nil {
			switchID = tracker.Snapshot().ID
		}
		notifyContextSwitchCallbacks(newContext, switchID)
		return nil
	})
	if err != nil {
		return err
	}
	log.Printf("[ops] Context switch to %q COMPLETE (%v total)", newContext, time.Since(switchStart))

	return nil
}

func notifyContextSwitchCallbacks(contextName, switchID string) {
	contextSwitchMu.RLock()
	callbacks := make([]func(string, string), len(contextSwitchCallbacks))
	copy(callbacks, contextSwitchCallbacks)
	contextSwitchMu.RUnlock()

	for _, callback := range callbacks {
		callback(contextName, switchID)
	}
}

func requireNamespaceScopeTarget(contextName string) error {
	if !ForceNamespaceScope || GetNamespaceScopeTarget() != "" {
		return nil
	}
	return fmt.Errorf("--namespace-scope requires --namespace, a namespace on context %q, or a saved namespace pick", contextName)
}

var ErrNamespaceScopePreferenceSave = errors.New("failed to save namespace pick")

// ErrNamespaceScopeContextChanged refuses a rescope validated against a context
// that a switch has since replaced; nothing was saved or torn down.
var ErrNamespaceScopeContextChanged = errors.New("the cluster changed while the namespace was being applied")

// PerformNamespaceRescope replaces the connection for a local namespace pin on
// validatedContext, the context the caller checked the namespace against. The
// bool reports whether a new scope was admitted.
func PerformNamespaceRescope(validatedContext, namespace string) (changed bool, rescopeErr error) {
	if namespace == "" {
		return false, fmt.Errorf("namespace is required")
	}
	activeContextOperations.Add(1)
	contextOpMu.Lock()
	defer func() {
		activeContextOperations.Add(-1)
		contextOpMu.Unlock()
	}()

	clientMu.RLock()
	selectedContext := contextName
	previousOverride := namespaceScopeOverride
	previousNamespace := namespaceScopeTargetLocked(previousOverride, selectedContext, contextNamespace)
	persist := namespaceScopePersister
	clientMu.RUnlock()
	// The request may have waited here behind a switch.
	if selectedContext != validatedContext {
		return false, ErrNamespaceScopeContextChanged
	}
	var saved []string
	if persist != nil && selectedContext != "" {
		var err error
		saved, err = persist(selectedContext, []string{namespace})
		if err != nil {
			return false, fmt.Errorf("%w: %w", ErrNamespaceScopePreferenceSave, err)
		}
	}
	// While nothing serves (after a failed rescope or a Stop), the current
	// scope still has to be opened.
	if namespace == previousNamespace && ServingConnectionID() != "" {
		return false, nil
	}

	rescopeStart := time.Now()
	safeNamespace := SanitizeForLog(namespace)
	log.Printf("[ops] Namespace rescope START → %q", safeNamespace)

	operation, myGen := CancelOngoingOperations()
	var build *Connection
	defer func() {
		if rescopeErr == nil {
			return
		}
		if build != nil {
			build.Close()
			clientMu.Lock()
			namespaceScopeOverride = previousOverride
			clientMu.Unlock()
		}
		if persist != nil && selectedContext != "" {
			if _, err := persist(selectedContext, saved); err != nil {
				log.Printf("[namespace] failed to restore saved pick after rescope failure for context %q: %v", selectedContext, err)
			}
		}
		if build != nil {
			SetConnectionStatusIfCurrent(operation, ConnectionStatus{
				State: StateDisconnected, Context: selectedContext, ClusterName: build.ClusterName(),
				Error: rescopeErr.Error(), ErrorType: ClassifyError(rescopeErr),
			})
		}
	}()
	reportProgress("Testing cluster connectivity...")
	t := time.Now()
	connCtx, connCancel := context.WithTimeout(operation, connectionTestOperationTimeout())
	defer connCancel()
	if err := TestClusterConnection(connCtx); err != nil {
		elapsed := time.Since(rescopeStart).Truncate(time.Millisecond)
		log.Printf("[ops] Namespace rescope FAILED at connectivity test: %v (%v since rescope start)", err, elapsed)
		errorlog.Record("namespace-rescope", "error",
			"stage=TestClusterConnection namespace=%q elapsed=%v: %v", safeNamespace, elapsed, err)
		return false, fmt.Errorf("cluster connection failed: %w", err)
	}
	log.Printf("[ops] Cluster connectivity verified (%v)", time.Since(t))

	reportProgress("Stopping caches...")
	t = time.Now()
	ResetAllSubsystems()
	logTiming("   [ops] ResetAllSubsystems: %v", time.Since(t))
	build = newCandidateOnCurrentClients(namespace)

	superseded := func() error {
		return fmt.Errorf("namespace rescope to %q superseded by a newer operation", namespace)
	}
	// Cache initialization has its own deadline. Admission belongs to the
	// outer operation after a successful build.
	initCtx, initCancel := context.WithTimeout(operation, ContextSwitchTimeout)
	defer initCancel()
	t = time.Now()
	err := openCandidate(operation, build, func() error {
		if err := build.InitSubsystems(initCtx, reportProgress); err != nil {
			elapsed := time.Since(rescopeStart).Truncate(time.Millisecond)
			log.Printf("[ops] Namespace rescope FAILED at subsystem init: %v (%v since rescope start)", err, elapsed)
			errorlog.Record("namespace-rescope", "error",
				"stage=InitAllSubsystems namespace=%q elapsed=%v: %v", safeNamespace, elapsed, err)
			if currentOperationGen() != myGen {
				return superseded()
			}
			return fmt.Errorf("subsystem init failed: %w", err)
		}
		logTiming("   [ops] InitAllSubsystems: %v", time.Since(t))
		return nil
	}, func() error {
		if currentOperationGen() != myGen {
			return superseded()
		}
		reportProgress("Building topology...")
		log.Printf("[ops] Namespace rescope to %q COMPLETE (%v total)", safeNamespace, time.Since(rescopeStart))
		return nil
	})
	return err == nil, err
}
