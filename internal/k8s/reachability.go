package k8s

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"k8s.io/client-go/rest"
)

// ErrClusterUnreachable refuses a write while the serving connection's API
// server doesn't answer reachability checks. Nothing was sent.
var ErrClusterUnreachable = errors.New("cluster API server unreachable")

// reachabilitySettings is how admissions watch their API server; nil until
// the binary opts in, because test fixtures admit connections to invented
// hosts and must not see them flagged mid-run.
var reachabilitySettings atomic.Pointer[reachabilityConfig]

type reachabilityConfig struct {
	interval time.Duration
	recheck  time.Duration
	// Never runs an exec or auth-provider plugin (a hung plugin holds
	// client-go's credential lock): credential-free in kubeconfig mode, and
	// uses the ServiceAccount bearer token over verified HTTPS in-cluster.
	// Any non-gateway HTTP response (anything except 502/503/504) counts as
	// reachable, leaving credential loss to the auth pipeline.
	probe func(context.Context, *rest.Config) error
}

// Informers retry a dead endpoint silently and the cache keeps serving its
// last state, so nothing else tells Radar its API server went away. Two missed
// checks in a row flag it; while checks fail they run more often so the flag
// clears soon after the server answers again.
const reachabilityFailuresToFlag = 2

// EnableReachabilityChecks makes every later admission watch its API server.
// Called once at startup, before the first admission.
func EnableReachabilityChecks() {
	reachabilitySettings.Store(&reachabilityConfig{
		interval: 15 * time.Second,
		recheck:  5 * time.Second,
		probe:    defaultReachabilityProbe,
	})
}

// defaultReachabilityProbe is the endpoint probe auth recovery uses, except
// that a gateway's 502, 503 or 504 counts as unreachable: a proxy in front of
// the API server answers those when its upstream is gone.
func defaultReachabilityProbe(ctx context.Context, probeConfig *rest.Config) error {
	status, err := probeEndpoint(ctx, probeConfig)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return fmt.Errorf("API endpoint answered %d", status)
	}
	return nil
}

// reachabilityProbeConfig starts from the credential-free endpointProbeConfig
// so an exec or auth-provider plugin can never hang client-go's credential
// lock, and keeps the ServiceAccount bearer token over verified HTTPS when
// conn uses Radar's own in-cluster ServiceAccount. Reading conn directly
// avoids clientMu, so a slow kubeconfig refresh cannot stall liveness checks.
func reachabilityProbeConfig(conn *Connection) (*rest.Config, error) {
	config := conn.Config()
	probeConfig, err := endpointProbeConfig(config)
	if err != nil {
		return nil, err
	}
	if conn.ownServiceAccount &&
		config.ExecProvider == nil &&
		config.AuthProvider == nil &&
		!probeConfig.Insecure &&
		strings.HasPrefix(probeConfig.Host, "https://") {
		if config.BearerTokenFile != "" {
			probeConfig.BearerTokenFile = config.BearerTokenFile
		} else {
			probeConfig.BearerToken = config.BearerToken
		}
	}
	return probeConfig, nil
}

// watchReachability checks one admission's API server until the admission
// retires, and publishes whether it answers. It never changes the connection
// state: the admission keeps serving its caches whether or not the server
// answers, and credential loss stays with the auth pipeline.
func watchReachability(conn *Connection, id string, done <-chan struct{}, settings reachabilityConfig) {
	config, err := reachabilityProbeConfig(conn)
	if err != nil {
		return
	}
	failures := 0
	timer := time.NewTimer(jitter(settings.interval))
	defer timer.Stop()
	for {
		select {
		case <-done:
			return
		case <-timer.C:
		}
		err := probeReachability(settings.probe, config, done)
		select {
		case <-done:
			return
		default:
		}
		switch {
		case err == nil:
			failures = 0
		case errors.Is(err, errProbeSetup):
			// Never reached the endpoint: no evidence either way.
		default:
			failures++
		}
		flagged := failures >= reachabilityFailuresToFlag
		if err == nil || flagged {
			setAPIUnreachable(id, flagged)
		}
		next := settings.interval
		if failures > 0 {
			next = settings.recheck
		}
		timer.Reset(jitter(next))
	}
}

func probeReachability(probe func(context.Context, *rest.Config) error, config *rest.Config, done <-chan struct{}) error {
	ctx, cancel := context.WithTimeout(context.Background(), runtimeAuthEndpointProbeTimeout)
	defer cancel()
	go func() {
		select {
		case <-done:
			cancel()
		case <-ctx.Done():
		}
	}()
	return probe(ctx, config)
}

// jitter spreads checks by up to a fifth so replicas behind one API server
// don't probe in lockstep.
func jitter(d time.Duration) time.Duration {
	return d - d/10 + time.Duration(rand.Int64N(int64(d/5)+1))
}

// setAPIUnreachable records whether admission id's API server answers, while
// that admission is still serving, and republishes the status if it changed.
func setAPIUnreachable(id string, unreachable bool) {
	connectionStatusMu.Lock()
	if serving == nil || serving.id != id || !serving.apiUnreachableSince.IsZero() == unreachable {
		connectionStatusMu.Unlock()
		return
	}
	if unreachable {
		serving.apiUnreachableSince = time.Now().UTC()
	} else {
		serving.apiUnreachableSince = time.Time{}
	}
	status, changed := updateConnectionStatusLocked(connectionStatus)
	connectionStatusMu.Unlock()
	// Observers only: reachability is not a lifecycle transition, so the auth
	// pipeline's connected/disconnected hooks must not run for it.
	if changed {
		notifyConnectionChange(status)
	}
}

// APIUnreachable reports whether this admission's API server has stopped
// answering reachability checks. False once the admission has retired.
func (a Admission) APIUnreachable() bool {
	connectionStatusMu.RLock()
	defer connectionStatusMu.RUnlock()
	return a.conn != nil && a.conn.id == a.id && !a.conn.apiUnreachableSince.IsZero()
}

// apiUnreachableSinceLocked is the published value of APIUnreachableSince for
// status: set only while the serving connection is connected and flagged.
func apiUnreachableSinceLocked(status ConnectionStatus) string {
	if status.State != StateConnected || serving == nil || serving.apiUnreachableSince.IsZero() {
		return ""
	}
	return serving.apiUnreachableSince.Format(time.RFC3339)
}
