package connectionruntime

import (
	"context"
	"errors"
	"log"
	"reflect"
	"slices"

	"github.com/skyhook-io/radar/internal/argocd"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/connections"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/loki"
	"github.com/skyhook-io/radar/internal/opencost"
	"github.com/skyhook-io/radar/internal/openobserve"
	"github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/internal/substrate"
	"github.com/skyhook-io/radar/internal/traffic"
	"github.com/skyhook-io/radar/internal/upgrade"
	"github.com/skyhook-io/radar/pkg/argoapi"
	"github.com/skyhook-io/radar/pkg/prom"
)

type Set struct {
	Metrics          *prometheus.Client
	Substrate        *substrate.Manager
	ArgoCD           *argocd.Manager
	Traffic          *traffic.Manager
	Cost             *opencost.Manager
	Currency         *opencost.CurrencyResolver
	Helm             *helm.UninstallMemo
	Upgrade          *upgrade.Memo
	Loki             *loki.Client
	settings         Settings
	observe          *openobserve.Activator
	unavailableScans *prometheus.RightsizingScanManager
}

type Settings struct {
	observeTarget                      openobserve.Target
	observeConfig                      *config.OpenObserveConfig
	scopeCleared                       bool
	Metrics                            prom.Connection
	MetricsError                       error
	ArgoCD                             argoapi.Connection
	ArgoError                          error
	ArgoEnv                            bool
	ArgoTokenContext, ArgoTokenBinding string
	Cost                               opencost.ManagerConfig
	CostError                          error
	CostEnv                            bool
	Currency                           string
	Scope                              prom.WorkloadMetricsScope
	BeylaSelector                      string
	Loki                               prom.Connection
	LokiError                          error
	relay                              *prometheus.RelayConfig
}

func SetFor(conn *k8s.Connection) Set {
	if s := ownedSetFor(conn); s != nil {
		return *s
	}
	return Set{}
}

func ownedSetFor(conn *k8s.Connection) *Set {
	s, _ := conn.Integrations().(*Set)
	return s
}

func (s Set) ArgoSettingsError() error { return s.settings.ArgoError }

func Capture(ctx context.Context) Set { return SetFor(k8s.BoundOrCurrent(ctx)) }

func CaptureMetrics(ctx context.Context) (*prometheus.Client, error) {
	return Capture(ctx).MetricsClient()
}

func (s Set) MetricsClient() (*prometheus.Client, error) {
	if err := s.settings.metricsError(); err != nil {
		return nil, err
	}
	if s.Metrics == nil {
		return nil, prometheus.ErrPrometheusUnavailable
	}
	return s.Metrics, nil
}

func (s Set) MetricsAvailability(ctx context.Context) prometheus.AvailabilityState {
	if client, err := s.MetricsClient(); err == nil {
		return client.Availability(ctx)
	} else if errors.Is(err, prometheus.ErrPrometheusUnavailable) {
		return prometheus.AvailabilityState{State: prometheus.AvailabilityAbsent}
	} else {
		return prometheus.AvailabilityState{State: prometheus.AvailabilityConfiguredFailed, Err: err}
	}
}

func (s Set) RightsizingScans() *prometheus.RightsizingScanManager {
	if s.Metrics != nil {
		return s.Metrics.RightsizingScans()
	}
	return s.unavailableScans
}

func (r *Runtime) build(conn *k8s.Connection, settings Settings, previous *Set, rebuild []config.Integration) *Set {
	if previous == nil {
		previous = &Set{Helm: helm.NewUninstallMemo(), Upgrade: upgrade.NewMemo()}
	}
	s := *previous
	s.settings = settings
	if s.Substrate == nil {
		target, targetErr := k8s.ProfileTargetFor(conn)
		s.Substrate = substrate.NewManager(r.SubstrateStore, substrate.Kube{
			Client: conn.ClientInterface(), Config: conn.Config(), Context: conn.ContextName(),
			Binding: target.Binding, Fingerprint: target.Fingerprint, TargetError: targetErr,
			Forwards: conn.PortForwards(), KagentServed: func() bool { return substrate.ServesKagent(conn) },
		}, r.SubstrateInstallation.Settings)
	}
	old := previous.settings
	inCluster := k8s.IsInCluster()
	newMetrics := previous.Traffic == nil || slices.Contains(rebuild, config.IntegrationMetrics) || !reflect.DeepEqual(settings.Metrics, old.Metrics) ||
		errorText(settings.metricsError()) != errorText(old.metricsError()) || !sameRelayBackend(settings.relay, old.relay) ||
		!reflect.DeepEqual(settings.Scope, old.Scope) || settings.scopeCleared != old.scopeCleared ||
		!previous.observe.SameActivation(settings.observeTarget, old.observeConfig, settings.observeConfig)
	if newMetrics {
		s.Metrics, s.observe, s.unavailableScans = nil, nil, nil
		if err := settings.metricsError(); err != nil {
			s.unavailableScans = prometheus.NewUnavailableRightsizingScans(err)
		} else {
			s.Metrics = prometheus.NewClient(conn.ClientInterface(), conn.Config(), conn.ContextName(), conn.PortForwards(), inCluster, conn.ResourceCache())
			s.Metrics.Configure(settings.Metrics.URL, settings.Metrics.Headers)
			if settings.scopeCleared {
				s.Metrics.NoteWorkloadScopeCleared()
			}
			if settings.Scope.SingleCluster || len(settings.Scope.ClusterLabels) != 0 {
				_ = s.Metrics.SetWorkloadMetricsScope(settings.Scope, settings.BeylaSelector)
			}
			if settings.relay != nil {
				_ = s.Metrics.EnableRelay(*settings.relay)
			} else if settings.observeConfig != nil && settings.observeTarget.Client != nil {
				s.observe = openobserve.NewConnectionActivator(s.Metrics, s.Metrics.Lifetime())
			}
		}
		s.Traffic = traffic.NewConnectionManager(conn, s.Metrics, settings.metricsError(), settings.BeylaSelector)
		s.Traffic.PreferSource(previous.Traffic.SourcePreference())
	}
	if previous.ArgoCD == nil || slices.Contains(rebuild, config.IntegrationArgoCD) || settings.ArgoCD != old.ArgoCD ||
		settings.ArgoTokenBinding != old.ArgoTokenBinding || settings.ArgoTokenContext != old.ArgoTokenContext ||
		errorText(settings.ArgoError) != errorText(old.ArgoError) || settings.ArgoEnv != old.ArgoEnv {
		s.ArgoCD = argocd.NewConnectionManager(conn, inCluster, conn.ContextBinding())
		switch {
		case settings.ArgoError != nil:
			s.ArgoCD.SeedFromEnvFailed(settings.ArgoError.Error())
		case settings.ArgoEnv:
			s.ArgoCD.SeedFromEnv(settings.ArgoCD.URL, settings.ArgoCD.Token, settings.ArgoCD.InsecureTLS, settings.ArgoTokenContext, settings.ArgoTokenBinding)
		default:
			s.ArgoCD.RestoreConfig(settings.ArgoCD.URL, settings.ArgoCD.Token, settings.ArgoCD.InsecureTLS, settings.ArgoTokenContext, settings.ArgoTokenBinding)
		}
	}
	if newMetrics || previous.Cost == nil || slices.Contains(rebuild, config.IntegrationCost) || settings.Cost != old.Cost ||
		errorText(settings.CostError) != errorText(old.CostError) || settings.CostEnv != old.CostEnv {
		s.Cost = opencost.NewManager(conn, inCluster, s.Metrics, settings.metricsError())
		if err := s.Cost.ConfigureResolved(settings.Cost, settings.CostEnv, settings.CostError); err != nil {
			// An invalid credential must never leave a fresh manager in Auto.
			// Keep the existing fallback for uncredentialed legacy settings.
			if settings.CostEnv || settings.CostError != nil || settings.Cost.APIKey != "" {
				if settings.CostError != nil {
					err = settings.CostError
				} else if !settings.CostEnv {
					err = &connections.SettingsError{Kind: config.IntegrationCost, Err: err}
				}
				_ = s.Cost.ConfigureResolved(opencost.ManagerConfig{}, settings.CostEnv, err)
			} else {
				log.Printf("[opencost] Invalid cost source configuration: %v", err)
			}
		}
	}
	if previous.Loki == nil || slices.Contains(rebuild, config.IntegrationLoki) || !reflect.DeepEqual(settings.Loki, old.Loki) ||
		errorText(settings.LokiError) != errorText(old.LokiError) {
		s.Loki = loki.NewClient(conn, settings.Loki, settings.LokiError)
	}
	if s.Cost != previous.Cost || settings.Currency != old.Currency {
		s.Currency = opencost.NewConnectionCurrencyResolver(settings.Currency, conn, s.Cost, s.Metrics)
	}
	return &s
}

func (s Settings) metricsError() error {
	if s.relay == nil {
		return s.MetricsError
	}
	return nil
}

func sameRelayBackend(a, b *prometheus.RelayConfig) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Key == b.Key
}

func (s *Set) start(previous *Set) {
	if previous == nil || previous.Metrics != s.Metrics {
		s.Metrics.Prewarm()
		if s.observe != nil {
			go s.observe.ApplyConfig(s.settings.observeTarget, s.settings.observeConfig)
		}
	}
	if s.ArgoCD != nil && (previous == nil || previous.ArgoCD != s.ArgoCD) {
		s.ArgoCD.Prewarm()
	}
}

func (s *Set) closeDisplaced(kept *Set) {
	if s == nil {
		return
	}
	if kept == nil {
		kept = &Set{}
	}
	if s.Substrate != kept.Substrate {
		_ = s.Substrate.Close()
	}
	if s.Traffic != nil && s.Traffic != kept.Traffic {
		_ = s.Traffic.Close()
	}
	if s.Cost != kept.Cost {
		_ = s.Cost.Close()
	}
	if s.ArgoCD != kept.ArgoCD {
		_ = s.ArgoCD.Close()
	}
	if s.Loki != kept.Loki {
		_ = s.Loki.Close()
	}
	if s.unavailableScans != nil && s.unavailableScans != kept.unavailableScans {
		s.unavailableScans.Close()
	}
	if s.Metrics != kept.Metrics {
		_ = s.Metrics.Close()
	}
}

func (s *Set) Close() error {
	s.closeDisplaced(nil)
	return nil
}

func HelmMemoFor(conn *k8s.Connection) *helm.UninstallMemo {
	if set, ok := conn.Integrations().(*Set); ok {
		return set.Helm
	}
	return nil
}
