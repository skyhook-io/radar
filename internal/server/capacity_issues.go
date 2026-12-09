package server

import (
	"net/http"
	"strings"
	"sync"
	"time"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/subject"
)

type capacityIssueProjection struct {
	available bool
	grouped   []issues.Issue
	idsByRef  map[string]map[string]struct{}
	flatByRef map[string][]issues.Issue
}

type capacityIssueMemo struct {
	mu          sync.Mutex
	ttl         time.Duration
	contextName string
	resource    *k8s.ResourceCache
	dynamic     *k8s.DynamicResourceCache
	discovery   *k8s.ResourceDiscovery
	expiresAt   time.Time
	flat        []issues.Issue
}

func newCapacityIssueMemo(ttl time.Duration) *capacityIssueMemo {
	return &capacityIssueMemo{ttl: ttl}
}

func (m *capacityIssueMemo) load(
	contextName string,
	resource *k8s.ResourceCache,
	dynamic *k8s.DynamicResourceCache,
	discovery *k8s.ResourceDiscovery,
	build func() []issues.Issue,
	valid func() bool,
) ([]issues.Issue, bool) {
	if m == nil || m.ttl <= 0 {
		flat := build()
		return flat, valid == nil || valid()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.contextName == contextName && m.resource == resource && m.dynamic == dynamic && m.discovery == discovery && time.Now().Before(m.expiresAt) {
		if valid != nil && !valid() {
			return nil, false
		}
		return m.flat, true
	}
	flat := build()
	if valid != nil && !valid() {
		return nil, false
	}
	m.contextName = contextName
	m.resource = resource
	m.dynamic = dynamic
	m.discovery = discovery
	m.expiresAt = time.Now().Add(m.ttl)
	m.flat = flat
	return flat, true
}

func (m *capacityIssueMemo) clear() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.contextName = ""
	m.resource = nil
	m.dynamic = nil
	m.discovery = nil
	m.expiresAt = time.Time{}
	m.flat = nil
	m.mu.Unlock()
}

func (s *Server) capacityIssuesForRequest(r *http.Request) capacityIssueProjection {
	conn := k8s.BoundOrCurrent(r.Context())
	contextName := conn.ContextName()
	provider := issues.NewCacheProviderFor(conn)
	if provider == nil {
		return newCapacityIssueProjection(nil, false)
	}
	resource, dynamic, discovery := provider.CacheIdentity()
	flat, available := s.capacityIssueMemo.load(contextName, resource, dynamic, discovery, func() []issues.Issue {
		composed := issues.Compose(provider, issues.Filters{
			SkipPodTemplateContext:        true,
			Limit:                         issues.NoLimit,
			IncludeClusterScopedKarpenter: true,
			AllowUnfilteredEvidence:       true,
		})
		capacity := make([]issues.Issue, 0, len(composed))
		for _, issue := range composed {
			if issue.CapacityRelevant || capacityActionCodeForIssue(issue.Reason) != "" {
				capacity = append(capacity, issue)
			}
		}
		return capacity
	}, func() bool {
		return k8s.StillBound(r.Context()) &&
			resource == conn.ResourceCache() &&
			dynamic == conn.DynamicResourceCache()
	})
	if !available {
		return newCapacityIssueProjection(nil, false)
	}
	namespaces := s.capacityNamespacesForUser(r)
	return newCapacityIssueProjection(capacityVisibleIssues(flat, namespaces, s.issueClusterScopedAccess(r), s.issueSubjectAccess(r), s.issueRelatedResourceAccess(r), s.issueEvidenceAccess(r)), true)
}

// memoizedVisibleIssuesForSubjects loads the cached flat issue list for the
// bound cluster, narrows it to the caller-provided subject keys, and authorizes
// every returned issue through capacityVisibleIssues before leaving this file.
// Keeping unfiltered memo composition confined to capacity_issues.go preserves
// TestUserIssueProjectionsSupplyAuthorizers without exposing raw issues.
func (s *Server) memoizedVisibleIssuesForSubjects(
	r *http.Request,
	conn *k8s.Connection,
	contextName string,
	expectedResource *k8s.ResourceCache,
	expectedDynamic *k8s.DynamicResourceCache,
	expectedDiscovery *k8s.ResourceDiscovery,
	subjectKey func(group, kind, namespace, name string) string,
	relevantSubjects map[string]bool,
	allowedNamespaces []string,
	stillCurrent func() bool,
) ([]issues.Issue, bool) {
	if len(relevantSubjects) == 0 {
		return nil, true
	}
	provider := issues.NewCacheProviderFor(conn)
	if provider == nil {
		return nil, true
	}
	resource, dynamic, discovery := provider.CacheIdentity()
	if resource != expectedResource || dynamic != expectedDynamic || discovery != expectedDiscovery {
		return nil, false
	}
	flat, available := s.gpuIssueMemo.load(
		contextName,
		resource,
		dynamic,
		discovery,
		func() []issues.Issue {
			return issues.Compose(provider, issues.Filters{
				SkipPodTemplateContext:  true,
				Limit:                   issues.NoLimit,
				AllowUnfilteredEvidence: true,
			})
		},
		stillCurrent,
	)
	if !available {
		return nil, false
	}
	candidates := make([]issues.Issue, 0, len(relevantSubjects))
	for _, iss := range flat {
		if relevantSubjects[subjectKey(iss.Group, iss.Kind, iss.Namespace, iss.Name)] {
			candidates = append(candidates, iss)
		}
	}
	if len(candidates) == 0 {
		return nil, true
	}
	return capacityVisibleIssues(
		candidates,
		allowedNamespaces,
		s.issueClusterScopedAccess(r),
		s.issueSubjectAccess(r),
		s.issueRelatedResourceAccess(r),
		s.issueEvidenceAccess(r),
	), true
}

// hasMemoizedVisibleNonNodeIssuesInNamespaces reports whether the caller can
// see any non-Node issue inside targetNamespaces. Lives alongside
// memoizedVisibleIssuesForSubjects so unfiltered memo composition remains
// confined to capacity_issues.go and every check runs through caller
// authorization.
func (s *Server) hasMemoizedVisibleNonNodeIssuesInNamespaces(
	r *http.Request,
	conn *k8s.Connection,
	contextName string,
	expectedResource *k8s.ResourceCache,
	expectedDynamic *k8s.DynamicResourceCache,
	expectedDiscovery *k8s.ResourceDiscovery,
	targetNamespaces map[string]bool,
	allowedNamespaces []string,
	stillCurrent func() bool,
) (bool, bool) {
	if len(targetNamespaces) == 0 {
		return false, true
	}
	provider := issues.NewCacheProviderFor(conn)
	if provider == nil {
		return false, true
	}
	resource, dynamic, discovery := provider.CacheIdentity()
	if resource != expectedResource || dynamic != expectedDynamic || discovery != expectedDiscovery {
		return false, false
	}
	flat, available := s.gpuIssueMemo.load(
		contextName,
		resource,
		dynamic,
		discovery,
		func() []issues.Issue {
			return issues.Compose(provider, issues.Filters{
				SkipPodTemplateContext:  true,
				Limit:                   issues.NoLimit,
				AllowUnfilteredEvidence: true,
			})
		},
		stillCurrent,
	)
	if !available {
		return false, false
	}
	candidates := make([]issues.Issue, 0)
	for _, iss := range flat {
		if iss.Namespace != "" && targetNamespaces[iss.Namespace] {
			candidates = append(candidates, iss)
		}
	}
	if len(candidates) == 0 {
		return false, true
	}
	visible := capacityVisibleIssues(
		candidates,
		allowedNamespaces,
		s.issueClusterScopedAccess(r),
		s.issueSubjectAccess(r),
		s.issueRelatedResourceAccess(r),
		s.issueEvidenceAccess(r),
	)
	return len(visible) > 0, true
}

func capacityVisibleIssues(
	in []issues.Issue,
	namespaces []string,
	canReadClusterScoped func(kind, group string) bool,
	canReadSubject func(issues.Ref) bool,
	canReadRelated func(issues.Ref) bool,
	canReadEvidence func(issues.EvidenceRead) bool,
) []issues.Issue {
	allowed := make(map[string]struct{}, len(namespaces))
	for _, namespace := range namespaces {
		allowed[namespace] = struct{}{}
	}
	// The same rule Compose applies to a namespaced row and its owner, within
	// the namespaces Capacity reads for this caller.
	readable := func(ref issues.Ref) bool {
		_, ok := allowed[ref.Namespace]
		return (namespaces == nil || ok) && (canReadSubject == nil || canReadSubject(ref))
	}
	out := make([]issues.Issue, 0, len(in))
	for _, issue := range in {
		// The memo keeps findings with inventory dependencies in full for this check.
		shown, ok := issues.ForEvidence(issue, canReadEvidence, false)
		if !ok || !issues.CanReadIssueRelatedRefs(shown, canReadRelated) {
			continue
		}
		issue = shown
		// The memo composes user-agnostically; per-user redaction of
		// referenced-by-NodePool context and owners happens here, at read time.
		issue = issues.RedactIssueRelatedRefs(issue, canReadRelated)
		issue = issues.WithReadableOwner(issue, readable, canReadClusterScoped)
		if issue.Namespace == "" {
			if canReadClusterScoped == nil || canReadClusterScoped(issue.Kind, issue.Group) {
				out = append(out, issue)
			}
			continue
		}
		if readable(issues.Ref{Group: issue.Group, Kind: issue.Kind, Namespace: issue.Namespace, Name: issue.Name}) {
			out = append(out, issue)
		}
	}
	return out
}

func newCapacityIssueProjection(flat []issues.Issue, available bool) capacityIssueProjection {
	projection := capacityIssueProjection{
		available: available,
		grouped:   issues.GroupIssues(flat),
		idsByRef:  map[string]map[string]struct{}{},
		flatByRef: map[string][]issues.Issue{},
	}
	for _, issue := range flat {
		ref := subject.Ref{Group: issue.Group, Kind: issue.Kind, Namespace: issue.Namespace, Name: issue.Name}
		projection.mark(ref, issue.ID)
		if issue.CapacityRelevant {
			key := capacityIssueRefKey(ref)
			projection.flatByRef[key] = append(projection.flatByRef[key], issue)
		}
		if issue.Owner.Kind != "" {
			projection.mark(subject.Ref(issue.Owner), issue.ID)
		}
	}
	return projection
}

func (p capacityIssueProjection) mark(ref subject.Ref, id string) {
	if ref.Kind == "" || ref.Name == "" || id == "" {
		return
	}
	key := capacityIssueRefKey(ref)
	if p.idsByRef[key] == nil {
		p.idsByRef[key] = map[string]struct{}{}
	}
	p.idsByRef[key][id] = struct{}{}
}

func capacityIssueRefKey(ref subject.Ref) string {
	return ref.Group + "\x00" + strings.ToLower(ref.Kind) + "\x00" + ref.Namespace + "\x00" + ref.Name
}

func (p capacityIssueProjection) related(refs ...subject.Ref) []issuesapi.Issue {
	ids := map[string]struct{}{}
	for _, ref := range refs {
		for id := range p.idsByRef[capacityIssueRefKey(ref)] {
			ids[id] = struct{}{}
		}
	}
	out := make([]issuesapi.Issue, 0, len(ids))
	for _, issue := range p.grouped {
		if _, ok := ids[issue.ID]; ok {
			out = append(out, issue)
		}
	}
	return out
}

func (p capacityIssueProjection) attachPools(model *capacitymodel.Model) {
	if model == nil {
		return
	}
	for index := range model.Pools {
		pool := &model.Pools[index]
		refs := []subject.Ref{pool.Observation.Resource.Ref}
		if nodeClass := pool.Observation.NodeClass; nodeClass != nil {
			refs = append(refs, subject.Ref{
				Group: nodeClass.Reference.Group,
				Kind:  nodeClass.Reference.Kind,
				Name:  nodeClass.Reference.Name,
			})
		}
		for _, claim := range pool.Claims {
			refs = append(refs, claim.Resource.Ref)
		}
		pool.Observation.Issues = p.related(refs...)
	}
}

func (p capacityIssueProjection) attachDemand(groups []capacitymodel.DemandGroupModel) {
	for index := range groups {
		group := &groups[index].Group
		podRefs := make(map[string]struct{}, group.PodCount)
		for _, ref := range groups[index].PodRefs() {
			podRefs[capacityIssueRefKey(ref)] = struct{}{}
		}
		flat := make([]issues.Issue, 0)
		for ref := range podRefs {
			for _, issue := range p.flatByRef[ref] {
				dup := issue
				dup.Owner = issues.Ref{}
				if group.Owner != nil {
					dup.Owner = issues.Ref(*group.Owner)
				}
				dup.DiagnosticContext = nil
				dup.IncidentParent = nil
				dup.ChangeContext = nil
				dup.CorrelatedChanges = nil
				dup.NoRecentChanges = nil
				issues.RebindIdentity(&dup)
				flat = append(flat, dup)
			}
		}
		for _, issue := range issues.GroupIssues(flat) {
			if issue.CapacityRelevant {
				group.Issues = append(group.Issues, issue)
			}
		}
	}
}
