package k8s

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/pkg/k8score"
)

var secretsGVR = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}

// Under --secret-access=manual a cluster admin grants Radar Secrets with
// their own Roles, and can change them at any time. Radar's informers are
// built from the startup probe, so a grant or revoke made later is picked up
// by re-running that probe and rebuilding the connection when the set of
// namespaces changed: a revoked namespace then stops being served.
const (
	manualSecretRecheckInterval = 5 * time.Minute
	// manualSecretNamespacePoll compares the cached namespace list, with no
	// API call, so a new namespace is checked without waiting for the timer.
	manualSecretNamespacePoll = 15 * time.Second
)

// allSecretNamespaces stands for cluster-wide Secret collection in a set.
const allSecretNamespaces = "*"

var manualSecretWatchStarted atomic.Bool

// StartManualSecretWatch starts the re-check loop once per process. It does
// nothing unless --secret-access=manual.
func StartManualSecretWatch() {
	if !ManualSecretAccess || !manualSecretWatchStarted.CompareAndSwap(false, true) {
		return
	}
	go runManualSecretWatch()
}

func runManualSecretWatch() {
	recheck := time.NewTicker(manualSecretRecheckInterval)
	defer recheck.Stop()
	poll := time.NewTicker(manualSecretNamespacePoll)
	defer poll.Stop()
	var seen []string
	for {
		check := productionManualSecretCheck()
		select {
		case <-recheck.C:
		case <-poll.C:
			names, ok := cachedNamespaceNames(Current().ResourceCache())
			if !ok {
				continue
			}
			slices.Sort(names)
			var added []string
			if seen != nil {
				for _, ns := range names {
					if !slices.Contains(seen, ns) {
						added = append(added, ns)
					}
				}
			}
			seen = names
			if len(added) == 0 {
				continue
			}
			// Only a new namespace can hold a grant the last full check
			// missed: probe those, not every namespace again.
			conn := Current()
			check.probe = func(ctx context.Context, current []string) (manualSecretScan, bool) {
				return conn.manualSecretNewNamespacesScan(ctx, conn.Dynamic(), current, added)
			}
		}
		recheckManualSecretAccess(context.Background(), check)
	}
}

// manualSecretCheck is what one re-check reads and does, so tests can drive
// it without a cluster.
type manualSecretCheck struct {
	// collected is the set the serving caches collect Secrets in; ok is
	// false when nothing is serving.
	collected func() (namespaces []string, ok bool)
	// probe scans where Radar may collect Secrets now, including current, the
	// namespaces it collects them in; ok is false when it could not run.
	probe func(ctx context.Context, current []string) (scan manualSecretScan, ok bool)
	// reconnect rebuilds the connection, using scan as the rebuild's
	// manual Secret scan.
	reconnect func(scan manualSecretScan) error
}

// recheckManualSecretAccess rebuilds the connection when the namespaces Radar
// may collect Secrets in differ from the ones it collects. Returns whether it
// asked for a rebuild.
func recheckManualSecretAccess(ctx context.Context, check manualSecretCheck) bool {
	current, ok := check.collected()
	if !ok {
		return false
	}
	scan, ok := check.probe(ctx, current)
	if !ok {
		return false
	}
	// Only definite answers count: a namespace the scan missed would read as
	// a revoke.
	scan, ok = scan.settle(current)
	if !ok {
		return false
	}
	added, removed := diffNamespaceSets(current, scan.collected())
	if len(added) == 0 && len(removed) == 0 {
		return false
	}
	log.Printf("[secrets] Radar's Secret access changed (rbac.secretAccess: manual): added %s, removed %s; reloading its caches",
		describeNamespaceSet(added), describeNamespaceSet(removed))
	if err := check.reconnect(scan); err != nil {
		log.Printf("[secrets] Reloading after a Secret access change failed: %v", err)
	}
	return true
}

func diffNamespaceSets(current, next []string) (added, removed []string) {
	for _, ns := range next {
		if !slices.Contains(current, ns) {
			added = append(added, ns)
		}
	}
	for _, ns := range current {
		if !slices.Contains(next, ns) {
			removed = append(removed, ns)
		}
	}
	return added, removed
}

func describeNamespaceSet(namespaces []string) string {
	if len(namespaces) == 0 {
		return "none"
	}
	out := make([]string, len(namespaces))
	for i, ns := range namespaces {
		if ns == allSecretNamespaces {
			out[i] = "every namespace"
		} else {
			out[i] = SanitizeForLog(ns)
		}
	}
	return strings.Join(out, ", ")
}

// collectedSecretNamespaces is the set a cache collects Secrets in.
func collectedSecretNamespaces(rc *ResourceCache) []string {
	if rc.KindReadinessFor(k8score.Secrets) == KindUnavailable {
		return []string{}
	}
	namespaces := rc.KindNamespaces(k8score.Secrets)
	if namespaces == nil {
		return []string{allSecretNamespaces}
	}
	return namespaces
}

func productionManualSecretCheck() manualSecretCheck {
	conn := Current()
	var status ConnectionStatus
	var gen uint64
	return manualSecretCheck{
		collected: func() ([]string, bool) {
			status = GetConnectionStatus()
			gen = currentOperationGen()
			rc := conn.ResourceCache()
			if status.State != StateConnected || rc == nil || conn != Current() {
				return nil, false
			}
			return collectedSecretNamespaces(rc), true
		},
		probe: func(ctx context.Context, current []string) (manualSecretScan, bool) {
			return conn.manualSecretRecheckScan(ctx, conn.Dynamic(), current)
		},
		reconnect: func(scan manualSecretScan) error {
			handOff := &handedOffSecretScan{key: conn.secretScanKey(), scan: scan}
			pendingManualSecretScan.Store(handOff)
			defer pendingManualSecretScan.CompareAndSwap(handOff, nil)
			return reloadAfterSecretAccessChange(status.Context, gen)
		},
	}
}

// reloadAfterSecretAccessChange rebuilds the connection and, when that fails
// after the serving connection was retired, marks it disconnected with the
// error. This watch only runs while connected, so without that Radar would
// stay "connecting" with nothing to retry it; disconnected hands it to the
// usual retry. A newer operation owns the status instead.
func reloadAfterSecretAccessChange(contextName string, gen uint64) error {
	if !IsInCluster() {
		// As a local Retry does: a checked switch publishes its own failure
		// under the operation it started.
		return performContextSwitch(contextName, gen, true, &checkedSwitch{ctx: context.Background()})
	}
	// This rebuild runs no connectivity check, and the API server may have been
	// upgraded since the last one.
	InvalidateServerVersionCache()
	err := getRuntimeAuthReconnect()(contextName, gen)
	if err != nil && !errors.Is(err, ErrReconnectSuperseded) {
		publishFailedManualSecretReload(contextName, gen, err)
	}
	return err
}

// publishFailedManualSecretReload publishes a failed in-cluster reload, which
// starts no operation of its own, unless a newer operation started since.
func publishFailedManualSecretReload(contextName string, gen uint64, err error) {
	contextOpMu.Lock()
	defer contextOpMu.Unlock()
	if currentOperationGen() != gen {
		return
	}
	SetConnectionStatus(ConnectionStatus{State: StateDisconnected, Context: contextName, Error: err.Error(), ErrorType: ClassifyError(err)})
}

// manualSecretRecheckScan scans what startup would, plus current, the
// namespaces Radar collects Secrets in now. Without permission to list
// namespaces startup falls back to the operator-named ones; current keeps a
// revoked grant outside those visible to the re-check.
func (c *Connection) manualSecretRecheckScan(ctx context.Context, dyn dynamic.Interface, current []string) (manualSecretScan, bool) {
	inputs := c.namespaceListInputs()
	if dyn == nil || inputs.forceNamespace && inputs.target == "" {
		return manualSecretScan{}, false
	}
	if inputs.forceNamespace {
		return c.scanManualSecretAccess(ctx, dyn, inputs, nil, []string{inputs.target}, nil), true
	}
	fallback, _ := mergeScopeCandidateLists(c.contextNamespace, inputs.candidates, nil, false)
	for _, ns := range current {
		if ns != allSecretNamespaces && !slices.Contains(fallback, ns) {
			fallback = append(fallback, ns)
		}
	}
	// The namespaces Radar collects Secrets in go first: if the scan runs out
	// of time, a revoked grant still gets its answer.
	return c.scanManualSecretAccess(ctx, dyn, inputs, fallback, nil, current), true
}

// manualSecretNewNamespacesScan probes only added, namespaces that appeared
// since the last poll. ok is false when that can't change anything: Radar
// already collects Secrets everywhere, or --namespace-scope pins one
// namespace, which the full re-check covers.
func (c *Connection) manualSecretNewNamespacesScan(ctx context.Context, dyn dynamic.Interface, current, added []string) (manualSecretScan, bool) {
	if dyn == nil || len(added) == 0 || slices.Contains(current, allSecretNamespaces) || c.namespaceListInputs().forceNamespace {
		return manualSecretScan{}, false
	}
	scanCtx, cancel := manualSecretScanContext(ctx, len(added))
	defer cancel()
	scan := probeSecretNamespaces(scanCtx, dyn, added, true)
	scan.onlyNamespaces = true
	return scan, true
}

// A re-check that finds a change hands its scan to the rebuild it
// starts. Scanning every namespace again would cost the rebuild minutes on a
// large cluster, and could come back short.
type handedOffSecretScan struct {
	key  secretScanKey
	scan manualSecretScan
}

// secretScanKey is what a manual scan was computed for. Another rebuild that
// starts first, such as a --namespace-scope change, has a different key and
// scans for itself.
type secretScanKey struct {
	contextName    string
	forceNamespace bool
	target         string
}

func (c *Connection) secretScanKey() secretScanKey {
	inputs := c.namespaceListInputs()
	return secretScanKey{contextName: c.ContextName(), forceNamespace: inputs.forceNamespace, target: inputs.target}
}

var pendingManualSecretScan atomic.Pointer[handedOffSecretScan]

// takeManualSecretScan returns the scan handed off for c's context and
// namespace scope, once.
func takeManualSecretScan(c *Connection) *manualSecretScan {
	h := pendingManualSecretScan.Load()
	if h == nil || h.key != c.secretScanKey() || !pendingManualSecretScan.CompareAndSwap(h, nil) {
		return nil
	}
	return &h.scan
}
