package server

import (
	"cmp"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	gatewayRoutesResponseLimit = 100
)

var gatewayRouteKindSpecs = []struct {
	kind   string
	plural string
}{
	{kind: "HTTPRoute", plural: "httproutes"},
	{kind: "GRPCRoute", plural: "grpcroutes"},
	{kind: "TCPRoute", plural: "tcproutes"},
	{kind: "TLSRoute", plural: "tlsroutes"},
	{kind: "UDPRoute", plural: "udproutes"},
}

type gatewayRouteRef struct {
	Kind      string `json:"kind"`
	Group     string `json:"group"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type gatewayRouteVerdictRow struct {
	Route    gatewayRouteRef `json:"route"`
	Listener string          `json:"listener,omitempty"`
	Port     *int64          `json:"port,omitempty"`
	State    string          `json:"state"`
	Reason   string          `json:"reason,omitempty"`
	Message  string          `json:"message,omitempty"`
}

type gatewayRoutesCoverage struct {
	Restricted            bool     `json:"restricted,omitempty"`
	PermissionCheckFailed bool     `json:"permissionCheckFailed,omitempty"`
	UnsyncedKinds         []string `json:"unsyncedKinds,omitempty"`
	UnavailableKinds      []string `json:"unavailableKinds,omitempty"`
}

type gatewayRoutesResponse struct {
	Routes    []gatewayRouteVerdictRow `json:"routes"`
	Total     int                      `json:"total"`
	Truncated bool                     `json:"truncated,omitempty"`
	Coverage  gatewayRoutesCoverage    `json:"coverage"`
}

// handleGatewayRoutes returns ranked, caller-authorized attachment verdicts for
// Gateway API routes whose spec.parentRefs directly target one Gateway.
// ListenerSet-only routes are excluded (they belong on the ListenerSet page),
// and experimental spec.useDefaultGateways attachments are deferred.
//
// Restricted coverage is derived strictly from the caller's permissions and
// Radar's collection/sync scope — never from whether a hidden matching route
// exists in an unreadable namespace.
func (s *Server) handleGatewayRoutes(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")
	if namespace == "" || name == "" {
		s.writeError(w, http.StatusBadRequest, "namespace and name are required")
		return
	}

	namespaces, accessCheckFailed := s.parseNamespacesForUserWithStatus(withNamespaceFilter(r, namespace))
	if _, failure := s.preflightResourceList(r, "gateways", configrefs.GatewayAPIGroup, namespaces); failure != nil {
		if failure.code == readreason.UserNoNamespaceAccess && accessCheckFailed {
			failure = readFailuref(readreason.UserPermissionCheckFailed, "Radar could not determine your namespace access; retry when the permission check is available")
		}
		s.writeErrorCode(w, readStatusFor(failure.code), string(failure.code), failure.message)
		return
	}
	conn := k8s.BoundOrCurrent(r.Context())
	cache, ok := s.gateResourceRead(w, conn, "gateways", configrefs.GatewayAPIGroup)
	if !ok {
		return
	}

	session, err := k8s.BeginOwnershipReadFor(conn, cache)
	if err != nil {
		s.writeErrorCode(w, http.StatusServiceUnavailable, string(readreason.ClusterConnecting), "Resource cache is not ready")
		return
	}
	rs, ok := session.(relations.Session)
	if !ok {
		s.writeErrorCode(w, http.StatusServiceUnavailable, string(readreason.ReadError), "Relationship session unavailable")
		return
	}

	gwRef := resourceid.Ref{Group: configrefs.GatewayAPIGroup, Kind: "Gateway", Namespace: namespace, Name: name}
	gwObj, gwRead := rs.Borrow(gwRef)
	if gwRead.State == ownership.Absent {
		if !k8s.StillBound(r.Context()) || session.ValidateCaches() != nil {
			s.writeErrorCode(w, http.StatusServiceUnavailable, string(readreason.ConnectionChanged), errReadHandlesChanged.Error())
			return
		}
		s.writeErrorCode(w, http.StatusNotFound, string(readreason.ObjectNotFound), "Gateway not found")
		return
	}
	gw, isUnstructured := gwObj.(*unstructured.Unstructured)
	if gwRead.State != ownership.Present || !isUnstructured {
		if !k8s.StillBound(r.Context()) || session.ValidateCaches() != nil {
			s.writeErrorCode(w, http.StatusServiceUnavailable, string(readreason.ConnectionChanged), errReadHandlesChanged.Error())
			return
		}
		s.writeErrorCode(w, http.StatusServiceUnavailable, string(readreason.KindSyncPending), "Gateway cache is still syncing")
		return
	}

	resp := s.buildGatewayRoutesResponse(r, conn, cache, rs, gwRef, gw)
	if !k8s.StillBound(r.Context()) || session.ValidateCaches() != nil {
		s.writeErrorCode(w, http.StatusServiceUnavailable, string(readreason.ConnectionChanged), errReadHandlesChanged.Error())
		return
	}
	s.writeJSON(w, resp)
}

func (s *Server) buildGatewayRoutesResponse(r *http.Request, conn *k8s.Connection, cache *k8s.ResourceCache, rs relations.Session, gwRef resourceid.Ref, gw *unstructured.Unstructured) gatewayRoutesResponse {
	declaredPorts, declaredExists := gatewayDeclaredListeners(gw)
	activeController := s.gatewayActiveController(r, rs, gw)

	user := auth.UserFromContext(r.Context())
	var userNamespaces []string
	var userNSFailed bool
	if user != nil {
		userNamespaces, userNSFailed = s.getUserNamespacesWithStatus(r, nil)
	}
	// If Radar itself is namespace-scoped, mark collection scope as restricted
	// strictly from server configuration, never from hidden route existence.
	var coverage gatewayRoutesCoverage
	if k8s.ForceNamespaceScope {
		coverage.Restricted = true
	} else if perm := conn.CachedPermissionResult(); perm != nil && perm.NamespaceScoped {
		coverage.Restricted = true
	}

	var (
		allRows     []gatewayRouteVerdictRow
		unsynced    = map[string]bool{}
		unavailable = map[string]bool{}
	)

	catalog := rs.Catalog()
	indexName := relations.GatewayParents.ReferrersIndex.Name
	indexKey := relations.GatewayParents.ReferrersIndex.Key(gwRef)

	for _, spec := range gatewayRouteKindSpecs {
		routeGK := resourceid.GroupKind{Group: configrefs.GatewayAPIGroup, Kind: spec.kind}
		if _, known := catalog.Kind(routeGK); !known {
			if !catalog.CoversGroup(configrefs.GatewayAPIGroup) {
				unavailable[spec.kind] = true
			}
			continue
		}

		scope, restricted, permFailed, readable := s.gatewayRouteSearchScope(r, cache, user, userNamespaces, userNSFailed, spec.plural)
		if restricted {
			coverage.Restricted = true
		}
		if permFailed {
			coverage.PermissionCheckFailed = true
		}
		if !readable {
			continue
		}

		indexed := rs.Indexed(routeGK, indexName, []string{indexKey}, scope)
		for _, g := range indexed.Gaps {
			switch g.Reason {
			case readreason.KindSyncPending:
				unsynced[spec.kind] = true
			case readreason.RadarNamespaceNotCollected, readreason.RadarKindNotCollected, readreason.OutsideNamespacePin:
				coverage.Restricted = true
			default:
				unavailable[spec.kind] = true
			}
		}

		for _, item := range indexed.Objects {
			route, ok := item.Object.(*unstructured.Unstructured)
			if !ok {
				continue
			}
			rows := evaluateGatewayRouteVerdicts(gwRef, declaredPorts, declaredExists, activeController, spec.kind, route)
			allRows = append(allRows, rows...)
		}
	}

	if len(unsynced) > 0 {
		for k := range unsynced {
			coverage.UnsyncedKinds = append(coverage.UnsyncedKinds, k)
		}
		slices.Sort(coverage.UnsyncedKinds)
	}
	if len(unavailable) > 0 {
		for k := range unavailable {
			coverage.UnavailableKinds = append(coverage.UnavailableKinds, k)
		}
		slices.Sort(coverage.UnavailableKinds)
	}

	sortGatewayRouteVerdicts(allRows)

	total := len(allRows)
	truncated := total > gatewayRoutesResponseLimit
	if len(allRows) > gatewayRoutesResponseLimit {
		allRows = allRows[:gatewayRoutesResponseLimit]
	}
	if allRows == nil {
		allRows = []gatewayRouteVerdictRow{}
	}

	return gatewayRoutesResponse{
		Routes:    allRows,
		Total:     total,
		Truncated: truncated,
		Coverage:  coverage,
	}
}

// gatewayRouteSearchScope computes the caller's SearchScope for one route kind
// purely from permissions and namespace visibility (never from route data), so
// adding a denied route in another namespace leaves the response identical.
func (s *Server) gatewayRouteSearchScope(
	r *http.Request,
	cache *k8s.ResourceCache,
	user *auth.User,
	userNamespaces []string,
	userNSFailed bool,
	plural string,
) (scope ownership.SearchScope, restricted bool, permFailed bool, readable bool) {
	if user == nil {
		return ownership.SearchScope{AllNamespaces: true}, false, false, true
	}
	clusterAllowed, clusterDecided := s.canReadDecision(r, configrefs.GatewayAPIGroup, plural, "", "list")
	if clusterAllowed {
		if userNamespaces == nil {
			return ownership.SearchScope{AllNamespaces: true}, false, false, true
		}
		return ownership.SearchScope{Namespaces: userNamespaces}, true, false, len(userNamespaces) > 0
	}
	if !clusterDecided {
		return ownership.SearchScope{}, true, true, false
	}
	// Caller lacks cluster-wide list on this route kind: always restricted,
	// regardless of whether routes exist in unreadable namespaces.
	restricted = true
	if userNSFailed {
		return ownership.SearchScope{}, true, true, false
	}
	candidates := userNamespaces
	if candidates == nil {
		candidates = namespaceNamesInCache(cache)
	}
	if len(candidates) == 0 {
		return ownership.SearchScope{}, true, false, false
	}
	var allowed []string
	for _, ns := range candidates {
		ok, decided := s.canReadDecision(r, configrefs.GatewayAPIGroup, plural, ns, "list")
		if !decided {
			permFailed = true
			continue
		}
		if ok {
			allowed = append(allowed, ns)
		}
	}
	if len(allowed) == 0 {
		return ownership.SearchScope{}, true, permFailed, false
	}
	return ownership.SearchScope{Namespaces: allowed}, true, permFailed, true
}

func (s *Server) gatewayActiveController(r *http.Request, rs relations.Session, gw *unstructured.Unstructured) string {
	classRef, ok := configrefs.GatewayClassOf(gw)
	if !ok {
		return ""
	}
	if auth.UserFromContext(r.Context()) != nil {
		if canGet, _ := s.canReadDecision(r, configrefs.GatewayAPIGroup, "gatewayclasses", "", "get"); !canGet {
			if canList, _ := s.canReadDecision(r, configrefs.GatewayAPIGroup, "gatewayclasses", "", "list"); !canList {
				return ""
			}
		}
	}
	obj, read := rs.Borrow(classRef.Ref)
	if read.State != ownership.Present {
		return ""
	}
	gc, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return ""
	}
	controller, _, _ := unstructured.NestedString(gc.Object, "spec", "controllerName")
	return controller
}

func gatewayDeclaredListeners(gw *unstructured.Unstructured) (map[string]int64, map[string]bool) {
	ports := map[string]int64{}
	exists := map[string]bool{}
	raw, _, _ := unstructured.NestedSlice(gw.Object, "spec", "listeners")
	for _, item := range raw {
		lm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := lm["name"].(string)
		if name == "" {
			continue
		}
		exists[name] = true
		if port, ok := gatewayRoutePortValue(lm["port"]); ok {
			ports[name] = port
		}
	}
	return ports, exists
}

type routeParentReport struct {
	controllerName string
	sectionName    string
	port           *int64
	conditions     []map[string]any
	inferred       bool
}

type routeVerdict struct {
	state   string
	reason  string
	message string
}

func evaluateGatewayRouteVerdicts(
	gwRef resourceid.Ref,
	declaredPorts map[string]int64,
	declaredExists map[string]bool,
	activeController string,
	routeKind string,
	route *unstructured.Unstructured,
) []gatewayRouteVerdictRow {
	routeNS := route.GetNamespace()
	routeName := route.GetName()
	routeGen := route.GetGeneration()
	routeRef := gatewayRouteRef{
		Kind:      routeKind,
		Group:     configrefs.GatewayAPIGroup,
		Namespace: routeNS,
		Name:      routeName,
	}

	specParents, _, _ := unstructured.NestedSlice(route.Object, "spec", "parentRefs")
	if len(specParents) == 0 {
		return nil
	}
	statusParents, _, _ := unstructured.NestedSlice(route.Object, "status", "parents")

	var out []gatewayRouteVerdictRow
	for _, rawSpec := range specParents {
		specRef, ok := rawSpec.(map[string]any)
		if !ok || !configrefs.GatewayParentIsGateway(specRef) {
			continue
		}
		if configrefs.GatewayParentRefTarget(specRef, routeNS) != gwRef {
			continue
		}

		specSection, _ := specRef["sectionName"].(string)
		specPort, hasSpecPort := gatewayRoutePortValue(specRef["port"])
		var specPortPtr *int64
		if hasSpecPort {
			p := specPort
			specPortPtr = &p
		}

		var exactReports []routeParentReport
		expandedByListener := map[string][]routeParentReport{}
		var expandedListenerOrder []string
		expandedByPort := map[int64][]routeParentReport{}
		var expandedPortOrder []int64

		hasDeclaredPort := func(port int64) bool {
			for name := range declaredExists {
				if p, ok := declaredPorts[name]; ok && p == port {
					return true
				}
			}
			return false
		}

		for _, rawStatus := range statusParents {
			pm, ok := rawStatus.(map[string]any)
			if !ok {
				continue
			}
			ctrl, _ := pm["controllerName"].(string)
			if activeController != "" && ctrl != activeController {
				continue
			}
			statusRef, _ := pm["parentRef"].(map[string]any)
			if len(statusRef) == 0 || !configrefs.GatewayParentIsGateway(statusRef) {
				continue
			}
			if configrefs.GatewayParentRefTarget(statusRef, routeNS) != gwRef {
				continue
			}
			conds := extractRouteConditions(pm["conditions"])
			statusSection, _ := statusRef["sectionName"].(string)
			statusPort, hasStatusPort := gatewayRoutePortValue(statusRef["port"])
			var statusPortPtr *int64
			if hasStatusPort {
				p := statusPort
				statusPortPtr = &p
			}

			if configrefs.GatewayParentRefInSpec(statusRef, []any{specRef}, routeNS) {
				exactReports = append(exactReports, routeParentReport{
					controllerName: ctrl,
					sectionName:    statusSection,
					port:           statusPortPtr,
					conditions:     conds,
				})
				continue
			}

			// Expanded listener- or port-scoped reports for unscoped or port-only spec parentRefs.
			if specSection != "" || !hasProvenCurrentCondition(conds, routeGen) {
				continue
			}
			if statusSection != "" {
				if !declaredExists[statusSection] {
					continue
				}
				declaredPort, hasDeclared := declaredPorts[statusSection]
				if hasSpecPort {
					// Port-only expansion: attach to listener L only when L's declared
					// port matches P (and status port, if set, agrees with P).
					if (hasStatusPort && statusPort != specPort) || !hasDeclared || declaredPort != specPort {
						continue
					}
				} else if hasStatusPort && (!hasDeclared || declaredPort != statusPort) {
					// Unscoped expansion with a reported port: require port to match listener.
					continue
				}
				if _, seen := expandedByListener[statusSection]; !seen {
					expandedListenerOrder = append(expandedListenerOrder, statusSection)
				}
				expandedByListener[statusSection] = append(expandedByListener[statusSection], routeParentReport{
					controllerName: ctrl,
					sectionName:    statusSection,
					port:           statusPortPtr,
					conditions:     conds,
					inferred:       true,
				})
			} else if !hasSpecPort && hasStatusPort && hasDeclaredPort(statusPort) {
				// Unscoped spec ref with a current port-only status report: keep at port scope.
				if _, seen := expandedByPort[statusPort]; !seen {
					expandedPortOrder = append(expandedPortOrder, statusPort)
				}
				expandedByPort[statusPort] = append(expandedByPort[statusPort], routeParentReport{
					controllerName: ctrl,
					port:           statusPortPtr,
					conditions:     conds,
					inferred:       true,
				})
			}
		}

		// For port-only or unscoped refs, emit current named-listener and port-scoped
		// expanded rows separately so an aggregate acceptance can never hide a
		// listener-level rejection. Keep the exact aggregate row when exact reports
		// exist or when nothing expanded.
		if specSection == "" && (len(expandedListenerOrder) > 0 || len(expandedPortOrder) > 0) {
			if len(exactReports) > 0 {
				v := aggregateRouteReports(exactReports, routeGen, activeController)
				out = append(out, gatewayRouteVerdictRow{
					Route:    routeRef,
					Listener: "",
					Port:     specPortPtr,
					State:    v.state,
					Reason:   v.reason,
					Message:  v.message,
				})
			}
			slices.Sort(expandedListenerOrder)
			for _, listenerName := range expandedListenerOrder {
				v := aggregateRouteReports(expandedByListener[listenerName], routeGen, activeController)
				var rowPort *int64
				if specPortPtr != nil {
					p := *specPortPtr
					rowPort = &p
				}
				out = append(out, gatewayRouteVerdictRow{
					Route:    routeRef,
					Listener: listenerName,
					Port:     rowPort,
					State:    v.state,
					Reason:   v.reason,
					Message:  v.message,
				})
			}
			slices.Sort(expandedPortOrder)
			for _, port := range expandedPortOrder {
				p := port
				v := aggregateRouteReports(expandedByPort[port], routeGen, activeController)
				out = append(out, gatewayRouteVerdictRow{
					Route:    routeRef,
					Listener: "",
					Port:     &p,
					State:    v.state,
					Reason:   v.reason,
					Message:  v.message,
				})
			}
			continue
		}

		v := aggregateRouteReports(exactReports, routeGen, activeController)
		out = append(out, gatewayRouteVerdictRow{
			Route:    routeRef,
			Listener: specSection,
			Port:     specPortPtr,
			State:    v.state,
			Reason:   v.reason,
			Message:  v.message,
		})
	}
	return out
}

func extractRouteConditions(raw any) []map[string]any {
	slice, _ := raw.([]any)
	if len(slice) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(slice))
	for _, item := range slice {
		if cm, ok := item.(map[string]any); ok {
			out = append(out, cm)
		}
	}
	return out
}

func routeConditionObservedGen(cm map[string]any) int64 {
	v, ok := gatewayRoutePortValue(cm["observedGeneration"])
	if !ok {
		return 0
	}
	return v
}

func hasProvenCurrentCondition(conds []map[string]any, routeGen int64) bool {
	if routeGen <= 0 {
		return false
	}
	for _, cm := range conds {
		if routeConditionObservedGen(cm) == routeGen {
			return true
		}
	}
	return false
}

func lastCurrentRouteCondition(report routeParentReport, condType string, routeGen int64) map[string]any {
	var found map[string]any
	for _, cm := range report.conditions {
		if t, _ := cm["type"].(string); t != condType {
			continue
		}
		obs := routeConditionObservedGen(cm)
		if report.inferred {
			if routeGen <= 0 || obs != routeGen {
				continue
			}
		} else {
			if routeGen > 0 && obs > 0 && obs != routeGen {
				continue
			}
		}
		found = cm
	}
	return found
}

func hasSupersededExactCondition(reports []routeParentReport, routeGen int64) bool {
	if routeGen <= 0 {
		return false
	}
	for _, rep := range reports {
		if rep.inferred {
			continue
		}
		for _, cm := range rep.conditions {
			t, _ := cm["type"].(string)
			if t != "Accepted" && t != "ResolvedRefs" {
				continue
			}
			if obs := routeConditionObservedGen(cm); obs > 0 && obs != routeGen {
				return true
			}
		}
	}
	return false
}

func evaluateSingleReport(report routeParentReport, routeGen int64) (routeVerdict, bool) {
	accepted := lastCurrentRouteCondition(report, "Accepted", routeGen)
	resolved := lastCurrentRouteCondition(report, "ResolvedRefs", routeGen)
	if accepted == nil && resolved == nil {
		return routeVerdict{}, false
	}
	reasonAndMessage := func(cm map[string]any) (string, string) {
		if cm == nil {
			return "", ""
		}
		reason, _ := cm["reason"].(string)
		message, _ := cm["message"].(string)
		return reason, message
	}
	acceptedStatus, _ := accepted["status"].(string)
	resolvedStatus, _ := resolved["status"].(string)
	if acceptedStatus == "False" {
		reason, message := reasonAndMessage(accepted)
		return routeVerdict{state: "rejected", reason: reason, message: message}, true
	}
	if resolvedStatus == "False" {
		reason, message := reasonAndMessage(resolved)
		return routeVerdict{state: "unresolved", reason: reason, message: message}, true
	}
	if acceptedStatus == "True" && resolvedStatus == "True" {
		return routeVerdict{state: "accepted"}, true
	}
	if accepted != nil && acceptedStatus != "True" {
		reason, message := reasonAndMessage(accepted)
		return routeVerdict{state: "unknown", reason: reason, message: message}, true
	}
	if resolved != nil && resolvedStatus != "True" {
		reason, message := reasonAndMessage(resolved)
		return routeVerdict{state: "unknown", reason: reason, message: message}, true
	}
	return routeVerdict{state: "pending"}, true
}

func aggregateRouteReports(reports []routeParentReport, routeGen int64, activeController string) routeVerdict {
	if len(reports) == 0 {
		return routeVerdict{state: "unreported"}
	}
	sorted := slices.Clone(reports)
	slices.SortStableFunc(sorted, func(a, b routeParentReport) int {
		return cmp.Compare(a.controllerName, b.controllerName)
	})

	// Reduce to one worst current verdict per controllerName first, so multiple
	// reports from a single controller never look like conflicting controllers.
	perController := map[string]routeVerdict{}
	var controllers []string
	for _, rep := range sorted {
		v, ok := evaluateSingleReport(rep, routeGen)
		if !ok {
			continue
		}
		if prev, seen := perController[rep.controllerName]; !seen {
			controllers = append(controllers, rep.controllerName)
			perController[rep.controllerName] = v
		} else if gatewayRouteStateRank(v.state) < gatewayRouteStateRank(prev.state) {
			perController[rep.controllerName] = v
		}
	}
	if len(controllers) == 0 {
		if hasSupersededExactCondition(reports, routeGen) {
			return routeVerdict{state: "pending"}
		}
		return routeVerdict{state: "unreported"}
	}
	if len(controllers) == 1 {
		return perController[controllers[0]]
	}

	// When GatewayClass controllerName is unreadable and distinct controllers
	// report conflicting states, surface an explicit unknown verdict instead of
	// silently picking one.
	if activeController == "" {
		firstState := perController[controllers[0]].state
		for _, c := range controllers[1:] {
			if perController[c].state != firstState {
				return routeVerdict{
					state:   "unknown",
					reason:  "ConflictingControllers",
					message: "Multiple controllers reported different statuses for this parent.",
				}
			}
		}
	}

	best := perController[controllers[0]]
	for _, c := range controllers[1:] {
		if v := perController[c]; gatewayRouteStateRank(v.state) < gatewayRouteStateRank(best.state) {
			best = v
		}
	}
	return best
}

func gatewayRouteStateRank(state string) int {
	switch state {
	case "rejected":
		return 0
	case "unresolved":
		return 1
	case "unknown":
		return 2
	case "pending":
		return 3
	case "unreported":
		return 4
	case "accepted":
		return 5
	default:
		return 6
	}
}

func sortGatewayRouteVerdicts(rows []gatewayRouteVerdictRow) {
	slices.SortStableFunc(rows, func(a, b gatewayRouteVerdictRow) int {
		if c := cmp.Compare(gatewayRouteStateRank(a.State), gatewayRouteStateRank(b.State)); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Route.Namespace, b.Route.Namespace); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Route.Name, b.Route.Name); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Route.Kind, b.Route.Kind); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Listener, b.Listener); c != 0 {
			return c
		}
		ap, bp := int64(-1), int64(-1)
		if a.Port != nil {
			ap = *a.Port
		}
		if b.Port != nil {
			bp = *b.Port
		}
		return cmp.Compare(ap, bp)
	})
}

func gatewayRoutePortValue(v any) (int64, bool) {
	switch t := v.(type) {
	case int64:
		return t, true
	case int32:
		return int64(t), true
	case int:
		return int64(t), true
	case float64:
		return int64(t), true
	default:
		return 0, false
	}
}
