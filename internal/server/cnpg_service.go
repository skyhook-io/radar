package server

import (
	"context"
	"log"
	"net/http"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	cnpgsvc "github.com/skyhook-io/radar/internal/cnpg"
	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/featureaccess"
	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	bp "github.com/skyhook-io/radar/pkg/audit"
)

type cnpgReadAdapter struct {
	*cnpgsvc.Reader
	dynamic       dynamic.Interface
	config        *rest.Config
	actionContext string
	captured      bool
	promClient    *prometheuspkg.Client
}

func (s *Server) cnpgActionClients(r *http.Request, req integration.ActionRequest) (cnpgsvc.ActionClients, error) {
	reader := s.cnpgReader(r)
	if reader.dynamic == nil {
		return cnpgsvc.ActionClients{}, integration.RefuseAction(http.StatusServiceUnavailable, integration.ActionCodeUnavailable, "cluster client not available — check cluster connection")
	}
	if err := integration.CheckReviewedContext(req.ReviewedContext, reader.actionContext); err != nil {
		return cnpgsvc.ActionClients{}, err
	}
	return cnpgsvc.ActionClients{Dynamic: reader.dynamic, Typed: reader.Clients.Typed, Exec: reader.Clients.Exec}, nil
}

func (s *Server) requireCNPGReader(w http.ResponseWriter, r *http.Request) (*cnpgReadAdapter, bool) {
	reader := s.cnpgReader(r)
	if !reader.captured {
		s.writeError(w, http.StatusServiceUnavailable, "cluster connection is changing; try again")
		return nil, false
	}
	return reader, true
}

func (s *Server) writeCNPGMetricsResponse(w http.ResponseWriter, reader *cnpgReadAdapter, response any) {
	if reader.promClient != nil && reader.promClient.Closed() {
		s.writeError(w, http.StatusServiceUnavailable, prometheuspkg.ConnectionClosedMessage)
		return
	}
	s.writeJSON(w, response)
}

func (s *Server) cnpgReader(r *http.Request) *cnpgReadAdapter {
	var cache *k8s.ResourceCache
	var discovery *k8s.ResourceDiscovery
	var dynamicCache *k8s.DynamicResourceCache
	var operation context.Context
	var identity, clusterContext, target string
	var connected, forced bool
	adapter := &cnpgReadAdapter{Reader: &cnpgsvc.Reader{}}
	stillBound := true
	adapter.captured = k8s.CaptureClusterReads(func() {
		if stillBound = k8s.StillBound(r.Context()); !stillBound {
			return
		}
		operation = k8s.OperationContext()
		conn := k8s.BoundOrCurrent(r.Context())
		cache, discovery, dynamicCache = conn.ResourceCache(), conn.Discovery(), conn.DynamicResourceCache()
		connected = k8s.IsConnected()
		identity, clusterContext = cnpgRuntimeIdentity(r), k8s.TimelineClusterContext(conn.ContextName())
		forced, target = k8s.ForceNamespaceScope, conn.NamespaceScopeTarget()
		adapter.promClient = connectionruntime.SetFor(conn).Metrics
		adapter.dynamic, adapter.actionContext = conn.Dynamic(), clusterContext
		adapter.config = conn.ConfigCopy()
		adapter.Clients.Typed = conn.ClientInterface()
		adapter.Clients.ClusterDone = operation.Done()
	}) && stillBound
	if user := auth.UserFromContext(r.Context()); user != nil {
		adapter.dynamic, adapter.Clients.Typed = nil, nil
		if adapter.config != nil {
			adapter.config = k8s.UserRESTConfig(adapter.config, user)
			var err error
			adapter.Clients.Typed, err = kubernetes.NewForConfig(adapter.config)
			if err != nil {
				adapter.Clients.Typed = nil
				log.Printf("[auth] Failed to build CNPG typed client for %s: %v", k8s.SanitizeForLog(user.Username), err)
			}
			adapter.dynamic, err = dynamic.NewForConfig(adapter.config)
			if err != nil {
				adapter.dynamic = nil
				log.Printf("[auth] Failed to build CNPG dynamic client for %s: %v", k8s.SanitizeForLog(user.Username), err)
			}
		}
	}
	adapter.Clients.Proxy = cnpgRuntimeClient(adapter.config)
	adapter.Clients.Exec = cnpgsvc.NewExec(adapter.Clients.Typed, adapter.config)
	if k8s.ForceDisableExec {
		// Session reads and cancel/terminate actions run psql through this
		// client; a forbidden error surfaces as "exec denied" in both.
		adapter.Clients.Exec = func(context.Context, string, string, string, []string, string) ([]byte, error) {
			return nil, errExecDisabled
		}
	}
	current := func() bool { return operation != nil && operation.Err() == nil }
	boundBudget := func(ctx context.Context) *syncBudget {
		budget := newSyncBudget(ctx)
		budget.bound, budget.discovery, budget.dynamicCache = true, discovery, dynamicCache
		return budget
	}
	budget := boundBudget(r.Context())
	auditConfig := getAuditConfig()
	clients := adapter.Clients
	promClient := adapter.promClient
	adapter.Reader = &cnpgsvc.Reader{
		ClusterContext: clusterContext,
		Identity:       identity,
		Metrics: cnpgsvc.Metrics{
			Closed: func() bool { return promClient != nil && promClient.Closed() },
			Connection: func(ctx context.Context) (bool, error) {
				if promClient == nil {
					return false, nil
				}
				_, _, err := promClient.EnsureConnected(ctx)
				return true, err
			},
			PVCUsage: promClient.QueryPVCUsage, CNPGScope: promClient.ResolveCNPGScope, PVCScope: promClient.ResolvePVCScope,
			History: promClient.QueryCNPGHistory, FleetLag: promClient.QueryCNPGFleetLag, FleetSlots: promClient.QueryCNPGFleetSlots, DiskGrowth: promClient.QueryCNPGDiskGrowth,
		},
		Access: cnpgsvc.Access{
			CanRead: func(ctx context.Context, group, resource, namespace, verb string) bool {
				if !current() {
					return false
				}
				allowed := s.canRead(r.WithContext(ctx), group, resource, namespace, verb)
				return current() && allowed
			},
			Permission: func(ctx context.Context, grant auth.Grant) string {
				if !current() {
					return integration.PermissionDenied
				}
				permission := s.grantPermission(r.WithContext(ctx), grant)
				if !current() {
					return integration.PermissionDenied
				}
				return permission
			},
			MetricsRead: func(ctx context.Context, group, resource, namespace, verb string) bool {
				if !current() {
					return false
				}
				allowed := s.prometheusAuthGate(r.WithContext(ctx), group, resource, namespace, verb)
				return current() && allowed
			},
		},
		Observations: cnpgsvc.Observations{
			FilterAudit: func(results *bp.ScanResults) *bp.ScanResults {
				if featureDisabled(r.Context(), featureaccess.FeatureChecks) {
					return nil
				}
				return applyAuditSettings(results, auditConfig)
			},
			WorkspaceRead: func(ctx context.Context, cache *k8s.ResourceCache, k integration.WorkspaceKind, namespaces, groups []string) (integration.KindAccess, []*unstructured.Unstructured) {
				if !current() {
					return integration.KindAccess{State: integration.KindCoverageSyncing}, nil
				}
				access, items := s.readWorkspaceKind(r.WithContext(ctx), cache, k, namespaces, groups, budget)
				if !current() {
					return integration.KindAccess{State: integration.KindCoverageSyncing}, nil
				}
				return access, items
			},
			Issues: func(ctx context.Context, namespaces []string) []issues.Issue {
				if !current() {
					return nil
				}
				rows := s.cnpgIssueRows(r.WithContext(ctx), namespaces)
				if !current() {
					return nil
				}
				return rows
			},
			Cache: cache, Discovery: discovery, Connected: connected,
			Cluster: func(ctx context.Context, namespace, name string, grants ...auth.Grant) (*k8s.ResourceCache, *unstructured.Unstructured, error) {
				if !connected || !current() {
					return nil, nil, cnpgsvc.ErrCNPGDisconnected
				}
				if err := s.authorizeCNPGCachedRead(r.WithContext(ctx), namespace, "clusters", grants...); err != nil {
					return nil, nil, err
				}
				if cache == nil {
					return nil, nil, &cnpgsvc.ReadFailure{Status: http.StatusServiceUnavailable, Message: "resource cache not available"}
				}
				if !current() {
					return nil, nil, cnpgsvc.ErrCNPGDisconnected
				}
				objects, err := listDynamicSyncedWithin(ctx, cache, "Cluster", cnpgsvc.Group, namespace, boundBudget(ctx))
				obj, err := cnpgsvc.SelectCluster(objects, err, namespace, name)
				obj, err = cnpgCachedResourceResult(obj, err, "Cluster", namespace, name)
				if !current() {
					return nil, nil, cnpgsvc.ErrCNPGDisconnected
				}
				return cache, obj, err
			},
			OperatorScope: func(ctx context.Context) []string {
				if !current() {
					return []string{}
				}
				var requested []string
				if forced {
					if target == "" {
						return []string{}
					}
					requested = []string{target}
				}
				namespaces := s.getUserNamespaces(r.WithContext(ctx), requested)
				if !current() {
					return []string{}
				}
				return namespaces
			},
			TypedScope: func(ctx context.Context, cache *k8s.ResourceCache, namespaces []string, group, resource string) (integration.KindAccess, []string) {
				if !current() {
					return integration.KindAccess{State: integration.KindCoverageSyncing}, []string{}
				}
				access, read := s.typedKindScopeWithCandidates(r.WithContext(ctx), cache, namespaces, group, resource, func() []string { return namespaceNamesInCache(cache) })
				if !current() {
					return integration.KindAccess{State: integration.KindCoverageSyncing}, []string{}
				}
				return access, read
			},
			DynamicList: func(ctx context.Context, cache *k8s.ResourceCache, kind, group, namespace string) ([]*unstructured.Unstructured, error) {
				if !current() {
					return nil, integration.ErrDynamicNotSynced
				}
				return listDynamicSyncedWithin(ctx, cache, kind, group, namespace, boundBudget(ctx))
			},
		},
		Clients: clients,
	}
	return adapter
}
